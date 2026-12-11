package persona

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/storage"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

const (
	dispatchBucketPrefix       = "PERSONA_DISPATCH_"
	dispatchObjectKeyNamespace = "persona_dispatch/"
	// DispatchPersistMargin reserves post-HTTP time inside a companion
	// reservation lease so the owner can persist its outcome before another
	// runner may treat the reservation as abandoned.
	DispatchPersistMargin = 3 * time.Second
	// dispatchInlineMaxBytes keeps every single NATS KV value comfortably below
	// stock NATS 2.15.3's 1 MiB message payload limit. Larger wire responses or
	// oversized metadata records spill automatically into the manager-owned
	// SemEngine ObjectStore before the atomic KV Create or CAS Update.
	dispatchInlineMaxBytes = 512 * 1024
	// maxDispatchRespBlobBytes matches modelwire.MaxResponseBytes (8 MiB) so
	// every accepted wire response persists and hydrates by construction.
	maxDispatchRespBlobBytes = modelwire.MaxResponseBytes
	// maxDispatchRecordBlobBytes bounds an ObjectStore-spilled logical metadata
	// DispatchRecord (e.g. a broker-admissible very large TaskID repeated across
	// TaskID, LoopID, and spend payloads) independently of the 512 KiB KV cap.
	maxDispatchRecordBlobBytes = 8 * 1024 * 1024
	maxDispatchCallErrBytes    = 2048
)

var spendEnvelopeDecoder = newSpendEnvelopeDecoder()

func newSpendEnvelopeDecoder() *message.Decoder {
	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		panic(fmt.Sprintf("persona dispatch spend decoder registration failed: %v", err))
	}
	return message.NewDecoder(reg)
}

var (
	// ErrDispatchExists reports that a dispatch record key was already created.
	ErrDispatchExists = errors.New("persona dispatch record already exists")
	// ErrDispatchNotFound reports that no dispatch record exists for the task key.
	ErrDispatchNotFound = errors.New("persona dispatch record not found")
	// ErrDispatchConflict reports a KV revision conflict updating a dispatch record.
	ErrDispatchConflict = errors.New("persona dispatch record revision conflict")
	// ErrDispatchActive reports that another active send still holds the reservation lease.
	ErrDispatchActive = errors.New("persona dispatch reservation is still active")
	// ErrDispatchCorrupt reports a persisted dispatch record that fails phase-specific invariants.
	ErrDispatchCorrupt = errors.New("persona dispatch record is corrupt")
)

// DispatchState tracks the durable crash-recovery phase of one persona task.
type DispatchState string

const (
	// DispatchStateReserved marks an atomic pre-dispatch send reservation.
	DispatchStateReserved DispatchState = "reserved"
	// DispatchStateResponded marks a persisted provider outcome and spend pairs.
	DispatchStateResponded DispatchState = "responded"
	// DispatchStateCompleted marks a terminally committed or failed task.
	DispatchStateCompleted DispatchState = "completed"
)

// DispatchBlobStore is the narrow raw-object persistence surface used when a
// dispatch response or logical metadata record exceeds the inline NATS KV
// budget. Production borrows the ComponentManager-owned SemEngine ObjectStore
// via content.ManagedBackend.
type DispatchBlobStore interface {
	Put(ctx context.Context, key string, data []byte) error
	Open(ctx context.Context, key string) (io.ReadCloser, error)
}

// DispatchBlobRef points to an immutable SHA-256-verified object stored in the
// manager-owned ObjectStore under a world-scoped dispatch key.
type DispatchBlobRef struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

type dispatchKVEnvelope struct {
	RecordRef *DispatchBlobRef `json:"record_ref,omitempty"`
}

// DispatchRecord is the minimal durable recovery record persisted per TaskID in
// the world-scoped NATS KV bucket (PERSONA_DISPATCH_<world_ns>).
type DispatchRecord struct {
	TaskID         string                            `json:"task_id"`
	LoopID         string                            `json:"loop_id"`
	Role           string                            `json:"role"`
	TaskDigest     string                            `json:"task_digest"`
	OwnerID        string                            `json:"owner_id"`
	State          DispatchState                     `json:"state"`
	LeaseUntil     time.Time                         `json:"lease_until,omitempty"`
	Iteration      int                               `json:"iteration"`
	Resp           *modelwire.ChatCompletionResponse `json:"resp,omitempty"`
	RespRef        *DispatchBlobRef                  `json:"resp_ref,omitempty"`
	RawRespJSON    []byte                            `json:"-"`
	CallErr        string                            `json:"call_err,omitempty"`
	CallErrTimeout bool                              `json:"call_err_timeout,omitempty"`
	Spends         []pendingSpend                    `json:"spends,omitempty"`
}

