package persona

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

const (
	dispatchBucketPrefix = "PERSONA_DISPATCH_"
	// DispatchPersistMargin reserves post-HTTP time inside a companion
	// reservation lease so the owner can persist its outcome to KV before
	// another runner may treat the reservation as abandoned.
	DispatchPersistMargin = 3 * time.Second
	// maxDispatchRecordBytes keeps every persisted DispatchRecord comfortably
	// below stock NATS 2.15.3's 1 MiB message payload limit.
	maxDispatchRecordBytes = 512 * 1024
)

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
	CallErr        string                            `json:"call_err,omitempty"`
	CallErrTimeout bool                              `json:"call_err_timeout,omitempty"`
	Spends         []pendingSpend                    `json:"spends,omitempty"`
}

// Validate checks phase-specific invariants on a persisted DispatchRecord
// before recovery publishes spend or executes effects.
func (r DispatchRecord) Validate(expectedKey string) error {
	if strings.TrimSpace(r.TaskID) == "" {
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
	for i, sp := range r.Spends {
		if strings.TrimSpace(sp.MsgID) == "" || len(sp.Data) == 0 {
			return fmt.Errorf("spend[%d] missing msg_id or payload: %w", i, ErrDispatchCorrupt)
		}
	}
	switch r.State {
	case DispatchStateReserved, DispatchStateCompleted:
		return nil
	case DispatchStateResponded:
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

func marshalDispatchRecord(key string, rec DispatchRecord) ([]byte, error) {
	if err := rec.Validate(key); err != nil {
		return nil, err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("encode dispatch record %q: %w", key, err)
	}
	if len(data) > maxDispatchRecordBytes {
		return nil, fmt.Errorf("dispatch record %q size %d exceeds limit %d bytes", key, len(data), maxDispatchRecordBytes)
	}
	return data, nil
}

func decodeDispatchRecord(key string, raw []byte) (DispatchRecord, error) {
	var rec DispatchRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return DispatchRecord{}, fmt.Errorf("decode dispatch record %q: %w: %w", key, ErrDispatchCorrupt, err)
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

func dispatchKVKey(taskID string) (string, error) {
	key := strings.TrimSpace(taskID)
	if key == "" {
		return "", errors.New("persona dispatch key requires non-empty task_id")
	}
	return key, nil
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
	data, err := marshalDispatchRecord(kvKey, rec)
	if err != nil {
		return 0, err
	}
	rev, err := bucket.Create(ctx, kvKey, data)
	if err != nil {
		if errors.Is(err, jetstream.ErrKeyExists) || natsclient.IsKVConflictError(err) {
			return 0, fmt.Errorf("create dispatch record %q: %w", kvKey, ErrDispatchExists)
		}
		return 0, fmt.Errorf("create dispatch record %q in %s: %w", kvKey, s.bucket, err)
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
		return DispatchRecord{}, 0, fmt.Errorf("read dispatch record %q from %s: %w", kvKey, s.bucket, err)
	}
	rec, err := decodeDispatchRecord(kvKey, entry.Value())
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
	data, err := marshalDispatchRecord(kvKey, rec)
	if err != nil {
		return 0, err
	}
	rev, err := bucket.Update(ctx, kvKey, data, expectedRev)
	if err != nil {
		if natsclient.IsKVConflictError(err) {
			return 0, fmt.Errorf("update dispatch record %q at rev %d: %w", kvKey, expectedRev, ErrDispatchConflict)
		}
		if natsclient.IsKVNotFoundError(err) {
			return 0, fmt.Errorf("update dispatch record %q: %w", kvKey, ErrDispatchNotFound)
		}
		return 0, fmt.Errorf("update dispatch record %q in %s: %w", kvKey, s.bucket, err)
	}
	return rev, nil
}

var _ DispatchStore = (*KVDispatchStore)(nil)

// MemoryDispatchStore is an in-process revision-fenced DispatchStore for unit tests.
type MemoryDispatchStore struct {
	mu             sync.Mutex
	records        map[string]memoryDispatchEntry
	failCreateOnce bool
	onCreate       func()
}

type memoryDispatchEntry struct {
	data []byte
	rev  uint64
}

// NewMemoryDispatchStore builds an empty in-memory DispatchStore for unit tests.
func NewMemoryDispatchStore() *MemoryDispatchStore {
	return &MemoryDispatchStore{records: make(map[string]memoryDispatchEntry)}
}

// putRaw stores raw JSON bytes directly for corrupt-record recovery tests.
func (m *MemoryDispatchStore) putRaw(key string, raw []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rev := m.records[key].rev + 1
	cp := make([]byte, len(raw))
	copy(cp, raw)
	m.records[key] = memoryDispatchEntry{data: cp, rev: rev}
}

// Create atomically inserts a new record into the memory store.
func (m *MemoryDispatchStore) Create(_ context.Context, key string, rec DispatchRecord) (uint64, error) {
	m.mu.Lock()
	if m.failCreateOnce {
		m.failCreateOnce = false
		m.mu.Unlock()
		return 0, errors.New("injected dispatch store create failure")
	}
	if _, exists := m.records[key]; exists {
		m.mu.Unlock()
		return 0, ErrDispatchExists
	}
	data, err := marshalDispatchRecord(key, rec)
	if err != nil {
		m.mu.Unlock()
		return 0, err
	}
	m.records[key] = memoryDispatchEntry{data: data, rev: 1}
	hook := m.onCreate
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	return 1, nil
}

// Get returns the stored record and revision.
func (m *MemoryDispatchStore) Get(_ context.Context, key string) (DispatchRecord, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.records[key]
	if !ok {
		return DispatchRecord{}, 0, ErrDispatchNotFound
	}
	rec, err := decodeDispatchRecord(key, entry.data)
	if err != nil {
		return DispatchRecord{}, 0, err
	}
	return rec, entry.rev, nil
}

// Update replaces an existing record only at expectedRev.
func (m *MemoryDispatchStore) Update(_ context.Context, key string, rec DispatchRecord, expectedRev uint64) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.records[key]
	if !ok {
		return 0, ErrDispatchNotFound
	}
	if entry.rev != expectedRev {
		return 0, ErrDispatchConflict
	}
	data, err := marshalDispatchRecord(key, rec)
	if err != nil {
		return 0, err
	}
	nextRev := entry.rev + 1
	m.records[key] = memoryDispatchEntry{data: data, rev: nextRev}
	return nextRev, nil
}

var _ DispatchStore = (*MemoryDispatchStore)(nil)

func encodeDigest(d [sha256.Size]byte) string {
	return hex.EncodeToString(d[:])
}
