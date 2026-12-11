package persona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/c360studio/semengine/message"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// NarrationStore is the durable home of a turn's prose.
type NarrationStore interface {
	// PutNarration stores the prose and returns the reference the turn entity
	// will carry. Called BEFORE the reference reaches the graph.
	PutNarration(ctx context.Context, turnEntityID string, narration *content.Narration) (content.Ref, error)
}

// The claim above, enforced by the compiler rather than by a doc comment.
var _ NarrationStore = (*content.Store)(nil)

// NarrationExecutor is the narrator's terminal tool.
//
// It is the smallest surface in the engine that a language model can reach, and
// that is its entire design. The narrator runs after the outcome is committed:
// the classes were judged by the adjudicator, the band was chosen by seeded
// dice, and the world changes were validated and written by the applier. So this
// tool takes prose and nothing else, writes prose and one pointer at it, and has
// no way to touch anything a rule can branch on beyond the pointer's arrival.
//
// "No mutation-capable tool" (the narration spec) is therefore three separate
// structural facts rather than a promise: the spawned task advertises exactly
// one tool, that tool's schema has exactly one property, and this executor's
// only registered predicate is a reference. None of the three is a review note.
type NarrationExecutor struct {
	store  NarrationStore
	graph  TurnWriter
	logger *slog.Logger
	now    func() time.Time
}

// NewNarrationExecutor builds the narrator's terminal tool.
func NewNarrationExecutor(
	store NarrationStore,
	writer TurnWriter,
	opts ...ExecutorOption,
) (*NarrationExecutor, error) {
	if store == nil {
		return nil, errors.New("the narration tool requires a content store; prose is fiction and exceeds the " +
			"triple-object budget, so it can only reach the graph as a reference to something stored")
	}
	if writer == nil {
		return nil, errors.New("the narration tool requires a graph write surface")
	}
	deps := resolveDeps(opts)
	return &NarrationExecutor{store: store, graph: writer, logger: deps.logger, now: deps.now}, nil
}

// ListTools implements the framework's tool-executor contract.
func (e *NarrationExecutor) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{narrationToolDefinition()}
}

// Execute implements the framework's tool-executor contract.
//
// The write order is the whole crash-safety argument of this stage and is not a
// preference: prose first, reference last. A reference to missing prose is a
// completed turn whose result cannot be delivered and cannot be re-derived — the
// player is told the turn finished and there is nothing to show them — while an
// object no turn points at is garbage that the next attempt overwrites at the
// identical derived key. The two failures are not symmetric, so the order is
// fixed rather than convenient.
func (e *NarrationExecutor) Execute(ctx context.Context, call ToolCall) (ToolResult, error) {
	if call.Name != NarrationToolName {
		return notFound(call, NarrationToolName)
	}

	identity, err := IdentityFrom(call.Metadata)
	if err != nil {
		return internalFailure(call, "resolve the turn this narration belongs to", err)
	}
	// The band is engine knowledge for the same reason the identifiers are. A
	// narrator asked which outcome it was voicing could answer wrongly, and a
	// narration filed under a band it does not voice is exactly the drift this
	// engine exists to make detectable.
	band, err := BandFrom(call.Metadata)
	if err != nil {
		return internalFailure(call, "resolve the outcome band this narration voices", err)
	}

	args, salience, err := parseNarrationArgs(call.Arguments)
	if err != nil {
		return correctable(call, err), nil
	}

	narration := &content.Narration{
		TurnID:   identity.TurnID,
		Band:     band,
		Prose:    args.Prose,
		Salience: salience,
	}
	if err := narration.Validate(); err != nil {
		return correctable(call, err), nil
	}

	ref, err := e.store.PutNarration(ctx, identity.TurnEntityID, narration)
	if err != nil {
		return transientFailure(call, "store the narration prose", err)
	}

	triples, err := narrationTriples(identity, ref, e.source(), e.now().UTC())
	if err != nil {
		return internalFailure(call, "project the narration reference onto the turn", err)
	}
	if err := graphio.RetryRevisionConflict(ctx, func() error {
		_, err := e.graph.Reconcile(ctx, projectioncontract.TurnNarration, identity.TurnEntityID, triples)
		return err
	}); err != nil {
		// The prose is stored and unreferenced. That is the survivable half of
		// the ordering, and the survival does not depend on the retry producing
		// the same bytes: a re-dispatched call writes this narration again, while
		// a resumed narration STAGE re-runs the model and writes different prose.
		// Both land at the same derived key on a replacing lane, so the turn ends
		// up carrying one narration and one reference to it — replace-writes
		// converge on one value, not on the same value. What the ordering
		// guarantees is the half that matters here: no reference ever pointed at
		// an object that was not there.
		return transientFailure(call, "record the narration reference on the turn", err)
	}

	body, err := json.Marshal(narration)
	if err != nil {
		return internalFailure(call, "encode the narration for the loop result", err)
	}

	return ToolResult{
		CallID:   call.ID,
		Name:     call.Name,
		Content:  string(body),
		StopLoop: true,
		Metadata: map[string]any{
			"turn_id":       identity.TurnID,
			"narration_ref": ref.String(),
			"band":          string(band),
			"salience":      string(salience),
			"prose_bytes":   len(narration.Prose),
		},
	}, nil
}

