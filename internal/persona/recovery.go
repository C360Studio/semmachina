package persona

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
)

const (
	// RunnerRecoveryStream is the single JetStream stream holding both
	// per-task revisioned recovery locators and chunked immutable recovery
	// bodies (pending spend events and completed outcomes) only when spend
	// publication is outstanding. Keeping locators and candidate chunks/meta
	// in the same stream lets the broker fence every chunk and metadata write
	// on the exact active reservation revision for that task's locator subject.
	RunnerRecoveryStream = "PERSONA_RUNNER_RECOVERY"

	recoveryLocatorSubjectPrefix = "persona.recovery.loc."
	recoveryChunkSubjectPrefix   = "persona.recovery.chunk."
	recoveryMetaSubjectPrefix    = "persona.recovery.meta."

	recoveryChunkSize  = 128 * 1024 // 128 KiB chunks, matching NATS ObjectStore default
	versionNonceHexLen = 16
	sha256HexLen       = 64
)

// ErrRecoveryConflict reports that a conditional recovery locator update,
// fenced chunk/metadata write, or retirement lost a broker-enforced CAS race.
var ErrRecoveryConflict = errors.New("recovery locator version conflict")

type pendingSpend struct {
	MsgID string `json:"msg_id"`
	Data  []byte `json:"data"`
}

type recoveryRecord struct {
	TaskID    string                            `json:"task_id"`
	Role      string                            `json:"role"`
	Iteration int                               `json:"iteration"`
	Messages  []modelwire.Message               `json:"messages,omitempty"`
	Resp      *modelwire.ChatCompletionResponse `json:"resp,omitempty"`
	CallErr   string                            `json:"call_err,omitempty"`
	TimedOut  bool                              `json:"timed_out,omitempty"`
	SpendOnly bool                              `json:"spend_only,omitempty"`
	Spends    []pendingSpend                    `json:"spends"`
}

// recoveryLocator binds one task's locator subject to strictly validated
// version nonces. Chunk and metadata subjects are ALWAYS derived
// deterministically from (delivery task key, nonce) — never read from an
// untrusted path field.
//
// CandidateVersion is reserved by broker CAS BEFORE any chunk write, and every
// chunk and metadata publish is fenced by the broker on that reservation
// revision. Takeover CASes CandidateClosed=true first, immediately fencing out
// any paused writer without relying on clocks.
type recoveryLocator struct {
	TaskID             string `json:"task_id"`
	Version            string `json:"version,omitempty"`
	PredecessorVersion string `json:"predecessor_version,omitempty"`
	CandidateVersion   string `json:"candidate_version,omitempty"`
	CandidateClosed    bool   `json:"candidate_closed,omitempty"`
	Retiring           bool   `json:"retiring,omitempty"`
}

type recoveryBodyMeta struct {
	TaskID    string `json:"task_id"`
	Version   string `json:"version"`
	Size      int64  `json:"size"`
	Chunks    int    `json:"chunks"`
	ChunkSize int    `json:"chunk_size"`
	SHA256    string `json:"sha256"`
}

type loadedRecovery struct {
	record      *recoveryRecord
	version     string
	rev         uint64
	retiring    bool
	unpersisted bool
}

type recoveryStore interface {
	Load(ctx context.Context, taskID string, validate func([]byte) error) (data []byte, version string, rev uint64, retiring bool, found bool, err error)
	Save(ctx context.Context, taskID string, expectedRev uint64, data []byte) (version string, rev uint64, err error)
	Retire(ctx context.Context, taskID, expectedVersion string) error
}

type objectRecoveryStore struct {
	client     *natsclient.Client
	streamName string

	// Optional hooks used only by internal package tests to deterministically
	// inject concurrent replacements, paused writers, or cleanup failures.
	beforeLocatorCAS    func() error
	beforeReserveCAS    func() error
	beforeBodyWrite     func() error
	beforeChunkWrite    func(chunkIdx int) error
	beforeMetaWrite     func() error
	beforePromoteCAS    func() error
	beforeMarkerCleanup func() error
}

func newObjectRecoveryStore(client *natsclient.Client) *objectRecoveryStore {
	return &objectRecoveryStore{
		client:     client,
		streamName: RunnerRecoveryStream,
	}
}

func recoveryTaskKey(taskID string) string {
	sum := sha256.Sum256([]byte(taskID))
	return hex.EncodeToString(sum[:])
}

func recoveryLocatorSubject(taskID string) string {
	return recoveryLocatorSubjectPrefix + recoveryTaskKey(taskID)
}

func recoveryChunkSubject(taskID, version string, idx int) string {
	return fmt.Sprintf("%s%s.%s.%d", recoveryChunkSubjectPrefix, recoveryTaskKey(taskID), version, idx)
}

func recoveryChunkWildcard(taskID, version string) string {
	return fmt.Sprintf("%s%s.%s.>", recoveryChunkSubjectPrefix, recoveryTaskKey(taskID), version)
}

func recoveryMetaSubject(taskID, version string) string {
	return fmt.Sprintf("%s%s.%s", recoveryMetaSubjectPrefix, recoveryTaskKey(taskID), version)
}