// Validate checks phase-specific invariants on a persisted DispatchRecord
// before recovery publishes spend or executes effects.
func (r DispatchRecord) Validate(expectedKey string) error {
	if r.TaskID == "" {
		return fmt.Errorf("missing task_id: %w", ErrDispatchCorrupt)
	}
	if expectedKey != "" && r.TaskID != expectedKey {
		return fmt.Errorf("task_id %q does not match key %q: %w", r.TaskID, expectedKey, ErrDispatchCorrupt)
	}
	if r.LoopID != r.TaskID {
		return fmt.Errorf("loop_id %q does not match task_id %q: %w", r.LoopID, r.TaskID, ErrDispatchCorrupt)
	}
	if strings.TrimSpace(r.Role) == "" {
		return fmt.Errorf("missing role: %w", ErrDispatchCorrupt)
	}
	if strings.TrimSpace(r.TaskDigest) == "" {
		return fmt.Errorf("missing task_digest: %w", ErrDispatchCorrupt)
	}
	if r.Iteration < 1 {
		return fmt.Errorf("invalid iteration %d: %w", r.Iteration, ErrDispatchCorrupt)
	}
	if r.RespRef != nil {
		return fmt.Errorf("unhydrated resp_ref reference: %w", ErrDispatchCorrupt)
	}
	for i, sp := range r.Spends {
		if err := validatePendingSpend(sp, r.TaskID, r.LoopID, r.Role); err != nil {
			return fmt.Errorf("spend[%d]: %w", i, err)
		}
	}
	switch r.State {
	case DispatchStateReserved, DispatchStateCompleted:
		return nil
	case DispatchStateResponded:
		if len(r.Spends) == 0 {
			return fmt.Errorf("responded record missing spend attribution: %w", ErrDispatchCorrupt)
		}
		if r.CallErr != "" {
			return nil
		}
		if r.Resp == nil || len(r.Resp.Choices) == 0 || r.Resp.Choices[0].Message == nil {
			return fmt.Errorf("responded record lacks call_err and usable first choice message: %w", ErrDispatchCorrupt)
		}
		return nil
	default:
		return fmt.Errorf("unknown dispatch state %q: %w", r.State, ErrDispatchCorrupt)
	}
}

func validatePendingSpend(sp pendingSpend, expectedTaskID, expectedLoopID, expectedRole string) error {
	if strings.TrimSpace(sp.MsgID) == "" || len(sp.Data) == 0 {
		return fmt.Errorf("missing msg_id or payload: %w", ErrDispatchCorrupt)
	}
	decoded, err := spendEnvelopeDecoder.Decode(sp.Data)
	if err != nil {
		return fmt.Errorf("malformed spend envelope: %w: %w", ErrDispatchCorrupt, err)
	}
	ev, ok := decoded.Payload().(*payload.ModelCallEvent)
	if !ok || ev == nil {
		return fmt.Errorf("spend payload is not a ModelCallEvent: %w", ErrDispatchCorrupt)
	}
	if err := ev.Validate(); err != nil {
		return fmt.Errorf("invalid spend event: %w: %w", ErrDispatchCorrupt, err)
	}
	if ev.TaskID != expectedTaskID || ev.LoopID != expectedLoopID || ev.Role != expectedRole {
		return fmt.Errorf(
			"spend attribution (%q, %q, %q) does not match dispatch record (%q, %q, %q): %w",
			ev.TaskID, ev.LoopID, ev.Role, expectedTaskID, expectedLoopID, expectedRole, ErrDispatchCorrupt,
		)
	}
	return nil
}

func dispatchRespObjectPrefix(worldNS string) string {
	return dispatchObjectKeyNamespace + worldNS + "/resp/"
}

