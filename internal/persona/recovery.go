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

	recoveryObjectPrefix = "recovery/"
	versionNonceHexLen   = 16
)

// ErrRecoveryConflict reports that a conditional recovery locator update lost
// a broker-enforced CAS race to a concurrent writer.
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

// recoveryLocator binds one task's index subject to a strictly validated
// version nonce. ObjectStore body names and purge targets are ALWAYS derived
// deterministically from (delivery task key, version) — never read from an
// untrusted path field.
type recoveryLocator struct {
	TaskID             string `json:"task_id"`
	Version            string `json:"version"`
	PredecessorVersion string `json:"predecessor_version,omitempty"`
	Retiring           bool   `json:"retiring,omitempty"`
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
	client      *natsclient.Client
	bucket      string
	indexStream string

	// Optional hooks used only by internal package tests to deterministically
	// inject concurrent replacements, publish ambiguities, or cleanup failures.
	beforeLocatorCAS    func() error
	beforeSavePublish   func() error
	beforeMarkerCleanup func() error
}

func newObjectRecoveryStore(client *natsclient.Client) *objectRecoveryStore {
	return &objectRecoveryStore{
		client:      client,
		bucket:      RunnerRecoveryBucket,
		indexStream: RunnerRecoveryIndexStream,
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
	if !isValidVersionNonce(loc.Version) {
		return recoveryLocator{}, fmt.Errorf("recovery locator has invalid version nonce %q", loc.Version)
	}
	if loc.PredecessorVersion != "" && (!isValidVersionNonce(loc.PredecessorVersion) || loc.PredecessorVersion == loc.Version) {
		return recoveryLocator{}, fmt.Errorf("recovery locator has invalid predecessor nonce %q", loc.PredecessorVersion)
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
	if loc.Retiring {
		return nil, formatVersionToken(curRev, loc), curRev, true, true, nil
	}

	obs, err := js.ObjectStore(ctx, s.bucket)
	if err != nil {
		return nil, "", 0, false, false, fmt.Errorf("open recovery object store %s: %w", s.bucket, err)
	}
	// Finish any interrupted predecessor cleanup carried on this locator before
	// returning so a restart always drains pending cleanup obligations.
	if loc.PredecessorVersion != "" {
		curRev, loc, err = s.drainPredecessor(ctx, js, obs, taskID, curRev, loc)
		if err != nil {
			return nil, "", 0, false, false, err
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
	curRev := expectedRev
	var prevVersion string

	prevMsg, prevErr := idxStream.GetLastMsgForSubject(ctx, subj)
	switch {
	case errors.Is(prevErr, jetstream.ErrMsgNotFound):
		if expectedRev != 0 {
			return "", 0, fmt.Errorf("%w: expected rev %d but locator is absent", ErrRecoveryConflict, expectedRev)
		}
	case prevErr != nil:
		return "", 0, fmt.Errorf("read current recovery locator for %s: %w", taskID, prevErr)
	default:
		prevLoc, decErr := decodeLocator(prevMsg.Data, taskID)
		if decErr != nil {
			return "", 0, fmt.Errorf("invalid existing recovery locator for %s: %w", taskID, decErr)
		}
		if prevMsg.Sequence != expectedRev {
			return "", 0, fmt.Errorf("%w: expected rev %d, broker has rev %d", ErrRecoveryConflict, expectedRev, prevMsg.Sequence)
		}
		if prevLoc.Retiring {
			return "", 0, fmt.Errorf("%w: locator rev %d is already retiring", ErrRecoveryConflict, prevMsg.Sequence)
		}
		// Finish any existing predecessor purge before replacing so the
		// single PredecessorVersion slot never drops a pending cleanup.
		if prevLoc.PredecessorVersion != "" {
			curRev, prevLoc, err = s.drainPredecessor(ctx, js, obs, taskID, curRev, prevLoc)
			if err != nil {
				return "", 0, err
			}
		}
		prevVersion = prevLoc.Version
	}

	newVersion := newVersionNonce()
	newBody := recoveryBodyName(taskID, newVersion)
	if _, err := obs.PutBytes(ctx, newBody, data); err != nil {
		return "", 0, fmt.Errorf("put recovery body %q for %s: %w", newBody, taskID, err)
	}

	if s.beforeSavePublish != nil {
		if hookErr := s.beforeSavePublish(); hookErr != nil {
			_ = s.deleteImmutableBody(ctx, js, obs, newBody)
			return "", 0, hookErr
		}
	}

	newLoc := recoveryLocator{
		TaskID:             taskID,
		Version:            newVersion,
		PredecessorVersion: prevVersion,
	}
	locBytes, err := json.Marshal(newLoc)
	if err != nil {
		_ = s.deleteImmutableBody(ctx, js, obs, newBody)
		return "", 0, fmt.Errorf("marshal recovery locator for %s: %w", taskID, err)
	}

	ack, pubErr := js.Publish(ctx, subj, locBytes, jetstream.WithExpectLastSequencePerSubject(curRev))
	if pubErr != nil {
		return s.reconcileFailedSave(ctx, js, idxStream, obs, taskID, subj, newVersion, newBody, newLoc, pubErr)
	}

	savedRev := ack.Sequence
	if newLoc.PredecessorVersion != "" {
		savedRev, newLoc, err = s.drainPredecessor(ctx, js, obs, taskID, savedRev, newLoc)
		if err != nil {
			return formatVersionToken(savedRev, newLoc), savedRev, err
		}
	}
	return formatVersionToken(savedRev, newLoc), savedRev, nil
}

func (s *objectRecoveryStore) reconcileFailedSave(
	ctx context.Context,
	js jetstream.JetStream,
	idxStream jetstream.Stream,
	obs jetstream.ObjectStore,
	taskID, subj, newVersion, newBody string,
	newLoc recoveryLocator,
	pubErr error,
) (string, uint64, error) {
	if isCASMismatch(pubErr) {
		if cleanErr := s.deleteImmutableBody(ctx, js, obs, newBody); cleanErr != nil {
			return "", 0, fmt.Errorf("%w (cleanup staged body %q: %w)", ErrRecoveryConflict, newBody, cleanErr)
		}
		return "", 0, fmt.Errorf("%w: %v", ErrRecoveryConflict, pubErr)
	}

	// Reconcile ambiguous publish errors (such as timeout) against broker state
	// before deciding whether newBody is unreferenced and safe to delete.
	checkMsg, checkErr := idxStream.GetLastMsgForSubject(ctx, subj)
	if checkErr == nil {
		if checkLoc, decErr := decodeLocator(checkMsg.Data, taskID); decErr == nil && checkLoc.Version == newVersion {
			savedRev := checkMsg.Sequence
			if checkLoc.PredecessorVersion != "" {
				var drainErr error
				savedRev, checkLoc, drainErr = s.drainPredecessor(ctx, js, obs, taskID, savedRev, checkLoc)
				if drainErr != nil {
					return formatVersionToken(savedRev, checkLoc), savedRev, drainErr
				}
			}
			return formatVersionToken(savedRev, checkLoc), savedRev, nil
		}
		// Broker holds a different version; our staged body is unreferenced.
		_ = s.deleteImmutableBody(ctx, js, obs, newBody)
		return "", 0, fmt.Errorf("put recovery locator for %s: %w", taskID, pubErr)
	}
	if errors.Is(checkErr, jetstream.ErrMsgNotFound) {
		_ = s.deleteImmutableBody(ctx, js, obs, newBody)
		return "", 0, fmt.Errorf("put recovery locator for %s: %w", taskID, pubErr)
	}
	// Broker state is unreadable; leave staged body intact rather than risking
	// deleting a committed version.
	_ = newLoc
	return "", 0, fmt.Errorf("put recovery locator for %s (reconcile failed: %v): %w", taskID, checkErr, pubErr)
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
		TaskID:   loc.TaskID,
		Version:  loc.Version,
		Retiring: loc.Retiring,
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
	// or confirmed LoopFailedEvent publication).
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
		ack, err := js.Publish(ctx, subj, retiringBytes, jetstream.WithExpectLastSequencePerSubject(expectedRev))
		if err != nil {
			if isCASMismatch(err) {
				// Superseded by a newer replacement Save: leave the replacement
				// locator and its body untouched; reclaim only our own derived
				// immutable version body.
				if obs, obsErr := js.ObjectStore(ctx, s.bucket); obsErr == nil {
					if cleanErr := s.deleteImmutableBody(ctx, js, obs, recoveryBodyName(taskID, loc.Version)); cleanErr != nil {
						return fmt.Errorf("reclaim superseded recovery version %q: %w", loc.Version, cleanErr)
					}
				} else if !errors.Is(obsErr, jetstream.ErrBucketNotFound) {
					return fmt.Errorf("open recovery object store %s for superseded cleanup: %w", s.bucket, obsErr)
				}
				return nil
			}
			return fmt.Errorf("cas-retire recovery locator for %s: %w", taskID, err)
		}
		retiringRev = ack.Sequence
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
