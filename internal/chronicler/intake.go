package chronicler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/pkg/types"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/epistemic"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/ledger"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

const (
	// ConsumerName is the durable consumer chronicler intake binds on CAMPAIGN_LEDGER.
	ConsumerName = "semmachina-chronicler-intake"
	// SceneSalienceSource names chronicler intake in scene.salience.* provenance.
	SceneSalienceSource = "chronicler-intake"
	// DefaultAckWait bounds one CAMPAIGN_LEDGER manifest delivery in flight.
	DefaultAckWait = 60 * time.Second
	// DefaultHeartbeat resets the ack clock while intake reads artifacts and reconciles scene salience.
	DefaultHeartbeat = 15 * time.Second
	// DefaultMaxDeliver caps broker redeliveries of a permanently failing manifest.
	DefaultMaxDeliver = 10
)

// ConsumerConfig returns the durable consumer specification on CAMPAIGN_LEDGER.
func ConsumerConfig() natsclient.StreamConsumerConfig {
	return natsclient.StreamConsumerConfig{
		StreamName:    ledger.Stream,
		ConsumerName:  ConsumerName,
		FilterSubject: ledger.SubjectFilter,
		DeliverPolicy: "all",
		AckPolicy:     "explicit",
		MaxDeliver:    DefaultMaxDeliver,
		AckWait:       DefaultAckWait,
	}
}

// IntakeGraph is the narrow graph surface chronicler intake needs.
type IntakeGraph interface {
	GetEntity(ctx context.Context, id string) (*graph.EntityState, error)
	GetEntityExact(ctx context.Context, id string) (*graph.EntityState, uint64, error)
	ReconcileAt(
		ctx context.Context,
		target projectioncontract.Target,
		entityID string,
		expectedRevision uint64,
		desired []message.Triple,
	) (*graph.EntityState, uint64, error)
}

// TurnArtifactReader reads the immutable source-turn artifacts evaluated by
// salience rules.
type TurnArtifactReader interface {
	GetVerdict(ctx context.Context, ref content.Ref) (*payload.Verdict, error)
	GetRoll(ctx context.Context, ref content.Ref) (*payload.RollResult, error)
	GetEffectBatch(ctx context.Context, ref content.Ref) (*payload.EffectBatch, error)
	GetNarration(ctx context.Context, ref content.Ref) (*content.Narration, error)
	GetAccusationRecord(ctx context.Context, ref content.Ref) (*content.AccusationRecord, error)
	GetCaseProgressRecord(ctx context.Context, ref content.Ref) (*content.CaseProgressRecord, error)
	GetTurnProjectionBytes(ctx context.Context, turnID string) ([]byte, error)
}

// ErrHistoricalProjectionUnavailable reports that a completed turn lacks its
// frozen resolution-time narrator projection snapshot, so historical location
// and cast cannot be recovered honestly from durable turn evidence.
var ErrHistoricalProjectionUnavailable = errors.New("historical source-turn projection unavailable")

// PromptBuilder renders the audience-safe chronicler task request.
type PromptBuilder interface {
	Chronicle(ctx context.Context, view *epistemic.Projection, manifest *payload.TurnManifest) (persona.TaskRequest, error)
}

// TaskPublisher publishes one chronicler task onto AGENT with msgID deduplication.
type TaskPublisher interface {
	PublishToStreamWithMsgID(ctx context.Context, subject string, data []byte, msgID string) error
}

// DurableBinder binds the durable CAMPAIGN_LEDGER consumer.
type DurableBinder interface {
	ConsumeDurable(
		ctx context.Context,
		cfg natsclient.StreamConsumerConfig,
		heartbeat time.Duration,
		handler func(context.Context, []byte) error,
	) error
}

// StreamLookup opens CAMPAIGN_LEDGER so Handle can read the immutable stream
// sequence for a turn's manifest subject.
type StreamLookup interface {
	GetStream(ctx context.Context, name string) (jetstream.Stream, error)
}

type subjectSequenceReader interface {
	GetLastMsgForSubject(ctx context.Context, subject string) (*jetstream.RawStreamMsg, error)
}

