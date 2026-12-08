package persona

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
)

const (
	// RunnerRecoveryBucket is the chunked JetStream ObjectStore bucket holding
	// immutable version-specific recovery bodies (pending spend events and
	// completed outcomes) only when spend publication is outstanding.
	RunnerRecoveryBucket = "PERSONA_RUNNER_RECOVERY"
	// RunnerRecoveryIndexStream is the bounded JetStream locator stream mapping
	// each recovering task to its current immutable ObjectStore body version.
	// It stores only a small JSON locator (never prose or completions), allows
	// sequence-specific DeleteMsg without tombstones, and is never written to
	// or deleted from by ordinary successful tasks.
	RunnerRecoveryIndexStream  = "PERSONA_RUNNER_RECOVERY_INDEX"
	recoveryIndexSubjectPrefix = "persona.recovery.index."

	recoveryObjectPrefix  = "recovery/"
	versionNonceHexLen    = 16
	defaultCandidateLease = 15 * time.Second
)

// ErrRecoveryConflict reports that a conditional recovery locator update or
// retirement lost a broker-enforced CAS race to a concurrent writer.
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

// recoveryLocator binds one task's index subject to strictly validated version
// nonces. ObjectStore body names and purge targets are ALWAYS derived
// deterministically from (delivery task key, nonce) — never read from an
// untrusted path field.
//
// CandidateVersion is reserved by broker CAS BEFORE any ObjectStore write, so
// losing writers create zero speculative objects.
type recoveryLocator struct {
	TaskID              string `json:"task_id"`
	Version             string `json:"version,omitempty"`
	PredecessorVersion  string `json:"predecessor_version,omitempty"`
	CandidateVersion    string `json:"candidate_version,omitempty"`
	CandidateLeaseUntil int64  `json:"candidate_lease_until,omitempty"`
	Retiring            bool   `json:"retiring,omitempty"`
}

type loadedRecovery struct {
	record      *recoveryRecord
	version     string
	rev         uint64
	retiring    bool
	unpersisted bool
}

type recoveryStore interface {
	Load(ctx context.Context, taskID string) (data []byte, version string, rev uint64, retiring bool, found bool, err error)
	Save(ctx context.Context, taskID string, expectedRev uint64, data []byte) (version string, rev uint64, err error)
	Retire(ctx context.Context, taskID, expectedVersion string) error
}

type objectRecoveryStore struct {
	client         *natsclient.Client
	bucket         string
	indexStream    string
	now            func() time.Time
	candidateLease time.Duration

	// Optional hooks used only by internal package tests to deterministically
	// inject concurrent replacements, delayed writers, or cleanup failures.
	beforeLocatorCAS    func() error
	beforeReserveCAS    func() error
	beforeBodyWrite     func() error
	beforePromoteCAS    func() error
	beforeMarkerCleanup func() error
}

func newObjectRecoveryStore(client *natsclient.Client, clock func() time.Time) *objectRecoveryStore {
	if clock == nil {
		clock = time.Now
	}
	return &objectRecoveryStore{
		client:         client,
		bucket:         RunnerRecoveryBucket,
		indexStream:    RunnerRecoveryIndexStream,
		now:            clock,
		candidateLease: defaultCandidateLease,
	}
}

func recoveryTaskKey(taskID string) string {
	sum := sha256.Sum256([]byte(taskID))
	return hex.EncodeToString(sum[:])
}

func recoveryIndexSubject(taskID string) string {
	return recoveryIndexSubjectPrefix + recoveryTaskKey(taskID)
}

func newVersionNonce() string {
	var nonce [versionNonceHexLen / 2]byte
	_, _ = rand.Read(nonce[:])
	return hex.EncodeToString(nonce[:])
}

