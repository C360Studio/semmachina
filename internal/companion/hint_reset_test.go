package companion

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/projection"

	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/projectioncontract"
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
			kept := make([]message.Triple, 0, len(st.Triples)+2)
			hintSrc := payload.WorldImportSource
			for _, tr := range st.Triples {
				if tr.Predicate == vocabulary.CompanionBondHintLevel.String() {
					hintSrc = tr.Source
					continue
				}
				if tr.Predicate == vocabulary.CompanionBondHintResetRevision.String() {
					continue
				}
				kept = append(kept, tr)
			}
			now := time.Now().UTC()
			kept = append(kept,
				message.Triple{
					Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(),
					Object: string(vocabulary.HintLevelNudge), Source: hintSrc, Timestamp: now, Confidence: 1, Context: bondID,
				},
				message.Triple{
					Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(),
					Object: "88", Source: hintSrc, Timestamp: now, Confidence: 1, Context: bondID,
				},
			)
			st.Triples = kept
			g.revisions[bondID]++
			g.mu.Unlock()
		}
	}
	err = authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
		_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelConnect)
		return advErr
	})
	if !errors.Is(err, ErrBondIntegrity) || !strings.Contains(err.Error(), "changed to nudge") {
		t.Fatalf("AdvanceHint after concurrent reset = %v, want ErrBondIntegrity(changed to nudge)", err)
	}
	// Context cancellation stops retry cleanly.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	g.beforeReconcile = nil
	if _, err := authority.ResetHintForKnowledge(cancelCtx, companionID, 99); err == nil {
		t.Fatal("ResetHintForKnowledge succeeded on cancelled context")
	}
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestAuthority_SingleNamespaceHintReconciliationAndBaseWorldCompatibility(t *testing.T) {
	ctx := t.Context()

	setHintSource := func(g *authorityGraph, bondID, src, ctxVal string, level vocabulary.HintLevel, watermark string) {
		st := g.states[bondID]
		kept := make([]message.Triple, 0, len(st.Triples)+2)
		for _, tr := range st.Triples {
			if tr.Predicate == vocabulary.CompanionBondHintLevel.String() ||
				tr.Predicate == vocabulary.CompanionBondHintResetRevision.String() {
				continue
			}
			kept = append(kept, tr)
		}
		now := time.Now().UTC()
		kept = append(kept, message.Triple{
			Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(),
			Object: string(level), Source: src, Timestamp: now, Confidence: 1, Context: ctxVal,
		})
		if watermark != "" {
			kept = append(kept, message.Triple{
				Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(),
				Object: watermark, Source: src, Timestamp: now, Confidence: 1, Context: ctxVal,
			})
		}
		st.Triples = kept
	}

	assertHintSource := func(t *testing.T, g *authorityGraph, bondID, wantSource string, wantWM string) {
		t.Helper()
		var levels, wms []message.Triple
		for _, tr := range g.states[bondID].Triples {
			switch tr.Predicate {
			case vocabulary.CompanionBondHintLevel.String():
				levels = append(levels, tr)
			case vocabulary.CompanionBondHintResetRevision.String():
				wms = append(wms, tr)
			}
		}
		if len(levels) != 1 || levels[0].Source != wantSource || levels[0].Context != bondID {
			t.Fatalf("hint-level triples = %+v, want 1 triple with source=%q context=%q", levels, wantSource, bondID)
		}
		if wantWM == "" {
			if len(wms) != 0 {
				t.Fatalf("unexpected watermarks = %+v, want 0", wms)
			}
			return
		}
		if len(wms) != 1 || wms[0].Source != wantSource || wms[0].Context != bondID || wms[0].Object != wantWM {
			t.Fatalf("watermark triples = %+v, want 1 triple with source=%q context=%q object=%q", wms, wantSource, bondID, wantWM)
		}
	}

	for _, tc := range []struct {
		name       string
		startSrc   string
		startCtx   string
		startLevel vocabulary.HintLevel
		startWM    string
		wantSrc    string
	}{
		{
			name:       "fresh imported companion-hint-ladder seed keeps companion-hint-ladder for lifetime",
			startSrc:   hintLadderSource,
			startCtx:   "starter@1.0.0",
			startLevel: vocabulary.HintLevelNudge,
			wantSrc:    hintLadderSource,
		},
		{
			name:       "already-materialized world-import template seed retains world-import for lifetime",
			startSrc:   payload.WorldImportSource,
			startCtx:   "starter@1.0.0",
			startLevel: vocabulary.HintLevelNudge,
			wantSrc:    payload.WorldImportSource,
		},
		{
			name:       "already-materialized world-import runtime singleton retains world-import for lifetime",
			startSrc:   payload.WorldImportSource,
			startCtx:   "", // replaced with bondID below
			startLevel: vocabulary.HintLevelConnect,
			startWM:    "55",
			wantSrc:    payload.WorldImportSource,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authority, g, bondID := validAuthority(t)
			ctxVal := tc.startCtx
			if ctxVal == "" {
				ctxVal = bondID
			}
			setHintSource(g, bondID, tc.startSrc, ctxVal, tc.startLevel, tc.startWM)
			startRev := g.revOfLocked(bondID)

			// Ordinary ValidateBond and wrong-caller rejection are strictly read-only.
			const wrongPlayer = "c360.semmachina.world1.starter.player.other"
			if _, err := authority.ValidateBond(ctx, bondID, playerID, companionID); err != nil {
				t.Fatalf("ValidateBond: %v", err)
			}
			if _, err := authority.ValidateBond(ctx, bondID, wrongPlayer, companionID); !errors.Is(err, ErrBondIntegrity) {
				t.Fatalf("ValidateBond(wrong player) = %v, want ErrBondIntegrity", err)
			}
			if len(g.reconcileLog) != 0 || g.revOfLocked(bondID) != startRev {
				t.Fatalf("ValidateBond mutated graph: reconciles=%v rev=%d", g.reconcileLog, g.revOfLocked(bondID))
			}

			// Climb from start level through next-step, confirming ceiling no-op and lifetime source preservation.
			if tc.startLevel == vocabulary.HintLevelNudge {
				if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
					_, err := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
					return err
				}); err != nil {
					t.Fatalf("AdvanceHint(nudge): %v", err)
				}
				assertHintSource(t, g, bondID, tc.wantSrc, tc.startWM)
			}
			if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
				_, err := tx.AdvanceHint(ctx, vocabulary.HintLevelConnect)
				return err
			}); err != nil {
				t.Fatalf("AdvanceHint(connect): %v", err)
			}
			assertHintSource(t, g, bondID, tc.wantSrc, tc.startWM)
			reconcilesBeforeCeiling := len(g.reconcileLog)
			if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
				_, err := tx.AdvanceHint(ctx, vocabulary.HintLevelNextStep)
				return err
			}); err != nil {
				t.Fatalf("AdvanceHint(next-step ceiling): %v", err)
			}
			if len(g.reconcileLog) != reconcilesBeforeCeiling {
				t.Fatalf("ceiling AdvanceHint issued unexpected write: %d -> %d", reconcilesBeforeCeiling, len(g.reconcileLog))
			}

			// ResetHintForKnowledge writes nudge + watermark 101 in the bond's single source namespace.
			reset, err := authority.ResetHintForKnowledge(ctx, companionID, 101)
			if err != nil || !reset {
				t.Fatalf("ResetHintForKnowledge(101) = (%t, %v), want (true, nil)", reset, err)
			}
			assertHintSource(t, g, bondID, tc.wantSrc, "101")

			// Advance nudge -> connect preserves watermark 101 and source, then explicit ResetHint
			// returns to nudge while preserving watermark 101 and source.
			if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
				_, err := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
				return err
			}); err != nil {
				t.Fatalf("AdvanceHint after reset: %v", err)
			}
			assertHintSource(t, g, bondID, tc.wantSrc, "101")
			if bond, err := authority.ResetHint(ctx, bondID); err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision != 101 {
				t.Fatalf("ResetHint = %+v err=%v, want nudge + watermark 101", bond, err)
			}
			assertHintSource(t, g, bondID, tc.wantSrc, "101")
		})
	}

	t.Run("mixed sources, duplicates, bad provenance, or malformed hint states fail with zero writes", func(t *testing.T) {
		now := time.Now().UTC()
		cases := []struct {
			name   string
			mutate func(bondID string, g *authorityGraph)
		}{
			{
				name: "mixed world-import and companion-hint-ladder hint-level triples",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelConnect), Source: hintLadderSource, Timestamp: now, Context: bondID},
					)
				},
			},
			{
				name: "mixed sources between hint-level and watermark",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, payload.WorldImportSource, bondID, vocabulary.HintLevelNudge, "")
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "101", Source: hintLadderSource, Timestamp: now, Context: bondID},
					)
				},
			},
			{
				name: "two companion-hint-ladder hint-level triples",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, hintLadderSource, bondID, vocabulary.HintLevelNudge, "")
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelConnect), Source: hintLadderSource, Timestamp: now, Context: bondID},
					)
				},
			},
			{
				name: "two watermarks under same source",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, hintLadderSource, bondID, vocabulary.HintLevelNudge, "10")
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "20", Source: hintLadderSource, Timestamp: now, Context: bondID},
					)
				},
			},
			{
				name: "watermark attached to untouched template seed",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, hintLadderSource, "starter@1.0.0", vocabulary.HintLevelNudge, "")
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "10", Source: hintLadderSource, Timestamp: now, Context: bondID},
					)
				},
			},
			{
				name: "inconsistent template provenance context",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, hintLadderSource, "other-world@1.0.0", vocabulary.HintLevelNudge, "")
				},
			},
			{
				name: "watermark carrying non-bond context",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, hintLadderSource, bondID, vocabulary.HintLevelNudge, "")
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "10", Source: hintLadderSource, Timestamp: now, Context: "starter@1.0.0"},
					)
				},
			},
			{
				name: "unsupported source",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, "rogue-source", bondID, vocabulary.HintLevelNudge, "")
				},
			},
			{
				name: "invalid ladder level",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, hintLadderSource, bondID, "bogus", "")
				},
			},
			{
				name: "zero watermark",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, hintLadderSource, bondID, vocabulary.HintLevelNudge, "0")
				},
			},
			{
				name: "non-numeric watermark",
				mutate: func(bondID string, g *authorityGraph) {
					setHintSource(g, bondID, hintLadderSource, bondID, vocabulary.HintLevelNudge, "abc")
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				authority, g, bondID := validAuthority(t)
				tc.mutate(bondID, g)
				startRev := g.revOfLocked(bondID)
				if _, err := authority.ValidateBond(ctx, bondID, playerID, companionID); !errors.Is(err, ErrBondIntegrity) {
					t.Fatalf("ValidateBond err = %v, want ErrBondIntegrity", err)
				}
				if _, err := authority.ResetHintForKnowledge(ctx, companionID, 200); !errors.Is(err, ErrBondIntegrity) {
					t.Fatalf("ResetHintForKnowledge err = %v, want ErrBondIntegrity", err)
				}
				if _, err := authority.ResetHint(ctx, bondID); !errors.Is(err, ErrBondIntegrity) {
					t.Fatalf("ResetHint err = %v, want ErrBondIntegrity", err)
				}
				if len(g.reconcileLog) != 0 || g.revOfLocked(bondID) != startRev {
					t.Fatalf("malformed state triggered writes: reconciles=%v rev=%d (want 0/%d)", g.reconcileLog, g.revOfLocked(bondID), startRev)
				}
			})
		}
	})
}

