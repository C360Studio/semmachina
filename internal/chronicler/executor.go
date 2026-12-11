package chronicler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/types"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// ExecutorSource names the chronicler terminal-tool executor in graph birth
// provenance.
const ExecutorSource = "chronicler-persona"

// VignetteWriter persists chronicle vignette prose in ObjectStore before any
// referencing graph entity births.
type VignetteWriter interface {
	PutChronicleVignette(ctx context.Context, v *content.ChronicleVignette) (content.Ref, error)
}

// ChronicleCreator atomically creates or verifies a committed world.chronicle
// entity under ChronicleBirthContract.
type ChronicleCreator interface {
	CreateEntity(ctx context.Context, contract string, entity *graph.EntityState) (graphio.CreateResult, error)
	GetEntity(ctx context.Context, id string) (*graph.EntityState, error)
}

var (
	_ VignetteWriter       = (*content.Store)(nil)
	_ ChronicleCreator     = (*graphio.Store)(nil)
	_ persona.ToolExecutor = (*Executor)(nil)
)

// Executor handles `submit_chronicle` terminal tool calls by writing the
// vignette to ObjectStore first, birthing `<org>.<platform>.<world_ns>.world.chronicle.<turnID>`
// second, and atomically exporting Markdown third when configured.
type Executor struct {
	store    VignetteWriter
	graph    ChronicleCreator
	exporter *Exporter
	now      func() time.Time
}

// ExecutorOption configures an Executor.
type ExecutorOption func(*Executor)

// WithClock overrides the birth timestamp clock in unit tests.
func WithClock(now func() time.Time) ExecutorOption {
	return func(e *Executor) {
		if now != nil {
			e.now = now
		}
	}
}

// NewExecutor builds the `submit_chronicle` terminal-tool executor.
func NewExecutor(
	store VignetteWriter,
	graphCreator ChronicleCreator,
	exporter *Exporter,
	opts ...ExecutorOption,
) (*Executor, error) {
	if store == nil {
		return nil, errors.New("chronicler executor requires an ObjectStore vignette writer")
	}
	if graphCreator == nil {
		return nil, errors.New("chronicler executor requires a graph entity creator")
	}
	exec := &Executor{
		store:    store,
		graph:    graphCreator,
		exporter: exporter,
		now:      time.Now,
	}
	for _, opt := range opts {
		opt(exec)
	}
	return exec, nil
}

// ListTools implements persona.ToolExecutor for `submit_chronicle`.
func (e *Executor) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{persona.Chronicler().Tool}
}

type rawChronicleArguments struct {
	Title   *string `json:"title"`
	Summary *string `json:"summary"`
	Prose   *string `json:"prose"`
}

func toolFailure(call persona.ToolCall, kind persona.ToolErrorKind, msg string) persona.ToolResult {
	return persona.ToolResult{
		CallID:    call.ID,
		Name:      call.Name,
		Error:     msg,
		ErrorKind: kind,
	}
}