func isValidVersionNonce(v string) bool {
	if len(v) != versionNonceHexLen {
		return false
	}
	for i := range len(v) {
		c := v[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func recoveryBodyName(taskID, version string) string {
	return recoveryObjectPrefix + recoveryTaskKey(taskID) + "/" + version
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
		if loc.CandidateLeaseUntil <= 0 {
			return recoveryLocator{}, errors.New("candidate recovery locator requires positive lease expiry")
		}
	}
	return loc, nil
}

func (s *objectRecoveryStore) Load(ctx context.Context, taskID string) ([]byte, string, uint64, bool, bool, error) {
	js, err := s.client.JetStream()
	if err != nil {
		return nil, "", 0, false, false, fmt.Errorf("open jetstream for recovery read: %w", err)
	}
	idxStream, err := js.Stream(ctx, s.indexStream)
	if err != nil {
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			return nil, "", 0, false, false, nil
		}
		return nil, "", 0, false, false, fmt.Errorf("open recovery index %s: %w", s.indexStream, err)
	}
	rawMsg, err := idxStream.GetLastMsgForSubject(ctx, recoveryIndexSubject(taskID))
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

	// A retiring locator with a committed Version means a terminal outcome was
	// already confirmed; return retiring=true so Runner finishes cleanup and acks.
	// A retiring locator with empty Version is an abandoned initial reservation
	// that never committed: finish purging it here and report confirmed absence.
	if loc.Retiring {
		if loc.Version != "" {
			return nil, formatVersionToken(curRev, loc), curRev, true, true, nil
		}
		if err := s.finishAbandonedInitial(ctx, js, idxStream, taskID, curRev, loc); err != nil {
			return nil, "", 0, false, false, err
		}
		return nil, "", 0, false, false, nil
	}

	obs, err := js.ObjectStore(ctx, s.bucket)
	if err != nil {
		return nil, "", 0, false, false, fmt.Errorf("open recovery object store %s: %w", s.bucket, err)
	}

	if loc.PredecessorVersion != "" {
		curRev, loc, err = s.drainPredecessor(ctx, js, obs, taskID, curRev, loc)
		if err != nil {
			return nil, "", 0, false, false, err
		}
	}

	if loc.CandidateVersion != "" {
		var absent bool
		curRev, loc, absent, err = s.resolveCandidate(ctx, js, idxStream, obs, taskID, curRev, loc)
		if err != nil {
			return nil, "", 0, false, false, err
		}
		if absent {
			return nil, "", 0, false, false, nil
		}
	}

	bodyName := recoveryBodyName(taskID, loc.Version)
	res, err := obs.Get(ctx, bodyName)
	if err != nil {
		return nil, "", 0, false, false, fmt.Errorf("read recovery body %q for %s: %w", bodyName, taskID, err)
	}
	defer func() { _ = res.Close() }()

	data, err := io.ReadAll(res)
	if err != nil {
		return nil, "", 0, false, false, fmt.Errorf("read recovery body bytes for %s: %w", taskID, err)
	}
	return data, formatVersionToken(curRev, loc), curRev, false, true, nil
}

func (s *objectRecoveryStore) resolveCandidate(
	ctx context.Context,
	js jetstream.JetStream,
	idxStream jetstream.Stream,
	obs jetstream.ObjectStore,
	taskID string,
	curRev uint64,
	loc recoveryLocator,
) (uint64, recoveryLocator, bool, error) {
	// A missing body alone cannot establish that an in-flight writer has stopped.
	// Respect the active writer's lease until it expires.
	if s.now().UnixNano() < loc.CandidateLeaseUntil {
		return curRev, loc, false, fmt.Errorf("%w: candidate %q write lease still active", ErrRecoveryConflict, loc.CandidateVersion)
	}
	// Lease expired: abandon the incomplete candidate via broker CAS.
	if loc.Version == "" {
		abandonLoc := recoveryLocator{
			TaskID:             taskID,
			PredecessorVersion: loc.CandidateVersion,
			Retiring:           true,
		}
		abandonBytes, err := json.Marshal(abandonLoc)
		if err != nil {
			return curRev, loc, false, fmt.Errorf("marshal abandoned initial locator: %w", err)
		}
		ack, err := js.Publish(ctx, recoveryIndexSubject(taskID), abandonBytes, jetstream.WithExpectLastSequencePerSubject(curRev))
		if err != nil {
			if isCASMismatch(err) {
				return curRev, loc, false, fmt.Errorf("%w: candidate changed during abandonment", ErrRecoveryConflict)
			}
			return curRev, loc, false, fmt.Errorf("abandon expired initial candidate: %w", err)
		}
		if err := s.finishAbandonedInitial(ctx, js, idxStream, taskID, ack.Sequence, abandonLoc); err != nil {
			return ack.Sequence, abandonLoc, false, err
		}
		return 0, recoveryLocator{}, true, nil
	}

	// Previous committed Version exists: move expired CandidateVersion to
	// PredecessorVersion via CAS, then drain it while keeping Version intact.
	movedLoc := recoveryLocator{
		TaskID:             taskID,
		Version:            loc.Version,
		PredecessorVersion: loc.CandidateVersion,
	}
	movedBytes, err := json.Marshal(movedLoc)
	if err != nil {
		return curRev, loc, false, fmt.Errorf("marshal abandoned candidate locator: %w", err)
	}
	ack, err := js.Publish(ctx, recoveryIndexSubject(taskID), movedBytes, jetstream.WithExpectLastSequencePerSubject(curRev))
	if err != nil {
		if isCASMismatch(err) {
			return curRev, loc, false, fmt.Errorf("%w: candidate changed during abandonment", ErrRecoveryConflict)
		}
		return curRev, loc, false, fmt.Errorf("abandon expired candidate: %w", err)
	}
	nextRev, nextLoc, err := s.drainPredecessor(ctx, js, obs, taskID, ack.Sequence, movedLoc)
	return nextRev, nextLoc, false, err
}

func (s *objectRecoveryStore) finishAbandonedInitial(
	ctx context.Context,
	js jetstream.JetStream,
	idxStream jetstream.Stream,
	taskID string,
	retiringRev uint64,
	loc recoveryLocator,
) error {
	if loc.PredecessorVersion != "" {
		if obs, err := js.ObjectStore(ctx, s.bucket); err == nil {
			if err := s.deleteImmutableBody(ctx, js, obs, recoveryBodyName(taskID, loc.PredecessorVersion)); err != nil {
				return fmt.Errorf("purge abandoned candidate %q: %w", loc.PredecessorVersion, err)
			}
		} else if !errors.Is(err, jetstream.ErrBucketNotFound) {
			return fmt.Errorf("open recovery object store for abandoned cleanup: %w", err)
		}
	}
	if s.beforeMarkerCleanup != nil {
		if hookErr := s.beforeMarkerCleanup(); hookErr != nil {
			return hookErr
		}
	}
	if err := idxStream.DeleteMsg(ctx, retiringRev); err != nil && !isMsgAlreadyGone(err) {
		return fmt.Errorf("delete abandoned locator seq %d: %w", retiringRev, err)
	}
	return nil
}

func (s *objectRecoveryStore) ensureIndexStream(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
	stream, err := js.Stream(ctx, s.indexStream)
	if err == nil {
		return stream, nil
	}
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		return nil, err
	}
	return js.CreateStream(ctx, jetstream.StreamConfig{
		Name:              s.indexStream,
		Description:       "Revisioned locators for active persona runner recovery objects",
		Subjects:          []string{recoveryIndexSubjectPrefix + "*"},
		MaxMsgsPerSubject: 1,
		AllowDirect:       true,
		DenyDelete:        false,
	})
}

