package boot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	ssconfig "github.com/c360studio/semengine/config"
	semessage "github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/pkg/lifecycle"
	"github.com/c360studio/semengine/service"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/accusation"
	"github.com/c360studio/semmachina/internal/campaign"
	"github.com/c360studio/semmachina/internal/caseflow"
	"github.com/c360studio/semmachina/internal/chronicler"
	"github.com/c360studio/semmachina/internal/companion"
	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/dice"
	"github.com/c360studio/semmachina/internal/effect"
	"github.com/c360studio/semmachina/internal/egress"
	"github.com/c360studio/semmachina/internal/epistemic"
	"github.com/c360studio/semmachina/internal/gateway"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/knowledge"
	"github.com/c360studio/semmachina/internal/ledger"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/playersocket"
	"github.com/c360studio/semmachina/internal/resume"
	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/scene"
	"github.com/c360studio/semmachina/internal/stage"
	"github.com/c360studio/semmachina/internal/turn"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

// The boot sequence's step ids, declared as constants so a prerequisite is a
// compile-time name rather than a string somebody spells twice.
const (
	// StepConnect opens the NATS connection.
	StepConnect StepID = "connect"
	// StepStreams declaratively provisions every ordinary stream this composition
	// owns before a component can bind or publish.
	StepStreams StepID = "streams"
	// StepEntityStream creates the fact lane graph-ingest consumes and the world
	// importer publishes onto.
	StepEntityStream StepID = "entity-stream"
	// StepGraph starts graph-ingest (the sole ENTITY_STATES writer) and
	// graph-index (the reverse-edge projection).
	StepGraph StepID = "graph"
	// StepAgentStream creates the stream the agentic loop's ports bind.
	StepAgentStream StepID = "agent-stream"
	// StepPersonas seeds the world's voice into the PERSONAS bucket.
	StepPersonas StepID = "personas"
	// StepAgentic registers the terminal tools and starts the agentic loop.
	StepAgentic StepID = "agentic"
	// StepWorld claims the campaign and instantiates the world.
	StepWorld StepID = "world"
	// StepLifecycle registers and attaches case lifecycle after world import.
	StepLifecycle StepID = "lifecycle"
	// StepStageStream creates the stage-trigger stream.
	StepStageStream StepID = "stage-stream"
	// StepKnowledge binds the deterministic grant consumer before rules can publish to it.
	StepKnowledge StepID = "knowledge"
	// StepAccusation binds the deterministic verifier consumer before rules can publish to it.
	StepAccusation StepID = "accusation"
	// StepCaseProgress binds deterministic lifecycle receipt handling before rules publish to it.
	StepCaseProgress StepID = "case-progress"
	// StepRules starts the rule processor that IS the turn's state machine.
	StepRules StepID = "rules"
	// StepResume runs the boot-time stranded-turn pass.
	StepResume StepID = "resume"
	// StepLoopFailures binds the durable loop-failure watcher and drains failures
	// that accumulated before this boot.
	StepLoopFailures StepID = "loop-failures"
	// StepStages binds the executable stage runners.
	StepStages StepID = "stages"
	// StepStallWatcher binds the live stalled-turn deadline consumer after boot
	// recovery and stage runners are active.
	StepStallWatcher StepID = "stall-watcher"
	// StepEgress binds the resolved-turn notifier.
	StepEgress StepID = "egress"
	// StepLedger creates the archive, reconciles it, and binds its consumer.
	StepLedger StepID = "ledger"
	// StepChronicler reconciles missing Markdown exports and binds the CAMPAIGN_LEDGER salience consumer.
	StepChronicler StepID = "chronicler"
	// StepActionStream creates the player-action stream.
	StepActionStream StepID = "action-stream"
	// StepIntake binds the player-action consumer.
	StepIntake StepID = "intake"
	// StepIngress opens the player socket.
	StepIngress StepID = "ingress"
)

// streamReader is the narrow read surface the boot checks need.
type streamReader interface {
	GetStream(ctx context.Context, name string) (jetstream.Stream, error)
}

// clientShutdown is the shared-client teardown surface Stop owns. Keeping it
// narrow makes shutdown ordering testable without constructing a live broker.
type clientShutdown interface {
	StopAllConsumers()
	Close(context.Context) error
}

// Engine is one world instance: every component, in one process, started in an
// order whose violations are refusals rather than lost turns.
type Engine struct {
	cfg Config

	client         *natsclient.Client
	durable        *graphio.DurableConsumer
	shutdownClient clientShutdown
	graph          *graphio.Store
	contentBackend *content.ManagedBackend
	content        *content.Store
	recorder       *turn.Recorder
	gate           *campaign.Gate
	importer       *world.Importer
	results        *egress.Results
	lifecycle      *lifecycle.Manager

	pkg       *world.Package
	plan      *world.Plan
	personas  []persona.Record
	mechanics []selectedMechanicsDefinition
	sceneID   string
	playerID  string

	instantiation campaign.Instantiation

	verdictContract    persona.VerdictContract
	personaStore       *persona.Store
	personaRunner      *persona.Runner
	tools              *persona.ToolRegistry
	companionExhaust   *companion.Executor
	chroniclerExporter *chronicler.Exporter
	gatewaySv          *gateway.Gateway
	listener           net.Listener

	// ComponentManager barriers are stopped in reverse activation order. The
	// Sequence remains the composition root and owns ordering between managers.
	managers           []namedManager
	configManagers     []*ssconfig.Manager
	graphManager       *service.ComponentManager
	agenticManager     *service.ComponentManager
	ruleBarrier        *ruleComponentBarrier
	ruleStatusBaseline uint64

	seq    *Sequence
	served chan error
}

type namedManager struct {
	name    string
	manager componentManagerLifecycle
}

type componentManagerLifecycle interface {
	Start(context.Context) error
	Stop(context.Context) error
}

