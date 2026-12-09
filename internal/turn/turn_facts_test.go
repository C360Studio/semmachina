package turn_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/projection"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/turn"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: turn-sequencing / Turn timing, failing persona loop, and cap facts are graph predicates
func TestRecorder_PreservesStartTimeAcrossPhasesAndEndTimeAcrossDuplicateTerminals(t *testing.T) {
	now := testTime
	store := newFakeStore()
	recorder, err := turn.NewRecorder(store, newFakeActions(store.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}

	acc, err := recorder.Accept(t.Context(), testAction())
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	startedAt := now.UTC().Format(time.RFC3339Nano)

	now = now.Add(5 * time.Second)
	for _, phase := range []vocabulary.TurnPhase{
		vocabulary.PhaseInterpreting, vocabulary.PhaseAdjudicating,
		vocabulary.PhaseApplying, vocabulary.PhaseCompanion, vocabulary.PhaseNarrating,
	} {
		if _, err := recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, phase); err != nil {
			t.Fatalf("Advance(%s): %v", phase, err)
		}
		now = now.Add(2 * time.Second)
	}

	endedAt := now.UTC().Format(time.RFC3339Nano)
	if _, err := recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseComplete); err != nil {
		t.Fatalf("Advance(complete): %v", err)
	}

	// Duplicate terminal delivery at a later clock instant must preserve original endedAt.
	now = now.Add(30 * time.Second)
	tr, err := recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseComplete)
	if err != nil {
		t.Fatalf("duplicate Advance(complete): %v", err)
	}
	if tr.Outcome != turn.OutcomeDeclined {
		t.Fatalf("duplicate terminal outcome = %q, want %q", tr.Outcome, turn.OutcomeDeclined)
	}

	entity, err := store.GetEntity(t.Context(), acc.TurnEntityID)
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	if got := objectsFor(entity, vocabulary.TurnTimeStarted); len(got) != 1 || got[0] != startedAt {
		t.Fatalf("turn.time.started = %v, want [%s]", got, startedAt)
	}
	if got := objectsFor(entity, vocabulary.TurnTimeEnded); len(got) != 1 || got[0] != endedAt {
		t.Fatalf("turn.time.ended = %v, want [%s]", got, endedAt)
	}
}

// spec: turn-sequencing / Turn timing, failing persona loop, and cap facts are graph predicates
func TestRecorder_FailLoopProjectsZeroIterationsAndCap(t *testing.T) {
	store := newFakeStore()
	recorder := newRecorder(t, store)
	acc, err := recorder.Accept(t.Context(), testAction())
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	tr, err := recorder.FailLoop(t.Context(), acc.TurnID, acc.TurnEntityID,
		vocabulary.FailurePersonaLoopFailed, content.Ref{}, payload.TurnLoopFailure{
			LoopID: "loop-zero-1", Iterations: 0, Cap: 3,
		})
	if err != nil {
		t.Fatalf("FailLoop: %v", err)
	}
	if tr.Phase != vocabulary.PhaseFailed || tr.Outcome != turn.OutcomeAdvanced {
		t.Fatalf("FailLoop transition = %+v, want failed/advanced", tr)
	}
	entity, err := store.GetEntity(t.Context(), acc.TurnEntityID)
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	if got := objectsFor(entity, vocabulary.TurnLoopID); len(got) != 1 || got[0] != "loop-zero-1" {
		t.Fatalf("turn.loop.id = %v, want [loop-zero-1]", got)
	}
	if got := objectsFor(entity, vocabulary.TurnLoopIterations); len(got) != 1 || got[0] != 0 {
		t.Fatalf("turn.loop.iterations = %v, want [0]", got)
	}
	if got := objectsFor(entity, vocabulary.TurnLoopCap); len(got) != 1 || got[0] != 3 {
		t.Fatalf("turn.loop.cap = %v, want [3]", got)
	}
	if got := objectsFor(entity, vocabulary.TurnTimeEnded); len(got) != 1 {
		t.Fatalf("turn.time.ended = %v, want 1 timestamp", got)
	}
}

type hookedStore struct {
	*fakeStore
	beforeReconcileAt func(target projectioncontract.Target, entityID string, rev uint64)
}