var (
	_ IntakeGraph        = (*graphio.Store)(nil)
	_ TurnArtifactReader = (*content.Store)(nil)
	_ PromptBuilder      = (*persona.Builder)(nil)
	_ TaskPublisher      = (*natsclient.Client)(nil)
	_ DurableBinder      = (*graphio.DurableConsumer)(nil)
	_ StreamLookup       = (*natsclient.Client)(nil)
)

// IntakeConfig wires the durable CAMPAIGN_LEDGER chronicler intake consumer.
type IntakeConfig struct {
	Graph     IntakeGraph
	Artifacts TurnArtifactReader
	Builder   PromptBuilder
	Publisher TaskPublisher
	Consumer  DurableBinder
	Streams   StreamLookup
	Decoder   *message.Decoder
	Threshold vocabulary.SalienceThreshold
	Rules     []world.SalienceRule
	Exporter  *Exporter
	Logger    *slog.Logger
	Heartbeat time.Duration
}

// Intake consumes PhaseComplete manifests from CAMPAIGN_LEDGER, reconciles
// latest scene salience markers (refusing stale repair overwrites), and
// publishes background chronicler tasks for threshold-eligible turns whose
// frozen resolution-time world projection is present.
type Intake struct {
	graph     IntakeGraph
	artifacts TurnArtifactReader
	builder   PromptBuilder
	publisher TaskPublisher
	consumer  DurableBinder
	streams   StreamLookup
	decoder   *message.Decoder
	threshold vocabulary.SalienceThreshold
	rules     []world.SalienceRule
	exporter  *Exporter
	logger    *slog.Logger
	heartbeat time.Duration

	mu     sync.Mutex
	stream subjectSequenceReader
}

// NewIntake validates and constructs a chronicler intake consumer.
func NewIntake(cfg IntakeConfig) (*Intake, error) {
	switch {
	case cfg.Graph == nil:
		return nil, errors.New("chronicler intake requires a graph store")
	case cfg.Artifacts == nil:
		return nil, errors.New("chronicler intake requires a turn artifact reader")
	case cfg.Builder == nil:
		return nil, errors.New("chronicler intake requires a chronicler prompt builder")
	case cfg.Publisher == nil:
		return nil, errors.New("chronicler intake requires a task publisher")
	}
	if !cfg.Threshold.Valid() {
		return nil, fmt.Errorf("chronicler intake requires a valid salience threshold, got %q", cfg.Threshold)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	heartbeat := cfg.Heartbeat
	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeat
	}
	return &Intake{
		graph:     cfg.Graph,
		artifacts: cfg.Artifacts,
		builder:   cfg.Builder,
		publisher: cfg.Publisher,
		consumer:  cfg.Consumer,
		streams:   cfg.Streams,
		decoder:   cfg.Decoder,
		threshold: cfg.Threshold,
		rules:     cfg.Rules,
		exporter:  cfg.Exporter,
		logger:    logger,
		heartbeat: heartbeat,
	}, nil
}

// Start binds the durable CAMPAIGN_LEDGER consumer.
func (i *Intake) Start(ctx context.Context) error {
	if i.consumer == nil || i.streams == nil || i.decoder == nil {
		return errors.New("chronicler intake Start requires consumer, stream lookup, and payload decoder")
	}
	if _, err := i.ledgerStream(ctx); err != nil {
		return err
	}
	if err := i.consumer.ConsumeDurable(ctx, ConsumerConfig(), i.heartbeat, i.Handle); err != nil {
		return fmt.Errorf("bind chronicler intake consumer: %w", err)
	}
	return nil
}

func (i *Intake) ledgerStream(ctx context.Context) (subjectSequenceReader, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.stream != nil {
		return i.stream, nil
	}
	stream, err := i.streams.GetStream(ctx, ledger.Stream)
	if err != nil {
		return nil, fmt.Errorf("open %s stream for chronicler intake: %w", ledger.Stream, err)
	}
	i.stream = stream
	return stream, nil
}

