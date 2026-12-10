package persona

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

const (
	dispatchBucketPrefix     = "PERSONA_DISPATCH_"
	encodedDispatchKeyPrefix = "enc_"
	blobDispatchKeyPrefix    = "blob_"
	hashedDispatchKeyPrefix  = "sha_"
	// maxDispatchKVKeyBytes bounds physical NATS KV keys well below NATS's
	// control-line / subject limits so arbitrarily long valid TaskIDs never
	// fail or close the broker connection.
	maxDispatchKVKeyBytes = 128
	// DispatchPersistMargin reserves post-HTTP time inside a companion
	// reservation lease so the owner can persist its outcome to KV before
	// another runner may treat the reservation as abandoned.
	DispatchPersistMargin = 3 * time.Second
	// dispatchInlineMaxBytes keeps every single NATS KV value comfortably below
	// stock NATS 2.15.3's 1 MiB message payload limit; larger compact responses
	// spill automatically into immutable SHA-256-verified KV chunks in the same
	// bucket before the atomic CAS update of the task record.
	dispatchInlineMaxBytes       = 512 * 1024
	dispatchChunkBytes           = 512 * 1024
	dispatchRespBlobFormatLegacy = ""
	dispatchRespBlobFormatWireV1 = "wire_v1"
	// maxDispatchBlobBytes equals modelwire.MaxResponseBytes (8 MiB, at most
	// 16 x 512 KiB chunks) so every accepted wire response fits by construction.
	maxDispatchBlobBytes    = modelwire.MaxResponseBytes
	maxDispatchBlobChunks   = (maxDispatchBlobBytes + dispatchChunkBytes - 1) / dispatchChunkBytes
	maxDispatchCallErrBytes = 2048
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

// DispatchRespBlob references an oversized completion response stored across
// immutable SHA-256-verified chunks in the same KV bucket. Format "" decodes as
// a legacy ChatCompletionResponse JSON object; Format "wire_v1" stores the raw
// accepted modelwire HTTP response JSON (<= modelwire.MaxResponseBytes by
// construction) and decodes via modelwire.DecodeChatCompletionResponse.
type DispatchRespBlob struct {
	Format string `json:"format,omitempty"`
	SHA256 string `json:"sha256"`
	Chunks int    `json:"chunks"`
	Bytes  int    `json:"bytes"`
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
	RespBlob       *DispatchRespBlob                 `json:"resp_blob,omitempty"`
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
	if r.RespBlob != nil {
		return fmt.Errorf("unhydrated resp_blob reference: %w", ErrDispatchCorrupt)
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

func blobChunkKey(digest string, index int) string {
	return fmt.Sprintf("%s%s_%d", blobDispatchKeyPrefix, digest, index)
}

func validateRespBlobRef(ref *DispatchRespBlob) error {
	if ref == nil {
		return nil
	}
	if ref.Format != dispatchRespBlobFormatLegacy && ref.Format != dispatchRespBlobFormatWireV1 {
		return fmt.Errorf("unknown resp_blob format %q: %w", ref.Format, ErrDispatchCorrupt)
	}
	if len(ref.SHA256) != 64 {
		return fmt.Errorf("invalid resp_blob sha256 length %d: %w", len(ref.SHA256), ErrDispatchCorrupt)
	}
	if _, err := hex.DecodeString(ref.SHA256); err != nil {
		return fmt.Errorf("invalid resp_blob sha256 hex: %w: %w", ErrDispatchCorrupt, err)
	}
	if ref.Bytes <= 0 || ref.Bytes > maxDispatchBlobBytes {
		return fmt.Errorf("invalid resp_blob byte length %d: %w", ref.Bytes, ErrDispatchCorrupt)
	}
	expectedChunks := (ref.Bytes + dispatchChunkBytes - 1) / dispatchChunkBytes
	if ref.Chunks < 1 || ref.Chunks > maxDispatchBlobChunks || ref.Chunks != expectedChunks {
		return fmt.Errorf("invalid resp_blob chunk count %d (want %d): %w", ref.Chunks, expectedChunks, ErrDispatchCorrupt)
	}
	return nil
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

func marshalDispatchBlob(key string, rec DispatchRecord) ([]byte, string, error) {
	if len(rec.RawRespJSON) > 0 {
		return rec.RawRespJSON, dispatchRespBlobFormatWireV1, nil
	}
	respBytes, err := json.Marshal(rec.Resp)
	if err != nil {
		return nil, "", fmt.Errorf("encode dispatch response blob %q: %w", key, err)
	}
	return respBytes, dispatchRespBlobFormatLegacy, nil
}

func decodeRespBlob(key string, format string, joined []byte) (*modelwire.ChatCompletionResponse, error) {
	switch format {
	case dispatchRespBlobFormatWireV1:
		resp, err := modelwire.DecodeChatCompletionResponse(joined)
		if err != nil {
			return nil, fmt.Errorf("decode wire resp_blob for %q: %w: %w", key, ErrDispatchCorrupt, err)
		}
		return resp, nil
	case dispatchRespBlobFormatLegacy:
		var resp modelwire.ChatCompletionResponse
		if err := json.Unmarshal(joined, &resp); err != nil {
			return nil, fmt.Errorf("decode resp_blob for %q: %w: %w", key, ErrDispatchCorrupt, err)
		}
		return &resp, nil
	default:
		return nil, fmt.Errorf("unknown resp_blob format %q for %q: %w", format, key, ErrDispatchCorrupt)
	}
}

func prepareDispatchPayload(
	key string, rec DispatchRecord, putChunk func(chunkKey string, data []byte) error,
) ([]byte, error) {
	if err := rec.Validate(key); err != nil {
		return nil, err
	}
	if rec.Resp == nil || len(rec.RawRespJSON) == 0 || estimateRespRawBytes(rec.Resp) <= dispatchInlineMaxBytes {
		data, err := json.Marshal(rec)
		if err != nil {
			return nil, fmt.Errorf("encode dispatch record %q: %w", key, err)
		}
		if len(data) <= dispatchInlineMaxBytes {
			return data, nil
		}
		if rec.Resp == nil {
			return nil, fmt.Errorf("dispatch record %q size %d exceeds inline limit %d bytes", key, len(data), dispatchInlineMaxBytes)
		}
	}
	blobBytes, blobFormat, err := marshalDispatchBlob(key, rec)
	if err != nil {
		return nil, err
	}
	if len(blobBytes) > maxDispatchBlobBytes {
		return nil, fmt.Errorf("dispatch response blob %q size %d exceeds limit %d bytes", key, len(blobBytes), maxDispatchBlobBytes)
	}
	sum := sha256.Sum256(blobBytes)
	digest := hex.EncodeToString(sum[:])
	chunks := (len(blobBytes) + dispatchChunkBytes - 1) / dispatchChunkBytes
	for i := range chunks {
		start := i * dispatchChunkBytes
		end := min(start+dispatchChunkBytes, len(blobBytes))
		if err := putChunk(blobChunkKey(digest, i), blobBytes[start:end]); err != nil {
			return nil, fmt.Errorf("persist dispatch response chunk %d/%d for %q: %w", i+1, chunks, key, err)
		}
	}
	header := rec
	header.Resp = nil
	header.RawRespJSON = nil
	header.RespBlob = &DispatchRespBlob{Format: blobFormat, SHA256: digest, Chunks: chunks, Bytes: len(blobBytes)}
	headerData, err := json.Marshal(header)
	if err != nil {
		return nil, fmt.Errorf("encode dispatch header %q: %w", key, err)
	}
	if len(headerData) > dispatchInlineMaxBytes {
		return nil, fmt.Errorf("dispatch header %q size %d exceeds inline limit %d bytes", key, len(headerData), dispatchInlineMaxBytes)
	}
	return headerData, nil
}

func loadDispatchRecord(
	key string, raw []byte, getChunk func(chunkKey string) ([]byte, error),
) (DispatchRecord, error) {
	var rec DispatchRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return DispatchRecord{}, fmt.Errorf("decode dispatch record %q: %w: %w", key, ErrDispatchCorrupt, err)
	}
	if rec.RespBlob != nil {
		if rec.Resp != nil {
			return DispatchRecord{}, fmt.Errorf("invalid dispatch record %q: both inline resp and resp_blob set: %w", key, ErrDispatchCorrupt)
		}
		if err := validateRespBlobRef(rec.RespBlob); err != nil {
			return DispatchRecord{}, fmt.Errorf("invalid dispatch record %q: %w", key, err)
		}
		joined := make([]byte, 0, rec.RespBlob.Bytes)
		for i := range rec.RespBlob.Chunks {
			chunk, err := getChunk(blobChunkKey(rec.RespBlob.SHA256, i))
			if err != nil {
				if errors.Is(err, ErrDispatchNotFound) {
					return DispatchRecord{}, fmt.Errorf("missing resp_blob chunk %d for %q: %w", i, key, ErrDispatchCorrupt)
				}
				return DispatchRecord{}, fmt.Errorf("read resp_blob chunk %d for %q: %w", i, key, err)
			}
			if len(joined)+len(chunk) > rec.RespBlob.Bytes {
				return DispatchRecord{}, fmt.Errorf("oversized resp_blob chunk %d for %q: %w", i, key, ErrDispatchCorrupt)
			}
			joined = append(joined, chunk...)
		}
		if len(joined) != rec.RespBlob.Bytes {
			return DispatchRecord{}, fmt.Errorf("resp_blob byte count mismatch for %q (%d != %d): %w", key, len(joined), rec.RespBlob.Bytes, ErrDispatchCorrupt)
		}
		sum := sha256.Sum256(joined)
		if hex.EncodeToString(sum[:]) != rec.RespBlob.SHA256 {
			return DispatchRecord{}, fmt.Errorf("resp_blob sha256 mismatch for %q: %w", key, ErrDispatchCorrupt)
		}
		resp, err := decodeRespBlob(key, rec.RespBlob.Format, joined)
		if err != nil {
			return DispatchRecord{}, err
		}
		rec.Resp = resp
		rec.RespBlob = nil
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

// KVDispatchStore persists persona dispatch records in a world-scoped NATS KV
// bucket (PERSONA_DISPATCH_<world_ns>) using atomic Create and revision CAS.
type KVDispatchStore struct {
	client *natsclient.Client
	bucket string
}

// NewKVDispatchStore builds a durable dispatch store bound to PERSONA_DISPATCH_<worldNS>.
func NewKVDispatchStore(client *natsclient.Client, worldNS string) (*KVDispatchStore, error) {
	if client == nil {
		return nil, errors.New("persona dispatch store requires a NATS client")
	}
	bucket, err := DispatchBucketName(worldNS)
	if err != nil {
		return nil, err
	}
	return &KVDispatchStore{client: client, bucket: bucket}, nil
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

func isPlainKVKey(s string) bool {
	if len(s) == 0 || len(s) > maxDispatchKVKeyBytes || s[0] == '.' || s[len(s)-1] == '.' || strings.Contains(s, "..") {
		return false
	}
	if strings.HasPrefix(s, encodedDispatchKeyPrefix) ||
		strings.HasPrefix(s, blobDispatchKeyPrefix) ||
		strings.HasPrefix(s, hashedDispatchKeyPrefix) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		isPunct := c == '-' || c == '/' || c == '_' || c == '=' || c == '.'
		if !isAlphaNum && !isPunct {
			return false
		}
	}
	return true
}

func dispatchKVKey(taskID string) (string, error) {
	if taskID == "" {
		return "", errors.New("persona dispatch key requires non-empty task_id")
	}
	if isPlainKVKey(taskID) {
		return taskID, nil
	}
	encoded := encodedDispatchKeyPrefix + base64.RawURLEncoding.EncodeToString([]byte(taskID))
	if len(encoded) <= maxDispatchKVKeyBytes {
		return encoded, nil
	}
	sum := sha256.Sum256([]byte(taskID))
	return hashedDispatchKeyPrefix + hex.EncodeToString(sum[:]), nil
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
	data, err := prepareDispatchPayload(key, rec, func(chunkKey string, chunk []byte) error {
		_, putErr := bucket.Put(ctx, chunkKey, chunk)
		return putErr
	})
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
	rec, err := loadDispatchRecord(key, entry.Value(), func(chunkKey string) ([]byte, error) {
		ce, getErr := bucket.Get(ctx, chunkKey)
		if getErr != nil {
			if natsclient.IsKVNotFoundError(getErr) {
				return nil, ErrDispatchNotFound
			}
			return nil, getErr
		}
		return ce.Value(), nil
	})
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
	data, err := prepareDispatchPayload(key, rec, func(chunkKey string, chunk []byte) error {
		_, putErr := bucket.Put(ctx, chunkKey, chunk)
		return putErr
	})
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

// MemoryDispatchStore is an in-process revision-fenced DispatchStore for unit tests.
type MemoryDispatchStore struct {
	mu             sync.Mutex
	records        map[string]memoryDispatchEntry
	blobs          map[string][]byte
	failCreateOnce bool
	onCreate       func()
}

type memoryDispatchEntry struct {
	data []byte
	rev  uint64
}

// NewMemoryDispatchStore builds an empty in-memory DispatchStore for unit tests.
func NewMemoryDispatchStore() *MemoryDispatchStore {
	return &MemoryDispatchStore{
		records: make(map[string]memoryDispatchEntry),
		blobs:   make(map[string][]byte),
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
	cp := make([]byte, len(raw))
	copy(cp, raw)
	m.records[kvKey] = memoryDispatchEntry{data: cp, rev: rev}
}

// putRawChunk stores raw chunk bytes directly for corrupt-blob recovery tests.
func (m *MemoryDispatchStore) putRawChunk(chunkKey string, raw []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(raw))
	copy(cp, raw)
	m.blobs[chunkKey] = cp
}

// Create atomically inserts a new record into the memory store.
func (m *MemoryDispatchStore) Create(_ context.Context, key string, rec DispatchRecord) (uint64, error) {
	kvKey, err := dispatchKVKey(key)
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
	data, err := prepareDispatchPayload(key, rec, func(chunkKey string, chunk []byte) error {
		cp := make([]byte, len(chunk))
		copy(cp, chunk)
		m.blobs[chunkKey] = cp
		return nil
	})
	if err != nil {
		m.mu.Unlock()
		return 0, err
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
func (m *MemoryDispatchStore) Get(_ context.Context, key string) (DispatchRecord, uint64, error) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return DispatchRecord{}, 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.records[kvKey]
	if !ok {
		return DispatchRecord{}, 0, ErrDispatchNotFound
	}
	rec, err := loadDispatchRecord(key, entry.data, func(chunkKey string) ([]byte, error) {
		chunk, exists := m.blobs[chunkKey]
		if !exists {
			return nil, ErrDispatchNotFound
		}
		cp := make([]byte, len(chunk))
		copy(cp, chunk)
		return cp, nil
	})
	if err != nil {
		return DispatchRecord{}, 0, err
	}
	return rec, entry.rev, nil
}

// Update replaces an existing record only at expectedRev.
func (m *MemoryDispatchStore) Update(_ context.Context, key string, rec DispatchRecord, expectedRev uint64) (uint64, error) {
	kvKey, err := dispatchKVKey(key)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.records[kvKey]
	if !ok {
		return 0, ErrDispatchNotFound
	}
	if entry.rev != expectedRev {
		return 0, ErrDispatchConflict
	}
	data, err := prepareDispatchPayload(key, rec, func(chunkKey string, chunk []byte) error {
		cp := make([]byte, len(chunk))
		copy(cp, chunk)
		m.blobs[chunkKey] = cp
		return nil
	})
	if err != nil {
		return 0, err
	}
	nextRev := entry.rev + 1
	m.records[kvKey] = memoryDispatchEntry{data: data, rev: nextRev}
	return nextRev, nil
}

var _ DispatchStore = (*MemoryDispatchStore)(nil)

func encodeDigest(d [sha256.Size]byte) string {
	return hex.EncodeToString(d[:])
}