type commitUnknownGraph struct {
	*authorityGraph
	dropReplyAfterApply bool
	failWithoutApply    bool
	injected            atomic.Bool
}

func (g *commitUnknownGraph) ReconcileAt(
	ctx context.Context, target projectioncontract.Target, id string, expectedRevision uint64, triples []message.Triple,
) (*graph.EntityState, uint64, error) {
	if g.injected.CompareAndSwap(false, true) {
		if g.dropReplyAfterApply {
			if _, _, err := g.authorityGraph.ReconcileAt(ctx, target, id, expectedRevision, triples); err != nil {
				return nil, 0, err
			}
		}
		if g.dropReplyAfterApply || g.failWithoutApply {
			return nil, 0, &projection.MutationError{
				Operation: projection.MutationOperationReconcile,
				Kind:      projection.MutationCommitUnknown,
				Commit:    projection.CommitUnknown,
				Err:       errors.New("simulated lost reply after reconcile"),
			}
		}
	}
	return g.authorityGraph.ReconcileAt(ctx, target, id, expectedRevision, triples)
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestAuthority_CommitUnknownEstablishesResidentOutcome(t *testing.T) {
	ctx := t.Context()

	t.Run("AdvanceHint confirms landed commit without duplicate write", func(t *testing.T) {
		_, base, bondID := validAuthority(t)
		wrapped := &commitUnknownGraph{authorityGraph: base, dropReplyAfterApply: true}
		auth, err := NewAuthority(wrapped)
		if err != nil {
			t.Fatal(err)
		}
		var returned *Bond
		err = auth.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
			var advErr error
			returned, advErr = tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		})
		if err != nil {
			t.Fatalf("AdvanceHint with landed commit-unknown: %v", err)
		}
		if returned.HintLevel != vocabulary.HintLevelConnect || returned.Revision != base.revOfLocked(bondID) {
			t.Fatalf("returned = %+v, want connect at rev %d", returned, base.revOfLocked(bondID))
		}
		if len(base.reconcileLog) != 1 {
			t.Fatalf("reconcileLog = %v, want exactly 1 write", base.reconcileLog)
		}
	})

	t.Run("ResetHintForKnowledge confirms landed commit and fails cleanly when not landed", func(t *testing.T) {
		_, baseLanded, _ := validAuthority(t)
		landed := &commitUnknownGraph{authorityGraph: baseLanded, dropReplyAfterApply: true}
		authLanded, err := NewAuthority(landed)
		if err != nil {
			t.Fatal(err)
		}
		if reset, err := authLanded.ResetHintForKnowledge(ctx, companionID, 123); err != nil || !reset {
			t.Fatalf("ResetHintForKnowledge(landed commit-unknown) = (%t, %v), want (true, nil)", reset, err)
		}
		if len(baseLanded.reconcileLog) != 1 {
			t.Fatalf("reconcileLog = %v, want 1", baseLanded.reconcileLog)
		}

		_, baseLost, _ := validAuthority(t)
		lost := &commitUnknownGraph{authorityGraph: baseLost, failWithoutApply: true}
		authLost, err := NewAuthority(lost)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := authLost.ResetHintForKnowledge(ctx, companionID, 123); err == nil {
			t.Fatal("expected error when commit-unknown did not land")
		}
	})
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestAuthority_HintMutationsReturnAuthoritativeBucketRevisionAndNoOpRetry(t *testing.T) {
	ctx := t.Context()

	t.Run("AdvanceHint returns bucket-wide revision after intervening writes to another entity", func(t *testing.T) {
		authority, g, bondID := validAuthority(t)
		before, err := authority.ValidateBond(ctx, bondID, playerID, companionID)
		if err != nil {
			t.Fatalf("ValidateBond: %v", err)
		}
		var otherLastRev uint64
		g.beforeReconcile = func(id string, _ uint64) {
			if id == bondID {
				otherLastRev = g.touchOtherEntity(actorID, 5)
			}
		}
		var returned *Bond
		err = authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
			var advErr error
			returned, advErr = tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		})
		if err != nil {
			t.Fatalf("AdvanceHint: %v", err)
		}
		_, exactRev, err := g.GetEntityExact(ctx, bondID)
		if err != nil {
			t.Fatalf("GetEntityExact: %v", err)
		}
		wantRev := otherLastRev + 1
		if wantRev <= before.Revision+1 {
			t.Fatalf("test setup did not jump past before+1: before=%d want=%d", before.Revision, wantRev)
		}
		if exactRev != wantRev {
			t.Fatalf("setup exactRev = %d, want %d", exactRev, wantRev)
		}
		if returned.HintLevel != vocabulary.HintLevelConnect || returned.Revision != wantRev {
			t.Fatalf("AdvanceHint returned %+v, want level=connect rev=%d", returned, wantRev)
		}
	})

	t.Run("ResetHint returns bucket-wide revision after intervening writes to another entity", func(t *testing.T) {
		authority, g, bondID := validAuthority(t)
		if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		}); err != nil {
			t.Fatalf("setup AdvanceHint: %v", err)
		}
		before, err := authority.ValidateBond(ctx, bondID, playerID, companionID)
		if err != nil {
			t.Fatalf("ValidateBond: %v", err)
		}
		var otherLastRev uint64
		g.beforeReconcile = func(id string, _ uint64) {
			if id == bondID {
				otherLastRev = g.touchOtherEntity(locationID, 4)
			}
		}
		returned, err := authority.ResetHint(ctx, bondID)
		if err != nil {
			t.Fatalf("ResetHint: %v", err)
		}
		_, exactRev, err := g.GetEntityExact(ctx, bondID)
		if err != nil {
			t.Fatalf("GetEntityExact: %v", err)
		}
		wantRev := otherLastRev + 1
		if wantRev <= before.Revision+1 {
			t.Fatalf("test setup did not jump past before+1: before=%d want=%d", before.Revision, wantRev)
		}
		if exactRev != wantRev {
			t.Fatalf("setup exactRev = %d, want %d", exactRev, wantRev)
		}
		if returned.HintLevel != vocabulary.HintLevelNudge || returned.Revision != wantRev {
			t.Fatalf("ResetHint returned %+v, want level=nudge rev=%d", returned, wantRev)
		}
	})

	t.Run("ResetHint conflict retry converging to nudge does not write or increment revision", func(t *testing.T) {
		authority, g, bondID := validAuthority(t)
		if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		}); err != nil {
			t.Fatalf("setup AdvanceHint: %v", err)
		}
		reconcilesBefore := len(g.reconcileLog)
		var injected atomic.Bool
		var concurrentRev uint64
		g.beforeReconcile = func(id string, _ uint64) {
			if id == bondID && injected.CompareAndSwap(false, true) {
				g.touchOtherEntity(actorID, 3)
				g.mu.Lock()
				st := g.states[bondID]
				kept := make([]message.Triple, 0, len(st.Triples)+2)
				hintSrc := payload.WorldImportSource
				for _, tr := range st.Triples {
					if tr.Predicate == vocabulary.CompanionBondHintLevel.String() {
						hintSrc = tr.Source
						continue
					}
					if tr.Predicate == vocabulary.CompanionBondHintResetRevision.String() {
						continue
					}
					kept = append(kept, tr)
				}
				now := time.Now().UTC()
				kept = append(kept,
					message.Triple{
						Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(),
						Object: string(vocabulary.HintLevelNudge), Source: hintSrc, Timestamp: now, Confidence: 1, Context: bondID,
					},
					message.Triple{
						Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(),
						Object: "77", Source: hintSrc, Timestamp: now, Confidence: 1, Context: bondID,
					},
				)
				st.Triples = kept
				concurrentRev = g.nextBucketRevLocked(bondID)
				g.mu.Unlock()
			}
		}
		returned, err := authority.ResetHint(ctx, bondID)
		if err != nil {
			t.Fatalf("ResetHint under concurrent convergence: %v", err)
		}
		if len(g.reconcileLog) != reconcilesBefore+1 {
			t.Fatalf("reconcile attempts = %d, want 1 (initial conflict only; retry must converge without writing)", len(g.reconcileLog)-reconcilesBefore)
		}
		if returned.HintLevel != vocabulary.HintLevelNudge || returned.HintResetRevision != 77 || returned.Revision != concurrentRev {
			t.Fatalf("ResetHint returned %+v, want level=nudge watermark=77 rev=%d", returned, concurrentRev)
		}
	})

	t.Run("AdvanceHint after benign conflict retry returns final bucket-wide revision", func(t *testing.T) {
		authority, g, bondID := validAuthority(t)
		var attempts atomic.Int32
		var afterConflictRev uint64
		g.beforeReconcile = func(id string, _ uint64) {
			if id != bondID {
				return
			}
			switch attempts.Add(1) {
			case 1:
				g.touchOtherEntity(actorID, 2)
				g.mu.Lock()
				afterConflictRev = g.nextBucketRevLocked(bondID)
				g.mu.Unlock()
			case 2:
				g.touchOtherEntity(locationID, 4)
			}
		}
		var returned *Bond
		err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
			var advErr error
			returned, advErr = tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		})
		if err != nil {
			t.Fatalf("AdvanceHint under conflict retry: %v", err)
		}
		wantRev := afterConflictRev + 5
		_, exactRev, err := g.GetEntityExact(ctx, bondID)
		if err != nil {
			t.Fatalf("GetEntityExact: %v", err)
		}
		if exactRev != wantRev {
			t.Fatalf("setup exactRev = %d, want %d", exactRev, wantRev)
		}
		if returned.HintLevel != vocabulary.HintLevelConnect || returned.Revision != wantRev {
			t.Fatalf("AdvanceHint returned %+v, want level=connect rev=%d", returned, wantRev)
		}
	})

	t.Run("AdvanceHint and ResetHint fail closed when ReconcileAt returns zero revision", func(t *testing.T) {
		_, baseAdv, bondIDAdv := validAuthority(t)
		advAuth, err := NewAuthority(&zeroRevisionWriterGraph{authorityGraph: baseAdv})
		if err != nil {
			t.Fatal(err)
		}
		err = advAuth.WithBondTransaction(ctx, bondIDAdv, playerID, companionID, func(tx *LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		})
		if !errors.Is(err, ErrBondIntegrity) {
			t.Fatalf("AdvanceHint with zero receipt rev = %v, want ErrBondIntegrity", err)
		}

		baseAuth, baseReset, bondIDReset := validAuthority(t)
		if err := baseAuth.WithBondTransaction(ctx, bondIDReset, playerID, companionID, func(tx *LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		}); err != nil {
			t.Fatalf("setup AdvanceHint: %v", err)
		}
		resetAuth, err := NewAuthority(&zeroRevisionWriterGraph{authorityGraph: baseReset})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := resetAuth.ResetHint(ctx, bondIDReset); !errors.Is(err, ErrBondIntegrity) {
			t.Fatalf("ResetHint with zero receipt rev = %v, want ErrBondIntegrity", err)
		}
	})
}

type zeroRevisionWriterGraph struct {
	*authorityGraph
}

func (g *zeroRevisionWriterGraph) ReconcileAt(
	ctx context.Context, target projectioncontract.Target, id string, expectedRevision uint64, triples []message.Triple,
) (*graph.EntityState, uint64, error) {
	st, _, err := g.authorityGraph.ReconcileAt(ctx, target, id, expectedRevision, triples)
	return st, 0, err
}