func newVersionNonce() string {
	var nonce [versionNonceHexLen / 2]byte
	_, _ = rand.Read(nonce[:])
	return hex.EncodeToString(nonce[:])
}

func isLowerHex(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isValidVersionNonce(v string) bool {
	return isLowerHex(v, versionNonceHexLen)
}

func formatVersionToken(rev uint64, loc recoveryLocator) string {
	state := "active"
	if loc.Retiring {
		state = "retiring"
	}
	return fmt.Sprintf("%d|%s|%s|%s", rev, state, loc.Version, loc.PredecessorVersion)
}

func parseVersionToken(token string) (rev uint64, loc recoveryLocator, err error) {
	parts := strings.SplitN(token, "|", 4)
	if len(parts) != 4 {
		return 0, recoveryLocator{}, fmt.Errorf("malformed recovery version token %q", token)
	}
	rev, err = strconv.ParseUint(parts[0], 10, 64)
	if err != nil || rev == 0 {
		return 0, recoveryLocator{}, fmt.Errorf("malformed recovery revision in %q", token)
	}
	loc = recoveryLocator{
		Retiring:           parts[1] == "retiring",
		Version:            parts[2],
		PredecessorVersion: parts[3],
	}
	if !isValidVersionNonce(loc.Version) {
		return 0, recoveryLocator{}, fmt.Errorf("invalid recovery version nonce %q", loc.Version)
	}
	if loc.PredecessorVersion != "" && (!isValidVersionNonce(loc.PredecessorVersion) || loc.PredecessorVersion == loc.Version) {
		return 0, recoveryLocator{}, fmt.Errorf("invalid recovery predecessor nonce %q", loc.PredecessorVersion)
	}
	return rev, loc, nil
}

func decodeLocator(data []byte, expectedTaskID string) (recoveryLocator, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var loc recoveryLocator
	if err := dec.Decode(&loc); err != nil {
		return recoveryLocator{}, fmt.Errorf("decode recovery locator: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return recoveryLocator{}, errors.New("recovery locator has trailing JSON data")
	}
	if loc.TaskID != expectedTaskID {
		return recoveryLocator{}, fmt.Errorf("recovery locator task_id %q does not match delivery task %q",
			loc.TaskID, expectedTaskID)
	}
	if loc.Version == "" && loc.CandidateVersion == "" && loc.PredecessorVersion == "" {
		return recoveryLocator{}, errors.New("recovery locator carries no version nonce")
	}
	if loc.Version != "" && !isValidVersionNonce(loc.Version) {
		return recoveryLocator{}, fmt.Errorf("recovery locator has invalid version nonce %q", loc.Version)
	}
	if loc.PredecessorVersion != "" && (!isValidVersionNonce(loc.PredecessorVersion) || loc.PredecessorVersion == loc.Version) {
		return recoveryLocator{}, fmt.Errorf("recovery locator has invalid predecessor nonce %q", loc.PredecessorVersion)
	}
	if loc.CandidateVersion != "" {
		if loc.Retiring {
			return recoveryLocator{}, errors.New("retiring recovery locator must not carry a candidate version")
		}
		if !isValidVersionNonce(loc.CandidateVersion) ||
			loc.CandidateVersion == loc.Version ||
			loc.CandidateVersion == loc.PredecessorVersion {
			return recoveryLocator{}, fmt.Errorf("recovery locator has invalid candidate nonce %q", loc.CandidateVersion)
		}
	} else if loc.CandidateClosed {
		return recoveryLocator{}, errors.New("recovery locator marks candidate_closed without candidate_version")
	}
	return loc, nil
}

func decodeBodyMeta(data []byte, expectedTaskID, expectedVersion string) (recoveryBodyMeta, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var meta recoveryBodyMeta
	if err := dec.Decode(&meta); err != nil {
		return recoveryBodyMeta{}, fmt.Errorf("decode recovery metadata: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return recoveryBodyMeta{}, errors.New("recovery metadata has trailing JSON data")
	}
	if meta.TaskID != expectedTaskID {
		return recoveryBodyMeta{}, fmt.Errorf("recovery metadata task_id %q does not match %q", meta.TaskID, expectedTaskID)
	}
	if meta.Version != expectedVersion {
		return recoveryBodyMeta{}, fmt.Errorf("recovery metadata version %q does not match %q", meta.Version, expectedVersion)
	}
	if meta.Size < 0 || meta.Chunks < 0 || meta.ChunkSize <= 0 {
		return recoveryBodyMeta{}, fmt.Errorf("recovery metadata has invalid dimensions size=%d chunks=%d chunk_size=%d",
			meta.Size, meta.Chunks, meta.ChunkSize)
	}
	wantChunks := 0
	if meta.Size > 0 {
		wantChunks = int((meta.Size + int64(meta.ChunkSize) - 1) / int64(meta.ChunkSize))
	}
	if meta.Chunks != wantChunks {
		return recoveryBodyMeta{}, fmt.Errorf("recovery metadata chunk count %d does not match expected %d for size %d",
			meta.Chunks, wantChunks, meta.Size)
	}
	if !isLowerHex(meta.SHA256, sha256HexLen) {
		return recoveryBodyMeta{}, fmt.Errorf("recovery metadata has invalid sha256 %q", meta.SHA256)
	}
	return meta, nil
}

func (s *objectRecoveryStore) Load(
	ctx context.Context,
	taskID string,
	validate func([]byte) error,
) ([]byte, string, uint64, bool, bool, error) {
	js, err := s.client.JetStream()
	if err != nil {
		return nil, "", 0, false, false, fmt.Errorf("open jetstream for recovery read: %w", err)
	}
	stream, err := js.Stream(ctx, s.streamName)
	if err != nil {
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			return nil, "", 0, false, false, nil
		}
		return nil, "", 0, false, false, fmt.Errorf("open recovery stream %s: %w", s.streamName, err)
	}
	rawMsg, err := stream.GetLastMsgForSubject(ctx, recoveryLocatorSubject(taskID))
	if err != nil {
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return nil, "", 0, false, false, nil
		}
		return nil, "", 0, false, false, fmt.Errorf("read recovery locator for %s: %w", taskID, err)
	}
	loc, err := decodeLocator(rawMsg.Data, taskID)
	if err != nil {
		return nil, "", 0, false, false, fmt.Errorf("invalid recovery locator for %s: %w", taskID, err)
	}
	curRev := rawMsg.Sequence

	if loc.Retiring {
		if loc.Version != "" {
			return nil, formatVersionToken(curRev, loc), curRev, true, true, nil
		}
		if err := s.finishAbandonedInitial(ctx, stream, taskID, curRev, loc); err != nil {
			return nil, "", 0, false, false, err
		}
		return nil, "", 0, false, false, nil
	}

	if loc.PredecessorVersion != "" {
		curRev, loc, err = s.drainPredecessor(ctx, js, stream, taskID, curRev, loc)
		if err != nil {
			return nil, "", 0, false, false, err
		}
	}

	if loc.CandidateVersion != "" {
		var candData []byte
		var absent bool
		curRev, loc, candData, absent, err = s.resolveCandidate(ctx, js, stream, taskID, curRev, loc, validate)
		if err != nil {
			return nil, "", 0, false, false, err
		}
		if absent {
			return nil, "", 0, false, false, nil
		}
		if candData != nil {
			return candData, formatVersionToken(curRev, loc), curRev, false, true, nil
		}
	}

	data, hasMeta, err := s.readBody(ctx, stream, taskID, loc.Version)
	if err != nil {
		return nil, "", 0, false, false, err
	}
	if !hasMeta {
		return nil, "", 0, false, false, fmt.Errorf("recovery body %q for %s is missing metadata", loc.Version, taskID)
	}
	return data, formatVersionToken(curRev, loc), curRev, false, true, nil
}

func (s *objectRecoveryStore) resolveCandidate(
	ctx context.Context,
	js jetstream.JetStream,
	stream jetstream.Stream,
	taskID string,
	curRev uint64,
	loc recoveryLocator,
	validate func([]byte) error,
) (uint64, recoveryLocator, []byte, bool, error) {
	subj := recoveryLocatorSubject(taskID)
	if !loc.CandidateClosed {
		closedLoc := recoveryLocator{
			TaskID:             taskID,
			Version:            loc.Version,
			PredecessorVersion: loc.PredecessorVersion,
			CandidateVersion:   loc.CandidateVersion,
			CandidateClosed:    true,
		}
		closedBytes, err := json.Marshal(closedLoc)
		if err != nil {
			return curRev, loc, nil, false, fmt.Errorf("marshal closed candidate locator: %w", err)
		}
		closedRev, err := s.publishLocatorWithReconcile(ctx, js, stream, taskID, subj, curRev, closedBytes, func(cur recoveryLocator) bool {
			return cur.CandidateVersion == loc.CandidateVersion && cur.CandidateClosed
		})
		if err != nil {
			return curRev, loc, nil, false, err
		}
		curRev = closedRev
		loc = closedLoc
	}

	// Candidate is now closed for writing on the broker: no further chunks or
	// metadata can land for loc.CandidateVersion. Inspect the stable body.
	candBytes, hasMeta, err := s.readBody(ctx, stream, taskID, loc.CandidateVersion)
	if err != nil {
		// Propagate read errors and preserve malformed/damaged bodies intact.
		return curRev, loc, nil, false, err
	}
	if hasMeta {
		if validate != nil {
			if valErr := validate(candBytes); valErr != nil {
				return curRev, loc, nil, false, fmt.Errorf("invalid complete recovery candidate %q for %s (preserved intact): %w",
					loc.CandidateVersion, taskID, valErr)
			}
		}
		promotedLoc := recoveryLocator{
			TaskID:             taskID,
			Version:            loc.CandidateVersion,
			PredecessorVersion: loc.Version,
		}
		promotedBytes, err := json.Marshal(promotedLoc)
		if err != nil {
			return curRev, loc, nil, false, fmt.Errorf("marshal promoted candidate locator: %w", err)
		}
		promotedRev, err := s.publishLocatorWithReconcile(ctx, js, stream, taskID, subj, curRev, promotedBytes, func(cur recoveryLocator) bool {
			return cur.Version == loc.CandidateVersion && cur.CandidateVersion == ""
		})
		if err != nil {
			return curRev, loc, nil, false, err
		}
		if promotedLoc.PredecessorVersion != "" {
			promotedRev, promotedLoc, err = s.drainPredecessor(ctx, js, stream, taskID, promotedRev, promotedLoc)
			if err != nil {
				return promotedRev, promotedLoc, nil, false, err
			}
		}
		return promotedRev, promotedLoc, candBytes, false, nil
	}

	// Confirmed incomplete: metadata was never published and the reservation
	// is closed for writing. Reclaim all partial chunks and metadata before
	// restoring the predecessor or completing initial cleanup.
	if err := s.deleteImmutableBody(ctx, stream, taskID, loc.CandidateVersion); err != nil {
		return curRev, loc, nil, false, fmt.Errorf("reclaim incomplete candidate %q: %w", loc.CandidateVersion, err)
	}
	if loc.Version == "" {
		if s.beforeMarkerCleanup != nil {
			if hookErr := s.beforeMarkerCleanup(); hookErr != nil {
				return curRev, loc, nil, false, hookErr
			}
		}
		if err := stream.DeleteMsg(ctx, curRev); err != nil && !isMsgAlreadyGone(err) {
			return curRev, loc, nil, false, fmt.Errorf("delete closed initial reservation seq %d: %w", curRev, err)
		}
		return 0, recoveryLocator{}, nil, true, nil
	}

	restoredLoc := recoveryLocator{
		TaskID:             taskID,
		Version:            loc.Version,
		PredecessorVersion: loc.PredecessorVersion,
	}
	restoredBytes, err := json.Marshal(restoredLoc)
	if err != nil {
		return curRev, loc, nil, false, fmt.Errorf("marshal restored predecessor locator: %w", err)
	}
	restoredRev, err := s.publishLocatorWithReconcile(ctx, js, stream, taskID, subj, curRev, restoredBytes, func(cur recoveryLocator) bool {
		return cur.Version == loc.Version && cur.CandidateVersion == ""
	})
	if err != nil {
		return curRev, loc, nil, false, err
	}
	return restoredRev, restoredLoc, nil, false, nil
}

func (s *objectRecoveryStore) finishAbandonedInitial(
	ctx context.Context,
	stream jetstream.Stream,
	taskID string,
	retiringRev uint64,
	loc recoveryLocator,
) error {
	if loc.PredecessorVersion != "" {
		if err := s.deleteImmutableBody(ctx, stream, taskID, loc.PredecessorVersion); err != nil {
			return fmt.Errorf("purge abandoned candidate %q: %w", loc.PredecessorVersion, err)
		}
	}
	if s.beforeMarkerCleanup != nil {
		if hookErr := s.beforeMarkerCleanup(); hookErr != nil {
			return hookErr
		}
	}
	if err := stream.DeleteMsg(ctx, retiringRev); err != nil && !isMsgAlreadyGone(err) {
		return fmt.Errorf("delete abandoned locator seq %d: %w", retiringRev, err)
	}
	return nil
}

func (s *objectRecoveryStore) ensureRecoveryStream(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
	stream, err := js.Stream(ctx, s.streamName)
	if err == nil {
		return stream, nil
	}
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		return nil, err
	}
	return js.CreateStream(ctx, jetstream.StreamConfig{
		Name:        s.streamName,
		Description: "Single-stream broker-fenced recovery locators and chunked bodies for persona runner",
		Subjects: []string{
			recoveryLocatorSubjectPrefix + "*",
			recoveryChunkSubjectPrefix + ">",
			recoveryMetaSubjectPrefix + ">",
		},
		AllowDirect: true,
		AllowRollup: true,
		DenyDelete:  false,
		DenyPurge:   false,
	})
}

