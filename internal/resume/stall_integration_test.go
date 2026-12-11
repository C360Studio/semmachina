//go:build integration

package resume_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/pkg/lifecycle"
	"github.com/c360studio/semengine/pkg/projection"
	"github.com/c360studio/semengine/processor/rule"
	"github.com/c360studio/semengine/types"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/caseflow"
	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/resume"
	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/testinfra"
	"github.com/c360studio/semmachina/internal/turn"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

type liveStallFixture struct {
	harness    *testinfra.Harness
	store      *graphio.Store
	content    *content.Store
	recorder   *turn.Recorder
	queues     *resume.WorkQueues
	reconciler *resume.Reconciler
	stages     jetstream.Stream
	agent      jetstream.Stream
	namespace  string
	campaignID string
	playerID   string
	sceneID    string
	identity   turn.Identity
}

func startLiveStallFixture(t *testing.T, clock func() time.Time) *liveStallFixture {
	t.Helper()
	harness := testinfra.Require(t)
	ctx := t.Context()

	ns := fmt.Sprintf("stall%d", worldCounter.Add(1))
	store, err := graphio.NewStore(harness.Client)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	obj, err := content.NewObjectStore(ctx, harness.Client, content.WithBucket("STALL_CONTENT_"+ns))
	if err != nil {
		t.Fatalf("NewObjectStore: %v", err)
	}
	artifacts, err := content.NewStore(obj)
	if err != nil {
		t.Fatalf("content.NewStore: %v", err)
	}

	stages := harness.EnsureArchivalStream(t, rulepack.StageStream, []string{rulepack.StageSubjectFilter}, "")
	agent, err := harness.Client.EnsureStream(ctx, jetstream.StreamConfig{
		Name:      persona.TaskStream,
		Subjects:  []string{persona.AgentSubjectFilter},
		Storage:   jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy,
		MaxAge:    7 * 24 * time.Hour,
		MaxBytes:  1 << 30,
		Discard:   jetstream.DiscardOld,
	})
	if err != nil {
		t.Fatalf("ensure AGENT stream: %v", err)
	}
	// Ensure a task consumer exists so WorkQueues.Pending succeeds on AGENT.
	for info := range agent.ListConsumers(ctx).Info() {
		if info == nil || !declaresTaskFilter(info.Config) {
			continue
		}
		_ = agent.DeleteConsumer(ctx, info.Name)
	}
	if _, err := agent.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       "stall-fixture-agent-tasks-" + ns,
		FilterSubject: persona.TaskSubjectFilter,
		DeliverPolicy: jetstream.DeliverNewPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       30 * time.Second,
	}); err != nil {
		t.Fatalf("ensure agent task consumer: %v", err)
	}

	identity := turn.Identity{Org: "c360", Platform: "dep1", WorldNS: ns, Template: "starter"}
	playerID := fmt.Sprintf("c360.dep1.%s.world.player.p1", ns)
	sceneID := fmt.Sprintf("c360.dep1.%s.world.scene.gatehouse", ns)
	campaignID := fmt.Sprintf("c360.dep1.%s.engine.campaign.main", ns)

	// Materialize the player entity through graph-ingest so Recorder writes player.turn.current/resolved cleanly.
	nowBirth := time.Now().UTC()
	playerEntity := &payload.WorldEntity{
		ID: playerID, Kind: vocabulary.EntityKindPlayer,
		Template:   payload.TemplateRef{ID: "starter", Version: "test", LocalID: "p1"},
		Facts:      []payload.WorldFact{{Predicate: vocabulary.WorldEntityName, Object: "p1"}},
		RecordedAt: nowBirth,
	}
	wire, err := json.Marshal(message.NewBaseMessage(
		playerEntity.Schema(), playerEntity, "stall-fixture-import", message.WithTime(nowBirth)))
	if err != nil {
		t.Fatalf("encode player entity: %v", err)
	}
	if _, err := harness.Client.PublishToStreamWithAck(ctx, world.DefaultImportSubject, wire); err != nil {
		t.Fatalf("publish player entity: %v", err)
	}
	harness.AwaitEntity(t, playerID)

	var recOpts []turn.Option
	if clock != nil {
		recOpts = append(recOpts, turn.WithClock(clock))
	}
	recorder, err := turn.NewRecorder(store, artifacts, identity, recOpts...)
	if err != nil {
		t.Fatalf("turn.NewRecorder: %v", err)
	}
	queues, err := resume.NewWorkQueues(stages, agent, resume.WithSettleWindow(20*time.Millisecond, 2*time.Second))
	if err != nil {
		t.Fatalf("NewWorkQueues: %v", err)
	}
	var reconOpts []resume.Option
	if clock != nil {
		reconOpts = append(reconOpts, resume.WithClock(clock))
	}
	reconciler, err := resume.NewReconciler(store, harness.Client, recorder, artifacts, queues, campaignID, reconOpts...)
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}

	return &liveStallFixture{
		harness: harness, store: store, content: artifacts, recorder: recorder,
		queues: queues, reconciler: reconciler, stages: stages, agent: agent,
		namespace: ns, campaignID: campaignID, playerID: playerID, sceneID: sceneID, identity: identity,
	}
}

