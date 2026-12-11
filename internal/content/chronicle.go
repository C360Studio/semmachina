package content

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/c360studio/semengine/pkg/types"

	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

const (
	// MaxChronicleTitleBytes bounds a chronicle vignette title so it fits
	// world.entity.name on the projected world.chronicle entity.
	MaxChronicleTitleBytes = payload.MaxFactTextBytes
	// MaxChronicleSummaryBytes bounds a chronicle vignette summary so it fits
	// world.entity.description on the projected world.chronicle entity.
	MaxChronicleSummaryBytes = payload.MaxFactTextBytes
)

// ChronicleVignette is one salient turn's durable prose vignette stored in
// ObjectStore at chronicle/<turnID>/vignette and referenced from
// <org>.<platform>.<world_ns>.world.chronicle.<turnID> via
// chronicle.vignette.ref.
type ChronicleVignette struct {
	TurnID         string                    `json:"turn_id"`
	ChronicleID    string                    `json:"chronicle_id"`
	Sequence       int64                     `json:"sequence"`
	Title          string                    `json:"title"`
	Summary        string                    `json:"summary"`
	Prose          string                    `json:"prose"`
	SalienceLevel  vocabulary.SalienceLevel  `json:"salience_level"`
	SalienceMarker vocabulary.SalienceMarker `json:"salience_marker"`
}

// Validate holds a chronicle vignette to its ObjectStore and graph-projection bounds.
func (v *ChronicleVignette) Validate() error {
	if v == nil {
		return errors.New("chronicle vignette is nil")
	}
	if err := vocabulary.ValidateIDSegment(v.TurnID); err != nil {
		return fmt.Errorf("turn_id: %w", err)
	}
	parsed, err := types.ParseEntityID(v.ChronicleID)
	if err != nil {
		return fmt.Errorf("chronicle_id %q: %w", v.ChronicleID, err)
	}
	if parsed.Domain != vocabulary.DomainWorld || parsed.Type != string(vocabulary.EntityKindChronicle) ||
		parsed.Instance != v.TurnID {
		return fmt.Errorf("chronicle_id %q does not match %s.%s.%s",
			v.ChronicleID, vocabulary.DomainWorld, vocabulary.EntityKindChronicle, v.TurnID)
	}
	if v.Sequence < 1 {
		return fmt.Errorf("chronicle sequence must be >= 1, got %d", v.Sequence)
	}
	if strings.TrimSpace(v.Title) == "" {
		return errors.New("chronicle title is required")
	}
	if len(v.Title) > MaxChronicleTitleBytes {
		return fmt.Errorf("chronicle title is %d bytes, which exceeds the %d-byte fact-text budget",
			len(v.Title), MaxChronicleTitleBytes)
	}
	if strings.TrimSpace(v.Summary) == "" {
		return errors.New("chronicle summary is required")
	}
	if len(v.Summary) > MaxChronicleSummaryBytes {
		return fmt.Errorf("chronicle summary is %d bytes, which exceeds the %d-byte fact-text budget",
			len(v.Summary), MaxChronicleSummaryBytes)
	}
	if strings.TrimSpace(v.Prose) == "" {
		return errors.New("chronicle prose is required")
	}
	if len(v.Prose) > MaxProseBytes {
		return fmt.Errorf("chronicle prose is %d bytes, which exceeds the %d-byte prose budget",
			len(v.Prose), MaxProseBytes)
	}
	level, err := vocabulary.ParseSalienceLevel(string(v.SalienceLevel))
	if err != nil {
		return err
	}
	if !level.Positive() {
		return fmt.Errorf("chronicle salience_level must be positive, got %q", v.SalienceLevel)
	}
	marker, err := vocabulary.ParseSalienceMarker(string(v.SalienceMarker))
	if err != nil {
		return err
	}
	if marker == vocabulary.SalienceMarkerNone {
		return errors.New("chronicle salience_marker cannot be none")
	}
	return nil
}

// MarshalJSON keeps the storage artifact envelope-free.
func (v *ChronicleVignette) MarshalJSON() ([]byte, error) {
	type Alias ChronicleVignette
	return json.Marshal((*Alias)(v))
}

// UnmarshalJSON decodes the storage artifact body.
func (v *ChronicleVignette) UnmarshalJSON(data []byte) error {
	type Alias ChronicleVignette
	return json.Unmarshal(data, (*Alias)(v))
}
