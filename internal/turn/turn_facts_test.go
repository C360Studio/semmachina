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
	"github.com/c360studio/semmachina/internal/graphio"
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
) (*graph.EntityState, uint64, error) {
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

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestRecorder_GuardedPlayerPointerWritesFencePlayerRevisionAgainstInterleaving(t *testing.T) {
	t.Run("RepairResolvedPointer preserves newer resolved turn B when B resolves and C starts between guard and write", func(t *testing.T) {
		now := testTime
		base := newFakeStore()
		failing := &playerMergeFailingStore{fakeStore: base}
		hooked := &hookedStore{fakeStore: base}

		failRec, err := turn.NewRecorder(failing, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatalf("NewRecorder(fail): %v", err)
		}
		repairRec, err := turn.NewRecorder(hooked, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatalf("NewRecorder(repair): %v", err)
		}
		liveRec, err := turn.NewRecorder(base, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		if err != nil {
			t.Fatalf("NewRecorder(live): %v", err)
		}

		// Turn A is accepted, then fails while its initial resolved-pointer write is lost.
		accA, err := failRec.Accept(t.Context(), testAction())
		if err != nil {
			t.Fatalf("Accept(A): %v", err)
		}
		failing.fail = true
		if _, err := failRec.Fail(t.Context(), accA.TurnID, accA.TurnEntityID, vocabulary.FailureTurnStranded, content.Ref{}); err == nil {
			t.Fatal("expected initial pointer write failure on Turn A")
		}
		failing.fail = false

		// Between RepairResolvedPointer(A)'s guard read (seeing A as current) and its
		// ReconcileAt write, Turn B is accepted and resolves, and Turn C becomes current.
		actB := testAction()
		actB.ActionID = "act-b"
		actC := testAction()
		actC.ActionID = "act-c"
		var accB, accC turn.Acceptance
		hooked.beforeReconcileAt = func(target projectioncontract.Target, entityID string, _ uint64) {
			if target != projectioncontract.PlayerResolvedTurn || entityID != testPlayerID {
				return
			}
			now = now.Add(5 * time.Second)
			var bErr error
			accB, bErr = liveRec.Accept(t.Context(), actB)
			if bErr != nil {
				t.Errorf("Accept(B): %v", bErr)
				return
			}
			now = now.Add(5 * time.Second)
			if _, bErr = liveRec.Fail(t.Context(), accB.TurnID, accB.TurnEntityID, vocabulary.FailureEffectInvalid, content.Ref{}); bErr != nil {
				t.Errorf("Fail(B): %v", bErr)
				return
			}
			now = now.Add(5 * time.Second)
			accC, bErr = liveRec.Accept(t.Context(), actC)
			if bErr != nil {
				t.Errorf("Accept(C): %v", bErr)
			}
		}

		if err := repairRec.RepairResolvedPointer(t.Context(), accA.TurnID, accA.TurnEntityID); err != nil {
			t.Fatalf("RepairResolvedPointer(A): %v", err)
		}
		if got := resolvedPointers(t, base, testPlayerID); len(got) != 1 || got[0] != accB.TurnEntityID {
			t.Fatalf("player.turn.resolved = %v, want Turn B (%s) preserved over stale Turn A repair", got, accB.TurnEntityID)
		}
		if got := playerPointers(t, base); len(got) != 1 || got[0] != accC.TurnEntityID {
			t.Fatalf("player.turn.current = %v, want Turn C (%s)", got, accC.TurnEntityID)
		}
	})

	t.Run("declined terminal Fail redelivery preserves newer resolved turn B across guard-to-write interleaving", func(t *testing.T) {
		now := testTime
		base := newFakeStore()
		failing := &playerMergeFailingStore{fakeStore: base}
		hooked := &hookedStore{fakeStore: base}

		failRec, _ := turn.NewRecorder(failing, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		redeliverRec, _ := turn.NewRecorder(hooked, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		liveRec, _ := turn.NewRecorder(base, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))

		accA, err := failRec.Accept(t.Context(), testAction())
		if err != nil {
			t.Fatalf("Accept(A): %v", err)
		}
		failing.fail = true
		if _, err := failRec.Fail(t.Context(), accA.TurnID, accA.TurnEntityID, vocabulary.FailureTurnStranded, content.Ref{}); err == nil {
			t.Fatal("expected initial pointer write failure on Turn A")
		}
		failing.fail = false

		actB := testAction()
		actB.ActionID = "act-b-declined"
		var accB turn.Acceptance
		hooked.beforeReconcileAt = func(target projectioncontract.Target, entityID string, _ uint64) {
			if target != projectioncontract.PlayerResolvedTurn || entityID != testPlayerID {
				return
			}
			now = now.Add(5 * time.Second)
			var bErr error
			accB, bErr = liveRec.Accept(t.Context(), actB)
			if bErr != nil {
				t.Errorf("Accept(B): %v", bErr)
				return
			}
			if _, bErr = liveRec.Fail(t.Context(), accB.TurnID, accB.TurnEntityID, vocabulary.FailureEffectInvalid, content.Ref{}); bErr != nil {
				t.Errorf("Fail(B): %v", bErr)
			}
		}

		tr, err := redeliverRec.Fail(t.Context(), accA.TurnID, accA.TurnEntityID, vocabulary.FailureTurnStranded, content.Ref{})
		if err != nil || tr.Outcome != turn.OutcomeDeclined {
			t.Fatalf("declined Fail(A) = (%+v, %v), want declined", tr, err)
		}
		if got := resolvedPointers(t, base, testPlayerID); len(got) != 1 || got[0] != accB.TurnEntityID {
			t.Fatalf("player.turn.resolved = %v, want Turn B (%s) preserved", got, accB.TurnEntityID)
		}
	})

	t.Run("late Accept current-turn pointer write preserves newer live turn B across guard-to-write interleaving", func(t *testing.T) {
		now := testTime
		base := newFakeStore()
		hooked := &hookedStore{fakeStore: base}

		acceptARec, _ := turn.NewRecorder(hooked, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		acceptBRec, _ := turn.NewRecorder(base, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))

		actB := testAction()
		actB.ActionID = "act-b-current"
		var accB turn.Acceptance
		hooked.beforeReconcileAt = func(target projectioncontract.Target, entityID string, _ uint64) {
			if target != projectioncontract.PlayerCurrentTurn || entityID != testPlayerID {
				return
			}
			var bErr error
			accB, bErr = acceptBRec.Accept(t.Context(), actB)
			if bErr != nil {
				t.Errorf("Accept(B): %v", bErr)
			}
		}

		if _, err := acceptARec.Accept(t.Context(), testAction()); err != nil {
			t.Fatalf("Accept(A): %v", err)
		}
		if got := playerPointers(t, base); len(got) != 1 || got[0] != accB.TurnEntityID {
			t.Fatalf("player.turn.current = %v, want newer live Turn B (%s) preserved", got, accB.TurnEntityID)
		}
	})

	t.Run("absent player on Accept(A) performs no unpinned pointer write and redelivery preserves live turn B", func(t *testing.T) {
		now := testTime
		base := newFakeStore()
		savedPlayer := base.entities[testPlayerID]
		savedRev := base.revisions[testPlayerID]
		delete(base.entities, testPlayerID)
		delete(base.revisions, testPlayerID)

		hooked := &hookedStore{fakeStore: base}
		var pointerWriteAttempted bool
		hooked.beforeReconcileAt = func(target projectioncontract.Target, entityID string, _ uint64) {
			if target == projectioncontract.PlayerCurrentTurn && entityID == testPlayerID {
				pointerWriteAttempted = true
				// Simulate player appearing and Turn B installing its live pointer before A writes.
				base.entities[testPlayerID] = savedPlayer
				base.revisions[testPlayerID] = savedRev
				acceptBRec, _ := turn.NewRecorder(base, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
				actB := testAction()
				actB.ActionID = "act-b-after-absent"
				if _, bErr := acceptBRec.Accept(t.Context(), actB); bErr != nil {
					t.Errorf("Accept(B): %v", bErr)
				}
			}
		}

		acceptARec, _ := turn.NewRecorder(hooked, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		_, err := acceptARec.Accept(t.Context(), testAction())
		if !errors.Is(err, graphio.ErrEntityNotFound) {
			t.Fatalf("Accept(A) with absent player err = %v, want wrapped ErrEntityNotFound", err)
		}
		if pointerWriteAttempted || base.mergesInto(testPlayerID) != 0 {
			t.Fatalf("Accept(A) attempted pointer write after absent player read (hook=%v merges=%d)",
				pointerWriteAttempted, base.mergesInto(testPlayerID))
		}

		// Player is now materialized and Turn B is accepted as the live turn.
		base.entities[testPlayerID] = savedPlayer
		base.revisions[testPlayerID] = savedRev
		liveRec, _ := turn.NewRecorder(base, newFakeActions(base.journal), testIdentity(), turn.WithClock(func() time.Time { return now }))
		actB := testAction()
		actB.ActionID = "act-b-after-absent"
		accB, err := liveRec.Accept(t.Context(), actB)
		if err != nil {
			t.Fatalf("Accept(B): %v", err)
		}

		// Redelivery of Turn A after Turn B is live must re-read the player and leave Turn B intact.
		if _, err := liveRec.Accept(t.Context(), testAction()); err != nil {
			t.Fatalf("redelivered Accept(A): %v", err)
		}
		if got := playerPointers(t, base); len(got) != 1 || got[0] != accB.TurnEntityID {
			t.Fatalf("player.turn.current after redelivered Accept(A) = %v, want live Turn B (%s) preserved", got, accB.TurnEntityID)
		}
	})
}