func (s *objectRecoveryStore) Save(ctx context.Context, taskID string, expectedRev uint64, data []byte) (string, uint64, error) {
	js, err := s.client.JetStream()
	if err != nil {
		return "", 0, fmt.Errorf("open jetstream for recovery write: %w", err)
	}
	stream, err := s.ensureRecoveryStream(ctx, js)
	if err != nil {
		return "", 0, fmt.Errorf("open recovery stream %s: %w", s.streamName, err)
	}

	subj := recoveryLocatorSubject(taskID)
	curRev, prevVersion, err := s.prepareForReservation(ctx, js, stream, taskID, subj, expectedRev)
	if err != nil {
		return "", 0, err
	}

	// Phase 1: Reserve candidate nonce (the chunk identity) by broker CAS in
	// the locator BEFORE writing any chunk. A rejected reservation creates zero
	// chunks or metadata messages.
	candVersion := newVersionNonce()
	reservedLoc := recoveryLocator{
		TaskID:           taskID,
		Version:          prevVersion,
		CandidateVersion: candVersion,
	}
	reservedBytes, err := json.Marshal(reservedLoc)
	if err != nil {
		return "", 0, fmt.Errorf("marshal candidate reservation for %s: %w", taskID, err)
	}
	if s.beforeReserveCAS != nil {
		if hookErr := s.beforeReserveCAS(); hookErr != nil {
			return "", 0, hookErr
		}
	}
	reservedRev, err := s.publishLocatorWithReconcile(ctx, js, stream, taskID, subj, curRev, reservedBytes, func(loc recoveryLocator) bool {
		return loc.CandidateVersion == candVersion
	})
	if err != nil {
		return "", 0, err
	}

	// Phase 2: Write chunked candidate body and final metadata in the SAME
	// stream, each message broker-fenced on exact locator sequence reservedRev.
	if s.beforeBodyWrite != nil {
		if hookErr := s.beforeBodyWrite(); hookErr != nil {
			return "", 0, hookErr
		}
	}
	if err := s.writeFencedBody(ctx, js, stream, taskID, subj, reservedRev, candVersion, data); err != nil {
		return "", 0, err
	}

	// Phase 3: Promote candidate to committed Version by broker CAS on
	// reservedRev, retaining prevVersion as PredecessorVersion.
	if s.beforePromoteCAS != nil {
		if hookErr := s.beforePromoteCAS(); hookErr != nil {
			return "", 0, hookErr
		}
	}
	promotedLoc := recoveryLocator{
		TaskID:             taskID,
		Version:            candVersion,
		PredecessorVersion: prevVersion,
	}
	promotedBytes, err := json.Marshal(promotedLoc)
	if err != nil {
		return "", 0, fmt.Errorf("marshal promoted locator for %s: %w", taskID, err)
	}
	savedRev, err := s.publishLocatorWithReconcile(ctx, js, stream, taskID, subj, reservedRev, promotedBytes, func(loc recoveryLocator) bool {
		return loc.Version == candVersion && loc.CandidateVersion == ""
	})
	if err != nil {
		return "", 0, err
	}

	// Phase 4: Reclaim superseded predecessor and conditionally clear it.
	// savedRev is already committed on the broker, so any cleanup error returns
	// (token, savedRev, err) and Runner reloads through the broker.
	if promotedLoc.PredecessorVersion != "" {
		savedRev, promotedLoc, err = s.drainPredecessor(ctx, js, stream, taskID, savedRev, promotedLoc)
		if err != nil {
			return formatVersionToken(savedRev, promotedLoc), savedRev, err
		}
	}
	return formatVersionToken(savedRev, promotedLoc), savedRev, nil
}

