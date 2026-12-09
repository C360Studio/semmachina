package resume_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"

	"github.com/c360studio/semmachina/internal/resume"
	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

var stallTestTime = time.Date(2026, 7, 28, 9, 15, 30, 0, time.UTC)

func turnEntityWith(id string, phase vocabulary.TurnPhase, extras ...message.Triple) *graph.EntityState {
	triples := []message.Triple{{
		Subject:   id,
		Predicate: vocabulary.TurnPhaseCurrent.String(),
		Object:    string(phase),
		Source:    "turn-recorder",
		Timestamp: stallTestTime,
	}}
	triples = append(triples, extras...)
	return &graph.EntityState{ID: id, Triples: triples}
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestReconcileTurn_DuplicateAfterArtifactOnlySightingSpendsNoExtraAttemptUntilDue(t *testing.T) {
	now := stallTestTime
	turnID := testTurnPrefix + ".turn-1"
	turns := &fakeTurns{
		exact: map[string]*graph.EntityState{
			turnID: turnEntityWith(turnID, vocabulary.PhaseAdjudicating, message.Triple{
				Subject:   turnID,
				Predicate: vocabulary.TurnVerdictRef.String(),
				Object:    "obj://SEMMACHINA_CONTENT/turn/turn-1/verdict",
				Source:    "verdict",
				Timestamp: stallTestTime,
			}),
		},
		revs: map[string]uint64{turnID: 1},
	}
	pub := &fakePublisher{}
	failer := &fakeFailer{}
	reconciler, err := resume.NewReconciler(
		turns, pub, failer, &fakeDetails{}, &fakeQueued{}, testCampaignID,
		resume.WithMaxAttempts(2),
		resume.WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}

	const revisit = 30 * time.Second

	// First check records sighting 1 (artifact present -> publishes nothing).
	outcome, err := reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, revisit)
	if err != nil || outcome != resume.StallOutcomeRevisit {
		t.Fatalf("first check = (%v, %v), want (Revisit, nil)", outcome, err)
	}
	if len(turns.merges) != 1 || len(pub.sent) != 0 || len(failer.failures) != 0 {
		t.Fatalf("after first sighting: merges=%d sent=%d failures=%d", len(turns.merges), len(pub.sent), len(failer.failures))
	}

	// Early duplicate delivery 5s later must NOT spend a second attempt.
	now = now.Add(5 * time.Second)
	outcome, err = reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, revisit)
	if err != nil || outcome != resume.StallOutcomeRevisit {
		t.Fatalf("early duplicate = (%v, %v), want (Revisit, nil)", outcome, err)
	}
	if len(turns.merges) != 1 || len(pub.sent) != 0 || len(failer.failures) != 0 {
		t.Fatalf("early duplicate spent extra work: merges=%d sent=%d failures=%d", len(turns.merges), len(pub.sent), len(failer.failures))
	}

	// Due revisit at +30s makes progress (records sighting 2).
	now = now.Add(25 * time.Second)
	outcome, err = reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, revisit)
	if err != nil || outcome != resume.StallOutcomeRevisit {
		t.Fatalf("due revisit = (%v, %v), want (Revisit, nil)", outcome, err)
	}
	if len(turns.merges) != 2 {
		t.Fatalf("due revisit merges = %d, want 2", len(turns.merges))
	}

	// Next due revisit at +30s exhausts budget (2/2) and abandons with turn-stranded.
	now = now.Add(revisit)
	outcome, err = reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, revisit)
	if err != nil || outcome != resume.StallOutcomeDone {
		t.Fatalf("exhaustion revisit = (%v, %v), want (Done, nil)", outcome, err)
	}
	if len(failer.failures) != 1 || failer.failures[0].reason != vocabulary.FailureTurnStranded {
		t.Fatalf("failures = %+v, want 1 turn-stranded failure", failer.failures)
	}
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestReconcileTurn_StalePhaseQueuedWorkQueueErrorAndStrandedPointerRepair(t *testing.T) {
	turnID := testTurnPrefix + ".turn-2"

	t.Run("stale phase notification acks harmlessly", func(t *testing.T) {
		turns := &fakeTurns{
			exact: map[string]*graph.EntityState{turnID: turnEntityWith(turnID, vocabulary.PhaseNarrating)},
			revs:  map[string]uint64{turnID: 2},
		}
		reconciler, _ := resume.NewReconciler(turns, &fakePublisher{}, &fakeFailer{}, &fakeDetails{}, &fakeQueued{}, testCampaignID)
		outcome, err := reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, 30*time.Second)
		if err != nil || outcome != resume.StallOutcomeDone {
			t.Fatalf("stale phase = (%v, %v), want (Done, nil)", outcome, err)
		}
		if len(turns.merges) != 0 {
			t.Fatalf("stale phase mutated turn: merges=%d", len(turns.merges))
		}
	})

	t.Run("failed queue read retries and spends no attempt", func(t *testing.T) {
		turns := &fakeTurns{
			exact: map[string]*graph.EntityState{turnID: turnEntityWith(turnID, vocabulary.PhaseAdjudicating)},
			revs:  map[string]uint64{turnID: 1},
		}
		queued := &fakeQueued{pendingErr: errors.New("broker timeout")}
		reconciler, _ := resume.NewReconciler(turns, &fakePublisher{}, &fakeFailer{}, &fakeDetails{}, queued, testCampaignID)
		outcome, err := reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, 30*time.Second)
		if err == nil || outcome != resume.StallOutcomeRevisit {
			t.Fatalf("queue error = (%v, %v), want (Revisit, non-nil err)", outcome, err)
		}
		if len(turns.merges) != 0 {
			t.Fatalf("queue error spent attempt: merges=%d", len(turns.merges))
		}
	})

	t.Run("queued work leaves turn alone and revisits", func(t *testing.T) {
		turns := &fakeTurns{
			exact: map[string]*graph.EntityState{turnID: turnEntityWith(turnID, vocabulary.PhaseAdjudicating)},
			revs:  map[string]uint64{turnID: 1},
		}
		pub := &fakePublisher{}
		queued := &fakeQueued{pending: map[string]int{turnID: 1}}
		reconciler, _ := resume.NewReconciler(turns, pub, &fakeFailer{}, &fakeDetails{}, queued, testCampaignID)
		outcome, err := reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, 30*time.Second)
		if err != nil || outcome != resume.StallOutcomeRevisit {
			t.Fatalf("queued work = (%v, %v), want (Revisit, nil)", outcome, err)
		}
		if len(turns.merges) != 0 || len(pub.sent) != 0 {
			t.Fatalf("queued work spent attempt or published: merges=%d sent=%d", len(turns.merges), len(pub.sent))
		}
	})

	t.Run("redelivery after stranded failure repairs resolved pointer and retries failed repair", func(t *testing.T) {
		turns := &fakeTurns{
			exact: map[string]*graph.EntityState{
				turnID: turnEntityWith(turnID, vocabulary.PhaseFailed, message.Triple{
					Subject:   turnID,
					Predicate: vocabulary.TurnFailureReason.String(),
					Object:    string(vocabulary.FailureTurnStranded),
					Source:    "turn-recorder",
					Timestamp: stallTestTime,
				}),
			},
			revs: map[string]uint64{turnID: 3},
		}
		failer := &fakeFailer{repairErr: errors.New("player store down")}
		reconciler, _ := resume.NewReconciler(turns, &fakePublisher{}, failer, &fakeDetails{}, &fakeQueued{}, testCampaignID)

		outcome, err := reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, 30*time.Second)
		if err == nil || outcome != resume.StallOutcomeRevisit {
			t.Fatalf("failed repair = (%v, %v), want (Revisit, err)", outcome, err)
		}
		if len(failer.repairs) != 1 {
			t.Fatalf("repair attempts = %d, want 1", len(failer.repairs))
		}

		failer.repairErr = nil
		outcome, err = reconciler.ReconcileTurn(t.Context(), turnID, vocabulary.PhaseAdjudicating, 30*time.Second)
		if err != nil || outcome != resume.StallOutcomeDone {
			t.Fatalf("succeeded repair = (%v, %v), want (Done, nil)", outcome, err)
		}
		if len(failer.repairs) != 2 {
			t.Fatalf("repair attempts = %d, want 2", len(failer.repairs))
		}
	})
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestStallWatcher_HandleTerminatesMalformedAndValidatesSubject(t *testing.T) {
	reconciler, _ := resume.NewReconciler(&fakeTurns{}, &fakePublisher{}, &fakeFailer{}, &fakeDetails{}, &fakeQueued{}, testCampaignID)
	watcher, err := resume.NewStallWatcher(stubStallConsumer{}, reconciler)
	if err != nil {
		t.Fatalf("NewStallWatcher: %v", err)
	}
	badPayloads := [][]byte{
		[]byte("not json"),
		[]byte(`{"entity_id":""}`),
		[]byte(`{"entity_id":"` + testTurnPrefix + `turn-1","subject":"semmachina.turn.stalled.complete"}`),
	}
	for _, raw := range badPayloads {
		err := watcher.Handle(t.Context(), raw)
		var perm *natsclient.PermanentDeliveryError
		if !errors.As(err, &perm) {
			t.Fatalf("Handle(%s) = %v, want PermanentDeliveryError", string(raw), err)
		}
	}

	// Valid payload for absent turn acks cleanly.
	subject, _ := rulepack.StallSubjectForPhase(vocabulary.PhaseAdjudicating)
	body, _ := json.Marshal(map[string]string{
		"entity_id": testTurnPrefix + ".turn-missing",
		"subject":   subject,
	})
	if err := watcher.Handle(t.Context(), body); err != nil {
		t.Fatalf("Handle(missing turn) = %v, want nil", err)
	}
}

type stubStallConsumer struct{}

func (stubStallConsumer) ConsumeDurable(
	_ context.Context, _ natsclient.StreamConsumerConfig, _ time.Duration, _ func(context.Context, []byte) error,
) error {
	return nil
}
