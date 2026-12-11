package stage

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/c360studio/semengine/message"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/epistemic"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// The agentic loop's wire coordinates are persona's, not this package's: three
// components have to agree on them exactly and only one of them is a stage — the
// spawner publishes a task, the loop-failure watcher binds the stream, and the
// boot-time stranded-turn pass reads which tasks are still unacknowledged. See
// internal/persona/transport.go.
const (
	// TaskStream is the agentic loop's stream.
	TaskStream = persona.TaskStream
	// TaskSubjectPrefix is the agentic loop's task subject space.
	TaskSubjectPrefix = persona.TaskSubjectPrefix
	// AgentSubjectFilter is the whole agentic subject space the AGENT stream
	// captures.
	AgentSubjectFilter = persona.AgentSubjectFilter
	// TaskSource is the producer stamped on every task envelope this package
	// publishes.
	TaskSource = "semmachina-stage"
)

// TaskSubjectFor returns the subject a role's tasks are published on.
func TaskSubjectFor(role persona.Role) string { return persona.TaskSubjectFor(role) }

// ResumeGuard answers whether a stage's artifact is already on the turn.
type ResumeGuard interface {
	Check(ctx context.Context, spec persona.Spec, turnID, turnEntityID string) (persona.Resumption, error)
}

// ContextProjector builds the purpose-authorized value projection a persona is
// prompted with.
type ContextProjector interface {
	Project(ctx context.Context, audience epistemic.AuthenticatedAudience) (*epistemic.Projection, error)
}

// Prompter renders an authorized projection into one persona's spawn request.
type Prompter interface {
	Interpret(ctx context.Context, projection *epistemic.Projection) (persona.TaskRequest, error)
	Adjudicate(ctx context.Context, projection *epistemic.Projection) (persona.TaskRequest, error)
	Narrate(ctx context.Context, projection *epistemic.Projection) (persona.TaskRequest, error)
}

// TaskPublisher hands a composed task to the agentic loop.
type TaskPublisher interface {
	PublishToStreamWithMsgID(ctx context.Context, subject string, data []byte, msgID string) error
}

// TurnProjectionStore binds one immutable resolution-time world projection to a
// turn's narration stage and returns the winning snapshot bytes so retries,
// concurrent attempts, and chronicler intake all see the same room and cast.
type TurnProjectionStore interface {
	ClaimTurnProjectionBytes(ctx context.Context, turnID string, data []byte) ([]byte, error)
}

// The claims above, enforced by the compiler rather than by doc comments.
var (
	_ ResumeGuard         = (*persona.Guard)(nil)
	_ ContextProjector    = (*epistemic.Projector)(nil)
	_ Prompter            = (*persona.Builder)(nil)
	_ TurnProjectionStore = (*content.Store)(nil)
)

// spawnPhases pairs each persona with the phase its stage enters.
var spawnPhases = map[persona.Role]vocabulary.TurnPhase{
	persona.RoleAdjudicator: vocabulary.PhaseAdjudicating,
	persona.RoleCasekeeper:  vocabulary.PhaseInterpreting,
	persona.RoleNarrator:    vocabulary.PhaseNarrating,
}

// Spawner is the stage that runs a persona.
//
// It is one type for both personas because the two differ in exactly three
// values — which phase they enter, which prompt they are given, and which
// artifact says they finished — and every one of those already lives on the
// persona's Spec. A second type would be a second copy of the ordering below,
// which is the part that is easy to get wrong.
type Spawner struct {
	spec      persona.Spec
	phase     vocabulary.TurnPhase
	recorder  PhaseRecorder
	guard     ResumeGuard
	projector ContextProjector
	prompter  Prompter
	tasks     TaskPublisher
	logger    *slog.Logger

	caseConfigured  bool
	caseScope       epistemic.Scope
	caseStore       persona.CaseDecisionStore
	caseWriter      persona.TurnWriter
	projectionStore TurnProjectionStore
	now             func() time.Time
}

// SpawnerOption configures a Spawner.
type SpawnerOption func(*Spawner)