// Handle decodes one CAMPAIGN_LEDGER message, resolves its immutable stream
// sequence, and processes the manifest.
func (i *Intake) Handle(ctx context.Context, data []byte) error {
	if i.decoder == nil {
		return natsclient.TerminateDelivery(errors.New("chronicler intake has no payload decoder"))
	}
	decoded, err := i.decoder.Decode(data)
	if err != nil {
		i.logger.Error("chronicler intake refused malformed ledger message", "error", err)
		return natsclient.TerminateDelivery(err)
	}
	manifest, ok := decoded.Payload().(*payload.TurnManifest)
	if !ok {
		err := fmt.Errorf("chronicler intake expected *payload.TurnManifest, got %T", decoded.Payload())
		i.logger.Error("chronicler intake refused non-manifest ledger message", "error", err)
		return natsclient.TerminateDelivery(err)
	}
	if err := manifest.Validate(); err != nil {
		i.logger.Error("chronicler intake refused invalid turn manifest", "turn", manifest.TurnID, "error", err)
		return natsclient.TerminateDelivery(err)
	}
	subject, err := ledger.SubjectFor(manifest.TurnID)
	if err != nil {
		return natsclient.TerminateDelivery(err)
	}
	stream, err := i.ledgerStream(ctx)
	if err != nil {
		return err
	}
	raw, err := stream.GetLastMsgForSubject(ctx, subject)
	if err != nil {
		return fmt.Errorf("read %s stream sequence for %s: %w", ledger.Stream, subject, err)
	}
	if err := i.HandleManifest(ctx, manifest, int64(raw.Sequence)); err != nil {
		if errors.Is(err, ErrHistoricalProjectionUnavailable) ||
			errors.Is(err, content.ErrArtifactCorrupt) ||
			errors.Is(err, content.ErrArtifactReference) {
			i.logger.Error("chronicler intake refused unrecoverable historical turn manifest without fabricating present-day state",
				"turn", manifest.TurnID, "sequence", raw.Sequence, "error", err)
			return natsclient.TerminateDelivery(err)
		}
		i.logger.Warn("chronicler intake failed to process turn manifest",
			"turn", manifest.TurnID, "sequence", raw.Sequence, "error", err)
		return err
	}
	return nil
}

// HandleManifest evaluates turn salience, reconciles latest scene salience
// without overwriting newer timestamps, and publishes a background chronicler
// task when threshold-eligible and not yet committed.
func (i *Intake) HandleManifest(ctx context.Context, manifest *payload.TurnManifest, ledgerSeq int64) error {
	if manifest == nil {
		return errors.New("chronicler intake requires a turn manifest")
	}
	if err := manifest.Validate(); err != nil {
		return fmt.Errorf("invalid turn manifest: %w", err)
	}
	if ledgerSeq <= 0 {
		return fmt.Errorf("chronicler intake requires a positive ledger sequence, got %d", ledgerSeq)
	}
	if manifest.Phase != vocabulary.PhaseComplete {
		return nil
	}

	turnEntityID, err := turnEntityIDFromScene(manifest.SceneID, manifest.TurnID)
	if err != nil {
		return err
	}
	chronicleID, err := ChronicleEntityID(manifest.SceneID, manifest.TurnID)
	if err != nil {
		return err
	}

	turnState, err := i.graph.GetEntity(ctx, turnEntityID)
	if err != nil {
		return fmt.Errorf("read source turn %s: %w", turnEntityID, err)
	}
	facts, narrationSalience, err := i.loadTurnFacts(ctx, manifest, turnState)
	if err != nil {
		return err
	}
	eval, err := world.EvaluateSalience(i.rules, facts, narrationSalience)
	if err != nil {
		return fmt.Errorf("evaluate salience for turn %s: %w", manifest.TurnID, err)
	}

	if err := i.reconcileSceneSalience(ctx, manifest.SceneID, turnEntityID, manifest.RecordedAt.UTC(), eval); err != nil {
		return err
	}
	if !i.threshold.Allows(eval.Level) {
		return nil
	}

	existingChronicle, err := i.graph.GetEntity(ctx, chronicleID)
	switch {
	case err == nil:
		if i.exporter.Enabled() {
			if _, exportErr := i.exporter.EnsureFile(ctx, existingChronicle); exportErr != nil {
				return exportErr
			}
		}
		return nil
	case errors.Is(err, graphio.ErrEntityNotFound):
	default:
		return fmt.Errorf("check chronicle entity %s: %w", chronicleID, err)
	}

	view, locationID, actorIDs, err := i.resolveSourceTurnContext(ctx, manifest, turnEntityID, facts)
	if err != nil {
		return err
	}

	taskReq, err := i.builder.Chronicle(ctx, view, manifest)
	if err != nil {
		return fmt.Errorf("build chronicler prompt for turn %s: %w", manifest.TurnID, err)
	}
	spec := persona.Chronicler()
	task, err := spec.Task(taskReq)
	if err != nil {
		return fmt.Errorf("compose chronicler task for turn %s: %w", manifest.TurnID, err)
	}

	meta := persona.ChroniclerMetadata{
		Identity: persona.Identity{
			TurnEntityID: turnEntityID,
			TurnID:       manifest.TurnID,
			ActionID:     manifest.ActionID,
			SceneID:      manifest.SceneID,
		},
		LedgerSequence: ledgerSeq,
		SalienceLevel:  eval.Level,
		SalienceMarker: eval.Marker,
		LocationID:     locationID,
		ActorIDs:       actorIDs,
		NarrationRef:   manifest.NarrationRef,
		VerdictRef:     manifest.VerdictRef,
		RollRef:        manifest.RollRef,
		EffectsRef:     manifest.EffectBatchRef,
	}
	if err := meta.StampTo(task.Metadata); err != nil {
		return fmt.Errorf("stamp chronicler metadata for turn %s: %w", manifest.TurnID, err)
	}

	subject := persona.BackgroundTaskSubjectFor(persona.RoleChronicler)
	envelope := message.NewBaseMessage(task.Schema(), &task, SceneSalienceSource)
	body, err := json.Marshal(envelope)
	if err != nil {
		return fmt.Errorf("encode chronicler task %s: %w", task.TaskID, err)
	}
	if err := i.publisher.PublishToStreamWithMsgID(ctx, subject, body, task.TaskID); err != nil {
		return fmt.Errorf("publish chronicler task %s to %s: %w", task.TaskID, subject, err)
	}
	return nil
}