func (s *objectRecoveryStore) writeFencedBody(
	ctx context.Context,
	js jetstream.JetStream,
	stream jetstream.Stream,
	taskID, locSubj string,
	reservedRev uint64,
	version string,
	data []byte,
) error {
	taskKey := recoveryTaskKey(taskID)
	hasher := sha256.New()
	numChunks := 0
	if len(data) > 0 {
		numChunks = (len(data) + recoveryChunkSize - 1) / recoveryChunkSize
	}

	for i := range numChunks {
		if s.beforeChunkWrite != nil {
			if hookErr := s.beforeChunkWrite(i); hookErr != nil {
				return hookErr
			}
		}
		start := i * recoveryChunkSize
		end := min(start+recoveryChunkSize, len(data))
		chunk := data[start:end]
		_, _ = hasher.Write(chunk)

		chunkSubj := recoveryChunkSubject(taskID, version, i)
		msgID := fmt.Sprintf("rec-chunk/%s/%s/%d", taskKey, version, i)
		_, pubErr := js.Publish(ctx, chunkSubj, chunk,
			jetstream.WithExpectLastSequenceForSubject(reservedRev, locSubj),
			jetstream.WithMsgID(msgID),
		)
		if pubErr != nil {
			if isCASMismatch(pubErr) {
				return fmt.Errorf("%w: recovery chunk %d fenced by broker: %v", ErrRecoveryConflict, i, pubErr)
			}
			if _, checkErr := stream.GetLastMsgForSubject(ctx, chunkSubj); checkErr == nil {
				continue
			}
			return fmt.Errorf("publish recovery chunk %d for %s: %w", i, taskID, pubErr)
		}
	}

	meta := recoveryBodyMeta{
		TaskID:    taskID,
		Version:   version,
		Size:      int64(len(data)),
		Chunks:    numChunks,
		ChunkSize: recoveryChunkSize,
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("marshal recovery metadata for %s: %w", taskID, err)
	}
	if s.beforeMetaWrite != nil {
		if hookErr := s.beforeMetaWrite(); hookErr != nil {
			return hookErr
		}
	}
	metaSubj := recoveryMetaSubject(taskID, version)
	metaMsgID := fmt.Sprintf("rec-meta/%s/%s", taskKey, version)
	if _, pubErr := js.Publish(ctx, metaSubj, metaBytes,
		jetstream.WithExpectLastSequenceForSubject(reservedRev, locSubj),
		jetstream.WithMsgID(metaMsgID),
	); pubErr != nil {
		if isCASMismatch(pubErr) {
			return fmt.Errorf("%w: recovery metadata fenced by broker: %v", ErrRecoveryConflict, pubErr)
		}
		if _, checkErr := stream.GetLastMsgForSubject(ctx, metaSubj); checkErr == nil {
			return nil
		}
		return fmt.Errorf("publish recovery metadata for %s: %w", taskID, pubErr)
	}
	return nil
}