// WithSpawnerLogger sets the spawner's logger.
func WithSpawnerLogger(logger *slog.Logger) SpawnerOption {
	return func(s *Spawner) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// WithCaseInterpretation supplies the package-derived applicability and the
// artifact/ref writers used by both the real and deterministic no-op paths.
func WithCaseInterpretation(
	scope epistemic.Scope,
	store persona.CaseDecisionStore,
	writer persona.TurnWriter,
) SpawnerOption {
	return func(s *Spawner) {
		s.caseConfigured = true
		s.caseScope = scope
		s.caseStore = store
		s.caseWriter = writer
	}
}

// WithTurnProjectionStore freezes the narrator stage's resolved world
// projection in ObjectStore before spawning narration.
func WithTurnProjectionStore(store TurnProjectionStore) SpawnerOption {
	return func(s *Spawner) {
		s.projectionStore = store
	}
}

// NewSpawner builds the stage that runs one persona.
func NewSpawner(
	spec persona.Spec,
	recorder PhaseRecorder,
	guard ResumeGuard,
	projector ContextProjector,
	prompter Prompter,
	tasks TaskPublisher,
	opts ...SpawnerOption,
) (*Spawner, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	phase, ok := spawnPhases[spec.Role]
	if !ok {
		return nil, fmt.Errorf("persona %q has no turn phase; a persona the turn loop cannot place has no stage",
			spec.Role)
	}
	switch {
	case recorder == nil:
		return nil, fmt.Errorf("the %s stage requires a phase recorder", spec.Role)
	case guard == nil:
		return nil, fmt.Errorf(
			"the %s stage requires a resume guard; without one every redelivered trigger buys a second billed "+
				"model call for a judgment the engine already has", spec.Role)
	case projector == nil:
		return nil, fmt.Errorf("the %s stage requires an epistemic context projector", spec.Role)
	case prompter == nil:
		return nil, fmt.Errorf("the %s stage requires a prompt builder", spec.Role)
	case tasks == nil:
		return nil, fmt.Errorf("the %s stage requires a task publisher", spec.Role)
	}

	spawner := &Spawner{
		spec: spec, phase: phase, recorder: recorder, guard: guard,
		projector: projector, prompter: prompter, tasks: tasks, logger: slog.Default(), now: time.Now,
	}
	for _, opt := range opts {
		opt(spawner)
	}
	if spec.Role == persona.RoleCasekeeper {
		if !spawner.caseConfigured || spawner.caseStore == nil || spawner.caseWriter == nil {
			return nil, fmt.Errorf("the casekeeper stage requires package applicability, content store, and graph writer")
		}
	}
	return spawner, nil
}

// Phase implements Stage.
func (s *Spawner) Phase() vocabulary.TurnPhase { return s.phase }

// Run enters the stage, decides whether the persona still has work, and spawns
// it.
//
// # The recorder and the guard answer different questions, in that order
//
// The recorder answers "is this transition legal, and is this stage still the
// turn's business?" The guard answers "did the interrupted attempt finish?" Both
// are needed and the order between them is not a preference:
//
//   - The recorder goes FIRST, so that by the time the guard is consulted the
//     turn is IN this stage's own phase. That is what makes the guard's answer
//     safe to act on. Ask the guard first and it can be answered about a turn
//     still sitting in `accepted`, where "skip" would mean skipping a stage that
//     never ran — and a caller that then tried to advance past this stage would
//     be refused by the recorder as an illegal stage skip, which is the collision
//     this ordering removes by construction.
//   - A SKIP therefore never means "advance past this stage". It means "the
//     artifact this stage produces is already on the turn, so do not pay for it
//     again". The turn is left in this stage's phase, which is exactly where the
//     artifact says it belongs, and the sequencing rule that matches that
//     artifact is what carries the turn onward — the same rule that would have
//     carried it onward had the persona just run.
//
// So the two never disagree: the guard is only ever asked about the phase it
// governs, and it never asks the recorder for a transition the FSM forbids.
func (s *Spawner) Run(ctx context.Context, trigger Trigger) error {
	run, err := enter(ctx, s.recorder, trigger, s.phase)
	if err != nil {
		return err
	}
	if !run {
		s.logger.Debug("stage trigger declined; the turn has moved past it",
			"phase", s.phase, "turn", trigger.TurnEntityID)
		return nil
	}

	resumption, err := s.guard.Check(ctx, s.spec, trigger.TurnID, trigger.TurnEntityID)
	if err != nil {
		return fmt.Errorf("check whether the %s stage already finished for turn %s: %w",
			s.spec.Role, trigger.TurnEntityID, err)
	}
	if resumption.Decision == persona.DecisionSkip {
		s.logger.Info("persona stage already produced its artifact; not re-running it",
			"role", s.spec.Role, "turn", trigger.TurnEntityID, "artifact", resumption.Ref.String())
		return nil
	}

	var audience epistemic.AuthenticatedAudience
	if s.spec.Role == persona.RoleCasekeeper {
		var applicable bool
		audience, applicable, err = s.caseScope.CasekeeperAudience(trigger.TurnID, trigger.TurnEntityID)
		if err != nil {
			return fmt.Errorf("derive casekeeper applicability for turn %s: %w", trigger.TurnEntityID, err)
		}
		if !applicable {
			return s.commitNotApplicable(ctx, trigger)
		}
	} else {
		audience, err = audienceFor(s.spec.Role, trigger)
		if err != nil {
			return err
		}
	}
	projection, err := s.projector.Project(ctx, audience)
	if err != nil {
		return fmt.Errorf("project %s context for turn %s: %w", s.spec.Role, trigger.TurnEntityID, err)
	}
	var liveAttempt int
	if s.spec.Role == persona.RoleNarrator && s.projectionStore != nil {
		liveAttempt, err = resumeAttemptFromProjection(projection)
		if err != nil {
			return fmt.Errorf("read narrator resume attempt for turn %s: %w", trigger.TurnEntityID, err)
		}
		candidateBytes, marshalErr := epistemic.MarshalTurnProjection(trigger.TurnID, projection)
		if marshalErr != nil {
			return fmt.Errorf("encode narrator projection for turn %s: %w", trigger.TurnEntityID, marshalErr)
		}
		winningBytes, claimErr := s.projectionStore.ClaimTurnProjectionBytes(ctx, trigger.TurnID, candidateBytes)
		if claimErr != nil {
			return fmt.Errorf("claim narrator projection for turn %s: %w", trigger.TurnEntityID, claimErr)
		}
		projection, err = epistemic.UnmarshalTurnProjection(trigger.TurnID, winningBytes)
		if err != nil {
			return fmt.Errorf("decode winning narrator projection for turn %s: %w", trigger.TurnEntityID, err)
		}
	}
	request, err := s.request(ctx, projection)
	if err != nil {
		return err
	}
	if s.spec.Role == persona.RoleNarrator && s.projectionStore != nil && liveAttempt > request.ResumeAttempt {
		request.ResumeAttempt = liveAttempt
	}
	task, err := s.spec.Task(request)
	if err != nil {
		return err
	}
	return s.publish(ctx, task)
}

func resumeAttemptFromProjection(view *epistemic.Projection) (int, error) {
	if view == nil {
		return 0, nil
	}
	triples := make([]message.Triple, 0, len(view.Turn.Facts))
	for _, fact := range view.Turn.Facts {
		triples = append(triples, message.Triple{
			Subject:   view.Turn.ID,
			Predicate: fact.Predicate.String(),
			Object:    fact.Object,
		})
	}
	return payload.ResumeAttemptsFromTriples(triples)
}

// request renders the prompt this persona is spawned with.
func (s *Spawner) request(ctx context.Context, projection *epistemic.Projection) (persona.TaskRequest, error) {
	switch s.spec.Role {
	case persona.RoleCasekeeper:
		return s.prompter.Interpret(ctx, projection)
	case persona.RoleAdjudicator:
		return s.prompter.Adjudicate(ctx, projection)
	case persona.RoleNarrator:
		return s.prompter.Narrate(ctx, projection)
	default:
		return persona.TaskRequest{}, fmt.Errorf("persona %q has no prompt", s.spec.Role)
	}
}

func (s *Spawner) commitNotApplicable(ctx context.Context, trigger Trigger) error {
	actionID, err := payload.ActionIDForTurn(trigger.TurnID)
	if err != nil {
		return fmt.Errorf("derive action identity for non-mystery turn %s: %w", trigger.TurnID, err)
	}
	record := &payload.CaseDecisionRecord{
		TurnID: trigger.TurnID, ActionID: actionID,
		Status: payload.CaseDecisionStatusNotApplicable,
	}
	ref, err := s.caseStore.PutCaseDecisionRecord(ctx, trigger.TurnEntityID, record)
	if err != nil {
		return fmt.Errorf("store non-mystery interpretation for turn %s: %w", trigger.TurnEntityID, err)
	}
	triples, err := record.Triples(
		trigger.TurnEntityID, ref.String(), "stage-casekeeper-not-applicable", s.now().UTC(),
	)
	if err != nil {
		return fmt.Errorf("project non-mystery interpretation for turn %s: %w", trigger.TurnEntityID, err)
	}
	if _, err := s.caseWriter.Reconcile(ctx, projectioncontract.TurnCaseDecision, trigger.TurnEntityID, triples); err != nil {
		return fmt.Errorf("record non-mystery interpretation for turn %s: %w", trigger.TurnEntityID, err)
	}
	return nil
}

func audienceFor(role persona.Role, trigger Trigger) (epistemic.AuthenticatedAudience, error) {
	switch role {
	case persona.RoleAdjudicator:
		return epistemic.PublicAdjudicatorAudience(trigger.TurnID, trigger.TurnEntityID), nil
	case persona.RoleNarrator:
		return epistemic.NarratorAudience(trigger.TurnID, trigger.TurnEntityID), nil
	default:
		return epistemic.AuthenticatedAudience{}, fmt.Errorf("persona %q has no epistemic audience", role)
	}
}

// publish hands the task to the agentic loop.
//
// The task rides inside a BaseMessage envelope because that is what the loop's
// intake decodes; publishing the bare TaskMessage would land bytes the consumer
// reads as an unknown payload and drops.
func (s *Spawner) publish(ctx context.Context, task payload.TaskMessage) error {
	envelope := message.NewBaseMessage(task.Schema(), &task, TaskSource)
	data, err := json.Marshal(envelope)
	if err != nil {
		return fmt.Errorf("encode the %s task: %w", s.spec.Role, err)
	}
	subject := TaskSubjectFor(s.spec.Role)
	if err := s.tasks.PublishToStreamWithMsgID(ctx, subject, data, task.TaskID); err != nil {
		return fmt.Errorf("publish the %s task to %s: %w", s.spec.Role, subject, err)
	}
	return nil
}