func parseSourceTurnRef(field, raw, turnID string, pred vocabulary.Predicate) (content.Ref, error) {
	ref, err := content.ParseRef(raw)
	if err != nil || ref.IsZero() {
		return content.Ref{}, fmt.Errorf("%w: parse turn %s %s %q: %v", content.ErrArtifactReference, turnID, field, raw, err)
	}
	wantKey, err := content.KeyFor(pred, content.SubjectTurn, turnID)
	if err != nil {
		return content.Ref{}, fmt.Errorf("%w: derive %s key: %v", content.ErrArtifactReference, field, err)
	}
	if ref.Key != wantKey {
		return content.Ref{}, fmt.Errorf("%w: turn %s %s %q has key %q, want %q",
			content.ErrArtifactReference, turnID, field, raw, ref.Key, wantKey)
	}
	return ref, nil
}

func (i *Intake) loadTurnFacts(
	ctx context.Context,
	manifest *payload.TurnManifest,
	turnState *graph.EntityState,
) (world.SalienceTurnFacts, vocabulary.SalienceLevel, error) {
	verdictRef, err := parseSourceTurnRef("verdict_ref", manifest.VerdictRef, manifest.TurnID, vocabulary.TurnVerdictRef)
	if err != nil {
		return world.SalienceTurnFacts{}, "", err
	}
	verdict, err := i.artifacts.GetVerdict(ctx, verdictRef)
	if err != nil {
		return world.SalienceTurnFacts{}, "", fmt.Errorf("read turn %s verdict: %w", manifest.TurnID, err)
	}
	if verdict.TurnID != manifest.TurnID {
		return world.SalienceTurnFacts{}, "", fmt.Errorf("%w: verdict %s belongs to turn %s, want %s",
			content.ErrArtifactCorrupt, verdictRef, verdict.TurnID, manifest.TurnID)
	}

	var roll *payload.RollResult
	if manifest.RollRef != "" {
		rollRef, parseErr := parseSourceTurnRef("roll_ref", manifest.RollRef, manifest.TurnID, vocabulary.TurnRollRef)
		if parseErr != nil {
			return world.SalienceTurnFacts{}, "", parseErr
		}
		roll, err = i.artifacts.GetRoll(ctx, rollRef)
		if err != nil {
			return world.SalienceTurnFacts{}, "", fmt.Errorf("read turn %s roll: %w", manifest.TurnID, err)
		}
		if roll.TurnID != manifest.TurnID {
			return world.SalienceTurnFacts{}, "", fmt.Errorf("%w: roll %s belongs to turn %s, want %s",
				content.ErrArtifactCorrupt, rollRef, roll.TurnID, manifest.TurnID)
		}
	}

	var effects *payload.EffectBatch
	if manifest.EffectBatchRef != "" {
		effectsRef, parseErr := parseSourceTurnRef("effects_ref", manifest.EffectBatchRef, manifest.TurnID, vocabulary.TurnEffectsRef)
		if parseErr != nil {
			return world.SalienceTurnFacts{}, "", parseErr
		}
		effects, err = i.artifacts.GetEffectBatch(ctx, effectsRef)
		if err != nil {
			return world.SalienceTurnFacts{}, "", fmt.Errorf("read turn %s effects: %w", manifest.TurnID, err)
		}
		if effects.TurnID != manifest.TurnID {
			return world.SalienceTurnFacts{}, "", fmt.Errorf("%w: effects %s belongs to turn %s, want %s",
				content.ErrArtifactCorrupt, effectsRef, effects.TurnID, manifest.TurnID)
		}
	}

	narrationRef, err := parseSourceTurnRef("narration_ref", manifest.NarrationRef, manifest.TurnID, vocabulary.TurnNarrationRef)
	if err != nil {
		return world.SalienceTurnFacts{}, "", err
	}
	narration, err := i.artifacts.GetNarration(ctx, narrationRef)
	if err != nil {
		return world.SalienceTurnFacts{}, "", fmt.Errorf("read turn %s narration: %w", manifest.TurnID, err)
	}
	if narration.TurnID != manifest.TurnID {
		return world.SalienceTurnFacts{}, "", fmt.Errorf("%w: narration %s belongs to turn %s, want %s",
			content.ErrArtifactCorrupt, narrationRef, narration.TurnID, manifest.TurnID)
	}

	var accusation *content.AccusationRecord
	if accRefRaw, refErr := soleStringTriple(turnState, vocabulary.TurnAccusationRef); refErr != nil {
		return world.SalienceTurnFacts{}, "", refErr
	} else if accRefRaw != "" {
		accRef, parseErr := parseSourceTurnRef("accusation_ref", accRefRaw, manifest.TurnID, vocabulary.TurnAccusationRef)
		if parseErr != nil {
			return world.SalienceTurnFacts{}, "", parseErr
		}
		accusation, err = i.artifacts.GetAccusationRecord(ctx, accRef)
		if err != nil {
			return world.SalienceTurnFacts{}, "", fmt.Errorf("read turn %s accusation record: %w", manifest.TurnID, err)
		}
	}

	var caseProgress *content.CaseProgressRecord
	if progRefRaw, refErr := soleStringTriple(turnState, vocabulary.TurnCaseProgressRef); refErr != nil {
		return world.SalienceTurnFacts{}, "", refErr
	} else if progRefRaw != "" {
		progRef, parseErr := parseSourceTurnRef("case_progress_ref", progRefRaw, manifest.TurnID, vocabulary.TurnCaseProgressRef)
		if parseErr != nil {
			return world.SalienceTurnFacts{}, "", parseErr
		}
		caseProgress, err = i.artifacts.GetCaseProgressRecord(ctx, progRef)
		if err != nil {
			return world.SalienceTurnFacts{}, "", fmt.Errorf("read turn %s case-progress record: %w", manifest.TurnID, err)
		}
	}

	narrationSalience := narration.Salience
	if narrationSalience == "" {
		narrationSalience = vocabulary.SalienceNone
	}
	return world.SalienceTurnFacts{
		Verdict:      verdict,
		Roll:         roll,
		Effects:      effects,
		Accusation:   accusation,
		CaseProgress: caseProgress,
	}, narrationSalience, nil
}

