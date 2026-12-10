package companion

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/c360studio/semengine/message"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: companion-support / Hint ladder is deterministic and bounded
func TestAuthority_ResetHintForKnowledge_RevisionFencedWatermarkAndAdvancePreservation(t *testing.T) {
	authority, g, bondID := validAuthority(t)
	ctx := t.Context()

	// Climb ladder to next-step: nudge -> connect -> next-step.
	for _, wantEmit := range []vocabulary.HintLevel{vocabulary.HintLevelNudge, vocabulary.HintLevelConnect} {
		err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
			if tx.Bond().HintLevel != wantEmit {
				t.Fatalf("bond hint level = %s, want %s", tx.Bond().HintLevel, wantEmit)
			}
			_, advErr := tx.AdvanceHint(ctx, wantEmit)
			return advErr
		})
		if err != nil {
			t.Fatalf("advance from %s: %v", wantEmit, err)
		}
	}
	bond, err := authority.ValidateBond(ctx, bondID, playerID, companionID)
	if err != nil || bond.HintLevel != vocabulary.HintLevelNextStep {
		t.Fatalf("bond after climb = %+v err=%v, want next-step", bond, err)
	}

	// 1. New runtime grant rev=42 resets ladder to nudge and stores watermark 42.
	reset, err := authority.ResetHintForKnowledge(ctx, companionID, 42)
	if err != nil || !reset {
		t.Fatalf("ResetHintForKnowledge(rev=42) = (%t, %v), want (true, nil)", reset, err)
	}
	bond, err = authority.ValidateBond(ctx, bondID, playerID, companionID)
	if err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision != 42 {
		t.Fatalf("bond after reset = %+v err=%v, want nudge + watermark 42", bond, err)
	}

	// 2. Subsequent AdvanceHint preserves watermark 42 in the complete reconcile group.
	err = authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
		_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
		return advErr
	})
	if err != nil {
		t.Fatalf("AdvanceHint after reset: %v", err)
	}
	bond, err = authority.ValidateBond(ctx, bondID, playerID, companionID)
	if err != nil || bond.HintLevel != vocabulary.HintLevelConnect || bond.HintResetRevision != 42 {
		t.Fatalf("bond after advance = %+v err=%v, want connect + preserved watermark 42", bond, err)
	}

	// 3. Duplicate delivery (rev=42) and stale older delivery (rev=30) must NOT reset.
	for _, rev := range []uint64{42, 30} {
		reset, err = authority.ResetHintForKnowledge(ctx, companionID, rev)
		if err != nil || reset {
			t.Fatalf("ResetHintForKnowledge(rev=%d) = (%t, %v), want (false, nil)", rev, reset, err)
		}
	}
	bond, err = authority.ValidateBond(ctx, bondID, playerID, companionID)
	if err != nil || bond.HintLevel != vocabulary.HintLevelConnect || bond.HintResetRevision != 42 {
		t.Fatalf("bond after duplicate/stale = %+v err=%v, want connect + watermark 42", bond, err)
	}

	// 4. Wrong actor (player character rook, not a bonded companion) is a no-op.
	reset, err = authority.ResetHintForKnowledge(ctx, actorID, 99)
	if err != nil || reset {
		t.Fatalf("ResetHintForKnowledge(wrong actor) = (%t, %v), want (false, nil)", reset, err)
	}

	// 5. Verify every write used a nonzero expected revision (never unconditional 0).
	for i, expected := range g.reconcileLog {
		if expected == 0 {
			t.Fatalf("reconcileLog[%d] used ExpectedRevision=0; want revision-fenced ReconcileAt", i)
		}
	}
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestAuthority_ResetHintForKnowledge_AdvancesWatermarkEvenWhenAlreadyAtNudge(t *testing.T) {
	authority, _, bondID := validAuthority(t)
	ctx := t.Context()

	// Bond starts at nudge with watermark 0; a new runtime grant rev=50 must still
	// persist watermark 50 alongside nudge so later replay of rev=50 cannot reset.
	reset, err := authority.ResetHintForKnowledge(ctx, companionID, 50)
	if err != nil || !reset {
		t.Fatalf("ResetHintForKnowledge at nudge = (%t, %v), want (true, nil)", reset, err)
	}
	bond, err := authority.ValidateBond(ctx, bondID, playerID, companionID)
	if err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision != 50 {
		t.Fatalf("bond = %+v err=%v, want nudge + watermark 50", bond, err)
	}

	// Climb to connect, then replay rev=50 — must NOT reset.
	if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
		_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
		return advErr
	}); err != nil {
		t.Fatalf("advance: %v", err)
	}
	reset, err = authority.ResetHintForKnowledge(ctx, companionID, 50)
	if err != nil || reset {
		t.Fatalf("replay rev=50 after climb = (%t, %v), want (false, nil)", reset, err)
	}
	bond, err = authority.ValidateBond(ctx, bondID, playerID, companionID)
	if err != nil || bond.HintLevel != vocabulary.HintLevelConnect {
		t.Fatalf("bond after replay = %+v err=%v, want connect", bond, err)
	}
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestAuthority_ResetAndAdvanceRetryOnConcurrentRevisionConflict(t *testing.T) {
	authority, g, bondID := validAuthority(t)
	ctx := t.Context()

	// Move bond to next-step first.
	for _, lvl := range []vocabulary.HintLevel{vocabulary.HintLevelNudge, vocabulary.HintLevelConnect} {
		if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, lvl)
			return advErr
		}); err != nil {
			t.Fatalf("setup advance %s: %v", lvl, err)
		}
	}

	// Inject one concurrent revision bump on the first ReconcileAt of ResetHintForKnowledge.
	var bumped atomic.Int32
	g.beforeReconcile = func(id string, _ uint64) {
		if id == bondID && bumped.Add(1) == 1 {
			g.mu.Lock()
			g.revisions[bondID]++
			g.mu.Unlock()
		}
	}
	reset, err := authority.ResetHintForKnowledge(ctx, companionID, 77)
	if err != nil || !reset {
		t.Fatalf("ResetHintForKnowledge under one conflict = (%t, %v), want (true, nil)", reset, err)
	}
	if bumped.Load() < 2 {
		t.Fatalf("reconcile attempts = %d, want >= 2 after revision conflict", bumped.Load())
	}
	bond, err := authority.ValidateBond(ctx, bondID, playerID, companionID)
	if err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision != 77 {
		t.Fatalf("bond after conflict retry = %+v err=%v, want nudge + watermark 77", bond, err)
	}

	// Inject one concurrent revision bump (preserving hint-level=nudge) on AdvanceHint.
	bumped.Store(0)
	g.beforeReconcile = func(id string, _ uint64) {
		if id == bondID && bumped.Add(1) == 1 {
			g.mu.Lock()
			g.revisions[bondID]++
			g.mu.Unlock()
		}
	}
	err = authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
		_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
		return advErr
	})
	if err != nil {
		t.Fatalf("AdvanceHint under benign revision bump: %v", err)
	}
	if bumped.Load() < 2 {
		t.Fatalf("AdvanceHint attempts = %d, want >= 2 after revision conflict", bumped.Load())
	}
	bond, err = authority.ValidateBond(ctx, bondID, playerID, companionID)
	if err != nil || bond.HintLevel != vocabulary.HintLevelConnect || bond.HintResetRevision != 77 {
		t.Fatalf("bond after AdvanceHint retry = %+v err=%v, want connect + watermark 77", bond, err)
	}

	// Now inject a concurrent transition that changes HintLevel out from under AdvanceHint
	// (connect -> nudge with newer watermark 88): revalidation must fail instead of clobbering.
	bumped.Store(0)
	g.beforeReconcile = func(id string, _ uint64) {
		if id == bondID && bumped.Add(1) == 1 {
			g.mu.Lock()
			st := g.states[bondID]
			for i := range st.Triples {
				if st.Triples[i].Predicate == vocabulary.CompanionBondHintLevel.String() {
					st.Triples[i].Object = string(vocabulary.HintLevelNudge)
				}
			}
			st.Triples = append(st.Triples, message.Triple{
				Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "88",
			})
			g.revisions[bondID]++
			g.mu.Unlock()
		}
	}
	err = authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
		_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelConnect)
		return advErr
	})
	if !errors.Is(err, ErrBondIntegrity) {
		t.Fatalf("AdvanceHint after concurrent reset = %v, want ErrBondIntegrity", err)
	}
	// Context cancellation stops retry cleanly.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	g.beforeReconcile = nil
	if _, err := authority.ResetHintForKnowledge(cancelCtx, companionID, 99); err == nil {
		t.Fatal("ResetHintForKnowledge succeeded on cancelled context")
	}
}