// source names this tool as the producer of the triple it writes.
func (e *NarrationExecutor) source() string { return sourceFor(RoleNarrator) }

// narrationArgs is the tool's argument shape: prose plus the narrator's closed
// salience mark (which defaults to none when omitted).
type narrationArgs struct {
	Prose    string  `json:"prose"`
	Salience *string `json:"salience"`
}

// parseNarrationArgs decodes the narrator's arguments strictly.
//
// Unknown fields are refused, and here that is not merely hygiene: this is the
// tool an over-helpful narrator would try to propose an effect through. A model
// that emits `{"prose": "...", "effects": [...]}` must be told no — not have its
// effects silently dropped while the call reports success, which is the shape
// where the fiction and the world quietly disagree.
func parseNarrationArgs(arguments map[string]any) (narrationArgs, vocabulary.SalienceLevel, error) {
	if raw, present := arguments["salience"]; present && raw == nil {
		_, err := vocabulary.ParseSalienceLevel("")
		return narrationArgs{}, "", err
	}
	var args narrationArgs
	if err := decodeStrict(arguments, &args); err != nil {
		return narrationArgs{}, "", fmt.Errorf(
			"%w. This tool takes `prose` and closed `salience` and nothing else: the outcome is already "+
				"decided and already committed, so there is nothing here to propose", err)
	}
	if args.Salience == nil {
		return args, vocabulary.SalienceNone, nil
	}
	salience, err := vocabulary.ParseSalienceLevel(*args.Salience)
	if err != nil {
		return narrationArgs{}, "", err
	}
	return args, salience, nil
}

// narrationTriples projects the narration's single mark on the graph.
//
// It goes through the shared projection like every other payload's triples, and
// the reason is the reference: the projection is where the storage-reference
// grammar is enforced and where the turn-id/turn-entity pairing is checked, so a
// hand-built triple here would be the one write in the engine that skipped both
// gates — on the one predicate whose object is guaranteed to be LLM-adjacent.
// That the narration lands NOTHING but the pointer is a property of the
// projection rather than of this function: TurnNarration declares itself
// scalar-less, the projection refuses a scalar-less shape that also registers
// predicates, and TestTurnNarration_ProjectsExactlyOneReferenceTriple holds the
// count. There is no assertion to make here that those do not already make
// better.
func narrationTriples(identity Identity, ref content.Ref, source string, at time.Time) ([]message.Triple, error) {
	state := &payload.TurnNarration{TurnID: identity.TurnID, NarrationRef: ref.String()}
	return state.Triples(identity.TurnEntityID, source, at)
}