func (i *Intake) reconcileSceneSalience(
	ctx context.Context,
	sceneID, turnEntityID string,
	recordedAt time.Time,
	eval world.SalienceEvaluation,
) error {
	return graphio.RetryRevisionConflict(ctx, func() error {
		sceneState, rev, err := i.graph.GetEntityExact(ctx, sceneID)
		if err != nil {
			return fmt.Errorf("read scene %s for salience reconciliation: %w", sceneID, err)
		}
		skip, err := shouldSkipSceneSalienceWrite(sceneState, turnEntityID, recordedAt, eval)
		if err != nil {
			return err
		}
		if skip {
			return nil
		}

		stamp := recordedAt.UTC().Format(time.RFC3339Nano)
		triple := func(pred vocabulary.Predicate, obj any) message.Triple {
			return message.Triple{
				Subject:    sceneID,
				Predicate:  pred.String(),
				Object:     obj,
				Source:     SceneSalienceSource,
				Timestamp:  recordedAt.UTC(),
				Confidence: 1.0,
			}
		}
		desired := []message.Triple{
			triple(vocabulary.SceneSalienceLevel, string(eval.Level)),
			triple(vocabulary.SceneSalienceMarker, string(eval.Marker)),
			triple(vocabulary.SceneSalienceTurn, turnEntityID),
			triple(vocabulary.SceneSalienceAt, stamp),
		}
		_, _, err = i.graph.ReconcileAt(ctx, projectioncontract.SceneSalience, sceneID, rev, desired)
		if err != nil {
			return fmt.Errorf("reconcile scene salience on %s: %w", sceneID, err)
		}
		return nil
	})
}