// New builds an engine from a validated configuration. It touches nothing.
func New(cfg Config) (*Engine, error) {
	cfg = cfg.withDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := vocabulary.RegisterPredicates(); err != nil {
		return nil, fmt.Errorf("register core vocabulary pack: %w", err)
	}
	if err := checkPayloadRegistry(cfg.Registry); err != nil {
		return nil, err
	}
	engine := &Engine{cfg: cfg, served: make(chan error, 1)}
	if err := engine.loadWorld(); err != nil {
		return nil, err
	}
	seq, err := NewSequence(cfg.Logger, engine.steps()...)
	if err != nil {
		return nil, err
	}
	engine.seq = seq
	return engine, nil
}

// SceneID returns the scene this instance plays in.
func (e *Engine) SceneID() string { return e.sceneID }

// PlayerID returns the instance player's entity id.
func (e *Engine) PlayerID() string { return e.playerID }

// CampaignID returns the campaign entity this instance serves.
func (e *Engine) CampaignID() string {
	if e.gate != nil {
		return e.gate.CampaignID()
	}
	id, _ := e.campaignIdentity().EntityID()
	return id
}

// GetFailureDetail resolves one diagnostic artifact through the
// ComponentManager-owned content provider. It lets read surfaces borrow the
// engine's authoritative store without creating or closing a second backend.
func (e *Engine) GetFailureDetail(ctx context.Context, ref content.Ref) (*content.FailureDetail, error) {
	if e.content == nil {
		return nil, errors.New("content provider is not prepared")
	}
	return e.content.GetFailureDetail(ctx, ref)
}

// BorrowContentStore returns the live read/write facade over the
// ComponentManager-owned objectstore provider. The facade borrows the current
// provider generation on every operation; callers must not invent a second
// physical-bucket backend to resolve logical obj://objectstore references.
func (e *Engine) BorrowContentStore() (*content.Store, error) {
	if e.content == nil {
		return nil, errors.New("content provider is not prepared")
	}
	return e.content, nil
}

// Addr returns the address the player socket is listening on, or "" before the
// ingress step has run.
func (e *Engine) Addr() string {
	if e.listener == nil {
		return ""
	}
	return e.listener.Addr().String()
}

// Steps returns the boot sequence, for a caller that wants to inspect or
// document it without running it.
func (e *Engine) Steps() []Step { return e.seq.Steps() }

// Start runs the boot sequence.
//
// # The order, and what each position is protecting
//
// It is stated once, here, because the order IS the correctness argument and a
// reader should not have to reassemble it from the individual step declarations:
//
//  1. connect, provision every stream, then graph-ingest and graph-index — nothing else can read or
//     write authoritative state until the sole writer is running.
//  2. the AGENT stream, before anything can start the agentic loop.
//  3. the world provenance gate: claim with the sealed experience, import (or
//     skip, or refuse), read the world back, and mark it. A mismatch or
//     pre-provenance campaign stops here, before persona prompts or rules start.
//  4. the world's persona fragments, then the agentic loop. The loop reads the
//     persona bucket at Start and binds a consumer per declared input port; it
//     must be RUNNING before any persona stage can be triggered, or every stage
//     publishes a task nothing consumes and nak-loops.
//  5. attach the case lifecycle after the imported case is queryable. This
//     registers the shared manager before any lifecycle-transition rule loads,
//     while attach-on-existing preserves an earlier boot's phase.
//  6. the stage-trigger stream, BEFORE the rule processor — a rule that fires
//     while the stream does not exist publishes into nothing, and a stage that
//     was never triggered looks exactly like a stage that ran and did nothing.
//  7. the rule processor, gated on the proven world as well as its stage
//     dependencies.
//  8. the stranded-turn pass. This is the position that ends live turns when it
//     is wrong: the pass reads which turns the substrate still holds work for
//     and acts on what is MISSING from that set, and the processor's bootstrap
//     replay publishes into that very set. Run before the processor, the pass
//     reads an empty set for a turn about to receive a trigger and FAILS it —
//     terminally, after which the replayed trigger is declined.
//  9. the stage runners and the egress notifier. The notifier's durable is
//     DeliverPolicy "new", so a turn that resolves before it binds stays
//     retrievable and is not pushed; binding it here rather than after intake is
//     what keeps that window empty.
//  10. the ledger, then intake, then ingress. Ingress opens last because it is
//     the only step that lets a stranger add work.
//
// Every one of those is a Needs declaration on the step, so a reordering is
// refused rather than merely wrong.
func (e *Engine) Start(ctx context.Context) error {
	if err := e.seq.Run(ctx); err != nil {
		// A boot that got half-way leaves components running and a connection
		// open; unwinding is the difference between a failed start and a process
		// holding consumers nobody is reading. Stop is idempotent, so a caller
		// with its own deferred Stop is not penalised for this.
		e.Stop()
		return err
	}
	return nil
}

// StartThrough runs the boot sequence up to and including one step, resuming
// from wherever a previous call stopped.
//
// It is how a test stands in the state the ordering exists to prevent — the rule
// processor not started, everything before it running — so the refusal that
// protects live turns is proven against the real condition rather than a fake of
// it. Nothing in cmd calls it. A half-run sequence still needs Stop.
func (e *Engine) StartThrough(ctx context.Context, last StepID) error {
	if err := e.seq.RunThrough(ctx, last); err != nil {
		if e.personaRunner != nil {
			e.personaRunner.Stop()
			e.personaRunner = nil
		}
		e.stopComponents()
		return err
	}
	return nil
}

// Run starts the engine and blocks until ctx is done or the socket stops.
func (e *Engine) Run(ctx context.Context) error {
	if err := e.Start(ctx); err != nil {
		return err
	}
	defer e.Stop()

	select {
	case <-ctx.Done():
		return nil
	case err := <-e.served:
		return err
	}
}

