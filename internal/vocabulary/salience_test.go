package vocabulary_test

import (
	"slices"
	"testing"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: chronicler / Closed scene salience vocabulary and ordered turn-bound pack rule evaluation
// spec: experience-packs / Mechanics packs declare optional salience thresholds and ordered turn-bound rules
func TestSalienceVocabularies_RankOrderingAndThresholdAdmission(t *testing.T) {
	levels := vocabulary.SalienceLevels()
	wantLevels := []vocabulary.SalienceLevel{
		vocabulary.SalienceNone,
		vocabulary.SalienceLow,
		vocabulary.SalienceModerate,
		vocabulary.SalienceHigh,
	}
	if !slices.Equal(levels, wantLevels) {
		t.Fatalf("SalienceLevels() = %v, want %v", levels, wantLevels)
	}
	for idx, lvl := range levels {
		if got := lvl.Rank(); got != idx {
			t.Fatalf("%q.Rank() = %d, want %d", lvl, got, idx)
		}
		if got := lvl.Positive(); got != (idx > 0) {
			t.Fatalf("%q.Positive() = %t, want %t", lvl, got, idx > 0)
		}
	}
	if vocabulary.SalienceLevel("extreme").Rank() != -1 || vocabulary.SalienceLevel("extreme").Positive() {
		t.Fatal("unregistered salience level reported valid rank or positivity")
	}
	if _, err := vocabulary.ParseSalienceLevel("extreme"); err == nil {
		t.Fatal("ParseSalienceLevel accepted out-of-vocabulary value")
	}

	markers := vocabulary.SalienceMarkers()
	wantMarkers := []vocabulary.SalienceMarker{
		vocabulary.SalienceMarkerNone,
		vocabulary.SalienceMarkerCharacterDeath,
		vocabulary.SalienceMarkerCriticalOutcome,
		vocabulary.SalienceMarkerCaseMilestone,
		vocabulary.SalienceMarkerWorldReaction,
		vocabulary.SalienceMarkerNarrativeTurn,
	}
	if !slices.Equal(markers, wantMarkers) {
		t.Fatalf("SalienceMarkers() = %v, want %v", markers, wantMarkers)
	}
	if _, err := vocabulary.ParseSalienceMarker("boss-fight"); err == nil {
		t.Fatal("ParseSalienceMarker accepted out-of-vocabulary value")
	}

	if vocabulary.SalienceThresholdDisabled.Enabled() {
		t.Fatal("disabled threshold reported Enabled() = true")
	}
	if vocabulary.SalienceThreshold("bogus").Enabled() {
		t.Fatal("invalid threshold reported Enabled() = true")
	}
	for _, th := range []vocabulary.SalienceThreshold{
		vocabulary.SalienceThresholdLow,
		vocabulary.SalienceThresholdModerate,
		vocabulary.SalienceThresholdHigh,
	} {
		if !th.Enabled() {
			t.Fatalf("threshold %q reported Enabled() = false", th)
		}
	}

	// Exact boundary matrix across all thresholds and salience levels.
	matrix := map[vocabulary.SalienceThreshold]map[vocabulary.SalienceLevel]bool{
		vocabulary.SalienceThresholdDisabled: {
			vocabulary.SalienceNone: false, vocabulary.SalienceLow: false,
			vocabulary.SalienceModerate: false, vocabulary.SalienceHigh: false,
		},
		vocabulary.SalienceThresholdLow: {
			vocabulary.SalienceNone: false, vocabulary.SalienceLow: true,
			vocabulary.SalienceModerate: true, vocabulary.SalienceHigh: true,
		},
		vocabulary.SalienceThresholdModerate: {
			vocabulary.SalienceNone: false, vocabulary.SalienceLow: false,
			vocabulary.SalienceModerate: true, vocabulary.SalienceHigh: true,
		},
		vocabulary.SalienceThresholdHigh: {
			vocabulary.SalienceNone: false, vocabulary.SalienceLow: false,
			vocabulary.SalienceModerate: false, vocabulary.SalienceHigh: true,
		},
	}
	for th, row := range matrix {
		for lvl, want := range row {
			if got := th.Allows(lvl); got != want {
				t.Fatalf("threshold %q.Allows(%q) = %t, want %t", th, lvl, got, want)
			}
		}
		if th.Allows(vocabulary.SalienceLevel("unknown")) {
			t.Fatalf("threshold %q allowed an unknown salience level", th)
		}
	}
	if vocabulary.SalienceThreshold("unknown").Allows(vocabulary.SalienceHigh) {
		t.Fatal("unknown threshold allowed high salience")
	}
}
