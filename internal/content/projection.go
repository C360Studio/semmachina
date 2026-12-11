package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/c360studio/semengine/storage"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

const (
	turnProjectionSlot = "projection"
	// MaxTurnProjectionBytes matches epistemic.DefaultMaxProjectionBytes (1 MiB)
	// without linking epistemic or scene into content/ledger.
	MaxTurnProjectionBytes = 1 << 20
)

// TurnProjectionKey derives the deterministic ObjectStore key holding a turn's
// frozen resolution-time narrator projection snapshot.
func TurnProjectionKey(turnID string) (string, error) {
	if err := vocabulary.ValidateIDSegment(turnID); err != nil {
		return "", fmt.Errorf("turn_id: %w", err)
	}
	return string(SubjectTurn) + refSeparator + turnID + refSeparator + turnProjectionSlot, nil
}

// PutTurnProjectionBytes stores pre-validated JSON bytes of a turn's frozen
// resolution-time narrator projection at turn/<turnID>/projection.
func (s *Store) PutTurnProjectionBytes(ctx context.Context, turnID string, data []byte) error {
	key, err := TurnProjectionKey(turnID)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("refusing to store empty turn projection for %s", turnID)
	}
	if len(data) > MaxTurnProjectionBytes {
		return fmt.Errorf("turn projection for %s is %d bytes; limit is %d", turnID, len(data), MaxTurnProjectionBytes)
	}
	if !json.Valid(data) {
		return fmt.Errorf("turn projection for %s is not valid JSON", turnID)
	}
	if err := s.backend.Put(ctx, key, data); err != nil {
		return fmt.Errorf("store turn projection at %s: %w", key, err)
	}
	return nil
}

// GetTurnProjectionBytes loads the raw JSON bytes of a turn's frozen
// resolution-time narrator projection, returning ErrArtifactNotFound when none
// was stored.
func (s *Store) GetTurnProjectionBytes(ctx context.Context, turnID string) ([]byte, error) {
	key, err := TurnProjectionKey(turnID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrArtifactReference, err)
	}
	data, err := s.backend.Get(ctx, key)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotFound) {
			return nil, fmt.Errorf("resolve %s: %w: %w", key, ErrArtifactNotFound, err)
		}
		return nil, fmt.Errorf("resolve %s: %w", key, err)
	}
	if len(data) == 0 || len(data) > MaxTurnProjectionBytes || !json.Valid(data) {
		return nil, fmt.Errorf("%w: stored turn projection at %s is invalid (%d bytes)",
			ErrArtifactCorrupt, key, len(data))
	}
	return data, nil
}