// Stop shuts the engine down, in reverse start order, and is safe to call twice.
//
// The order is the mirror of Start's and matters for the same reason: the socket
// stops taking work first, then ComponentManager barriers release the consumers
// they own in reverse activation order. Only then may the shared client's global
// consumer stop catch bindings the engine owns directly; running it earlier
// invalidates subscriptions while component teardown is still using them. The
// transport remains open until both ownership layers have stopped.
func (e *Engine) Stop() {
	if e.listener != nil {
		_ = e.listener.Close()
		e.listener = nil
	}
	if e.personaRunner != nil {
		e.personaRunner.Stop()
		e.personaRunner = nil
	}
	e.stopComponents()
	if e.shutdownClient != nil {
		// The consumers this engine bound itself — intake, the stages, the
		// loop-failure watcher, the egress notifier, the ledger — which no
		// component's Stop knows about. Component-owned consumers have already
		// been released above, while their subscriptions were still valid.
		e.shutdownClient.StopAllConsumers()
		ctx, cancel := context.WithTimeout(context.Background(), e.cfg.StopTimeout)
		defer cancel()
		_ = e.shutdownClient.Close(ctx)
		e.shutdownClient = nil
		e.durable = nil
		e.client = nil
	}
}

type engineClientShutdown struct {
	client  *natsclient.Client
	durable *graphio.DurableConsumer
}

func (s engineClientShutdown) StopAllConsumers() {
	if s.durable != nil {
		s.durable.StopAllConsumers()
	}
}

func (s engineClientShutdown) Close(ctx context.Context) error {
	if s.client != nil {
		return s.client.Close(ctx)
	}
	return nil
}

func (e *Engine) stopComponents() {
	for idx := len(e.managers) - 1; idx >= 0; idx-- {
		entry := e.managers[idx]
		ctx, cancel := context.WithTimeout(context.Background(), e.cfg.StopTimeout)
		err := entry.manager.Stop(ctx)
		cancel()
		if err != nil {
			e.log().Warn("a component barrier did not stop cleanly", "barrier", entry.name, "error", err)
		}
	}
	e.managers = nil
	for idx := len(e.configManagers) - 1; idx >= 0; idx-- {
		ctx, cancel := context.WithTimeout(context.Background(), e.cfg.StopTimeout)
		_ = e.configManagers[idx].Stop(ctx)
		cancel()
	}
	e.configManagers = nil
}

// steps declares the boot sequence: what runs, in what order, and what each step
// requires to have happened first.
func (e *Engine) steps() []Step {
	return []Step{
		{ID: StepConnect, Run: e.connect},
		{ID: StepStreams, Needs: []StepID{StepConnect}, Run: e.ensureStreams},
		{ID: StepEntityStream, Needs: []StepID{StepStreams}, Run: e.ensureEntityStream},
		{
			ID: StepGraph,
			// The fact lane first: graph-ingest binds its input consumer with
			// AutoCreate false, so a missing ENTITY stream is a sole-writer that
			// does not start.
			Needs: []StepID{StepConnect, StepEntityStream},
			Run:   e.startGraph,
		},
		{ID: StepAgentStream, Needs: []StepID{StepStreams}, Run: e.ensureAgentStream},
		{
			ID: StepWorld,
			// graph-ingest must be running to serve the claim and the import, and
			// graph-index to answer the membership readback the world step gates on.
			Needs: []StepID{StepGraph},
			Run:   e.instantiate,
		},
		{ID: StepPersonas, Needs: []StepID{StepConnect, StepWorld}, Run: e.seedPersonas},
		{
			ID: StepAgentic,
			// The stream first, because the loop binds a consumer per declared
			// input port and JetStream refuses a consumer whose filter its stream
			// does not capture — so a missing stream is a component that does not
			// start. The personas first, because the loop seeds its prompt
			// registry from the bucket at Start.
			Needs: []StepID{StepAgentStream, StepPersonas},
			Check: e.checkPersonaModels,
			Run:   e.startAgenticLoop,
		},
		{
			ID:    StepLifecycle,
			Needs: []StepID{StepWorld, StepGraph},
			Run:   e.attachCaseLifecycle,
		},
		{ID: StepStageStream, Needs: []StepID{StepStreams}, Run: e.ensureStageStream},
		{ID: StepKnowledge, Needs: []StepID{StepStageStream, StepGraph, StepWorld}, Run: e.startKnowledge},
		{
			ID:    StepAccusation,
			Needs: []StepID{StepStageStream, StepGraph, StepWorld, StepLifecycle},
			Run:   e.startAccusation,
		},
		{
			ID:    StepCaseProgress,
			Needs: []StepID{StepStageStream, StepGraph, StepWorld, StepLifecycle},
			Run:   e.startCaseProgress,
		},
		{
			ID: StepRules,
			// The stage stream must exist before a rule can fire: the pack's
			// actions publish stage triggers, and a JetStream publish into a
			// subject no stream captures reaches no durable consumer while
			// reporting success. The world must be instantiated because the pack
			// matches turn entities against a world the stages will read.
			Needs: []StepID{StepStageStream, StepGraph, StepWorld, StepLifecycle, StepKnowledge, StepAccusation,
				StepCaseProgress},
			Run: e.startRules,
		},
		{
			ID: StepResume,
			// The pass measures both queues that can deliver work for a turn, so
			// both streams must exist and the agentic loop's consumer must be
			// bound — an absent consumer on agent.task.* makes the pass refuse
			// rather than read "nothing in flight" and re-trigger every turn whose
			// persona is mid-flight. And the rule processor must have STARTED:
			// its bootstrap replay publishes into the set the pass reads.
			Needs: []StepID{StepRules, StepStageStream, StepAgentStream, StepAgentic, StepWorld, StepKnowledge,
				StepAccusation, StepCaseProgress},
			Check: e.checkResumePreconditions,
			Run:   e.reconcileStrandedTurns,
		},
		{
			ID: StepLoopFailures,
			// A queued failure is terminal evidence from work that already ran.
			// Drain it before an old stage trigger can spawn that work again.
			Needs: []StepID{StepResume, StepAgentStream, StepWorld},
			Run:   e.startLoopFailures,
		},
		{
			ID: StepStages,
			// After the pass, so no stage consumer drains a trigger the pass is
			// still measuring. This is the step after which a persona can run, so
			// it is where both gates that protect a persona live: the marker is
			// re-read, and the two lanes the agentic loop waits on are proven to
			// have somebody consuming them.
			Needs: []StepID{StepLoopFailures, StepAgentic, StepWorld},
			Check: e.checkStagePreconditions,
			Run:   e.startStages,
		},
		{
			ID:    StepStallWatcher,
			Needs: []StepID{StepStages, StepResume},
			Run:   e.startStallWatcher,
		},
		{
			ID: StepEgress,
			// Before intake, because the notifier's durable is DeliverPolicy
			// "new": a turn that resolved before it bound is retrievable and is
			// not pushed, and the way to keep that window empty is to bind before
			// anything can start a turn.
			Needs: []StepID{StepStageStream, StepResume},
			Run:   e.startEgress,
		},
		{ID: StepLedger, Needs: []StepID{StepWorld, StepResume}, Run: e.startLedger},
		{
			ID:    StepChronicler,
			Needs: []StepID{StepLedger, StepAgentic, StepWorld},
			Run:   e.startChronicler,
		},
		{ID: StepActionStream, Needs: []StepID{StepStreams}, Run: e.ensureActionStream},
		{
			ID: StepIntake,
			// The last step before a stranger can add work, and the one the
			// marker gate exists for: a partial-world boot that consumed an action
			// would create a turn against a world it is about to re-import.
			Needs: []StepID{
				StepActionStream, StepStages, StepStallWatcher, StepEgress, StepLedger, StepChronicler, StepWorld,
			},
			Check: e.checkImportMarked,
			Run:   e.startIntake,
		},
		{ID: StepIngress, Needs: []StepID{StepIntake}, Run: e.startIngress},
	}
}