func (s *objectRecoveryStore) readBody(
	ctx context.Context,
	stream jetstream.Stream,
	taskID, version string,
) ([]byte, bool, error) {
	metaMsg, err := stream.GetLastMsgForSubject(ctx, recoveryMetaSubject(taskID, version))
	if err != nil {
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read recovery metadata %q for %s: %w", version, taskID, err)
	}
	meta, err := decodeBodyMeta(metaMsg.Data, taskID, version)
	if err != nil {
		return nil, true, err
	}

	buf := make([]byte, 0, meta.Size)
	hasher := sha256.New()
	for i := range meta.Chunks {
		chunkMsg, err := stream.GetLastMsgForSubject(ctx, recoveryChunkSubject(taskID, version, i))
		if err != nil {
			return nil, true, fmt.Errorf("read recovery chunk %d/%d for %s/%s: %w", i, meta.Chunks, taskID, version, err)
		}
		buf = append(buf, chunkMsg.Data...)
		_, _ = hasher.Write(chunkMsg.Data)
	}
	if int64(len(buf)) != meta.Size {
		return nil, true, fmt.Errorf("recovery body %q size %d does not match metadata size %d",
			version, len(buf), meta.Size)
	}
	gotHash := hex.EncodeToString(hasher.Sum(nil))
	if gotHash != meta.SHA256 {
		return nil, true, fmt.Errorf("recovery body %q sha256 %s does not match metadata %s",
			version, gotHash, meta.SHA256)
	}
	return buf, true, nil
}

