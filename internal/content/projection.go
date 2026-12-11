package content

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// TurnProjectionKey derives the deterministic claim key naming a turn's
// immutable resolution-time narrator projection snapshot.
func TurnProjectionKey(turnID string) (string, error) {
	if err := vocabulary.ValidateIDSegment(turnID); err != nil {
		return "", fmt.Errorf("turn_id: %w", err)
	}
	return string(SubjectTurn) + refSeparator + turnID + refSeparator + turnProjectionSlot, nil
}

func turnProjectionBlobKey(claimKey, digest string) string {
	return claimKey + refSeparator + digest
}

func sha256LowerHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validateTurnProjectionPayload(turnID string, data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("refusing to store empty turn projection for %s", turnID)
	}
	if len(data) > MaxTurnProjectionBytes {
		return fmt.Errorf("turn projection for %s is %d bytes; limit is %d", turnID, len(data), MaxTurnProjectionBytes)
	}
	if !json.Valid(data) {
		return fmt.Errorf("turn projection for %s is not valid JSON", turnID)
	}
	return nil
}

// ClaimTurnProjectionBytes atomically binds one immutable resolution-time
// narrator projection to turnID and returns the winning JSON bytes.
//
// Candidate bytes are written first under their content-addressed key
// (`turn/<turnID>/projection/<sha256>`) so concurrent or retried attempts with
// changed room state cannot overwrite an earlier candidate's object bytes, and
// `ExactResidentBackend.ClaimExact` linearizes the winning 64-byte SHA-256
// digest at `turn/<turnID>/projection`. Every caller—initial narrator spawn,
// lost-PubAck retry, concurrent spawn, and subsequent chronicler intake—reads
// back the exact same winning projection.
func (s *Store) ClaimTurnProjectionBytes(ctx context.Context, turnID string, data []byte) ([]byte, error) {
	claimKey, err := TurnProjectionKey(turnID)
	if err != nil {
		return nil, err
	}
	if err := validateTurnProjectionPayload(turnID, data); err != nil {
		return nil, err
	}
	exact, ok := s.backend.(ExactResidentBackend)
	if !ok {
		return nil, errors.New("content backend does not support exact-resident turn projection claims")
	}

	candidateDigest := sha256LowerHex(data)
	candidateBlobKey := turnProjectionBlobKey(claimKey, candidateDigest)
	if err := s.backend.Put(ctx, candidateBlobKey, data); err != nil {
		return nil, fmt.Errorf("store turn projection candidate at %s: %w", candidateBlobKey, err)
	}

	winnerRaw, err := exact.ClaimExact(ctx, claimKey, []byte(candidateDigest))
	if err != nil {
		return nil, fmt.Errorf("claim turn projection at %s: %w", claimKey, err)
	}
	winningDigest := string(winnerRaw)
	if !isLowerSHA256Hex(winningDigest) {
		return nil, fmt.Errorf("%w: turn projection claim at %s holds invalid digest %q",
			ErrArtifactCorrupt, claimKey, winningDigest)
	}
	if winningDigest == candidateDigest {
		return bytes.Clone(data), nil
	}
	return s.loadTurnProjectionBlob(ctx, claimKey, winningDigest)
}

// GetTurnProjectionBytes loads and digest-verifies the immutable resolution-time
// narrator projection bound to turnID, returning ErrArtifactNotFound when no
// snapshot was frozen for that turn.
func (s *Store) GetTurnProjectionBytes(ctx context.Context, turnID string) ([]byte, error) {
	claimKey, err := TurnProjectionKey(turnID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrArtifactReference, err)
	}
	raw, err := s.backend.Get(ctx, claimKey)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotFound) {
			return nil, fmt.Errorf("resolve %s: %w: %w", claimKey, ErrArtifactNotFound, err)
		}
		return nil, fmt.Errorf("resolve %s: %w", claimKey, err)
	}
	digest := string(raw)
	if !isLowerSHA256Hex(digest) {
		return nil, fmt.Errorf("%w: stored turn projection claim at %s is not a SHA-256 digest",
			ErrArtifactCorrupt, claimKey)
	}
	return s.loadTurnProjectionBlob(ctx, claimKey, digest)
}

func (s *Store) loadTurnProjectionBlob(ctx context.Context, claimKey, digest string) ([]byte, error) {
	blobKey := turnProjectionBlobKey(claimKey, digest)
	data, err := s.backend.Get(ctx, blobKey)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotFound) {
			return nil, fmt.Errorf("%w: claimed turn projection blob %s is missing: %v",
				ErrArtifactCorrupt, blobKey, err)
		}
		return nil, fmt.Errorf("resolve %s: %w", blobKey, err)
	}
	if len(data) == 0 || len(data) > MaxTurnProjectionBytes || !json.Valid(data) {
		return nil, fmt.Errorf("%w: stored turn projection at %s is invalid (%d bytes)",
			ErrArtifactCorrupt, blobKey, len(data))
	}
	if gotDigest := sha256LowerHex(data); gotDigest != digest {
		return nil, fmt.Errorf("%w: stored turn projection at %s has digest %s, want %s",
			ErrArtifactCorrupt, blobKey, gotDigest, digest)
	}
	return data, nil
}