func shouldSkipSceneSalienceWrite(
	sceneState *graph.EntityState,
	incomingTurn string,
	incomingAt time.Time,
	eval world.SalienceEvaluation,
) (bool, error) {
	existingAtRaw, err := soleStringTriple(sceneState, vocabulary.SceneSalienceAt)
	if err != nil {
		return false, err
	}
	if existingAtRaw == "" {
		return false, nil
	}
	existingAt, err := time.Parse(time.RFC3339Nano, existingAtRaw)
	if err != nil {
		return false, fmt.Errorf("scene %s carries invalid %s %q: %w",
			sceneState.ID, vocabulary.SceneSalienceAt, existingAtRaw, err)
	}
	existingTurn, err := soleStringTriple(sceneState, vocabulary.SceneSalienceTurn)
	if err != nil {
		return false, err
	}
	existingLevel, err := soleStringTriple(sceneState, vocabulary.SceneSalienceLevel)
	if err != nil {
		return false, err
	}
	existingMarker, err := soleStringTriple(sceneState, vocabulary.SceneSalienceMarker)
	if err != nil {
		return false, err
	}

	incomingUTC := incomingAt.UTC()
	existingUTC := existingAt.UTC()
	if incomingUTC.Before(existingUTC) {
		return true, nil
	}
	if incomingUTC.Equal(existingUTC) {
		if existingTurn != "" && incomingTurn < existingTurn {
			return true, nil
		}
		if existingTurn == incomingTurn &&
			existingLevel == string(eval.Level) &&
			existingMarker == string(eval.Marker) {
			return true, nil
		}
	}
	return false, nil
}

func turnEntityIDFromScene(sceneID, turnID string) (string, error) {
	parsed, err := types.ParseEntityID(sceneID)
	if err != nil {
		return "", fmt.Errorf("parse scene entity id %q: %w", sceneID, err)
	}
	return vocabulary.ComposeEntityID(
		parsed.Org, parsed.Platform, parsed.System,
		vocabulary.DomainEngine, ledger.TurnTypeSegment, turnID,
	)
}