func (s *objectRecoveryStore) prepareForReservation(
	ctx context.Context,
	js jetstream.JetStream,
	stream jetstream.Stream,
	taskID, subj string,
	expectedRev uint64,
) (uint64, string, error) {
	prevMsg, prevErr := stream.GetLastMsgForSubject(ctx, subj)
	switch {
	case errors.Is(prevErr, jetstream.ErrMsgNotFound):
		if expectedRev != 0 {
			return 0, "", fmt.Errorf("%w: expected rev %d but locator is absent", ErrRecoveryConflict, expectedRev)
		}
		return 0, "", nil
	case prevErr != nil:
		return 0, "", fmt.Errorf("read current recovery locator for %s: %w", taskID, prevErr)
	}

	prevLoc, decErr := decodeLocator(prevMsg.Data, taskID)
	if decErr != nil {
		return 0, "", fmt.Errorf("invalid existing recovery locator for %s: %w", taskID, decErr)
	}
	if prevMsg.Sequence != expectedRev {
		return 0, "", fmt.Errorf("%w: expected rev %d, broker has rev %d", ErrRecoveryConflict, expectedRev, prevMsg.Sequence)
	}
	if prevLoc.Retiring {
		return 0, "", fmt.Errorf("%w: locator rev %d is already retiring", ErrRecoveryConflict, prevMsg.Sequence)
	}
	if prevLoc.CandidateVersion != "" {
		return 0, "", fmt.Errorf("%w: locator rev %d has active candidate %q; reload to resolve",
			ErrRecoveryConflict, prevMsg.Sequence, prevLoc.CandidateVersion)
	}

	curRev := prevMsg.Sequence
	if prevLoc.PredecessorVersion != "" {
		var err error
		curRev, prevLoc, err = s.drainPredecessor(ctx, js, stream, taskID, curRev, prevLoc)
		if err != nil {
			return 0, "", err
		}
	}
	return curRev, prevLoc.Version, nil
}

func (s *objectRecoveryStore) publishLocatorWithReconcile(
	ctx context.Context,
	js jetstream.JetStream,
	stream jetstream.Stream,
	taskID, subj string,
	expectedRev uint64,
	payloadBytes []byte,
	matches func(recoveryLocator) bool,
) (uint64, error) {
	msg := nats.NewMsg(subj)
	msg.Data = payloadBytes
	msg.Header.Set(jetstream.MsgRollup, jetstream.MsgRollupSubject)

	ack, pubErr := js.PublishMsg(ctx, msg, jetstream.WithExpectLastSequencePerSubject(expectedRev))
	if pubErr == nil {
		return ack.Sequence, nil
	}
	if isCASMismatch(pubErr) {
		return 0, fmt.Errorf("%w: %v", ErrRecoveryConflict, pubErr)
	}
	// Ambiguous publish error (such as timeout): read back broker ownership
	// before deciding whether our transition committed.
	checkMsg, checkErr := stream.GetLastMsgForSubject(ctx, subj)
	if checkErr == nil {
		if checkLoc, decErr := decodeLocator(checkMsg.Data, taskID); decErr == nil && matches(checkLoc) {
			return checkMsg.Sequence, nil
		}
	}
	return 0, fmt.Errorf("conditional recovery locator update for %s: %w", taskID, pubErr)
}