// Execute validates `submit_chronicle` arguments, persists the vignette in
// ObjectStore before birthing the public `world.chronicle` entity, and writes
// the optional Markdown file after graph commit.
func (e *Executor) Execute(ctx context.Context, call persona.ToolCall) (persona.ToolResult, error) {
	if call.Name != persona.ChroniclerToolName {
		return toolFailure(call, persona.ToolErrorNotFound,
			fmt.Sprintf("the chronicler executor handles %q, not %q", persona.ChroniclerToolName, call.Name)), nil
	}

	title, summary, prose, argErr := decodeChronicleArguments(call.Arguments)
	if argErr != nil {
		return toolFailure(call, persona.ToolErrorInvalidArgs, argErr.Error()), nil
	}

	meta, err := persona.ChroniclerMetadataFrom(call.Metadata)
	if err != nil {
		err = fmt.Errorf("submit_chronicle was called without engine chronicler metadata: %w", err)
		return toolFailure(call, persona.ToolErrorInternal, err.Error()), err
	}

	chronicleID, err := ChronicleEntityID(meta.Identity.SceneID, meta.Identity.TurnID)
	if err != nil {
		return toolFailure(call, persona.ToolErrorInternal, err.Error()), err
	}

	vignette := &content.ChronicleVignette{
		TurnID:         meta.Identity.TurnID,
		ChronicleID:    chronicleID,
		Sequence:       meta.LedgerSequence,
		Title:          title,
		Summary:        summary,
		Prose:          prose,
		SalienceLevel:  meta.SalienceLevel,
		SalienceMarker: meta.SalienceMarker,
	}
	if err := vignette.Validate(); err != nil {
		return toolFailure(call, persona.ToolErrorInvalidArgs, err.Error()), nil
	}

	// Step 1: ObjectStore FIRST so no world.chronicle entity can ever expose a
	// dangling chronicle.vignette.ref (M3).
	vignetteRef, err := e.store.PutChronicleVignette(ctx, vignette)
	if err != nil {
		err = fmt.Errorf("store chronicle vignette for turn %s: %w", meta.Identity.TurnID, err)
		return toolFailure(call, persona.ToolErrorNetwork, err.Error()), err
	}

	// Step 2: Public world.chronicle entity birth SECOND.
	entity := buildChronicleEntity(chronicleID, vignette, vignetteRef.String(), meta, e.now().UTC())
	if _, err := e.graph.CreateEntity(ctx, projectioncontract.ChronicleBirthContract, entity); err != nil {
		if !errors.Is(err, graphio.ErrEntityExists) {
			err = fmt.Errorf("birth chronicle entity %s: %w", chronicleID, err)
			return toolFailure(call, persona.ToolErrorNetwork, err.Error()), err
		}
		existing, readErr := e.graph.GetEntity(ctx, chronicleID)
		if readErr != nil {
			readErr = fmt.Errorf("verify existing chronicle entity %s: %w", chronicleID, readErr)
			return toolFailure(call, persona.ToolErrorNetwork, readErr.Error()), readErr
		}
		existingRef, refErr := requiredStringTriple(existing, vocabulary.ChronicleVignetteRef)
		if refErr != nil {
			return toolFailure(call, persona.ToolErrorNetwork, refErr.Error()), refErr
		}
		if existingRef != vignetteRef.String() {
			mismatchErr := fmt.Errorf("existing chronicle entity %s carries vignette ref %q, want %q",
				chronicleID, existingRef, vignetteRef.String())
			return toolFailure(call, persona.ToolErrorInternal, mismatchErr.Error()), mismatchErr
		}
	}

	// Step 3: Optional atomic Markdown export THIRD after graph commit.
	if e.exporter.Enabled() {
		entry := Entry{
			ChronicleID:    chronicleID,
			TurnID:         meta.Identity.TurnID,
			Sequence:       meta.LedgerSequence,
			Title:          vignette.Title,
			Summary:        vignette.Summary,
			Prose:          vignette.Prose,
			SalienceLevel:  meta.SalienceLevel,
			SalienceMarker: meta.SalienceMarker,
			SceneID:        meta.Identity.SceneID,
			LocationID:     meta.LocationID,
			ActorIDs:       meta.ActorIDs,
			VignetteRef:    vignetteRef.String(),
			NarrationRef:   meta.NarrationRef,
			VerdictRef:     meta.VerdictRef,
			RollRef:        meta.RollRef,
			EffectsRef:     meta.EffectsRef,
		}
		if _, err := e.exporter.Write(entry); err != nil {
			err = fmt.Errorf("export chronicle markdown for %s: %w", chronicleID, err)
			return toolFailure(call, persona.ToolErrorNetwork, err.Error()), err
		}
	}

	return persona.ToolResult{
		CallID:   call.ID,
		Name:     call.Name,
		Content:  fmt.Sprintf("chronicle %s recorded at %s", chronicleID, vignetteRef),
		StopLoop: true,
	}, nil
}

// ChronicleEntityID composes `<org>.<platform>.<world_ns>.world.chronicle.<turnID>`
// from a canonical six-part sibling entity ID in the same world instance.
func ChronicleEntityID(siblingEntityID, turnID string) (string, error) {
	parsed, err := types.ParseEntityID(siblingEntityID)
	if err != nil {
		return "", fmt.Errorf("derive chronicle world prefix from %q: %w", siblingEntityID, err)
	}
	return vocabulary.ComposeEntityID(
		parsed.Org, parsed.Platform, parsed.System,
		vocabulary.DomainWorld, string(vocabulary.EntityKindChronicle), turnID,
	)
}

