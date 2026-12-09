package rulepack_test

import (
	"testing"

	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: turn-sequencing / Stalled turns are detected and revisited while running
func TestStallDeadlineDefinitions_CoverEveryNonTerminalPhaseAndExcludeTerminals(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}

	defs, err := rulepack.StallDeadlineDefinitions()
	if err != nil {
		t.Fatalf("StallDeadlineDefinitions: %v", err)
	}

	wantPhases := rulepack.NonTerminalTurnPhases()
	if len(defs) != len(wantPhases) {
		t.Fatalf("got %d stall deadline rules, want %d", len(defs), len(wantPhases))
	}

	seen := make(map[vocabulary.TurnPhase]bool, len(defs))
	for _, def := range defs {
		if def.Deadline != "5m" {
			t.Errorf("rule %q deadline = %q, want %q", def.ID, def.Deadline, "5m")
		}
		if len(def.OnEnter) != 0 || len(def.OnRecovery) != 0 || len(def.WhileTrue) != 0 {
			t.Errorf("rule %q must fire only on_deadline, not on_enter/on_recovery/while_true", def.ID)
		}
		if len(def.OnDeadline) != 1 {
			t.Fatalf("rule %q has %d on_deadline actions, want 1", def.ID, len(def.OnDeadline))
		}
		subject, err := rulepack.PublishSubject(def.OnDeadline[0])
		if err != nil {
			t.Fatalf("rule %q PublishSubject: %v", def.ID, err)
		}
		phase, ok := rulepack.PhaseForStallSubject(subject)
		if !ok {
			t.Fatalf("rule %q publishes unknown stall subject %q", def.ID, subject)
		}
		if phase.IsTerminal() {
			t.Fatalf("rule %q targets terminal phase %q", def.ID, phase)
		}
		seen[phase] = true
	}

	for _, phase := range wantPhases {
		if !seen[phase] {
			t.Errorf("non-terminal phase %q has no stall deadline rule", phase)
		}
	}
	for _, terminal := range []vocabulary.TurnPhase{vocabulary.PhaseComplete, vocabulary.PhaseFailed} {
		if _, err := rulepack.StallSubjectForPhase(terminal); err == nil {
			t.Errorf("terminal phase %q unexpectedly accepted by StallSubjectForPhase", terminal)
		}
	}

	// Verify ProcessorConfig() composes and validates all ports with stall deadline rules included.
	if _, err := rulepack.ProcessorConfig(); err != nil {
		t.Fatalf("ProcessorConfig with stall deadline rules: %v", err)
	}
}