func (i *Intake) resolveSourceTurnContext(
	ctx context.Context,
	manifest *payload.TurnManifest,
	turnEntityID string,
	facts world.SalienceTurnFacts,
) (*epistemic.Projection, string, []string, error) {
	rawFrozen, err := i.artifacts.GetTurnProjectionBytes(ctx, manifest.TurnID)
	if err != nil {
		if errors.Is(err, content.ErrArtifactNotFound) {
			return nil, "", nil, fmt.Errorf(
				"%w: turn %s has no frozen resolution-time projection snapshot; refusing to stamp present-day location or cast: %w",
				ErrHistoricalProjectionUnavailable, manifest.TurnID, err)
		}
		return nil, "", nil, fmt.Errorf("read frozen turn projection for %s: %w", manifest.TurnID, err)
	}
	frozen, decodeErr := epistemic.UnmarshalTurnProjection(manifest.TurnID, rawFrozen)
	if decodeErr != nil {
		return nil, "", nil, fmt.Errorf("%w: frozen turn projection for %s: %v",
			content.ErrArtifactCorrupt, manifest.TurnID, decodeErr)
	}
	if verifyErr := verifyFrozenTurnProjection(frozen, manifest, turnEntityID, facts); verifyErr != nil {
		return nil, "", nil, fmt.Errorf("%w: %v", content.ErrArtifactCorrupt, verifyErr)
	}
	locationID, locErr := locationFromProjection(frozen)
	if locErr != nil {
		return nil, "", nil, fmt.Errorf("%w: resolve source-turn location for turn %s: %v",
			ErrHistoricalProjectionUnavailable, manifest.TurnID, locErr)
	}
	actorIDs, actErr := chronicleActorsFromView(frozen)
	if actErr != nil {
		return nil, "", nil, fmt.Errorf("%w: resolve source-turn actors for turn %s: %v",
			ErrHistoricalProjectionUnavailable, manifest.TurnID, actErr)
	}
	return frozen, locationID, actorIDs, nil
}

func verifyFrozenTurnProjection(
	frozen *epistemic.Projection,
	manifest *payload.TurnManifest,
	turnEntityID string,
	facts world.SalienceTurnFacts,
) error {
	if frozen == nil {
		return errors.New("frozen turn projection is nil")
	}
	if frozen.TurnID != manifest.TurnID || frozen.TurnEntityID != turnEntityID ||
		frozen.SceneID != manifest.SceneID || frozen.Actor.PlayerID != manifest.PlayerID {
		return fmt.Errorf("frozen turn projection identity (%s/%s/%s) disagrees with manifest (%s/%s/%s)",
			frozen.TurnID, frozen.SceneID, frozen.Actor.PlayerID,
			manifest.TurnID, manifest.SceneID, manifest.PlayerID)
	}
	solvedOnTurn := facts.Accusation != nil &&
		facts.Accusation.Status == content.AccusationResultRecorded &&
		facts.Accusation.Result != nil &&
		facts.Accusation.Result.Outcome == payload.AccusationCorrect
	if !solvedOnTurn && (frozen.Purpose == epistemic.PurposeDenouement || frozen.HasSolution) {
		return fmt.Errorf("frozen turn projection for non-solving turn %s carries unauthorized denouement disclosure",
			manifest.TurnID)
	}
	if solvedOnTurn && (frozen.Purpose != epistemic.PurposeDenouement || !frozen.HasSolution) {
		return fmt.Errorf("frozen turn projection for solving turn %s lacks authorized denouement disclosure",
			manifest.TurnID)
	}
	return nil
}

func locationFromProjection(view *epistemic.Projection) (string, error) {
	if view == nil {
		return "", errors.New("world projection is nil")
	}
	if view.LocationID != "" {
		if err := types.ValidateEntityID(view.LocationID); err != nil {
			return "", fmt.Errorf("projection location_id %q: %w", view.LocationID, err)
		}
		return view.LocationID, nil
	}
	locs := view.Scene.Objects(vocabulary.SceneLocationCurrent)
	if len(locs) == 1 {
		if locStr, ok := locs[0].(string); ok && locStr != "" {
			if err := types.ValidateEntityID(locStr); err != nil {
				return "", fmt.Errorf("projection scene.location.current %q: %w", locStr, err)
			}
			return locStr, nil
		}
	}
	return "", errors.New("projection carries no source-turn location_id")
}

func chronicleActorsFromView(view *epistemic.Projection) ([]string, error) {
	if view == nil {
		return nil, errors.New("world projection is nil")
	}
	var actors []string
	if view.Actor.CharacterID != "" {
		actors = append(actors, view.Actor.CharacterID)
	}
	for _, member := range view.Members {
		for _, kindObj := range member.Objects(vocabulary.WorldEntityKind) {
			if kindStr, isStr := kindObj.(string); isStr && kindStr == string(vocabulary.EntityKindCharacter) {
				actors = append(actors, member.ID)
			}
		}
	}
	return sortedUniqueStrings(actors), nil
}