func (e *Engine) log() *slog.Logger { return e.cfg.Logger }

// sleep waits, or returns the context's error.
func (e *Engine) sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// seedSource is the campaign gate's seed generator: the configured one when this
// deployment pinned a seed, and crypto/rand otherwise.
//
// A pinned seed is honoured only where the gate honours ANY minted seed — on the
// create that wins. The gate discards a minted seed the moment it learns the
// campaign already exists, so a boot that pins a seed into a living campaign
// changes nothing, which is the behaviour a replay guarantee requires.
func (e *Engine) seedSource() []campaign.GateOption {
	if e.cfg.CampaignSeed.IsZero() {
		return nil
	}
	pinned := e.cfg.CampaignSeed
	return []campaign.GateOption{campaign.WithSeedSource(func() (campaign.Seed, error) { return pinned, nil })}
}

func (e *Engine) campaignIdentity() campaign.Identity {
	return campaign.Identity{Org: e.cfg.Org, Platform: e.cfg.Platform, WorldNS: e.cfg.WorldNS, Template: e.plan.TemplateID}
}

func (e *Engine) turnIdentity() turn.Identity {
	return turn.Identity{Org: e.cfg.Org, Platform: e.cfg.Platform, WorldNS: e.cfg.WorldNS, Template: e.plan.TemplateID}
}

// connect opens the broker connection and the stores every later step is built
// on.
func (e *Engine) connect(ctx context.Context) error {
	client, err := natsclient.NewClient(e.cfg.NATSURL, natsclient.WithLogger(e.log()))
	if err != nil {
		return fmt.Errorf("build the NATS client: %w", err)
	}
	if err := client.Connect(ctx); err != nil {
		return fmt.Errorf("connect to %s: %w", e.cfg.NATSURL, err)
	}
	durable := graphio.NewDurableConsumer(client)
	e.client = client
	e.durable = durable
	e.shutdownClient = engineClientShutdown{client: client, durable: durable}

	personaStore, err := persona.NewStore(client, e.cfg.WorldNS)
	if err != nil {
		return fmt.Errorf("build the world-scoped persona store: %w", err)
	}
	e.personaStore = personaStore

	store, err := graphio.NewStore(client)
	if err != nil {
		return err
	}
	e.graph = store

	if err := e.prepareComponentBarriers(ctx); err != nil {
		return err
	}

	recorder, err := turn.NewRecorder(store, e.content, e.turnIdentity())
	if err != nil {
		return err
	}
	e.recorder = recorder

	gate, err := campaign.NewGate(store, e.campaignIdentity(), e.seedSource()...)
	if err != nil {
		return err
	}
	e.gate = gate

	importer, err := world.NewImporter(client)
	if err != nil {
		return err
	}
	e.importer = importer
	return nil
}

// startGraph runs graph-ingest and graph-index in-process.
//
// graph-ingest is the SOLE ENTITY_STATES writer, and running it here rather than
// writing the bucket directly is what makes the canonical mutation contract and
// indexing-profile stamp apply to this engine's writes. graph-index is the reverse-edge projection the
// context assembler's "who is in this scene" question is answered from.
func (e *Engine) startGraph(ctx context.Context) error {
	return e.startManager(ctx, "graph", e.graphManager)
}