func (s *objectRecoveryStore) drainPredecessor(
	ctx context.Context,
	js jetstream.JetStream,
	stream jetstream.Stream,
	taskID string,
	curRev uint64,
	loc recoveryLocator,
) (uint64, recoveryLocator, error) {
	if err := s.deleteImmutableBody(ctx, stream, taskID, loc.PredecessorVersion); err != nil {
		return curRev, loc, fmt.Errorf("reclaim predecessor recovery body %q: %w", loc.PredecessorVersion, err)
	}
	cleared := recoveryLocator{
		TaskID:           loc.TaskID,
		Version:          loc.Version,
		CandidateVersion: loc.CandidateVersion,
		CandidateClosed:  loc.CandidateClosed,
		Retiring:         loc.Retiring,
	}
	clearedBytes, err := json.Marshal(cleared)
	if err != nil {
		return curRev, loc, fmt.Errorf("marshal cleared recovery locator for %s: %w", taskID, err)
	}
	nextRev, err := s.publishLocatorWithReconcile(ctx, js, stream, taskID, recoveryLocatorSubject(taskID), curRev, clearedBytes, func(cur recoveryLocator) bool {
		return cur.Version == loc.Version && cur.PredecessorVersion == "" && cur.CandidateVersion == loc.CandidateVersion
	})
	if err != nil {
		return curRev, loc, err
	}
	return nextRev, cleared, nil
}

func (s *objectRecoveryStore) Retire(ctx context.Context, taskID, expectedVersion string) error {
	if expectedVersion == "" {
		return nil
	}
	expectedRev, loc, err := parseVersionToken(expectedVersion)
	if err != nil {
		return err
	}
	loc.TaskID = taskID

	js, err := s.client.JetStream()
	if err != nil {
		return fmt.Errorf("open jetstream for recovery retire: %w", err)
	}
	stream, err := js.Stream(ctx, s.streamName)
	if err != nil {
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			return nil
		}
		return fmt.Errorf("open recovery stream %s: %w", s.streamName, err)
	}

	subj := recoveryLocatorSubject(taskID)
	retiringRev := expectedRev

	// Phase 1: Broker-enforced CAS transition of the locator from active to
	// retiring. Only invoked after a terminal outcome (terminal tool StopLoop
	// or confirmed LoopFailedEvent publication). On a CAS mismatch, return
	// retryable ErrRecoveryConflict without deleting any body so redelivery
	// reads and processes the authoritative winning locator before Ack.
	if !loc.Retiring {
		if s.beforeLocatorCAS != nil {
			if hookErr := s.beforeLocatorCAS(); hookErr != nil {
				return hookErr
			}
		}
		retiringLoc := recoveryLocator{
			TaskID:             taskID,
			Version:            loc.Version,
			PredecessorVersion: loc.PredecessorVersion,
			Retiring:           true,
		}
		retiringBytes, err := json.Marshal(retiringLoc)
		if err != nil {
			return fmt.Errorf("marshal retiring locator for %s: %w", taskID, err)
		}
		retiringRev, err = s.publishLocatorWithReconcile(ctx, js, stream, taskID, subj, expectedRev, retiringBytes, func(cur recoveryLocator) bool {
			return cur.Retiring && cur.Version == loc.Version
		})
		if err != nil {
			return err
		}
	}

	// Phase 2: Purge any predecessor body and this retiring version's body,
	// always deriving subjects from (taskID, validated nonce).
	if loc.PredecessorVersion != "" {
		if err := s.deleteImmutableBody(ctx, stream, taskID, loc.PredecessorVersion); err != nil {
			return fmt.Errorf("cleanup retired predecessor body %q: %w", loc.PredecessorVersion, err)
		}
	}
	if err := s.deleteImmutableBody(ctx, stream, taskID, loc.Version); err != nil {
		return fmt.Errorf("cleanup retired recovery body %q: %w", loc.Version, err)
	}

	// Phase 3: Broker-enforced sequence-specific delete of ONLY retiringRev
	// from the locator subject. Leaves zero delete markers and never touches
	// any higher-sequence replacement.
	if s.beforeMarkerCleanup != nil {
		if hookErr := s.beforeMarkerCleanup(); hookErr != nil {
			return hookErr
		}
	}
	if err := stream.DeleteMsg(ctx, retiringRev); err != nil && !isMsgAlreadyGone(err) {
		return fmt.Errorf("delete retired recovery locator seq %d: %w", retiringRev, err)
	}
	return nil
}

func (s *objectRecoveryStore) deleteImmutableBody(
	ctx context.Context,
	stream jetstream.Stream,
	taskID, version string,
) error {
	if err := stream.Purge(ctx, jetstream.WithPurgeSubject(recoveryChunkWildcard(taskID, version))); err != nil {
		return err
	}
	if s.beforeMarkerCleanup != nil {
		if hookErr := s.beforeMarkerCleanup(); hookErr != nil {
			return hookErr
		}
	}
	return stream.Purge(ctx, jetstream.WithPurgeSubject(recoveryMetaSubject(taskID, version)))
}

func isCASMismatch(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, jetstream.ErrKeyExists) || errors.Is(err, jetstream.ErrKeyNotFound) {
		return true
	}
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence {
		return true
	}
	return strings.Contains(err.Error(), "wrong last sequence")
}

func isMsgAlreadyGone(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return true
	}
	return strings.Contains(err.Error(), "no message found")
}