func (f *liveStallFixture) acceptTurn(t *testing.T, actionID string) turn.Acceptance {
	t.Helper()
	acc, err := f.recorder.Accept(t.Context(), &payload.PlayerAction{
		ActionID:   actionID,
		PlayerID:   f.playerID,
		CampaignID: f.campaignID,
		SceneID:    f.sceneID,
		Text:       "I inspect the locked gate.",
		ArrivedAt:  time.Now().UTC(),
		Channel:    payload.ChannelBinding{Adapter: vocabulary.AdapterWebSocket, ReplyTo: "conn-1"},
	})
	if err != nil {
		t.Fatalf("Accept(%s): %v", actionID, err)
	}
	return acc
}

func (f *liveStallFixture) startLiveRulesWithShortDeadline(t *testing.T, deadline string) {
	t.Helper()
	raw, err := rulepack.ProcessorConfig()
	if err != nil {
		t.Fatalf("ProcessorConfig: %v", err)
	}
	text := string(raw)
	text = strings.ReplaceAll(text, "*.*.*.engine.turn.*", "c360.dep1."+f.namespace+".engine.turn.*")
	text = strings.ReplaceAll(text, `"deadline":"5m"`, fmt.Sprintf(`"deadline":%q`, deadline))
	// Give this test its own pack_id so RULE_DEADLINES timers are isolated per test namespace.
	text = strings.ReplaceAll(text, `"pack_id":"`+rulepack.PackID+`"`, `"pack_id":"stall-test-`+f.namespace+`"`)

	lm := lifecycle.NewManager(f.harness.Client, nil)
	if err := lm.Register(caseflow.Workflow()); err != nil {
		t.Fatalf("register caseflow workflow: %v", err)
	}
	reg := component.NewRegistry()
	if err := rule.RegisterWith(reg, rule.Extensions{LifecycleManager: lm}); err != nil {
		t.Fatalf("register rule processor: %v", err)
	}
	created, err := reg.CreateComponent("rule-processor", types.ComponentConfig{
		Type: types.ComponentTypeProcessor, Name: "rule-processor", Enabled: true, Config: []byte(text),
	}, component.Dependencies{
		NATSClient:      f.harness.Client,
		PayloadRegistry: f.harness.Registry,
		Logger:          slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}, nil)
	if err != nil {
		t.Fatalf("create rule processor: %v", err)
	}
	proc := created.(component.LifecycleComponent)
	if err := proc.Initialize(); err != nil {
		t.Fatalf("initialize rule processor: %v", err)
	}
	if err := proc.Start(context.Background()); err != nil {
		t.Fatalf("start rule processor: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = proc.Stop(ctx)
	})
}

func readTripleObject(entity *graph.EntityState, pred vocabulary.Predicate) (any, bool) {
	for _, tr := range entity.Triples {
		if tr.Predicate == pred.String() {
			return tr.Object, true
		}
	}
	return nil, false
}