func dispatchRecordObjectPrefix(worldNS string) string {
	return dispatchObjectKeyNamespace + worldNS + "/rec/"
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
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

func validateDispatchBlobRef(ref *DispatchBlobRef, wantPrefix string, maxBytes int) error {
	if ref == nil {
		return fmt.Errorf("missing dispatch object reference: %w", ErrDispatchCorrupt)
	}
	if !isLowerHex64(ref.SHA256) {
		return fmt.Errorf("invalid dispatch object sha256 %q: %w", ref.SHA256, ErrDispatchCorrupt)
	}
	if ref.Key != wantPrefix+ref.SHA256 {
		return fmt.Errorf("dispatch object key %q does not match canonical world-scoped digest key: %w",
			ref.Key, ErrDispatchCorrupt)
	}
	if ref.Bytes <= 0 || ref.Bytes > maxBytes {
		return fmt.Errorf("invalid dispatch object byte length %d (limit %d): %w",
			ref.Bytes, maxBytes, ErrDispatchCorrupt)
	}
	return nil
}

func putVerifiedBlob(
	ctx context.Context, blobs DispatchBlobStore, prefix string, maxBytes int, data []byte,
) (*DispatchBlobRef, error) {
	if len(data) == 0 || len(data) > maxBytes {
		return nil, fmt.Errorf("dispatch object size %d outside allowed range 1..%d", len(data), maxBytes)
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	objKey := prefix + digest
	if err := blobs.Put(ctx, objKey, data); err != nil {
		return nil, fmt.Errorf("persist dispatch object %q: %w", objKey, err)
	}
	return &DispatchBlobRef{Key: objKey, SHA256: digest, Bytes: len(data)}, nil
}

func isDefinitiveBlobOpenCorrupt(err error) bool {
	return errors.Is(err, storage.ErrObjectNotFound) ||
		errors.Is(err, jetstream.ErrObjectNotFound) ||
		errors.Is(err, jetstream.ErrBadObjectMeta) ||
		errors.Is(err, jetstream.ErrCantGetBucket) ||
		errors.Is(err, jetstream.ErrInvalidStoreName)
}

func isDefinitiveBlobReadCorrupt(err error) bool {
	if errors.Is(err, jetstream.ErrDigestMismatch) ||
		errors.Is(err, jetstream.ErrInvalidDigestFormat) {
		return true
	}
	var corruptB64 base64.CorruptInputError
	return errors.As(err, &corruptB64)
}

func readVerifiedBlob(
	ctx context.Context, blobs DispatchBlobStore, ref *DispatchBlobRef, wantPrefix string, maxBytes int,
) ([]byte, error) {
	if err := validateDispatchBlobRef(ref, wantPrefix, maxBytes); err != nil {
		return nil, err
	}
	rc, err := blobs.Open(ctx, ref.Key)
	if err != nil {
		if isDefinitiveBlobOpenCorrupt(err) {
			return nil, fmt.Errorf("unusable dispatch object %q: %w: %w", ref.Key, ErrDispatchCorrupt, err)
		}
		return nil, fmt.Errorf("open dispatch object %q: %w", ref.Key, err)
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(io.LimitReader(rc, int64(ref.Bytes)+1))
	if err != nil {
		if isDefinitiveBlobReadCorrupt(err) {
			return nil, fmt.Errorf("corrupt dispatch object stream %q: %w: %w", ref.Key, ErrDispatchCorrupt, err)
		}
		return nil, fmt.Errorf("read dispatch object %q: %w", ref.Key, err)
	}
	if len(data) != ref.Bytes {
		return nil, fmt.Errorf("dispatch object %q byte length %d does not match expected %d: %w",
			ref.Key, len(data), ref.Bytes, ErrDispatchCorrupt)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != ref.SHA256 {
		return nil, fmt.Errorf("dispatch object %q sha256 mismatch: %w", ref.Key, ErrDispatchCorrupt)
	}
	return data, nil
}

func estimateRespRawBytes(resp *modelwire.ChatCompletionResponse) int {
	if resp == nil {
		return 0
	}
	total := len(resp.ID) + len(resp.Model) + len(resp.UsageError)
	for _, ch := range resp.Choices {
		if ch.Message == nil {
			continue
		}
		total += len(ch.Message.Content) + len(ch.Message.ReasoningContent)
		for _, tc := range ch.Message.ToolCalls {
			total += 32 + len(tc.ID) + len(tc.Function.Name) + len(tc.Function.Arguments) + len(tc.ExtraContent)
		}
	}
	return total
}

func prepareDispatchKVValue(
	ctx context.Context, worldNS, key string, rec DispatchRecord, blobs DispatchBlobStore,
) ([]byte, error) {
	if err := rec.Validate(key); err != nil {
		return nil, err
	}
	var recordJSON []byte
	if rec.Resp != nil {
		// Fast inline path when the record fits inside the 512 KiB KV budget.
		if len(rec.RawRespJSON) == 0 || estimateRespRawBytes(rec.Resp) <= dispatchInlineMaxBytes {
			data, err := json.Marshal(rec)
			if err != nil {
				return nil, fmt.Errorf("encode dispatch record %q: %w", key, err)
			}
			if len(data) <= dispatchInlineMaxBytes {
				return data, nil
			}
		}
		// Spill the wire-bounded provider response to ObjectStore before KV write.
		respBytes := rec.RawRespJSON
		if len(respBytes) == 0 {
			var err error
			respBytes, err = json.Marshal(rec.Resp)
			if err != nil {
				return nil, fmt.Errorf("encode dispatch response %q: %w", key, err)
			}
		}
		respRef, err := putVerifiedBlob(ctx, blobs, dispatchRespObjectPrefix(worldNS), maxDispatchRespBlobBytes, respBytes)
		if err != nil {
			return nil, err
		}
		header := rec
		header.Resp = nil
		header.RawRespJSON = nil
		header.RespRef = respRef
		recordJSON, err = json.Marshal(header)
		if err != nil {
			return nil, fmt.Errorf("encode dispatch header %q: %w", key, err)
		}
		if len(recordJSON) <= dispatchInlineMaxBytes {
			return recordJSON, nil
		}
	} else {
		var err error
		recordJSON, err = json.Marshal(rec)
		if err != nil {
			return nil, fmt.Errorf("encode dispatch record %q: %w", key, err)
		}
		if len(recordJSON) <= dispatchInlineMaxBytes {
			return recordJSON, nil
		}
	}

	// Metadata itself overflowed the 512 KiB KV cap (for example a very large
	// broker-admissible TaskID repeated across TaskID, LoopID, and Spends):
	// spill the full logical record to ObjectStore and store a tiny KV pointer.
	recordRef, err := putVerifiedBlob(ctx, blobs, dispatchRecordObjectPrefix(worldNS), maxDispatchRecordBlobBytes, recordJSON)
	if err != nil {
		return nil, err
	}
	envData, err := json.Marshal(dispatchKVEnvelope{RecordRef: recordRef})
	if err != nil {
		return nil, fmt.Errorf("encode dispatch record envelope %q: %w", key, err)
	}
	return envData, nil
}

func loadDispatchKVValue(
	ctx context.Context, worldNS, key string, raw []byte, blobs DispatchBlobStore,
) (DispatchRecord, error) {
	var wrapper struct {
		DispatchRecord
		RecordRef *DispatchBlobRef `json:"record_ref,omitempty"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return DispatchRecord{}, fmt.Errorf("decode dispatch record %q: %w: %w", key, ErrDispatchCorrupt, err)
	}
	var rec DispatchRecord
	if wrapper.RecordRef != nil {
		if wrapper.TaskID != "" || wrapper.LoopID != "" || wrapper.Role != "" || wrapper.State != "" ||
			wrapper.Resp != nil || wrapper.RespRef != nil || len(wrapper.Spends) > 0 {
			return DispatchRecord{}, fmt.Errorf("invalid dispatch envelope %q: mixed inline fields and record_ref: %w",
				key, ErrDispatchCorrupt)
		}
		recBytes, err := readVerifiedBlob(ctx, blobs, wrapper.RecordRef, dispatchRecordObjectPrefix(worldNS), maxDispatchRecordBlobBytes)
		if err != nil {
			return DispatchRecord{}, err
		}
		var inner struct {
			DispatchRecord
			RecordRef *DispatchBlobRef `json:"record_ref,omitempty"`
		}
		if err := json.Unmarshal(recBytes, &inner); err != nil {
			return DispatchRecord{}, fmt.Errorf("decode spilled dispatch record %q: %w: %w", key, ErrDispatchCorrupt, err)
		}
		if inner.RecordRef != nil {
			return DispatchRecord{}, fmt.Errorf("invalid spilled dispatch record %q: nested record_ref: %w", key, ErrDispatchCorrupt)
		}
		rec = inner.DispatchRecord
	} else {
		rec = wrapper.DispatchRecord
	}

	if rec.RespRef != nil {
		if rec.Resp != nil {
			return DispatchRecord{}, fmt.Errorf("invalid dispatch record %q: both inline resp and resp_ref set: %w",
				key, ErrDispatchCorrupt)
		}
		respBytes, err := readVerifiedBlob(ctx, blobs, rec.RespRef, dispatchRespObjectPrefix(worldNS), maxDispatchRespBlobBytes)
		if err != nil {
			return DispatchRecord{}, err
		}
		resp, err := modelwire.DecodeChatCompletionResponse(respBytes)
		if err != nil {
			return DispatchRecord{}, fmt.Errorf("decode dispatch resp_ref for %q: %w: %w", key, ErrDispatchCorrupt, err)
		}
		rec.Resp = resp
		rec.RespRef = nil
	}

	if err := rec.Validate(key); err != nil {
		return DispatchRecord{}, fmt.Errorf("invalid dispatch record %q: %w", key, err)
	}
	return rec, nil
}

// DispatchStore is the atomic create/read/CAS persistence surface for persona
// task crash-recovery fencing.
type DispatchStore interface {
	Create(ctx context.Context, key string, rec DispatchRecord) (uint64, error)
	Get(ctx context.Context, key string) (DispatchRecord, uint64, error)
	Update(ctx context.Context, key string, rec DispatchRecord, expectedRev uint64) (uint64, error)
}

// DispatchBucketName returns the world-scoped NATS KV bucket name for dispatch fencing.
func DispatchBucketName(worldNS string) (string, error) {
	if err := vocabulary.ValidateIDSegment(worldNS); err != nil {
		return "", fmt.Errorf("persona dispatch store world namespace: %w", err)
	}
	return dispatchBucketPrefix + worldNS, nil
}

// dispatchKVKey maps every non-empty logical TaskID uniformly to its 64-char
// lowercase SHA-256 hex digest. Full logical identity lives in DispatchRecord
// and is verified on every read.
func dispatchKVKey(taskID string) (string, error) {
	if taskID == "" {
		return "", errors.New("persona dispatch key requires non-empty task_id")
	}
	sum := sha256.Sum256([]byte(taskID))
	return hex.EncodeToString(sum[:]), nil
}

// KVDispatchStore persists persona dispatch records in a world-scoped NATS KV
// bucket (PERSONA_DISPATCH_<world_ns>) using atomic Create and revision CAS,
// spilling oversized responses or metadata records to the manager-owned
// SemEngine ObjectStore before the KV write.
type KVDispatchStore struct {
	client  *natsclient.Client
	worldNS string
	bucket  string
	blobs   DispatchBlobStore
}

// NewKVDispatchStore builds a durable dispatch store bound to
// PERSONA_DISPATCH_<worldNS> backed by blobs for oversized spills.
func NewKVDispatchStore(client *natsclient.Client, worldNS string, blobs DispatchBlobStore) (*KVDispatchStore, error) {
	if client == nil {
		return nil, errors.New("persona dispatch store requires a NATS client")
	}
	if blobs == nil {
		return nil, errors.New("persona dispatch store requires an ObjectStore blob backend")
	}
	bucket, err := DispatchBucketName(worldNS)
	if err != nil {
		return nil, err
	}
	return &KVDispatchStore{client: client, worldNS: worldNS, bucket: bucket, blobs: blobs}, nil
}

// BucketName returns the world-scoped dispatch KV bucket name.
func (s *KVDispatchStore) BucketName() string { return s.bucket }

func (s *KVDispatchStore) openBucket(ctx context.Context) (jetstream.KeyValue, error) {
	return s.client.CreateKeyValueBucket(ctx, jetstream.KeyValueConfig{
		Bucket:      s.bucket,
		Description: "World-scoped persona dispatch and spend recovery fencing",
		Storage:     jetstream.FileStorage,
		History:     1,
	})
}

// Create atomically creates a new dispatch record; fails with ErrDispatchExists if present.
func (s *KVDispatchStore) Create(ctx context.Context, key string, rec DispatchRecord) (uint64, error) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return 0, err
	}
	bucket, err := s.openBucket(ctx)
	if err != nil {
		return 0, fmt.Errorf("open dispatch bucket %s: %w", s.bucket, err)
	}
	data, err := prepareDispatchKVValue(ctx, s.worldNS, key, rec, s.blobs)
	if err != nil {
		return 0, err
	}
	rev, err := bucket.Create(ctx, kvKey, data)
	if err != nil {
		if errors.Is(err, jetstream.ErrKeyExists) || natsclient.IsKVConflictError(err) {
			return 0, fmt.Errorf("create dispatch record %q: %w", key, ErrDispatchExists)
		}
		return 0, fmt.Errorf("create dispatch record %q in %s: %w", key, s.bucket, err)
	}
	return rev, nil
}

// Get reads an existing dispatch record and its authoritative KV revision.
func (s *KVDispatchStore) Get(ctx context.Context, key string) (DispatchRecord, uint64, error) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return DispatchRecord{}, 0, err
	}
	bucket, err := s.client.GetKeyValueBucket(ctx, s.bucket)
	if err != nil {
		if errors.Is(err, jetstream.ErrBucketNotFound) {
			return DispatchRecord{}, 0, ErrDispatchNotFound
		}
		return DispatchRecord{}, 0, fmt.Errorf("open dispatch bucket %s: %w", s.bucket, err)
	}
	entry, err := bucket.Get(ctx, kvKey)
	if err != nil {
		if natsclient.IsKVNotFoundError(err) {
			return DispatchRecord{}, 0, ErrDispatchNotFound
		}
		return DispatchRecord{}, 0, fmt.Errorf("read dispatch record %q from %s: %w", key, s.bucket, err)
	}
	rec, err := loadDispatchKVValue(ctx, s.worldNS, key, entry.Value(), s.blobs)
	if err != nil {
		return DispatchRecord{}, 0, err
	}
	return rec, entry.Revision(), nil
}

// Update atomically replaces an existing dispatch record at expectedRev.
func (s *KVDispatchStore) Update(ctx context.Context, key string, rec DispatchRecord, expectedRev uint64) (uint64, error) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return 0, err
	}
	bucket, err := s.openBucket(ctx)
	if err != nil {
		return 0, fmt.Errorf("open dispatch bucket %s: %w", s.bucket, err)
	}
	data, err := prepareDispatchKVValue(ctx, s.worldNS, key, rec, s.blobs)
	if err != nil {
		return 0, err
	}
	rev, err := bucket.Update(ctx, kvKey, data, expectedRev)
	if err != nil {
		if natsclient.IsKVConflictError(err) {
			return 0, fmt.Errorf("update dispatch record %q at rev %d: %w", key, expectedRev, ErrDispatchConflict)
		}
		if natsclient.IsKVNotFoundError(err) {
			return 0, fmt.Errorf("update dispatch record %q: %w", key, ErrDispatchNotFound)
		}
		return 0, fmt.Errorf("update dispatch record %q in %s: %w", key, s.bucket, err)
	}
	return rev, nil
}

var _ DispatchStore = (*KVDispatchStore)(nil)

type memoryBlobStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	openErr func(key string) error
	putHook func(key string, data []byte) error
}

func newMemoryBlobStore() *memoryBlobStore {
	return &memoryBlobStore{objects: make(map[string][]byte)}
}

func (b *memoryBlobStore) Put(_ context.Context, key string, data []byte) error {
	b.mu.Lock()
	hook := b.putHook
	b.mu.Unlock()
	if hook != nil {
		if err := hook(key, data); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = bytes.Clone(data)
	return nil
}

func (b *memoryBlobStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	b.mu.Lock()
	errHook := b.openErr
	data, ok := b.objects[key]
	b.mu.Unlock()
	if errHook != nil {
		if err := errHook(key); err != nil {
			return nil, err
		}
	}
	if !ok {
		return nil, fmt.Errorf("memory blob %q: %w", key, storage.ErrObjectNotFound)
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(data))), nil
}

func (b *memoryBlobStore) deleteObject(key string) {
	b.mu.Lock()
	delete(b.objects, key)
	b.mu.Unlock()
}

func (b *memoryBlobStore) putRawObject(key string, raw []byte) {
	b.mu.Lock()
	b.objects[key] = bytes.Clone(raw)
	b.mu.Unlock()
}

// MemoryDispatchStore is an in-process revision-fenced DispatchStore for unit tests.
type MemoryDispatchStore struct {
	mu             sync.Mutex
	worldNS        string
	records        map[string]memoryDispatchEntry
	memBlobs       *memoryBlobStore
	blobs          DispatchBlobStore
	failCreateOnce bool
	failUpdateOnce bool
	onCreate       func()
}

type memoryDispatchEntry struct {
	data []byte
	rev  uint64
}

// NewMemoryDispatchStore builds an empty in-memory DispatchStore for unit tests.
func NewMemoryDispatchStore() *MemoryDispatchStore {
	mb := newMemoryBlobStore()
	return &MemoryDispatchStore{
		worldNS:  "testworld",
		records:  make(map[string]memoryDispatchEntry),
		memBlobs: mb,
		blobs:    mb,
	}
}

// putRaw stores raw JSON bytes directly for corrupt-record recovery tests.
func (m *MemoryDispatchStore) putRaw(key string, raw []byte) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		kvKey = key
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rev := m.records[kvKey].rev + 1
	m.records[kvKey] = memoryDispatchEntry{data: bytes.Clone(raw), rev: rev}
}

func (m *MemoryDispatchStore) rawKV(key string) ([]byte, bool) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.records[kvKey]
	if !ok {
		return nil, false
	}
	return bytes.Clone(entry.data), true
}

// Create atomically inserts a new record into the memory store.
func (m *MemoryDispatchStore) Create(ctx context.Context, key string, rec DispatchRecord) (uint64, error) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return 0, err
	}
	data, err := prepareDispatchKVValue(ctx, m.worldNS, key, rec, m.blobs)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	if m.failCreateOnce {
		m.failCreateOnce = false
		m.mu.Unlock()
		return 0, errors.New("injected dispatch store create failure")
	}
	if _, exists := m.records[kvKey]; exists {
		m.mu.Unlock()
		return 0, ErrDispatchExists
	}
	m.records[kvKey] = memoryDispatchEntry{data: data, rev: 1}
	hook := m.onCreate
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	return 1, nil
}

// Get returns the stored record and revision.
func (m *MemoryDispatchStore) Get(ctx context.Context, key string) (DispatchRecord, uint64, error) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return DispatchRecord{}, 0, err
	}
	m.mu.Lock()
	entry, ok := m.records[kvKey]
	m.mu.Unlock()
	if !ok {
		return DispatchRecord{}, 0, ErrDispatchNotFound
	}
	rec, err := loadDispatchKVValue(ctx, m.worldNS, key, entry.data, m.blobs)
	if err != nil {
		return DispatchRecord{}, 0, err
	}
	return rec, entry.rev, nil
}

// Update replaces an existing record only at expectedRev.
func (m *MemoryDispatchStore) Update(ctx context.Context, key string, rec DispatchRecord, expectedRev uint64) (uint64, error) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return 0, err
	}
	data, err := prepareDispatchKVValue(ctx, m.worldNS, key, rec, m.blobs)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failUpdateOnce {
		m.failUpdateOnce = false
		return 0, errors.New("injected dispatch store update failure")
	}
	entry, ok := m.records[kvKey]
	if !ok {
		return 0, ErrDispatchNotFound
	}
	if entry.rev != expectedRev {
		return 0, ErrDispatchConflict
	}
	nextRev := entry.rev + 1
	m.records[kvKey] = memoryDispatchEntry{data: data, rev: nextRev}
	return nextRev, nil
}

var _ DispatchStore = (*MemoryDispatchStore)(nil)

func encodeDigest(d [sha256.Size]byte) string {
	return hex.EncodeToString(d[:])
}