func decodeAndValidateRecovery(
	data []byte,
	task *payload.TaskMessage,
	budget int,
	decoder *message.Decoder,
) (*recoveryRecord, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var rec recoveryRecord
	if err := dec.Decode(&rec); err != nil {
		return nil, fmt.Errorf("decode recovery record: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("recovery record contains trailing JSON data")
	}
	if err := validateRecoveryRecord(&rec, task, budget, decoder); err != nil {
		return nil, err
	}
	return &rec, nil
}

func validateRecoveryRecord(
	rec *recoveryRecord,
	task *payload.TaskMessage,
	budget int,
	decoder *message.Decoder,
) error {
	if rec == nil {
		return errors.New("recovery record is nil")
	}
	if rec.TaskID != task.TaskID {
		return fmt.Errorf("recovery record task_id %q does not match task %q", rec.TaskID, task.TaskID)
	}
	if rec.Role != task.Role {
		return fmt.Errorf("recovery record role %q does not match task role %q", rec.Role, task.Role)
	}
	if rec.Iteration < 1 || rec.Iteration > budget {
		return fmt.Errorf("recovery record iteration %d out of range [1,%d]", rec.Iteration, budget)
	}
	if len(rec.Spends) == 0 {
		return errors.New("recovery record must carry at least one pending spend event")
	}
	if err := validateRecoverySpends(rec, task, decoder); err != nil {
		return err
	}
	switch {
	case rec.SpendOnly:
		if rec.Resp != nil || rec.CallErr != "" {
			return errors.New("spend-only recovery record must not carry a response or call error")
		}
	case rec.CallErr != "":
		if rec.Resp != nil {
			return errors.New("error recovery record must not also carry a response")
		}
	default:
		if rec.Resp == nil || len(rec.Resp.Choices) == 0 || rec.Resp.Choices[0].Message == nil {
			return errors.New("completion recovery record must carry at least one choice with a message")
		}
	}
	return nil
}

func validateRecoverySpends(rec *recoveryRecord, task *payload.TaskMessage, decoder *message.Decoder) error {
	seenMsgIDs := make(map[string]bool, len(rec.Spends))
	seenAttempts := make(map[int]bool, len(rec.Spends))
	wantTurnID := stringMeta(task.Metadata, MetadataKeyTurnID)
	wantTurnEntityID := stringMeta(task.Metadata, MetadataKeyTurnEntityID)

	for i, sp := range rec.Spends {
		msgID := strings.TrimSpace(sp.MsgID)
		if msgID == "" {
			return fmt.Errorf("recovery spend[%d] has empty msg_id", i)
		}
		if seenMsgIDs[msgID] {
			return fmt.Errorf("recovery spend[%d] duplicates msg_id %q", i, msgID)
		}
		seenMsgIDs[msgID] = true

		if len(sp.Data) == 0 {
			return fmt.Errorf("recovery spend[%d] has empty payload", i)
		}
		decoded, err := decoder.Decode(sp.Data)
		if err != nil {
			return fmt.Errorf("recovery spend[%d] decode failed: %w", i, err)
		}
		ev, ok := decoded.Payload().(*payload.ModelCallEvent)
		if !ok {
			return fmt.Errorf("recovery spend[%d] payload is %T, want *payload.ModelCallEvent", i, decoded.Payload())
		}
		if err := ev.Validate(); err != nil {
			return fmt.Errorf("recovery spend[%d] invalid: %w", i, err)
		}
		if ev.LoopID != task.TaskID || ev.TaskID != task.TaskID || ev.Role != task.Role || ev.Capability != task.Model {
			return fmt.Errorf("recovery spend[%d] attribution (%s/%s/%s/%s) does not match task (%s/%s/%s)",
				i, ev.LoopID, ev.TaskID, ev.Role, ev.Capability, task.TaskID, task.Role, task.Model)
		}
		if ev.Iteration != rec.Iteration {
			return fmt.Errorf("recovery spend[%d] iteration %d does not match record iteration %d",
				i, ev.Iteration, rec.Iteration)
		}
		if ev.Attempt < 1 || seenAttempts[ev.Attempt] {
			return fmt.Errorf("recovery spend[%d] has invalid or duplicate attempt %d", i, ev.Attempt)
		}
		seenAttempts[ev.Attempt] = true
		if ev.TurnID != wantTurnID || ev.TurnEntityID != wantTurnEntityID {
			return fmt.Errorf("recovery spend[%d] turn attribution (%q/%q) does not match task (%q/%q)",
				i, ev.TurnID, ev.TurnEntityID, wantTurnID, wantTurnEntityID)
		}
	}
	return nil
}

func newRecoveryRecord(
	task *payload.TaskMessage,
	iteration int,
	messages []modelwire.Message,
	resp *modelwire.ChatCompletionResponse,
	callErr error,
	spendOnly bool,
	spends []pendingSpend,
) *recoveryRecord {
	rec := &recoveryRecord{
		TaskID:    task.TaskID,
		Role:      task.Role,
		Iteration: iteration,
		Messages:  cloneMessages(messages),
		Resp:      resp,
		SpendOnly: spendOnly,
		Spends:    spends,
	}
	if !spendOnly && callErr != nil {
		rec.CallErr = callErr.Error()
		rec.TimedOut = errors.Is(callErr, context.DeadlineExceeded)
	}
	return rec
}

func (rec *recoveryRecord) reconstructErr() error {
	if rec.CallErr == "" {
		return nil
	}
	if rec.TimedOut {
		return fmt.Errorf("%s: %w", rec.CallErr, context.DeadlineExceeded)
	}
	return errors.New(rec.CallErr)
}