func (f *liveStallFixture) ackStageConsumer(t *testing.T, phase vocabulary.TurnPhase) {
	t.Helper()
	subject, err := rulepack.SubjectForPhase(phase)
	if err != nil {
		t.Fatalf("SubjectForPhase(%s): %v", phase, err)
	}
	handle, err := f.harness.Client.ConsumeInternalStreamWithConfig(t.Context(), natsclient.StreamConsumerConfig{
		StreamName:    rulepack.StageStream,
		ConsumerName:  rulepack.StageConsumerName(phase),
		FilterSubject: subject,
		DeliverPolicy: "all",
		AckPolicy:     "explicit",
		AckWait:       10 * time.Second,
	}, func(_ context.Context, msg jetstream.Msg) {
		_ = msg.Ack()
	})
	if err != nil {
		t.Fatalf("bind ack-only stage consumer for %s: %v", phase, err)
	}
	t.Cleanup(handle.Stop)
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestIntegrationLiveStall_DeadlineFiresAndRevisitsToStrandedWhileServerStaysUp(t *testing.T) {
	f := startLiveStallFixture(t, nil)
	// Simulate stage consumers that ack triggers without producing an artifact (genuinely stranded).
	f.ackStageConsumer(t, vocabulary.PhaseInterpreting)
	f.ackStageConsumer(t, vocabulary.PhaseAdjudicating)
	f.startLiveRulesWithShortDeadline(t, "1s")

	acc := f.acceptTurn(t, "act-live-stall")
	if _, err := f.recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseInterpreting); err != nil {
		t.Fatalf("Advance(interpreting): %v", err)
	}
	if _, err := f.recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseAdjudicating); err != nil {
		t.Fatalf("Advance(adjudicating): %v", err)
	}

	// Bind a fixture-local durable stall consumer with fast 200ms delayed revisit.
	const revisit = 200 * time.Millisecond
	consumerName := "stall-live-" + f.namespace
	var checks atomic.Int32
	retry, err := natsclient.DelayedDeliveryRetry(revisit)
	if err != nil {
		t.Fatalf("DelayedDeliveryRetry: %v", err)
	}
	cfg := natsclient.StreamConsumerConfig{
		StreamName:    rulepack.StageStream,
		ConsumerName:  consumerName,
		FilterSubject: rulepack.SubjectStalledFilter,
		DeliverPolicy: "new",
		AckPolicy:     "explicit",
		MaxDeliver:    0,
		AckWait:       10 * time.Second,
	}
	policy, err := natsclient.ValidateHeartbeatDeliveryPolicy(t.Context(), cfg, 2*time.Second, retry,
		func(workCtx context.Context, data []byte) (natsclient.DeliveryDecision, error) {
			var msg struct {
				EntityID string `json:"entity_id"`
				Subject  string `json:"subject"`
			}
			if err := json.Unmarshal(data, &msg); err != nil || msg.EntityID != acc.TurnEntityID {
				return natsclient.DeliveryDecisionAck, nil
			}
			expectedPhase, ok := rulepack.PhaseForStallSubject(msg.Subject)
			if !ok {
				return natsclient.DeliveryDecisionTerminate, errors.New("unknown stall subject")
			}
			checks.Add(1)
			outcome, err := f.reconciler.ReconcileTurn(workCtx, msg.EntityID, expectedPhase, revisit)
			if err != nil {
				return natsclient.DeliveryDecisionRetry, err
			}
			if outcome == resume.StallOutcomeRevisit {
				return natsclient.DeliveryDecisionRetry, errors.New("revisit")
			}
			return natsclient.DeliveryDecisionAck, nil
		})
	if err != nil {
		t.Fatalf("ValidateHeartbeatDeliveryPolicy: %v", err)
	}
	handle, err := graphio.BindHeartbeatConsumer(t.Context(), f.harness.Client, cfg, policy, slog.Default())
	if err != nil {
		t.Fatalf("BindHeartbeatConsumer: %v", err)
	}
	defer handle.Stop()

	// Wait for the 1s rule deadline to fire and revisits to exhaust MaxAttempts (2) -> turn-stranded.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		phase, err := f.recorder.Current(t.Context(), acc.TurnEntityID)
		if err == nil && phase == vocabulary.PhaseFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	entity, err := f.store.GetEntity(t.Context(), acc.TurnEntityID)
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	if phase, _ := readTripleObject(entity, vocabulary.TurnPhaseCurrent); phase != string(vocabulary.PhaseFailed) {
		t.Fatalf("phase = %v, want failed (checks=%d)", phase, checks.Load())
	}
	if reason, _ := readTripleObject(entity, vocabulary.TurnFailureReason); reason != string(vocabulary.FailureTurnStranded) {
		t.Fatalf("reason = %v, want turn-stranded", reason)
	}
	if capVal, ok := readTripleObject(entity, vocabulary.TurnResumeCap); !ok || fmt.Sprint(capVal) != fmt.Sprint(resume.MaxAttempts) {
		t.Fatalf("turn.resume.cap = (%v, %v), want %d", capVal, ok, resume.MaxAttempts)
	}
	if _, ok := readTripleObject(entity, vocabulary.TurnTimeStarted); !ok {
		t.Fatal("turn.time.started missing after live stall abandonment")
	}
	if _, ok := readTripleObject(entity, vocabulary.TurnTimeEnded); !ok {
		t.Fatal("turn.time.ended missing after live stall abandonment")
	}
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestIntegrationLiveStall_DuplicateAfterArtifactSightingAndBothCommitOrders(t *testing.T) {
	now := time.Now().UTC()
	f := startLiveStallFixture(t, func() time.Time { return now })
	// Ack re-triggered interpreting messages so the turn remains genuinely stranded for the next revisit.
	f.ackStageConsumer(t, vocabulary.PhaseInterpreting)

	t.Run("duplicate after artifact-only sighting spends no extra attempt until due", func(t *testing.T) {
		acc := f.acceptTurn(t, "act-art-dup")
		_, _ = f.recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseInterpreting)
		_, _ = f.recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseAdjudicating)
		// Land the adjudicator artifact so the turn is artifact-present with no queued work.
		verdictTriple := message.Triple{
			Subject:   acc.TurnEntityID,
			Predicate: vocabulary.TurnVerdictRef.String(),
			Object:    "obj://SEMMACHINA_CONTENT/turn/" + acc.TurnID + "/verdict",
			Source:    "stall-fixture",
			Timestamp: now,
		}
		if _, err := f.store.Reconcile(t.Context(), projectioncontract.TurnVerdict, acc.TurnEntityID, []message.Triple{verdictTriple}); err != nil {
			t.Fatalf("land verdict ref: %v", err)
		}

		const revisit = 30 * time.Second
		// Sighting 1 lands attempts=1, cap=2.
		out, err := f.reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAdjudicating, revisit)
		if err != nil || out != resume.StallOutcomeRevisit {
			t.Fatalf("sighting 1 = (%v, %v), want (Revisit, nil)", out, err)
		}
		// Early duplicate 5s later must NOT increment attempts.
		now = now.Add(5 * time.Second)
		out, err = f.reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAdjudicating, revisit)
		if err != nil || out != resume.StallOutcomeRevisit {
			t.Fatalf("early duplicate = (%v, %v), want (Revisit, nil)", out, err)
		}
		ent, err := f.store.GetEntity(t.Context(), acc.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntity: %v", err)
		}
		if attempts, err := payload.ResumeAttemptsFromTriples(ent.Triples); err != nil || attempts != 1 {
			t.Fatalf("attempts after early duplicate = (%d, %v), want (1, nil)", attempts, err)
		}

		// Due revisit at +30s increments attempts to 2.
		now = now.Add(25 * time.Second)
		out, err = f.reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAdjudicating, revisit)
		if err != nil || out != resume.StallOutcomeRevisit {
			t.Fatalf("due revisit = (%v, %v), want (Revisit, nil)", out, err)
		}
		ent, _ = f.store.GetEntity(t.Context(), acc.TurnEntityID)
		if attempts, err := payload.ResumeAttemptsFromTriples(ent.Triples); err != nil || attempts != 2 {
			t.Fatalf("attempts after due revisit = (%d, %v), want (2, nil)", attempts, err)
		}
	})

	t.Run("stage advance before fenced abandonment is preserved", func(t *testing.T) {
		acc := f.acceptTurn(t, "act-race-stage-first")
		_, revAtAccepted, err := f.store.GetEntityExact(t.Context(), acc.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntityExact: %v", err)
		}
		if _, err := f.recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseInterpreting); err != nil {
			t.Fatalf("Advance(interpreting): %v", err)
		}
		_, err = f.recorder.FailAt(t.Context(), acc.TurnID, acc.TurnEntityID,
			vocabulary.PhaseAccepted, revAtAccepted, vocabulary.FailureTurnStranded, content.Ref{})
		var mutErr *projection.MutationError
		if !errors.As(err, &mutErr) || mutErr.Kind != projection.MutationRevisionConflict {
			t.Fatalf("FailAt after stage advance = %v, want MutationRevisionConflict", err)
		}
		phase, err := f.recorder.Current(t.Context(), acc.TurnEntityID)
		if err != nil || phase != vocabulary.PhaseInterpreting {
			t.Fatalf("phase = (%q, %v), want interpreting", phase, err)
		}
	})

	t.Run("abandonment before concurrent stage advance preserves winning terminal facts", func(t *testing.T) {
		acc := f.acceptTurn(t, "act-race-abandon-first")
		_, revAtAccepted, err := f.store.GetEntityExact(t.Context(), acc.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntityExact: %v", err)
		}
		endedAt := now.Add(10 * time.Second).UTC().Format(time.RFC3339Nano)
		now = now.Add(10 * time.Second)
		if _, err := f.recorder.FailAt(t.Context(), acc.TurnID, acc.TurnEntityID,
			vocabulary.PhaseAccepted, revAtAccepted, vocabulary.FailureTurnStranded, content.Ref{}); err != nil {
			t.Fatalf("FailAt: %v", err)
		}
		// Late stage Advance sees failed and declines without overwriting failure or end time.
		tr, err := f.recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseInterpreting)
		if err != nil || tr.Outcome != turn.OutcomeDeclined {
			t.Fatalf("late stage Advance = (%+v, %v), want declined", tr, err)
		}
		ent, _ := f.store.GetEntity(t.Context(), acc.TurnEntityID)
		if got, _ := readTripleObject(ent, vocabulary.TurnTimeEnded); got != endedAt {
			t.Fatalf("turn.time.ended = %v, want %s", got, endedAt)
		}
	})

	t.Run("stale post-completion notification acks harmlessly", func(t *testing.T) {
		acc := f.acceptTurn(t, "act-stale-done")
		for _, ph := range []vocabulary.TurnPhase{
			vocabulary.PhaseInterpreting, vocabulary.PhaseAdjudicating,
			vocabulary.PhaseApplying, vocabulary.PhaseCompanion,
			vocabulary.PhaseNarrating, vocabulary.PhaseComplete,
		} {
			if _, err := f.recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, ph); err != nil {
				t.Fatalf("Advance(%s): %v", ph, err)
			}
		}
		out, err := f.reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAdjudicating, 30*time.Second)
		if err != nil || out != resume.StallOutcomeDone {
			t.Fatalf("post-completion stall check = (%v, %v), want (Done, nil)", out, err)
		}
	})
}