// attachCaseLifecycle registers the workflow and adds its initial phase to an
// imported case. Manager.Create is attach-on-existing and returns AlreadyExists
// on restart, so an existing phase is preserved rather than reset.
func (e *Engine) attachCaseLifecycle(ctx context.Context) error {
	if e.lifecycle == nil {
		return errors.New("attach case lifecycle: lifecycle manager was not prepared")
	}
	if e.pkg.Mystery == nil {
		return nil
	}
	var caseID string
	for _, entity := range e.plan.Entities {
		if entity.Kind == vocabulary.EntityKindCase && entity.Template.LocalID == e.pkg.Mystery.ID {
			caseID = entity.ID
			break
		}
	}
	if caseID == "" {
		return fmt.Errorf("attach case lifecycle: resolved plan has no case %q", e.pkg.Mystery.ID)
	}
	initial := &caseflow.CaseState{ID: caseID, CurrentPhase: vocabulary.CasePhaseColdOpen}
	if err := e.lifecycle.Create(ctx, initial); err != nil && !errors.Is(err, lifecycle.ErrAlreadyExists) {
		return fmt.Errorf("attach case lifecycle to %s: %w", caseID, err)
	}
	return nil
}

// ensureAgentStream creates the stream the agentic loop's ports bind.
//
// This engine creates it because this engine runs the loop. Upstream's own
// milestone subscriber declines to create it — "they create the AGENT stream" —
// and that is the right posture for a subscriber; here there is no other "they".
// The configuration is stage.AgentStreamConfig, which states all three eviction
// limits rather than inheriting unlimited, and captures every subject the loop
// binds a consumer on (including tool.result.>, which upstream's subject
// derivation does not produce and without which the loop does not start).
func (e *Engine) ensureAgentStream(ctx context.Context) error {
	stream, err := e.client.EnsureStream(ctx, stage.AgentStreamConfig())
	if err != nil {
		return fmt.Errorf("ensure the %s stream: %w", stage.TaskStream, err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return fmt.Errorf("read the %s stream after declarative reconciliation: %w", stage.TaskStream, err)
	}
	if info.Config.MaxAge != stage.AgentStreamMaxAge || info.Config.Duplicates != info.Config.MaxAge {
		return fmt.Errorf(
			"the %s stream retained tasks for %s but duplicate evidence for %s; both must equal %s",
			stage.TaskStream, info.Config.MaxAge, info.Config.Duplicates, stage.AgentStreamMaxAge)
	}
	return checkStreamCaptures(ctx, e.client, stage.TaskStream, agentStreamSubjects...)
}

// ensureEntityStream creates the fact lane graph-ingest consumes and the
// importer publishes onto.
func (e *Engine) ensureEntityStream(ctx context.Context) error {
	if _, err := e.client.EnsureStream(ctx, world.EntityStreamConfig()); err != nil {
		return fmt.Errorf("ensure the %s stream: %w", world.EntityStream, err)
	}
	return checkStreamCaptures(ctx, e.client, world.EntityStream, world.DefaultImportSubject)
}

// ensureStageStream creates the stage-trigger stream and proves it captures the
// subjects the pack publishes on.
func (e *Engine) ensureStageStream(ctx context.Context) error {
	if _, err := e.client.EnsureStream(ctx, stage.StreamConfig()); err != nil {
		return fmt.Errorf("ensure the %s stream: %w", rulepack.StageStream, err)
	}
	return checkStreamCaptures(ctx, e.client, rulepack.StageStream, stageStreamSubjects...)
}

// ensureActionStream creates the player-action stream with the limits this
// engine requires, before anything binds a consumer on it.
func (e *Engine) ensureActionStream(ctx context.Context) error {
	return turn.EnsureActionStream(ctx, e.client)
}

// startAgenticLoop starts the agentic component manager (objectstore backing
// narration prose) and then builds and starts SemMachina's bounded persona
// runner.
//
// Starting e.agenticManager first ensures the prose artifact store is active
// before the runner binds its durable `agent.task.*` consumer on AGENT.
// Terminal tools were already registered into e.tools during component
// construction (e.registerAgenticTools), and boot propagates any registration
// error before starting the runner; persona.Runner resolves model endpoints
// from e.cfg.Models and dispatches terminal tools directly against e.tools
// with engine-injected turn identity.
func (e *Engine) startAgenticLoop(ctx context.Context) error {
	if err := e.startManager(ctx, "agentic", e.agenticManager); err != nil {
		return err
	}
	dispatchStore, err := persona.NewKVDispatchStore(e.client, e.cfg.WorldNS, e.contentBackend)
	if err != nil {
		return fmt.Errorf("build persona dispatch store: %w", err)
	}
	runner, err := persona.NewRunner(persona.RunnerConfig{
		Client:        e.client,
		Models:        e.cfg.Models,
		Decoder:       semessage.NewDecoder(e.cfg.Registry),
		Tools:         e.tools,
		Store:         e.personaStore,
		Dispatch:      dispatchStore,
		MaxIterations: maxPersonaIterations(),
		Logger:        e.log(),
	})
	if err != nil {
		return fmt.Errorf("build persona runner: %w", err)
	}
	if err := runner.Start(ctx); err != nil {
		return fmt.Errorf("start persona runner: %w", err)
	}
	e.personaRunner = runner
	return nil
}

// maxPersonaIterations is the widest budget any persona declares.
func maxPersonaIterations() int {
	widest := 1
	for _, spec := range persona.Specs() {
		if spec.MaxIterations > widest {
			widest = spec.MaxIterations
		}
	}
	return widest
}

// startRules loads the fixed engine turn-sequencing pack and the selected world
// mechanics into one real rule processor.
//
// The pack is INLINE rather than a file path: a deployment must not be able to
// boot with half a turn loop because somebody forgot to copy a directory, and a
// missing rules file would present as a game that accepts actions and never
// adjudicates them.
func (e *Engine) startRules(ctx context.Context) error {
	if err := e.captureRuleStatusBaseline(ctx); err != nil {
		return err
	}
	return e.activateManager(ctx, "rule", e.ruleBarrier, nil)
}

func (e *Engine) startKnowledge(ctx context.Context) error {
	scope, err := e.epistemicScope()
	if err != nil {
		return err
	}
	loader, err := knowledge.NewLoader(e.graph, e.content, scope.CaseID())
	if err != nil {
		return err
	}
	authority, err := companion.NewAuthority(e.graph)
	if err != nil {
		return err
	}
	granter, err := knowledge.NewGranter(e.graph, e.content, knowledge.WithCompanionHintResetter(authority))
	if err != nil {
		return err
	}
	consumer, err := knowledge.NewConsumer(e.durable, loader, granter, e.recorder, e.content, authority, authority)
	if err != nil {
		return err
	}
	return consumer.Start(ctx)
}

func (e *Engine) startAccusation(ctx context.Context) error {
	scope, err := e.epistemicScope()
	if err != nil {
		return err
	}
	assembler, err := scene.NewAssembler(e.graph)
	if err != nil {
		return err
	}
	projector, err := epistemic.NewProjector(assembler, e.graph, scope)
	if err != nil {
		return err
	}
	loader, err := accusation.NewLoader(e.graph, e.content, projector, scope.CaseID())
	if err != nil {
		return err
	}
	committer, err := accusation.NewCommitter(e.graph, e.content)
	if err != nil {
		return err
	}
	lifecycleRecorder, err := caseflow.NewRecorder(e.graph)
	if err != nil {
		return err
	}
	consumer, err := accusation.NewConsumer(e.durable, loader, committer, lifecycleRecorder, e.recorder)
	if err != nil {
		return err
	}
	return consumer.Start(ctx)
}

func (e *Engine) startCaseProgress(ctx context.Context) error {
	lifecycleRecorder, err := caseflow.NewRecorder(e.graph)
	if err != nil {
		return err
	}
	progressor, err := caseflow.NewProgressor(e.graph, e.content, lifecycleRecorder)
	if err != nil {
		return err
	}
	consumer, err := caseflow.NewProgressConsumer(e.durable, progressor, e.recorder, e.turnIdentity())
	if err != nil {
		return err
	}
	return consumer.Start(ctx)
}

// checkResumePreconditions is every external fact the stranded-turn pass needs
// that this boot can actually read.
func (e *Engine) checkResumePreconditions(ctx context.Context) error {
	if err := checkStreamCaptures(ctx, e.client, rulepack.StageStream, stageStreamSubjects...); err != nil {
		return err
	}
	if err := checkStreamCaptures(ctx, e.client, stage.TaskStream, agentStreamSubjects...); err != nil {
		return err
	}
	return e.checkRuleProcessorStarted(ctx)
}

// reconcileStrandedTurns runs the boot-time pass that puts parked turns back in
// motion.
//
// A per-turn failure is reported and does not stop the boot: the pass collects
// them precisely so one corrupt turn record does not leave every turn behind it
// waiting. A failure to READ the queues is different and does stop the boot,
// which is why the error is returned rather than logged.
func (e *Engine) reconcileStrandedTurns(ctx context.Context) error {
	stages, err := e.client.GetStream(ctx, rulepack.StageStream)
	if err != nil {
		return fmt.Errorf("read the %s stream: %w", rulepack.StageStream, err)
	}
	agent, err := e.client.GetStream(ctx, persona.TaskStream)
	if err != nil {
		return fmt.Errorf("read the %s stream: %w", persona.TaskStream, err)
	}
	queues, err := resume.NewWorkQueues(stages, agent)
	if err != nil {
		return err
	}
	reconciler, err := resume.NewReconciler(
		e.graph, e.client, e.recorder, e.content, queues, e.gate.CampaignID(),
		resume.WithLogger(e.log()))
	if err != nil {
		return err
	}

	report, err := reconciler.Reconcile(ctx)
	e.log().Info("stranded-turn pass complete",
		"scanned", report.Scanned, "resolved", report.Resolved,
		"queued", report.Queued, "retriggered", report.StageRetriggered,
		"unadvanceable", report.Unadvanceable, "abandoned", report.Abandoned)
	if err != nil {
		// Per-turn failures, already recorded on the turns themselves. Loud, and
		// not fatal: refusing to boot would leave every OTHER parked turn waiting
		// for the same reason this pass exists to end.
		e.log().Error("the stranded-turn pass could not resolve every turn it found", "error", err)
	}
	return nil
}

// startStallWatcher binds the live stalled-turn deadline consumer on TURN_STAGES
// reusing the same Reconciler and WorkQueues semantics as boot recovery.
func (e *Engine) startStallWatcher(ctx context.Context) error {
	stages, err := e.client.GetStream(ctx, rulepack.StageStream)
	if err != nil {
		return fmt.Errorf("read the %s stream for stall watcher: %w", rulepack.StageStream, err)
	}
	agent, err := e.client.GetStream(ctx, persona.TaskStream)
	if err != nil {
		return fmt.Errorf("read the %s stream for stall watcher: %w", persona.TaskStream, err)
	}
	queues, err := resume.NewWorkQueues(stages, agent)
	if err != nil {
		return err
	}
	reconciler, err := resume.NewReconciler(
		e.graph, e.client, e.recorder, e.content, queues, e.gate.CampaignID(),
		resume.WithLogger(e.log()))
	if err != nil {
		return err
	}
	watcher, err := resume.NewStallWatcher(e.durable, reconciler)
	if err != nil {
		return err
	}
	return watcher.Start(ctx)
}

// checkStagePreconditions is everything that must hold before a stage can spawn a
// persona: the world is whole, and the two lanes the agentic loop waits on have
// somebody on the other end.
func (e *Engine) checkStagePreconditions(ctx context.Context) error {
	if err := e.checkImportMarked(ctx); err != nil {
		return err
	}
	return e.checkAgenticBridges(ctx)
}

func (e *Engine) buildProjectionSurfaces() (epistemic.Scope, *companion.Authority, *epistemic.Projector, stage.ContextProjector, error) {
	assembler, err := scene.NewAssembler(e.graph)
	if err != nil {
		return epistemic.Scope{}, nil, nil, nil, err
	}
	scope, err := e.epistemicScope()
	if err != nil {
		return epistemic.Scope{}, nil, nil, nil, err
	}
	denouement, err := accusation.NewDenouementAuthorizer(e.graph, e.content)
	if err != nil {
		return epistemic.Scope{}, nil, nil, nil, err
	}
	authority, err := companion.NewAuthority(e.graph)
	if err != nil {
		return epistemic.Scope{}, nil, nil, nil, err
	}
	narrationEvidence, err := companion.NewNarrationResolver(e.graph, e.content, authority)
	if err != nil {
		return epistemic.Scope{}, nil, nil, nil, err
	}
	projector, err := epistemic.NewProjector(assembler, e.graph, scope,
		epistemic.WithDenouementAuthorizer(denouement),
		epistemic.WithCompanionBondValidator(authority),
		epistemic.WithNarrationEvidenceResolver(narrationEvidence))
	if err != nil {
		return epistemic.Scope{}, nil, nil, nil, err
	}
	var routed stage.ContextProjector = projector
	if scope.CaseID() != "" {
		router, routerErr := accusation.NewNarrationRouter(e.graph, e.content, projector, scope.CaseID())
		if routerErr != nil {
			return epistemic.Scope{}, nil, nil, nil, routerErr
		}
		routed = router
	}
	return scope, authority, projector, routed, nil
}

// startStages binds every executable stage of the turn loop.
func (e *Engine) startStages(ctx context.Context) error {
	scope, authority, projector, stageProjector, err := e.buildProjectionSurfaces()
	if err != nil {
		return err
	}
	guard, err := persona.NewGuard(e.graph)
	if err != nil {
		return err
	}
	builder, err := persona.NewBuilder(e.content)
	if err != nil {
		return err
	}

	adjudicatorSpec, err := persona.AdjudicatorWith(e.verdictContract)
	if err != nil {
		return err
	}
	adjudicator, err := stage.NewSpawner(
		adjudicatorSpec, e.recorder, guard, stageProjector, builder, e.client,
		stage.WithSpawnerLogger(e.log()))
	if err != nil {
		return err
	}
	casekeeper, err := stage.NewSpawner(
		persona.Casekeeper(), e.recorder, guard, stageProjector, builder, e.client,
		stage.WithSpawnerLogger(e.log()),
		stage.WithCaseInterpretation(scope, e.content, e.graph))
	if err != nil {
		return err
	}
	narrator, err := stage.NewSpawner(
		persona.Narrator(), e.recorder, guard, stageProjector, builder, e.client,
		stage.WithSpawnerLogger(e.log()),
		stage.WithTurnProjectionStore(e.content))
	if err != nil {
		return err
	}
	companionStage, err := stage.NewCompanionStage(
		e.recorder, e.graph, e.content, authority, projector, builder, e.client)
	if err != nil {
		return err
	}

	roller, err := dice.NewRoller(vocabulary.Mechanic2d6PbtaV1)
	if err != nil {
		return err
	}
	resolver, err := dice.NewResolver(roller, e.graph, e.instantiation)
	if err != nil {
		return err
	}
	diceStage, err := stage.NewResolver(
		e.recorder, e.graph, e.content, e.content, e.graph, resolver,
		stage.WithResolverLogger(e.log()))
	if err != nil {
		return err
	}

	applier, err := effect.NewApplier(e.graph)
	if err != nil {
		return err
	}
	effector, err := stage.NewEffector(
		e.recorder, e.recorder, e.graph, e.content, e.content, e.content, applier,
		stage.WithEffectorLogger(e.log()))
	if err != nil {
		return err
	}
	completer, err := stage.NewCompleter(e.recorder)
	if err != nil {
		return err
	}

	runner, err := stage.NewRunner(e.durable, e.client,
		[]stage.Stage{casekeeper, adjudicator, diceStage, effector, companionStage, narrator, completer},
		stage.WithLogger(e.log()))
	if err != nil {
		return err
	}
	return runner.Start(ctx)
}

func (e *Engine) epistemicScope() (epistemic.Scope, error) {
	if e.plan == nil || e.pkg == nil {
		return epistemic.Scope{}, errors.New("build epistemic scope: resolved world plan is unavailable")
	}
	if e.pkg.Mystery == nil {
		return epistemic.NewScope("", nil)
	}

	byLocalID := make(map[string]world.PlannedEntity, len(e.plan.Entities))
	for _, entity := range e.plan.Entities {
		byLocalID[entity.Template.LocalID] = entity
	}
	caseEntity, ok := byLocalID[e.pkg.Mystery.ID]
	if !ok || caseEntity.Kind != vocabulary.EntityKindCase {
		return epistemic.Scope{}, fmt.Errorf("build epistemic scope: resolved plan has no case %q",
			e.pkg.Mystery.ID)
	}

	beliefsByActorID := make(map[string][]string)
	for _, belief := range e.pkg.Mystery.Beliefs {
		record, recordOK := byLocalID[belief.Record]
		actor, actorOK := byLocalID[belief.Actor]
		if !recordOK || record.Kind != vocabulary.EntityKindBelief {
			return epistemic.Scope{}, fmt.Errorf("build epistemic scope: resolved plan has no belief %q",
				belief.Record)
		}
		if !actorOK || actor.Kind != vocabulary.EntityKindCharacter {
			return epistemic.Scope{}, fmt.Errorf("build epistemic scope: resolved plan has no belief actor %q",
				belief.Actor)
		}
		beliefsByActorID[actor.ID] = append(beliefsByActorID[actor.ID], record.ID)
	}
	return epistemic.NewScope(caseEntity.ID, beliefsByActorID)
}

// startLoopFailures binds the durable watcher and waits until every failure
// queued before this boot is acknowledged. Keeping this as its own sequence
// step makes the ordering relative to stage consumers explicit and testable.
func (e *Engine) startLoopFailures(ctx context.Context) error {
	watcher, err := stage.NewLoopFailureWatcher(
		e.durable, e.client, semessage.NewDecoder(e.cfg.Registry), e.recorder, e.content,
		stage.WithLoopFailureLogger(e.log()), stage.WithCompanionExhauster(e.companionExhaust))
	if err != nil {
		return err
	}
	if err := watcher.Start(ctx); err != nil {
		return err
	}
	return watcher.CatchUp(ctx)
}

// startEgress binds the push half of player delivery.
func (e *Engine) startEgress(ctx context.Context) error {
	results, err := egress.NewResults(e.graph, e.content, e.turnIdentity(), e.gate.CampaignID())
	if err != nil {
		return err
	}
	e.results = results
	if err := e.buildGateway(); err != nil {
		return err
	}
	router, err := egress.NewRouter(e.gatewaySv, playersocket.NewSink(), egress.WithRouterLogger(e.log()))
	if err != nil {
		return err
	}
	notifier, err := egress.NewNotifier(results, router, e.durable, egress.WithNotifierLogger(e.log()))
	if err != nil {
		return err
	}
	return notifier.Start(ctx)
}

// buildGateway constructs the session gateway once, whichever step needs it
// first.
//
// Egress needs it as a session DIRECTORY and ingress needs it as a submission
// surface, and they must be the same object: the session table is the only
// registry, and two of them would let a connection be present as a delivery
// target and absent as an identity — a socket that receives a player's fiction
// without being able to submit as them.
func (e *Engine) buildGateway() error {
	if e.gatewaySv != nil {
		return nil
	}
	roster, err := gateway.NewRoster(map[string]string{e.cfg.Player.Credential: e.playerID})
	if err != nil {
		return err
	}
	gw, err := gateway.New(roster, e.graph, e.client, gateway.Config{
		CampaignID: e.gate.CampaignID(),
		SceneID:    e.sceneID,
	}, gateway.WithLogger(e.log()))
	if err != nil {
		return err
	}
	e.gatewaySv = gw
	return nil
}

// PlayerConnectionCount reports how many live WebSocket sessions the configured
// player currently owns. It is operational state, not durable player identity;
// callers use it to synchronize shutdown and reconnect boundaries.
func (e *Engine) PlayerConnectionCount() int {
	if e.gatewaySv == nil || e.playerID == "" {
		return 0
	}
	return len(e.gatewaySv.SessionsFor(e.playerID))
}

// startLedger creates the archive, reconciles it against ENTITY_STATES, and
// binds the resolved-turn consumer.
func (e *Engine) startLedger(ctx context.Context) error {
	writer, err := ledger.NewWriter(
		e.graph, e.client, e.client, e.durable, semessage.NewDecoder(e.cfg.Registry),
		e.gate.CampaignID(), ledger.WithLogger(e.log()))
	if err != nil {
		return err
	}
	return writer.Start(ctx)
}

// startChronicler repairs any missing Markdown chronicle exports from committed
// truth and binds the durable CAMPAIGN_LEDGER salience/chronicler intake consumer.
func (e *Engine) startChronicler(ctx context.Context) error {
	if e.chroniclerExporter.Enabled() {
		if _, err := e.chroniclerExporter.ReconcileFiles(ctx); err != nil {
			return fmt.Errorf("reconcile chronicle markdown files: %w", err)
		}
	}
	_, _, _, routedProjector, err := e.buildProjectionSurfaces()
	if err != nil {
		return err
	}
	builder, err := persona.NewBuilder(e.content)
	if err != nil {
		return err
	}
	intake, err := chronicler.NewIntake(chronicler.IntakeConfig{
		Graph:     e.graph,
		Artifacts: e.content,
		Projector: routedProjector,
		Builder:   builder,
		Publisher: e.client,
		Consumer:  e.durable,
		Streams:   e.client,
		Decoder:   semessage.NewDecoder(e.cfg.Registry),
		Threshold: e.plan.Experience.SalienceThreshold,
		Rules:     e.plan.Experience.SalienceRules,
		Exporter:  e.chroniclerExporter,
		Logger:    e.log(),
	})
	if err != nil {
		return err
	}
	return intake.Start(ctx)
}

// startIntake binds the player-action consumer: the moment a submitted action
// becomes a turn.
func (e *Engine) startIntake(ctx context.Context) error {
	intake, err := turn.NewIntake(e.durable, e.recorder, semessage.NewDecoder(e.cfg.Registry))
	if err != nil {
		return err
	}
	return intake.Start(ctx)
}

// startIngress opens the player socket — the last step, because it is the only
// one that lets a stranger add work.
func (e *Engine) startIngress(ctx context.Context) error {
	if err := e.buildGateway(); err != nil {
		return err
	}
	if err := e.gatewaySv.Start(ctx, e.client); err != nil {
		return err
	}
	server, err := playersocket.NewServer(e.gatewaySv, e.cfg.Socket,
		playersocket.WithLogger(e.log()), playersocket.WithResultRetriever(e.results))
	if err != nil {
		return err
	}
	listener, err := server.Listen()
	if err != nil {
		return err
	}
	e.listener = listener

	go func() {
		err := server.Serve(ctx, listener)
		select {
		case e.served <- err:
		default:
		}
	}()
	e.log().Info("the player socket is open", "address", listener.Addr().String(), "path", e.cfg.Socket.Path)
	return nil
}

// decodePersona reads one world persona record as the upstream type the agentic
// loop will load it as.
//
// Unknown fields are refused, matching the world loader's own gate: an author who
// writes `model:` or `max_iterations:` is told immediately that those are
// deployment configuration and not world content, rather than having them
// silently dropped.
func decodePersona(data []byte) (*persona.Record, error) {
	return world.DecodePersonaRecord(data)
}
