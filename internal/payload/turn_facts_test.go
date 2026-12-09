package payload_test

import (
	"testing"
	"time"

	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: turn-sequencing / Turn timing, failing persona loop, and cap facts are graph predicates
func TestTurnState_LoopFailureProjectsZeroIterationsAndCap(t *testing.T) {
	state := &payload.TurnState{
		TurnID: testTurnID,
		Phase:  vocabulary.PhaseFailed,
		Reason: vocabulary.FailurePersonaLoopFailed,
		Loop: &payload.TurnLoopFailure{
			LoopID:     "loop-zero",
			Iterations: 0,
			Cap:        3,
		},
	}
	triples, err := state.Triples(testTurnEntity, "turn-recorder", testTime)
	if err != nil {
		t.Fatalf("Triples: %v", err)
	}
	want := map[string]any{
		vocabulary.TurnPhaseCurrent.String():   string(vocabulary.PhaseFailed),
		vocabulary.TurnFailureReason.String():  string(vocabulary.FailurePersonaLoopFailed),
		vocabulary.TurnTimeEnded.String():      testTime.UTC().Format(time.RFC3339Nano),
		vocabulary.TurnLoopID.String():         "loop-zero",
		vocabulary.TurnLoopIterations.String(): 0,
		vocabulary.TurnLoopCap.String():        3,
	}
	if len(triples) != len(want) {
		t.Fatalf("emitted %d triples, want %d: %+v", len(triples), len(want), triples)
	}
	for _, triple := range triples {
		expected, ok := want[triple.Predicate]
		if !ok {
			t.Fatalf("unexpected predicate %q", triple.Predicate)
		}
		if triple.Object != expected {
			t.Fatalf("%q = %#v, want %#v", triple.Predicate, triple.Object, expected)
		}
	}

	// Negative iterations, zero cap, and loop facts on a non-failed phase are refused.
	for _, tc := range []struct {
		name  string
		state *payload.TurnState
	}{
		{
			name: "negative iterations",
			state: &payload.TurnState{
				TurnID: testTurnID, Phase: vocabulary.PhaseFailed, Reason: vocabulary.FailurePersonaLoopFailed,
				Loop: &payload.TurnLoopFailure{LoopID: "l", Iterations: -1, Cap: 3},
			},
		},
		{
			name: "zero cap",
			state: &payload.TurnState{
				TurnID: testTurnID, Phase: vocabulary.PhaseFailed, Reason: vocabulary.FailurePersonaLoopFailed,
				Loop: &payload.TurnLoopFailure{LoopID: "l", Iterations: 0, Cap: 0},
			},
		},
		{
			name: "loop on non-failed phase",
			state: &payload.TurnState{
				TurnID: testTurnID, Phase: vocabulary.PhaseAdjudicating,
				Loop: &payload.TurnLoopFailure{LoopID: "l", Iterations: 0, Cap: 3},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.state.Triples(testTurnEntity, "turn-recorder", testTime); err == nil {
				t.Fatalf("expected %s to be refused", tc.name)
			}
		})
	}
}

// spec: turn-sequencing / Turn timing, failing persona loop, and cap facts are graph predicates
func TestTurnResume_ProjectsAttemptsAndCapAndReadsTimestamp(t *testing.T) {
	record := &payload.TurnResume{TurnID: testTurnID, Attempts: 1, Cap: 2}
	triples, err := record.Triples(testTurnEntity, "turn-resume", testTime)
	if err != nil {
		t.Fatalf("Triples: %v", err)
	}
	want := map[string]any{
		vocabulary.TurnResumeAttempts.String(): 1,
		vocabulary.TurnResumeCap.String():      2,
	}
	if len(triples) != len(want) {
		t.Fatalf("emitted %d triples, want %d: %+v", len(triples), len(want), triples)
	}
	for _, triple := range triples {
		if want[triple.Predicate] != triple.Object {
			t.Fatalf("%q = %#v, want %#v", triple.Predicate, triple.Object, want[triple.Predicate])
		}
	}

	ts, ok, err := payload.ResumeAttemptTimestampFromTriples(triples)
	if err != nil || !ok {
		t.Fatalf("ResumeAttemptTimestampFromTriples = (%v, %v, %v), want (%v, true, nil)", ts, ok, err, testTime.UTC())
	}
	if !ts.Equal(testTime.UTC()) {
		t.Fatalf("timestamp = %v, want %v", ts, testTime.UTC())
	}

	bad := &payload.TurnResume{TurnID: testTurnID, Attempts: 1, Cap: 0}
	if _, err := bad.Triples(testTurnEntity, "turn-resume", testTime); err == nil {
		t.Fatal("expected zero resume cap to be refused")
	}
}