type failPlayerPointerStore struct {
	*graphio.Store
	playerID          string
	failPointer       atomic.Bool
	beforeReconcileAt func(target projectioncontract.Target, entityID string, rev uint64)
}

func (s *failPlayerPointerStore) Reconcile(
	ctx context.Context, target projectioncontract.Target, entityID string, desired []message.Triple,
) (*graph.EntityState, error) {
	st, _, err := s.ReconcileAt(ctx, target, entityID, 0, desired)
	return st, err
}

func (s *failPlayerPointerStore) ReconcileAt(
	ctx context.Context, target projectioncontract.Target, entityID string, expectedRevision uint64, desired []message.Triple,
) (*graph.EntityState, uint64, error) {
	if s.beforeReconcileAt != nil {
		fn := s.beforeReconcileAt
		s.beforeReconcileAt = nil
		fn(target, entityID, expectedRevision)
	}
	if s.failPointer.Load() && entityID == s.playerID && target == projectioncontract.PlayerResolvedTurn {
		return nil, 0, errors.New("injected player resolved-pointer failure")
	}
	return s.Store.ReconcileAt(ctx, target, entityID, expectedRevision, desired)
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestIntegrationLiveStall_StrandedPointerRepairOnRedeliveryPreservesTerminalFacts(t *testing.T) {
	now := time.Now().UTC()
	f := startLiveStallFixture(t, func() time.Time { return now })
	// Ack re-triggered interpreting messages so the turn remains genuinely stranded for the next revisit.
	f.ackStageConsumer(t, vocabulary.PhaseInterpreting)

	wrapped := &failPlayerPointerStore{Store: f.store, playerID: f.playerID}
	recorder, err := turn.NewRecorder(wrapped, f.content, f.identity, turn.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("turn.NewRecorder: %v", err)
	}
	reconciler, err := resume.NewReconciler(f.store, f.harness.Client, recorder, f.content, f.queues, f.campaignID,
		resume.WithMaxAttempts(1), resume.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}

	acc, err := recorder.Accept(t.Context(), &payload.PlayerAction{
		ActionID:   "act-ptr-repair",
		PlayerID:   f.playerID,
		CampaignID: f.campaignID,
		SceneID:    f.sceneID,
		Text:       "I inspect the hinges.",
		ArrivedAt:  now,
		Channel:    payload.ChannelBinding{Adapter: vocabulary.AdapterWebSocket, ReplyTo: "conn-1"},
	})
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}

	// Spend attempt 1 (re-triggers interpreting; ackStageConsumer drains it).
	const revisit = 30 * time.Second
	if out, err := reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAccepted, revisit); err != nil || out != resume.StallOutcomeRevisit {
		t.Fatalf("attempt 1 = (%v, %v), want (Revisit, nil)", out, err)
	}
	// Wait for ackStageConsumer to acknowledge the re-triggered interpreting message.
	waitDrain := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitDrain) {
		pending, pErr := f.queues.Pending(t.Context())
		if pErr == nil && pending[acc.TurnEntityID] == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// On due revisit, inject player.turn.resolved failure after terminal failed commit.
	now = now.Add(revisit)
	endedAt := now.UTC().Format(time.RFC3339Nano)
	wrapped.failPointer.Store(true)
	out, err := reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAccepted, revisit)
	if err == nil || out != resume.StallOutcomeRevisit {
		t.Fatalf("abandonment with pointer failure = (%v, %v), want (Revisit, error)", out, err)
	}

	// Verify turn is already failed with endedAt, while player.turn.resolved is still absent.
	turnEnt, _ := f.store.GetEntity(t.Context(), acc.TurnEntityID)
	if got, _ := readTripleObject(turnEnt, vocabulary.TurnPhaseCurrent); got != string(vocabulary.PhaseFailed) {
		t.Fatalf("turn phase = %v, want failed", got)
	}
	if got, _ := readTripleObject(turnEnt, vocabulary.TurnTimeEnded); got != endedAt {
		t.Fatalf("turn.time.ended = %v, want %s", got, endedAt)
	}
	playerEnt, _ := f.store.GetEntity(t.Context(), f.playerID)
	if resolved, _ := turn.ResolvedTurns(playerEnt); len(resolved) != 0 {
		t.Fatalf("player.turn.resolved before repair = %v, want empty", resolved)
	}

	// Redelivery after pointer store recovers repairs player.turn.resolved and acks, preserving endedAt.
	now = now.Add(revisit)
	wrapped.failPointer.Store(false)
	out, err = reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAccepted, revisit)
	if err != nil || out != resume.StallOutcomeDone {
		t.Fatalf("redelivery repair = (%v, %v), want (Done, nil)", out, err)
	}
	playerEnt, _ = f.store.GetEntity(t.Context(), f.playerID)
	if resolved, _ := turn.ResolvedTurns(playerEnt); len(resolved) != 1 || resolved[0] != acc.TurnEntityID {
		t.Fatalf("player.turn.resolved after repair = %v, want [%s]", resolved, acc.TurnEntityID)
	}
	turnEnt, _ = f.store.GetEntity(t.Context(), acc.TurnEntityID)
	if got, _ := readTripleObject(turnEnt, vocabulary.TurnTimeEnded); got != endedAt {
		t.Fatalf("turn.time.ended after repair = %v, want preserved %s", got, endedAt)
	}
}