func (s *objectRecoveryStore) ensureObjectStore(ctx context.Context, js jetstream.JetStream) (jetstream.ObjectStore, error) {
	obs, err := js.ObjectStore(ctx, s.bucket)
	if err == nil {
		return obs, nil
	}
	if !errors.Is(err, jetstream.ErrBucketNotFound) {
		return nil, fmt.Errorf("open recovery object store %s: %w", s.bucket, err)
	}
	obs, err = js.CreateObjectStore(ctx, jetstream.ObjectStoreConfig{
		Bucket:      s.bucket,
		Description: "Immutable chunked pending spend and outcome recovery bodies for persona runner",
	})
	if err != nil {
		return nil, fmt.Errorf("create recovery object store %s: %w", s.bucket, err)
	}
	return obs, nil
}

func (s *objectRecoveryStore) Save(ctx context.Context, taskID string, expectedRev uint64, data []byte) (string, uint64, error) {
	js, err := s.client.JetStream()
	if err != nil {
		return "", 0, fmt.Errorf("open jetstream for recovery write: %w", err)
	}
	obs, err := s.ensureObjectStore(ctx, js)
	if err != nil {
		return "", 0, err
	}
	idxStream, err := s.ensureIndexStream(ctx, js)
	if err != nil {
		return "", 0, fmt.Errorf("open recovery index %s: %w", s.indexStream, err)
	}

	subj := recoveryIndexSubject(taskID)
	curRev, prevVersion, err := s.prepareForReservation(ctx, js, idxStream, obs, taskID, subj, expectedRev)
	if err != nil {
		return "", 0, err
	}

	// Phase 1: Reserve candidate nonce by broker CAS in the locator BEFORE
	// writing any ObjectStore body. A rejected reservation creates zero objects.
	candVersion := newVersionNonce()
	leaseDeadline := s.now().Add(s.candidateLease)
	reservedLoc := recoveryLocator{
		TaskID:              taskID,
		Version:             prevVersion,
		CandidateVersion:    candVersion,
		CandidateLeaseUntil: leaseDeadline.UnixNano(),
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
	reservedRev, err := s.publishWithReconcile(ctx, js, idxStream, taskID, subj, curRev, reservedBytes, func(loc recoveryLocator) bool {
		return loc.CandidateVersion == candVersion
	})
	if err != nil {
		return "", 0, err
	}

	// Phase 2: Write immutable candidate body ONLY after reservation ownership
	// is confirmed and bounded by the reservation lease deadline.
	if s.beforeBodyWrite != nil {
		if hookErr := s.beforeBodyWrite(); hookErr != nil {
			return "", 0, hookErr
		}
	}
	remaining := leaseDeadline.Sub(s.now())
	if remaining <= 0 {
		return "", 0, fmt.Errorf("%w: reservation lease expired before body write", ErrRecoveryConflict)
	}
	writeCtx, cancelWrite := context.WithTimeout(ctx, remaining)
	defer cancelWrite()
	candBody := recoveryBodyName(taskID, candVersion)
	if _, err := obs.PutBytes(writeCtx, candBody, data); err != nil {
		return "", 0, fmt.Errorf("put reserved recovery body %q for %s: %w", candBody, taskID, err)
	}

	// Phase 3: Promote candidate to committed Version by broker CAS on
	// reservedRev, retaining prevVersion as PredecessorVersion.
	if s.beforePromoteCAS != nil {
		if hookErr := s.beforePromoteCAS(); hookErr != nil {
			return "", 0, hookErr
		}
	}
	if !s.now().Before(leaseDeadline) {
		return "", 0, fmt.Errorf("%w: reservation lease expired before promotion", ErrRecoveryConflict)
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
	savedRev, err := s.publishWithReconcile(ctx, js, idxStream, taskID, subj, reservedRev, promotedBytes, func(loc recoveryLocator) bool {
		return loc.Version == candVersion
	})
	if err != nil {
		return "", 0, err
	}

	// Phase 4: Reclaim superseded predecessor and conditionally clear it.
	// Note: savedRev is already committed on the broker, so any cleanup error
	// returns (token, savedRev, err) and Runner reloads through the broker.
	if promotedLoc.PredecessorVersion != "" {
		savedRev, promotedLoc, err = s.drainPredecessor(ctx, js, obs, taskID, savedRev, promotedLoc)
		if err != nil {
			return formatVersionToken(savedRev, promotedLoc), savedRev, err
		}
	}
	return formatVersionToken(savedRev, promotedLoc), savedRev, nil
}

func (s *objectRecoveryStore) prepareForReservation(
	ctx context.Context,
	js jetstream.JetStream,
	idxStream jetstream.Stream,
	obs jetstream.ObjectStore,
	taskID, subj string,
	expectedRev uint64,
) (uint64, string, error) {
	prevMsg, prevErr := idxStream.GetLastMsgForSubject(ctx, subj)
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

	curRev := prevMsg.Sequence
	if prevLoc.PredecessorVersion != "" {
		var err error
		curRev, prevLoc, err = s.drainPredecessor(ctx, js, obs, taskID, curRev, prevLoc)
		if err != nil {
			return 0, "", err
		}
	}
	if prevLoc.CandidateVersion != "" {
		var absent bool
		var err error
		curRev, prevLoc, absent, err = s.resolveCandidate(ctx, js, idxStream, obs, taskID, curRev, prevLoc)
		if err != nil {
			return 0, "", err
		}
		if absent {
			return 0, "", nil
		}
	}
	return curRev, prevLoc.Version, nil
}

func (s *objectRecoveryStore) publishWithReconcile(
	ctx context.Context,
	js jetstream.JetStream,
	idxStream jetstream.Stream,
	taskID, subj string,
	expectedRev uint64,
	payloadBytes []byte,
	matches func(recoveryLocator) bool,
) (uint64, error) {
	ack, pubErr := js.Publish(ctx, subj, payloadBytes, jetstream.WithExpectLastSequencePerSubject(expectedRev))
	if pubErr == nil {
		return ack.Sequence, nil
	}
	if isCASMismatch(pubErr) {
		return 0, fmt.Errorf("%w: %v", ErrRecoveryConflict, pubErr)
	}
	// Ambiguous publish error (such as timeout): read back broker ownership
	// before deciding whether our transition committed.
	checkMsg, checkErr := idxStream.GetLastMsgForSubject(ctx, subj)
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
	obs jetstream.ObjectStore,
	taskID string,
	curRev uint64,
	loc recoveryLocator,
) (uint64, recoveryLocator, error) {
	predBody := recoveryBodyName(taskID, loc.PredecessorVersion)
	if err := s.deleteImmutableBody(ctx, js, obs, predBody); err != nil {
		return curRev, loc, fmt.Errorf("reclaim predecessor recovery body %q: %w", predBody, err)
	}
	cleared := recoveryLocator{
		TaskID:              loc.TaskID,
		Version:             loc.Version,
		CandidateVersion:    loc.CandidateVersion,
		CandidateLeaseUntil: loc.CandidateLeaseUntil,
		Retiring:            loc.Retiring,
	}
	clearedBytes, err := json.Marshal(cleared)
	if err != nil {
		return curRev, loc, fmt.Errorf("marshal cleared recovery locator for %s: %w", taskID, err)
	}
	ack, err := js.Publish(ctx, recoveryIndexSubject(taskID), clearedBytes, jetstream.WithExpectLastSequencePerSubject(curRev))
	if err != nil {
		if isCASMismatch(err) {
			return curRev, loc, fmt.Errorf("%w: locator changed while clearing predecessor", ErrRecoveryConflict)
		}
		return curRev, loc, fmt.Errorf("clear predecessor on recovery locator for %s: %w", taskID, err)
	}
	return ack.Sequence, cleared, nil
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
	idxStream, err := js.Stream(ctx, s.indexStream)
	if err != nil {
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			return nil
		}
		return fmt.Errorf("open recovery index %s: %w", s.indexStream, err)
	}

	subj := recoveryIndexSubject(taskID)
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
		retiringRev, err = s.publishWithReconcile(ctx, js, idxStream, taskID, subj, expectedRev, retiringBytes, func(cur recoveryLocator) bool {
			return cur.Retiring && cur.Version == loc.Version
		})
		if err != nil {
			return err
		}
	}

	// Phase 2: Delete any predecessor body and this retiring version's body,
	// always deriving object and purge targets from (taskID, validated nonce).
	if obs, err := js.ObjectStore(ctx, s.bucket); err == nil {
		if loc.PredecessorVersion != "" {
			predBody := recoveryBodyName(taskID, loc.PredecessorVersion)
			if err := s.deleteImmutableBody(ctx, js, obs, predBody); err != nil {
				return fmt.Errorf("cleanup retired predecessor body %q: %w", predBody, err)
			}
		}
		bodyName := recoveryBodyName(taskID, loc.Version)
		if err := s.deleteImmutableBody(ctx, js, obs, bodyName); err != nil {
			return fmt.Errorf("cleanup retired recovery body %q: %w", bodyName, err)
		}
	} else if !errors.Is(err, jetstream.ErrBucketNotFound) {
		return fmt.Errorf("open recovery object store %s for cleanup: %w", s.bucket, err)
	}

	// Phase 3: Broker-enforced sequence-specific delete of ONLY retiringRev from
	// the locator stream. Leaves zero delete markers and never touches any
	// higher-sequence replacement.
	if s.beforeMarkerCleanup != nil {
		if hookErr := s.beforeMarkerCleanup(); hookErr != nil {
			return hookErr
		}
	}
	if err := idxStream.DeleteMsg(ctx, retiringRev); err != nil && !isMsgAlreadyGone(err) {
		return fmt.Errorf("delete retired recovery locator seq %d: %w", retiringRev, err)
	}
	return nil
}

func (s *objectRecoveryStore) deleteImmutableBody(
	ctx context.Context,
	js jetstream.JetStream,
	obs jetstream.ObjectStore,
	bodyName string,
) error {
	if err := obs.Delete(ctx, bodyName); err != nil && !errors.Is(err, jetstream.ErrObjectNotFound) {
		return err
	}
	if s.beforeMarkerCleanup != nil {
		if hookErr := s.beforeMarkerCleanup(); hookErr != nil {
			return hookErr
		}
	}
	objStream, err := js.Stream(ctx, "OBJ_"+s.bucket)
	if err != nil {
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			return nil
		}
		return err
	}
	metaSubj := fmt.Sprintf("$O.%s.M.%s", s.bucket, base64.URLEncoding.EncodeToString([]byte(bodyName)))
	return objStream.Purge(ctx, jetstream.WithPurgeSubject(metaSubj))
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