func (s *hookedStore) ReconcileAt(
	ctx context.Context,
	target projectioncontract.Target,
	entityID string,
	expectedRevision uint64,
	triples []message.Triple,
) (*graph.EntityState, error) {
	if s.beforeReconcileAt != nil {
		fn := s.beforeReconcileAt
		s.beforeReconcileAt = nil
		fn(target, entityID, expectedRevision)
	}
	return s.fakeStore.ReconcileAt(ctx, target, entityID, expectedRevision, triples)
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestRecorder_SymmetricRevisionFencePreservesWinningTerminalInBothOrders(t *testing.T) {
	t.Run("stage advances before fenced abandonment", func(t *testing.T) {
		store := newFakeStore()
		recorder := newRecorder(t, store)
		acc, err := recorder.Accept(t.Context(), testAction())
		if err != nil {
			t.Fatalf("Accept: %v", err)
		}
		_, revAtAccepted, err := store.GetEntityExact(t.Context(), acc.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntityExact: %v", err)
		}
		// Stage advances out of accepted before FailAt commits.
		if _, err := recorder.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseInterpreting); err != nil {
			t.Fatalf("Advance(interpreting): %v", err)
		}
		_, err = recorder.FailAt(t.Context(), acc.TurnID, acc.TurnEntityID,
			vocabulary.PhaseAccepted, revAtAccepted, vocabulary.FailureTurnStranded, content.Ref{})
		var mutErr *projection.MutationError
		if !errors.As(err, &mutErr) || mutErr.Kind != projection.MutationRevisionConflict {
			t.Fatalf("FailAt err = %v, want MutationRevisionConflict", err)
		}
		phase, err := recorder.Current(t.Context(), acc.TurnEntityID)
		if err != nil || phase != vocabulary.PhaseInterpreting {
			t.Fatalf("phase after refused FailAt = (%q, %v), want interpreting", phase, err)
		}
	})

	t.Run("abandonment commits before concurrent stage advance", func(t *testing.T) {
		now := testTime
		base := newFakeStore()
		hooked := &hookedStore{fakeStore: base}
		stageRec, err := turn.NewRecorder(hooked, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatalf("NewRecorder(stage): %v", err)
		}
		abandonRec, err := turn.NewRecorder(base, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatalf("NewRecorder(abandon): %v", err)
		}
		acc, err := abandonRec.Accept(t.Context(), testAction())
		if err != nil {
			t.Fatalf("Accept: %v", err)
		}
		_, revAtAccepted, err := base.GetEntityExact(t.Context(), acc.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntityExact: %v", err)
		}

		endedAt := now.Add(10 * time.Second).UTC().Format(time.RFC3339Nano)
		// Between stageRec's GetEntityExact and ReconcileAt, abandonment commits failed.
		hooked.beforeReconcileAt = func(target projectioncontract.Target, entityID string, _ uint64) {
			if target == projectioncontract.TurnPhaseState && entityID == acc.TurnEntityID {
				now = now.Add(10 * time.Second)
				if _, failErr := abandonRec.FailAt(t.Context(), acc.TurnID, acc.TurnEntityID,
					vocabulary.PhaseAccepted, revAtAccepted, vocabulary.FailureTurnStranded, content.Ref{}); failErr != nil {
					t.Errorf("concurrent FailAt: %v", failErr)
				}
			}
		}

		tr, err := stageRec.Advance(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.PhaseInterpreting)
		if err != nil {
			t.Fatalf("stage Advance after concurrent FailAt: %v", err)
		}
		if tr.Outcome != turn.OutcomeDeclined || tr.Phase != vocabulary.PhaseFailed {
			t.Fatalf("stage Advance outcome = %+v, want declined/failed", tr)
		}
		entity, err := base.GetEntity(t.Context(), acc.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntity: %v", err)
		}
		if got := objectsFor(entity, vocabulary.TurnPhaseCurrent); len(got) != 1 || got[0] != string(vocabulary.PhaseFailed) {
			t.Fatalf("phase = %v, want [failed]", got)
		}
		if got := objectsFor(entity, vocabulary.TurnFailureReason); len(got) != 1 || got[0] != string(vocabulary.FailureTurnStranded) {
			t.Fatalf("reason = %v, want [turn-stranded]", got)
		}
		if got := objectsFor(entity, vocabulary.TurnTimeEnded); len(got) != 1 || got[0] != endedAt {
			t.Fatalf("turn.time.ended = %v, want [%s]", got, endedAt)
		}
	})
}

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestRecorder_RepairResolvedPointerRepairsWithoutOverwritingTerminalFacts(t *testing.T) {
	now := testTime
	store := &playerMergeFailingStore{fakeStore: newFakeStore(), fail: false}
	recorder, err := turn.NewRecorder(store, newFakeActions(store.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	acc, err := recorder.Accept(t.Context(), testAction())
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}

	endedAt := now.Add(5 * time.Second).UTC().Format(time.RFC3339Nano)
	now = now.Add(5 * time.Second)
	store.fail = true
	if _, err := recorder.Fail(t.Context(), acc.TurnID, acc.TurnEntityID, vocabulary.FailureTurnStranded, content.Ref{}); err == nil {
		t.Fatal("expected pointer write failure on Fail")
	}

	now = now.Add(30 * time.Second)
	store.fail = false
	if err := recorder.RepairResolvedPointer(t.Context(), acc.TurnID, acc.TurnEntityID); err != nil {
		t.Fatalf("RepairResolvedPointer: %v", err)
	}
	if got := resolvedPointers(t, store.fakeStore, testPlayerID); len(got) != 1 || got[0] != acc.TurnEntityID {
		t.Fatalf("player.turn.resolved = %v, want [%s]", got, acc.TurnEntityID)
	}
	entity, err := store.GetEntity(t.Context(), acc.TurnEntityID)
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	if got := objectsFor(entity, vocabulary.TurnTimeEnded); len(got) != 1 || got[0] != endedAt {
		t.Fatalf("turn.time.ended = %v, want preserved [%s]", got, endedAt)
	}
}