type hookedDetailStore struct {
	*content.Store
	beforePut func(turnEntityID string, detail *content.FailureDetail)
}

func (s *hookedDetailStore) PutFailureDetail(
	ctx context.Context, turnEntityID string, detail *content.FailureDetail,
) (content.Ref, error) {
	if s.beforePut != nil {
		fn := s.beforePut
		s.beforePut = nil
		fn(turnEntityID, detail)
	}
	return s.Store.PutFailureDetail(ctx, turnEntityID, detail)
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestIntegrationLiveStall_CompetingFailureDetailsPreserveWinningExplanationInBothOrders(t *testing.T) {
	now := time.Now().UTC()
	f := startLiveStallFixture(t, func() time.Time { return now })
	f.ackStageConsumer(t, vocabulary.PhaseInterpreting)

	drainPending := func(t *testing.T, turnEntityID string) {
		t.Helper()
		wait := time.Now().Add(5 * time.Second)
		for time.Now().Before(wait) {
			pending, err := f.queues.Pending(t.Context())
			if err == nil && pending[turnEntityID] == 0 {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("pending stage trigger for %s did not drain", turnEntityID)
	}

	const revisit = 30 * time.Second

	t.Run("persona failure wins while paused abandonment writes stranded detail afterward", func(t *testing.T) {
		acc := f.acceptTurn(t, "act-detail-race-persona-wins")
		hookedDetails := &hookedDetailStore{Store: f.content}
		reconciler, err := resume.NewReconciler(f.store, f.harness.Client, f.recorder, hookedDetails, f.queues, f.campaignID,
			resume.WithMaxAttempts(1), resume.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatalf("NewReconciler: %v", err)
		}

		// Exhaust the single recovery attempt so the next due revisit attempts abandonFenced.
		if out, err := reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAccepted, revisit); err != nil || out != resume.StallOutcomeRevisit {
			t.Fatalf("attempt 1 = (%v, %v), want (Revisit, nil)", out, err)
		}
		drainPending(t, acc.TurnEntityID)

		// Pause abandonFenced AFTER it read the turn revision and BEFORE it stores its
		// turn-stranded explanation; let persona.RecordLoopFailed commit its failure first.
		const personaErrText = "provider returned 503 during adjudication"
		hookedDetails.beforePut = func(turnEntityID string, _ *content.FailureDetail) {
			if turnEntityID != acc.TurnEntityID {
				return
			}
			pID := persona.Identity{
				TurnID:       acc.TurnID,
				TurnEntityID: acc.TurnEntityID,
				ActionID:     "act-detail-race-persona-wins",
				SceneID:      f.sceneID,
			}
			if _, pErr := persona.RecordLoopFailed(t.Context(), f.recorder, f.content, pID, persona.LoopFailure{
				Role:       persona.RoleAdjudicator,
				LoopID:     "adjudicator-" + acc.TurnID,
				Reason:     "model_error",
				Iterations: 1,
				LastError:  personaErrText,
			}); pErr != nil {
				t.Errorf("concurrent RecordLoopFailed: %v", pErr)
			}
		}

		now = now.Add(revisit)
		out, err := reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAccepted, revisit)
		if err != nil || out != resume.StallOutcomeDone {
			t.Fatalf("losing abandonFenced after competing terminal = (%v, %v), want (Done, nil)", out, err)
		}

		ent, err := f.store.GetEntity(t.Context(), acc.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntity: %v", err)
		}
		if reason, _ := readTripleObject(ent, vocabulary.TurnFailureReason); reason != string(vocabulary.FailurePersonaLoopFailed) {
			t.Fatalf("turn.failure.reason = %v, want %s", reason, vocabulary.FailurePersonaLoopFailed)
		}
		refText, _ := readTripleObject(ent, vocabulary.TurnFailureRef)
		ref, err := content.ParseRef(fmt.Sprint(refText))
		if err != nil || ref.IsZero() {
			t.Fatalf("turn.failure.ref = %v, err=%v", refText, err)
		}
		detail, err := f.content.GetFailureDetail(t.Context(), ref)
		if err != nil {
			t.Fatalf("GetFailureDetail(%s): %v", ref, err)
		}
		if detail.Reason != vocabulary.FailurePersonaLoopFailed || !strings.Contains(detail.Message, personaErrText) {
			t.Fatalf("winning failure detail overwritten: got reason=%q message=%q, want %q containing %q",
				detail.Reason, detail.Message, vocabulary.FailurePersonaLoopFailed, personaErrText)
		}
	})

	t.Run("abandonment wins while paused persona failure writes loop detail afterward", func(t *testing.T) {
		acc := f.acceptTurn(t, "act-detail-race-stranded-wins")
		reconciler, err := resume.NewReconciler(f.store, f.harness.Client, f.recorder, f.content, f.queues, f.campaignID,
			resume.WithMaxAttempts(1), resume.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatalf("NewReconciler: %v", err)
		}

		if out, err := reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAccepted, revisit); err != nil || out != resume.StallOutcomeRevisit {
			t.Fatalf("attempt 1 = (%v, %v), want (Revisit, nil)", out, err)
		}
		drainPending(t, acc.TurnEntityID)

		now = now.Add(revisit)
		hookedPersonaDetails := &hookedDetailStore{Store: f.content}
		hookedPersonaDetails.beforePut = func(turnEntityID string, _ *content.FailureDetail) {
			if turnEntityID != acc.TurnEntityID {
				return
			}
			if out, aErr := reconciler.ReconcileTurn(t.Context(), acc.TurnEntityID, vocabulary.PhaseAccepted, revisit); aErr != nil || out != resume.StallOutcomeDone {
				t.Errorf("concurrent abandonFenced = (%v, %v), want (Done, nil)", out, aErr)
			}
		}

		pID := persona.Identity{
			TurnID:       acc.TurnID,
			TurnEntityID: acc.TurnEntityID,
			ActionID:     "act-detail-race-stranded-wins",
			SceneID:      f.sceneID,
		}
		tr, err := persona.RecordLoopFailed(t.Context(), f.recorder, hookedPersonaDetails, pID, persona.LoopFailure{
			Role:       persona.RoleAdjudicator,
			LoopID:     "adjudicator-" + acc.TurnID,
			Reason:     "model_error",
			Iterations: 1,
			LastError:  "late losing persona error",
		})
		if err != nil || tr.Outcome != turn.OutcomeDeclined {
			t.Fatalf("late RecordLoopFailed = (%+v, %v), want declined", tr, err)
		}

		ent, err := f.store.GetEntity(t.Context(), acc.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntity: %v", err)
		}
		if reason, _ := readTripleObject(ent, vocabulary.TurnFailureReason); reason != string(vocabulary.FailureTurnStranded) {
			t.Fatalf("turn.failure.reason = %v, want %s", reason, vocabulary.FailureTurnStranded)
		}
		refText, _ := readTripleObject(ent, vocabulary.TurnFailureRef)
		ref, err := content.ParseRef(fmt.Sprint(refText))
		if err != nil || ref.IsZero() {
			t.Fatalf("turn.failure.ref = %v, err=%v", refText, err)
		}
		detail, err := f.content.GetFailureDetail(t.Context(), ref)
		if err != nil {
			t.Fatalf("GetFailureDetail(%s): %v", ref, err)
		}
		if detail.Reason != vocabulary.FailureTurnStranded || !strings.Contains(detail.Message, "recovery passes") {
			t.Fatalf("winning stranded detail overwritten: got reason=%q message=%q", detail.Reason, detail.Message)
		}
	})
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestIntegrationLiveStall_RepairResolvedPointerPreservesInterveningResolvedTurnB(t *testing.T) {
	now := time.Now().UTC()
	f := startLiveStallFixture(t, func() time.Time { return now })
	f.ackStageConsumer(t, vocabulary.PhaseInterpreting)

	wrapped := &failPlayerPointerStore{Store: f.store, playerID: f.playerID}
	wrappedRec, err := turn.NewRecorder(wrapped, f.content, f.identity, turn.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("turn.NewRecorder: %v", err)
	}
	reconciler, err := resume.NewReconciler(f.store, f.harness.Client, wrappedRec, f.content, f.queues, f.campaignID,
		resume.WithMaxAttempts(1), resume.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}

	// Accept Turn A and fail it with an injected player.turn.resolved write failure.
	accA, err := wrappedRec.Accept(t.Context(), &payload.PlayerAction{
		ActionID:   "act-race-ptr-a",
		PlayerID:   f.playerID,
		CampaignID: f.campaignID,
		SceneID:    f.sceneID,
		Text:       "Turn A action.",
		ArrivedAt:  now,
		Channel:    payload.ChannelBinding{Adapter: vocabulary.AdapterWebSocket, ReplyTo: "conn-1"},
	})
	if err != nil {
		t.Fatalf("Accept(A): %v", err)
	}
	wrapped.failPointer.Store(true)
	if _, err := wrappedRec.Fail(t.Context(), accA.TurnID, accA.TurnEntityID, vocabulary.FailureTurnStranded, content.Ref{}); err == nil {
		t.Fatal("expected injected resolved-pointer failure on Turn A")
	}
	wrapped.failPointer.Store(false)

	// On redelivery of Turn A's stall check, pause right before ReconcileAt(PlayerResolvedTurn)
	// and let Turn B accept + resolve and Turn C accept.
	var accB, accC turn.Acceptance
	wrapped.beforeReconcileAt = func(target projectioncontract.Target, entityID string, _ uint64) {
		if target != projectioncontract.PlayerResolvedTurn || entityID != f.playerID {
			return
		}
		now = now.Add(5 * time.Second)
		var bErr error
		accB, bErr = f.recorder.Accept(t.Context(), &payload.PlayerAction{
			ActionID:   "act-race-ptr-b",
			PlayerID:   f.playerID,
			CampaignID: f.campaignID,
			SceneID:    f.sceneID,
			Text:       "Turn B action.",
			ArrivedAt:  now,
			Channel:    payload.ChannelBinding{Adapter: vocabulary.AdapterWebSocket, ReplyTo: "conn-1"},
		})
		if bErr != nil {
			t.Errorf("Accept(B): %v", bErr)
			return
		}
		now = now.Add(5 * time.Second)
		if _, bErr = f.recorder.Fail(t.Context(), accB.TurnID, accB.TurnEntityID, vocabulary.FailureEffectInvalid, content.Ref{}); bErr != nil {
			t.Errorf("Fail(B): %v", bErr)
			return
		}
		now = now.Add(5 * time.Second)
		accC, bErr = f.recorder.Accept(t.Context(), &payload.PlayerAction{
			ActionID:   "act-race-ptr-c",
			PlayerID:   f.playerID,
			CampaignID: f.campaignID,
			SceneID:    f.sceneID,
			Text:       "Turn C action.",
			ArrivedAt:  now,
			Channel:    payload.ChannelBinding{Adapter: vocabulary.AdapterWebSocket, ReplyTo: "conn-1"},
		})
		if bErr != nil {
			t.Errorf("Accept(C): %v", bErr)
		}
	}

	out, err := reconciler.ReconcileTurn(t.Context(), accA.TurnEntityID, vocabulary.PhaseAccepted, 30*time.Second)
	if err != nil || out != resume.StallOutcomeDone {
		t.Fatalf("redelivery ReconcileTurn(A) = (%v, %v), want (Done, nil)", out, err)
	}

	playerEnt, err := f.store.GetEntity(t.Context(), f.playerID)
	if err != nil {
		t.Fatalf("GetEntity(player): %v", err)
	}
	if resolved, _ := turn.ResolvedTurns(playerEnt); len(resolved) != 1 || resolved[0] != accB.TurnEntityID {
		t.Fatalf("player.turn.resolved = %v, want Turn B (%s) preserved", resolved, accB.TurnEntityID)
	}
	if held, _ := turn.HeldTurns(playerEnt); len(held) != 1 || held[0] != accC.TurnEntityID {
		t.Fatalf("player.turn.current = %v, want Turn C (%s)", held, accC.TurnEntityID)
	}
}