func decodeChronicleArguments(arguments map[string]any) (title, summary, prose string, err error) {
	encoded, err := json.Marshal(arguments)
	if err != nil {
		return "", "", "", fmt.Errorf("arguments could not be read: %w", err)
	}
	var raw rawChronicleArguments
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return "", "", "", fmt.Errorf("arguments do not match the submit_chronicle schema: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return "", "", "", errors.New("arguments contain trailing JSON tokens after the object")
	}
	if raw.Title == nil {
		return "", "", "", errors.New("submit_chronicle requires a title string")
	}
	if raw.Summary == nil {
		return "", "", "", errors.New("submit_chronicle requires a summary string")
	}
	if raw.Prose == nil {
		return "", "", "", errors.New("submit_chronicle requires a prose string")
	}
	title = strings.TrimSpace(*raw.Title)
	if title == "" {
		return "", "", "", errors.New("title cannot be empty or whitespace")
	}
	if len(title) > content.MaxChronicleTitleBytes {
		return "", "", "", fmt.Errorf("title is %d bytes, exceeding the %d-byte limit",
			len(title), content.MaxChronicleTitleBytes)
	}
	summary = strings.TrimSpace(*raw.Summary)
	if summary == "" {
		return "", "", "", errors.New("summary cannot be empty or whitespace")
	}
	if len(summary) > content.MaxChronicleSummaryBytes {
		return "", "", "", fmt.Errorf("summary is %d bytes, exceeding the %d-byte limit",
			len(summary), content.MaxChronicleSummaryBytes)
	}
	prose = *raw.Prose
	if strings.TrimSpace(prose) == "" {
		return "", "", "", errors.New("prose cannot be empty or whitespace")
	}
	if len(prose) > content.MaxProseBytes {
		return "", "", "", fmt.Errorf("prose is %d bytes, exceeding the %d-byte limit",
			len(prose), content.MaxProseBytes)
	}
	return title, summary, prose, nil
}

func buildChronicleEntity(
	chronicleID string,
	vignette *content.ChronicleVignette,
	vignetteRef string,
	meta persona.ChroniclerMetadata,
	at time.Time,
) *graph.EntityState {
	triple := func(pred vocabulary.Predicate, obj any) message.Triple {
		return message.Triple{
			Subject:    chronicleID,
			Predicate:  pred.String(),
			Object:     obj,
			Source:     ExecutorSource,
			Timestamp:  at,
			Confidence: 1.0,
		}
	}

	triples := []message.Triple{
		triple(vocabulary.WorldEntityKind, string(vocabulary.EntityKindChronicle)),
		triple(vocabulary.WorldEntityName, vignette.Title),
		triple(vocabulary.WorldEntityDescription, vignette.Summary),
		triple(vocabulary.ChronicleVignetteRef, vignetteRef),
		triple(vocabulary.ChronicleEntrySequence, meta.LedgerSequence),
		triple(vocabulary.ChronicleSalienceLevel, string(meta.SalienceLevel)),
		triple(vocabulary.ChronicleSalienceMarker, string(meta.SalienceMarker)),
		triple(vocabulary.ChronicleSourceScene, meta.Identity.SceneID),
		triple(vocabulary.ChronicleSourceLocation, meta.LocationID),
	}
	for _, actorID := range sortedUniqueStrings(meta.ActorIDs) {
		triples = append(triples, triple(vocabulary.ChronicleSourceActor, actorID))
	}
	triples = append(triples,
		triple(vocabulary.ChronicleProvenanceTurnID, meta.Identity.TurnID),
		triple(vocabulary.ChronicleProvenanceNarrationRef, meta.NarrationRef),
		triple(vocabulary.ChronicleProvenanceVerdictRef, meta.VerdictRef),
	)
	if meta.RollRef != "" {
		triples = append(triples, triple(vocabulary.ChronicleProvenanceRollRef, meta.RollRef))
	}
	if meta.EffectsRef != "" {
		triples = append(triples, triple(vocabulary.ChronicleProvenanceEffectsRef, meta.EffectsRef))
	}

	return &graph.EntityState{
		ID:      chronicleID,
		Triples: triples,
		MessageType: message.Type{
			Domain:   payload.Domain,
			Category: payload.CategoryChronicleEntity,
			Version:  payload.SchemaVersion,
		},
		UpdatedAt: at,
	}
}
