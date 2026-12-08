package persona

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

const personaBucketPrefix = "PERSONAS_"

// Record is a world-authored persona voice fragment persisted in a world-scoped
// NATS KV bucket (PERSONAS_<world_ns>). It carries static prompt text and role
// targeting only — never model slots, iteration budgets, or tool schemas.
type Record struct {
	ID          string   `json:"id"`
	Category    int      `json:"category"`
	Priority    int      `json:"priority,omitempty"`
	Content     string   `json:"content"`
	Roles       []string `json:"roles,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Validate checks the minimum structural invariants of a persona record.
func (r *Record) Validate() error {
	if r == nil {
		return errors.New("invalid persona: record is nil")
	}
	if strings.TrimSpace(r.ID) == "" {
		return errors.New("invalid persona: id is required")
	}
	if strings.TrimSpace(r.Content) == "" {
		return errors.New("invalid persona: content is required")
	}
	return nil
}

// ValidateRecord enforces both base structural invariants and role targeting on
// a persona fragment. Role-less fragments are rejected because they would leak
// across unrelated personas.
func ValidateRecord(r *Record) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if len(r.Roles) == 0 {
		return errors.New(
			"the persona record declares no roles, so its text would be prepended to EVERY persona's prompt; " +
				"a world's adjudicator voice reaching the narrator is a world speaking in the wrong mouth")
	}
	for i, role := range r.Roles {
		if strings.TrimSpace(role) == "" {
			return fmt.Errorf("invalid persona: roles[%d] is empty", i)
		}
	}
	return nil
}

// DecodeRecord strict-decodes a persona fragment JSON payload, rejecting
// unknown fields (such as model or max_iterations), trailing tokens, and
// role-less records. Reused at both world-package load and KV read boundaries.
func DecodeRecord(data []byte) (*Record, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var rec Record
	if err := dec.Decode(&rec); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid persona: unexpected trailing JSON data")
	}
	if err := ValidateRecord(&rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// BucketName returns the world-scoped NATS KV bucket name for worldNS.
func BucketName(worldNS string) (string, error) {
	if err := vocabulary.ValidateIDSegment(worldNS); err != nil {
		return "", fmt.Errorf("persona store world namespace: %w", err)
	}
	return personaBucketPrefix + worldNS, nil
}

// PromptStore is the read surface the bounded persona runner uses to assemble a
// role's system prompt from world-scoped voice fragments.
type PromptStore interface {
	AssembleSystemPrompt(ctx context.Context, role Role) (string, error)
}

// Store persists and reads world-authored persona fragments inside one
// world-scoped NATS KV bucket (PERSONAS_<world_ns>), replacing legacy
// broker-global PERSONAS storage per ADR-001.
type Store struct {
	client *natsclient.Client
	bucket string
}

// NewStore builds a world-scoped persona store bound to PERSONAS_<worldNS>.
func NewStore(client *natsclient.Client, worldNS string) (*Store, error) {
	if client == nil {
		return nil, errors.New("persona store requires a NATS client")
	}
	bucket, err := BucketName(worldNS)
	if err != nil {
		return nil, err
	}
	return &Store{client: client, bucket: bucket}, nil
}

// BucketName returns the world-scoped NATS KV bucket name.
func (s *Store) BucketName() string { return s.bucket }

func (s *Store) openBucket(ctx context.Context) (jetstream.KeyValue, error) {
	return s.client.CreateKeyValueBucket(ctx, jetstream.KeyValueConfig{
		Bucket:      s.bucket,
		Description: "World-scoped persona prompt fragments",
		History:     5,
	})
}

// Upsert validates and writes record into the world-scoped KV bucket.
func (s *Store) Upsert(ctx context.Context, record *Record) error {
	if err := ValidateRecord(record); err != nil {
		return err
	}
	bucket, err := s.openBucket(ctx)
	if err != nil {
		return fmt.Errorf("open persona bucket %s: %w", s.bucket, err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode persona record %q: %w", record.ID, err)
	}
	if _, err := bucket.Put(ctx, record.ID, data); err != nil {
		return fmt.Errorf("put persona record %q in %s: %w", record.ID, s.bucket, err)
	}
	return nil
}

// ListForRole returns all persona fragments targeting role in deterministic
// (category, priority, id) order.
func (s *Store) ListForRole(ctx context.Context, role Role) ([]Record, error) {
	bucket, err := s.client.GetKeyValueBucket(ctx, s.bucket)
	if err != nil {
		if errors.Is(err, jetstream.ErrBucketNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("open persona bucket %s: %w", s.bucket, err)
	}
	keys, err := bucket.Keys(ctx)
	if err != nil {
		if errors.Is(err, jetstream.ErrNoKeysFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("list persona keys in %s: %w", s.bucket, err)
	}

	target := string(role)
	var records []Record
	for _, key := range keys {
		entry, getErr := bucket.Get(ctx, key)
		if getErr != nil {
			if errors.Is(getErr, jetstream.ErrKeyNotFound) {
				continue
			}
			return nil, fmt.Errorf("read persona %q from %s: %w", key, s.bucket, getErr)
		}
		rec, decErr := DecodeRecord(entry.Value())
		if decErr != nil {
			return nil, fmt.Errorf("decode persona %q from %s: %w", key, s.bucket, decErr)
		}
		if slices.Contains(rec.Roles, target) {
			records = append(records, *rec)
		}
	}

	slices.SortFunc(records, func(a, b Record) int {
		if c := cmp.Compare(a.Category, b.Category); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Priority, b.Priority); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return records, nil
}

// AssembleSystemPrompt concatenates all world-scoped fragments for role in
// deterministic (category, priority, id) order.
func (s *Store) AssembleSystemPrompt(ctx context.Context, role Role) (string, error) {
	records, err := s.ListForRole(ctx, role)
	if err != nil {
		return "", err
	}
	if len(records) == 0 {
		return "", nil
	}
	parts := make([]string, 0, len(records))
	for _, rec := range records {
		parts = append(parts, rec.Content)
	}
	return strings.Join(parts, "\n\n"), nil
}

var _ PromptStore = (*Store)(nil)
