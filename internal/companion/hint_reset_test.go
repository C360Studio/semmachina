package companion

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/message"

	"github.com/c360studio/semmachina/internal/payload"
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

// spec: companion-support / Hint ladder is deterministic and bounded
func TestAuthority_InterruptedWorldImportTransitionRecovery(t *testing.T) {
	ctx := t.Context()

	t.Run("interrupted first knowledge reset retires world-import seed without second reset", func(t *testing.T) {
		authority, g, bondID := validAuthority(t)
		now := time.Now().UTC()
		g.states[bondID].Triples = append(g.states[bondID].Triples,
			message.Triple{
				Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(),
				Object: string(vocabulary.HintLevelNudge), Source: hintLadderSource, Timestamp: now, Confidence: 1, Context: bondID,
			},
			message.Triple{
				Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(),
				Object: "101", Source: hintLadderSource, Timestamp: now, Confidence: 1, Context: bondID,
			},
		)

		reset, err := authority.ResetHintForKnowledge(ctx, companionID, 101)
		if err != nil {
			t.Fatalf("ResetHintForKnowledge(101) after interrupted transition: %v", err)
		}
		if reset {
			t.Fatal("ResetHintForKnowledge(101) reported reset=true, want false (watermark already committed)")
		}
		if len(g.reconcileLog) != 1 || g.reconcileLog[0] == 0 {
			t.Fatalf("reconcileLog = %v, want 1 revision-fenced seed retirement", g.reconcileLog)
		}
		bond, err := authority.ValidateBond(ctx, bondID, playerID, companionID)
		if err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision != 101 {
			t.Fatalf("bond after recovery = %+v err=%v, want nudge + watermark 101", bond, err)
		}
	})

	t.Run("interrupted first advance retires world-import seed and preserves committed connect level", func(t *testing.T) {
		authority, g, bondID := validAuthority(t)
		now := time.Now().UTC()
		g.states[bondID].Triples = append(g.states[bondID].Triples, message.Triple{
			Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(),
			Object: string(vocabulary.HintLevelConnect), Source: hintLadderSource, Timestamp: now, Confidence: 1, Context: bondID,
		})

		err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *LadderTransaction) error {
			if tx.Bond().HintLevel != vocabulary.HintLevelConnect {
				t.Fatalf("recovered level = %s, want connect", tx.Bond().HintLevel)
			}
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelConnect)
			return advErr
		})
		if err != nil {
			t.Fatalf("WithBondTransaction after interrupted first advance: %v", err)
		}
		bond, err := authority.ValidateBond(ctx, bondID, playerID, companionID)
		if err != nil || bond.HintLevel != vocabulary.HintLevelNextStep {
			t.Fatalf("bond after advance = %+v err=%v, want next-step", bond, err)
		}
	})

	t.Run("ValidateBond is strictly read-only on genuinely interrupted states and rejects wrong callers with zero writes", func(t *testing.T) {
		now := time.Now().UTC()
		const wrongPlayer = "c360.semmachina.world1.starter.player.other"
		const wrongCompanion = "c360.semmachina.world1.starter.character.other"

		for _, tc := range []struct {
			name      string
			level     vocabulary.HintLevel
			watermark string
			wantWM    uint64
		}{
			{name: "interrupted first advance (connect, no watermark)", level: vocabulary.HintLevelConnect},
			{name: "interrupted first knowledge reset (nudge, watermark 101)", level: vocabulary.HintLevelNudge, watermark: "101", wantWM: 101},
		} {
			t.Run(tc.name, func(t *testing.T) {
				authority, g, bondID := validAuthority(t)
				g.states[bondID].Triples = append(g.states[bondID].Triples, message.Triple{
					Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(),
					Object: string(tc.level), Source: hintLadderSource, Timestamp: now, Confidence: 1, Context: bondID,
				})
				if tc.watermark != "" {
					g.states[bondID].Triples = append(g.states[bondID].Triples, message.Triple{
						Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(),
						Object: tc.watermark, Source: hintLadderSource, Timestamp: now, Confidence: 1, Context: bondID,
					})
				}
				startRev := g.revOfLocked(bondID)

				// Ordinary ValidateBond succeeds with the post-retirement logical view and performs ZERO writes.
				bond, err := authority.ValidateBond(ctx, bondID, playerID, companionID)
				if err != nil || bond.HintLevel != tc.level || bond.HintResetRevision != tc.wantWM || bond.Revision != startRev {
					t.Fatalf("ValidateBond = %+v err=%v, want level=%s wm=%d rev=%d", bond, err, tc.level, tc.wantWM, startRev)
				}
				if len(g.reconcileLog) != 0 || g.revOfLocked(bondID) != startRev {
					t.Fatalf("ValidateBond mutated graph: reconciles=%v rev=%d (want 0/%d)", g.reconcileLog, g.revOfLocked(bondID), startRev)
				}

				// Failed caller checks (wrong player / wrong companion) fail with ErrBondIntegrity and ZERO writes.
				if _, err := authority.ValidateBond(ctx, bondID, wrongPlayer, companionID); !errors.Is(err, ErrBondIntegrity) {
					t.Fatalf("ValidateBond(wrong player) = %v, want ErrBondIntegrity", err)
				}
				if err := authority.WithBondTransaction(ctx, bondID, wrongPlayer, companionID, func(*LadderTransaction) error {
					t.Fatal("callback must not run on wrong player")
					return nil
				}); !errors.Is(err, ErrBondIntegrity) {
					t.Fatalf("WithBondTransaction(wrong player) = %v, want ErrBondIntegrity", err)
				}
				if _, err := authority.ValidateBond(ctx, bondID, playerID, wrongCompanion); !errors.Is(err, ErrBondIntegrity) {
					t.Fatalf("ValidateBond(wrong companion) = %v, want ErrBondIntegrity", err)
				}
				if len(g.reconcileLog) != 0 || g.revOfLocked(bondID) != startRev {
					t.Fatalf("rejected caller checks mutated graph: reconciles=%v rev=%d (want 0/%d)", g.reconcileLog, g.revOfLocked(bondID), startRev)
				}

				// Failed bond referent check (missing companion referent) fails with ErrBondIntegrity and ZERO writes.
				delete(g.states, companionID)
				if _, err := authority.ValidateBond(ctx, bondID, playerID, companionID); !errors.Is(err, ErrBondIntegrity) {
					t.Fatalf("ValidateBond(missing companion) = %v, want ErrBondIntegrity", err)
				}
				if _, err := authority.ResetHint(ctx, bondID); !errors.Is(err, ErrBondIntegrity) {
					t.Fatalf("ResetHint(missing companion) = %v, want ErrBondIntegrity", err)
				}
				if len(g.reconcileLog) != 0 || g.revOfLocked(bondID) != startRev {
					t.Fatalf("rejected referent checks mutated graph: reconciles=%v rev=%d (want 0/%d)", g.reconcileLog, g.revOfLocked(bondID), startRev)
				}
			})
		}
	})

	t.Run("interrupted first transition recovers via explicit ResetHint", func(t *testing.T) {
		authority, g, bondID := validAuthority(t)
		now := time.Now().UTC()
		g.states[bondID].Triples = append(g.states[bondID].Triples, message.Triple{
			Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(),
			Object: string(vocabulary.HintLevelConnect), Source: hintLadderSource, Timestamp: now, Confidence: 1, Context: bondID,
		})

		bond, err := authority.ResetHint(ctx, bondID)
		if err != nil || bond.HintLevel != vocabulary.HintLevelNudge {
			t.Fatalf("ResetHint after interrupted transition = %+v err=%v, want nudge", bond, err)
		}
		if len(g.reconcileLog) != 1 || g.reconcileLog[0] == 0 {
			t.Fatalf("reconcileLog = %v, want 1 revision-fenced reconcile", g.reconcileLog)
		}

		// Explicit ResetHint on an interrupted first knowledge reset (nudge + watermark 101)
		// also retires the dangling world-import seed while preserving watermark 101.
		authority2, g2, bondID2 := validAuthority(t)
		g2.states[bondID2].Triples = append(g2.states[bondID2].Triples,
			message.Triple{
				Subject: bondID2, Predicate: vocabulary.CompanionBondHintLevel.String(),
				Object: string(vocabulary.HintLevelNudge), Source: hintLadderSource, Timestamp: now, Confidence: 1, Context: bondID2,
			},
			message.Triple{
				Subject: bondID2, Predicate: vocabulary.CompanionBondHintResetRevision.String(),
				Object: "101", Source: hintLadderSource, Timestamp: now, Confidence: 1, Context: bondID2,
			},
		)
		bond2, err := authority2.ResetHint(ctx, bondID2)
		if err != nil || bond2.HintLevel != vocabulary.HintLevelNudge || bond2.HintResetRevision != 101 {
			t.Fatalf("ResetHint on interrupted reset = %+v err=%v, want nudge + watermark 101", bond2, err)
		}
		if len(g2.reconcileLog) != 1 || g2.reconcileLog[0] == 0 {
			t.Fatalf("reconcileLog2 = %v, want 1 revision-fenced seed retirement", g2.reconcileLog)
		}
	})

	t.Run("unrelated duplicate, impossible combinations, or malformed hint states fail with zero writes", func(t *testing.T) {
		now := time.Now().UTC()
		cases := []struct {
			name   string
			mutate func(bondID string, g *authorityGraph)
		}{
			{
				name: "impossible next-step plus watermark 101 alongside world-import nudge",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelNextStep), Source: hintLadderSource, Timestamp: now},
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "101", Source: hintLadderSource, Timestamp: now},
					)
				},
			},
			{
				name: "impossible connect plus watermark 101 alongside world-import nudge",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelConnect), Source: hintLadderSource, Timestamp: now},
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "101", Source: hintLadderSource, Timestamp: now},
					)
				},
			},
			{
				name: "impossible next-step without watermark alongside world-import nudge",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelNextStep), Source: hintLadderSource, Timestamp: now},
					)
				},
			},
			{
				name: "impossible nudge without watermark alongside world-import nudge",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelNudge), Source: hintLadderSource, Timestamp: now},
					)
				},
			},
			{
				name: "two companion-hint-ladder levels",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelNudge), Source: hintLadderSource, Timestamp: now},
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelConnect), Source: hintLadderSource, Timestamp: now},
					)
				},
			},
			{
				name: "non-nudge world-import seed",
				mutate: func(bondID string, g *authorityGraph) {
					for i := range g.states[bondID].Triples {
						if g.states[bondID].Triples[i].Predicate == vocabulary.CompanionBondHintLevel.String() {
							g.states[bondID].Triples[i].Object = string(vocabulary.HintLevelConnect)
						}
					}
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelNudge), Source: hintLadderSource, Timestamp: now},
					)
				},
			},
			{
				name: "world-import carries watermark",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "10", Source: payload.WorldImportSource, Timestamp: now, Context: "starter@1.0.0"},
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelNudge), Source: hintLadderSource, Timestamp: now},
					)
				},
			},
			{
				name: "unexpected third source",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelNudge), Source: "rogue-source", Timestamp: now},
					)
				},
			},
			{
				name: "invalid ladder level",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: "bogus", Source: hintLadderSource, Timestamp: now},
					)
				},
			},
			{
				name: "zero ladder watermark",
				mutate: func(bondID string, g *authorityGraph) {
					g.states[bondID].Triples = append(g.states[bondID].Triples,
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(vocabulary.HintLevelNudge), Source: hintLadderSource, Timestamp: now},
						message.Triple{Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(), Object: "0", Source: hintLadderSource, Timestamp: now},
					)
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
