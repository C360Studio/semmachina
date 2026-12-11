package world_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/c360studio/semengine/processor/rule/expression"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

func packageWithChroniclerFS(packsYAML string) fstest.MapFS {
	fsys := minimalPackageFS()
	fsys["personas/chronicler.json"] = &fstest.MapFile{Data: []byte(
		`{"id":"starter/chronicler","category":100,"roles":["chronicler"],"content":"Chronicle salient turns."}`)}
	if packsYAML != "" {
		fsys[world.PacksFile] = &fstest.MapFile{Data: []byte(packsYAML)}
	}
	return fsys
}

// spec: experience-packs / Mechanics packs declare optional salience thresholds and ordered turn-bound rules
func TestLoadPackage_SalienceThresholdDefaultsDisabledAndEnforcesChroniclerAndClosedFields(t *testing.T) {
	// Omitted salience configuration defaults to disabled and does not require chronicler.
	pkg, err := world.LoadPackage(catalogPackageFS(), world.LoadOptions{})
	if err != nil {
		t.Fatalf("LoadPackage without salience config: %v", err)
	}
	plan, err := pkg.Resolve(world.InstanceConfig{
		Org: "c360", Platform: "local", WorldNS: "w1",
		Player: world.PlayerBinding{LocalID: "p1", Name: "Player", Character: "local:rook"},
	})
	if err != nil {
		t.Fatalf("Resolve default disabled salience: %v", err)
	}
	if plan.Experience.SalienceThreshold != vocabulary.SalienceThresholdDisabled ||
		len(plan.Experience.SalienceRules) != 0 {
		t.Fatalf("default salience experience = (%q, %d rules), want (disabled, 0)",
			plan.Experience.SalienceThreshold, len(plan.Experience.SalienceRules))
	}

	// Valid chronicler-covered catalog compiles ordered rules.
	validSalienceCatalog := `version: 1
defaults:
  persona_pack: with_chronicler
  mechanics_pack: chronicled
persona_packs:
  with_chronicler:
    files:
      - personas/adjudicator.json
      - personas/narrator.json
      - personas/chronicler.json
  no_chronicler:
    files:
      - personas/adjudicator.json
      - personas/narrator.json
mechanics_packs:
  quiet:
    files: []
  chronicled:
    files: []
    salience_threshold: moderate
    salience_rules:
      - id: character_death
        level: high
        marker: character-death
        conditions:
          - field: effects.statuses
            operator: array_contains
            value: dead
      - id: critical_outcome
        level: high
        marker: critical-outcome
        logic: and
        conditions:
          - field: roll.dice_total
            operator: in
            value: [2, 12]
          - field: verdict.risk
            operator: eq
            value: high
      - id: case_solved
        level: high
        marker: case-milestone
        conditions:
          - field: case.accusation_outcome
            operator: eq
            value: correct
`
	loaded, err := world.LoadPackage(packageWithChroniclerFS(validSalienceCatalog), world.LoadOptions{})
	if err != nil {
		t.Fatalf("LoadPackage valid salience catalog: %v", err)
	}
	resolved, err := loaded.Resolve(world.InstanceConfig{
		Org: "c360", Platform: "local", WorldNS: "w1",
		Player: world.PlayerBinding{LocalID: "p1", Name: "Player", Character: "local:rook"},
	})
	if err != nil {
		t.Fatalf("Resolve valid salience catalog: %v", err)
	}
	if resolved.Experience.SalienceThreshold != vocabulary.SalienceThresholdModerate ||
		len(resolved.Experience.SalienceRules) != 3 {
		t.Fatalf("resolved salience = (%q, %d rules), want (moderate, 3)",
			resolved.Experience.SalienceThreshold, len(resolved.Experience.SalienceRules))
	}

	// Selecting a non-chronicler persona pack alongside an active mechanics threshold refuses at Resolve.
	_, err = loaded.Resolve(world.InstanceConfig{
		Org: "c360", Platform: "local", WorldNS: "w1",
		Player: world.PlayerBinding{LocalID: "p1", Name: "Player", Character: "local:rook"},
		Experience: world.ExperienceSelection{
			PersonaPack:   "no_chronicler",
			MechanicsPack: "chronicled",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "chronicler") || !strings.Contains(err.Error(), world.PacksFile) {
		t.Fatalf("Resolve accepted active threshold without chronicler coverage: %v", err)
	}

	// Invalid load-time catalog configurations must fail closed naming packs.yaml and the offending item.
	refused := map[string]struct {
		yaml string
		want []string
	}{
		"missing chronicler on default active pack": {
			yaml: strings.Replace(validSalienceCatalog,
				"  persona_pack: with_chronicler", "  persona_pack: no_chronicler", 1),
			want: []string{world.PacksFile, "no_chronicler", "chronicler"},
		},
		"salience_threshold on persona_packs": {
			yaml: strings.Replace(validSalienceCatalog,
				"  no_chronicler:\n    files:",
				"  no_chronicler:\n    salience_threshold: low\n    files:", 1),
			want: []string{world.PacksFile, "salience_threshold"},
		},
		"invalid threshold value": {
			yaml: strings.Replace(validSalienceCatalog,
				"salience_threshold: moderate", "salience_threshold: extreme", 1),
			want: []string{world.PacksFile, "extreme"},
		},
		"live mutable case.phase refused": {
			yaml: strings.Replace(validSalienceCatalog,
				"field: case.accusation_outcome", "field: case.phase", 1),
			want: []string{world.PacksFile, "case.phase"},
		},
		"redundant case.solved alias refused": {
			yaml: strings.Replace(validSalienceCatalog,
				"field: case.accusation_outcome", "field: case.solved", 1),
			want: []string{world.PacksFile, "case.solved"},
		},
		"secret case.solution.culprit refused": {
			yaml: strings.Replace(validSalienceCatalog,
				"field: case.accusation_outcome", "field: case.solution.culprit", 1),
			want: []string{world.PacksFile, "case.solution.culprit"},
		},
		"stateful transition operator refused": {
			yaml: strings.Replace(validSalienceCatalog,
				"operator: eq\n            value: correct", "operator: transition\n            value: correct", 1),
			want: []string{world.PacksFile, "transition"},
		},
		"stateful $entity.lifecycle.phase refused": {
			yaml: strings.Replace(validSalienceCatalog,
				"field: case.accusation_outcome", "field: $entity.lifecycle.phase", 1),
			want: []string{world.PacksFile, "$entity.lifecycle.phase"},
		},
	}
	for name, tc := range refused {
		t.Run(name, func(t *testing.T) {
			_, loadErr := world.LoadPackage(packageWithChroniclerFS(tc.yaml), world.LoadOptions{})
			if loadErr == nil {
				t.Fatalf("LoadPackage accepted invalid catalog (%s)", name)
			}
			for _, w := range tc.want {
				if !strings.Contains(loadErr.Error(), w) {
					t.Fatalf("error %q missing %q", loadErr, w)
				}
			}
		})
	}
}

// spec: chronicler / Closed scene salience vocabulary and ordered turn-bound pack rule evaluation
func TestEvaluateSalience_OverlappingPackOrderTieBreakDiceTotalAndTurnBoundAccusation(t *testing.T) {
	rules := []world.SalienceRule{
		{
			ID:     "character_death",
			Level:  vocabulary.SalienceHigh,
			Marker: vocabulary.SalienceMarkerCharacterDeath,
			Conditions: []expression.ConditionExpression{
				{Field: "effects.statuses", Operator: expression.OpArrayContains, Value: "dead"},
			},
		},
		{
			ID:     "critical_outcome",
			Level:  vocabulary.SalienceHigh,
			Marker: vocabulary.SalienceMarkerCriticalOutcome,
			Logic:  expression.LogicAnd,
			Conditions: []expression.ConditionExpression{
				{Field: "roll.dice_total", Operator: expression.OpIn, Value: []any{2, 12}},
				{Field: "verdict.risk", Operator: expression.OpEqual, Value: "high"},
			},
		},
		{
			ID:     "case_solved",
			Level:  vocabulary.SalienceHigh,
			Marker: vocabulary.SalienceMarkerCaseMilestone,
			Conditions: []expression.ConditionExpression{
				{Field: "case.accusation_outcome", Operator: expression.OpEqual, Value: "correct"},
			},
		},
		{
			ID:     "moderate_harm",
			Level:  vocabulary.SalienceModerate,
			Marker: vocabulary.SalienceMarkerWorldReaction,
			Conditions: []expression.ConditionExpression{
				{Field: "verdict.consequence", Operator: expression.OpEqual, Value: "harm"},
			},
		},
	}

	// Modified natural-12 roll (Dice=[6,6], ModifierTotal=+1 -> dice_total=12, total=13)
	// overlapping with dead status AND equal narrator salience="high" selects the FIRST
	// matching high pack rule's marker ("character-death") deterministically live and on replay.
	overlappingFacts := world.SalienceTurnFacts{
		Verdict: &payload.Verdict{
			TurnID: "turn-1",
			Scalars: payload.VerdictScalars{
				Plausibility: vocabulary.PlausibilityPlausible,
				Risk:         vocabulary.RiskHigh,
				Consequence:  vocabulary.ConsequenceHarm,
				RequiresRoll: true,
			},
		},
		Roll: &payload.RollResult{
			TurnID:        "turn-1",
			Dice:          []int{6, 6},
			ModifierTotal: 1,
			Total:         13,
			Band:          vocabulary.BandFull,
		},
		Effects: &payload.EffectBatch{
			TurnID: "turn-1",
			Band:   vocabulary.BandFull,
			Intents: []payload.EffectIntent{
				{
					Type:   vocabulary.EffectSetStatus,
					Target: "c360.local.w1.world.character.hollis",
					Status: vocabulary.StatusDead,
				},
			},
		},
	}
	liveGot, err := world.EvaluateSalience(rules, overlappingFacts, vocabulary.SalienceHigh)
	if err != nil {
		t.Fatalf("EvaluateSalience overlapping live: %v", err)
	}
	replayGot, err := world.EvaluateSalience(rules, overlappingFacts, vocabulary.SalienceHigh)
	if err != nil {
		t.Fatalf("EvaluateSalience overlapping replay: %v", err)
	}
	wantOverlap := world.SalienceEvaluation{
		Level:  vocabulary.SalienceHigh,
		Marker: vocabulary.SalienceMarkerCharacterDeath,
	}
	if liveGot != wantOverlap || replayGot != wantOverlap {
		t.Fatalf("overlapping tie-break live=%+v replay=%+v, want %+v", liveGot, replayGot, wantOverlap)
	}

	// Reversing the two high rules proves pack declaration order governs equal-level ties.
	swapped := []world.SalienceRule{rules[1], rules[0], rules[2], rules[3]}
	swappedGot, err := world.EvaluateSalience(swapped, overlappingFacts, vocabulary.SalienceHigh)
	if err != nil {
		t.Fatalf("EvaluateSalience swapped: %v", err)
	}
	if swappedGot.Marker != vocabulary.SalienceMarkerCriticalOutcome {
		t.Fatalf("swapped pack order marker = %q, want critical-outcome", swappedGot.Marker)
	}

	// Modified 11+1=12 (dice_total=11, total=12) MUST NOT match roll.dice_total in [2, 12];
	// while natural [6,6] + 1 = 13 without death DOES match critical-outcome!
	modifiedTwelveNotNatural := world.SalienceTurnFacts{
		Verdict: overlappingFacts.Verdict,
		Roll: &payload.RollResult{
			TurnID: "turn-2", Dice: []int{5, 6}, ModifierTotal: 1, Total: 12, Band: vocabulary.BandFull,
		},
	}
	nonNaturalGot, err := world.EvaluateSalience(rules, modifiedTwelveNotNatural, vocabulary.SalienceNone)
	if err != nil {
		t.Fatalf("EvaluateSalience modified 12: %v", err)
	}
	if nonNaturalGot.Level != vocabulary.SalienceModerate || nonNaturalGot.Marker != vocabulary.SalienceMarkerWorldReaction {
		t.Fatalf("modified 11+1=12 matched critical-outcome via roll.total instead of roll.dice_total: %+v", nonNaturalGot)
	}

	// Strictly higher narrator salience upgrades moderate pack match to high + narrative-turn.
	upgradedGot, err := world.EvaluateSalience(rules, modifiedTwelveNotNatural, vocabulary.SalienceHigh)
	if err != nil {
		t.Fatalf("EvaluateSalience narrator upgrade: %v", err)
	}
	if upgradedGot.Level != vocabulary.SalienceHigh || upgradedGot.Marker != vocabulary.SalienceMarkerNarrativeTurn {
		t.Fatalf("narrator upgrade = %+v, want {high narrative-turn}", upgradedGot)
	}

	// Investigation Turn A (not-applicable accusation) vs solving Turn B (correct accusation):
	// Turn A evaluates identically (none/none) both live and when repaired after Turn B enters denouement.
	turnAFacts := world.SalienceTurnFacts{
		Verdict: &payload.Verdict{
			TurnID: "turn-a",
			Scalars: payload.VerdictScalars{
				Plausibility: vocabulary.PlausibilityCertain,
				Risk:         vocabulary.RiskNone,
				Consequence:  vocabulary.ConsequenceNone,
				RequiresRoll: false,
			},
		},
		Accusation: &content.AccusationRecord{
			TurnID: "turn-a",
			Status: content.AccusationNotApplicable,
		},
		CaseProgress: &content.CaseProgressRecord{
			TurnID: "turn-a",
			Status: content.CaseProgressNotApplicable,
		},
	}
	turnALive, err := world.EvaluateSalience(rules, turnAFacts, vocabulary.SalienceNone)
	if err != nil {
		t.Fatalf("Turn A live: %v", err)
	}

	turnBFacts := world.SalienceTurnFacts{
		Verdict: turnAFacts.Verdict,
		Accusation: &content.AccusationRecord{
			TurnID: "turn-b",
			Status: content.AccusationResultRecorded,
			Result: &payload.AccusationResult{
				ResultID:   "res-b",
				TurnID:     "turn-b",
				DecisionID: "dec-b",
				CaseID:     "c360.local.w1.mystery.case.bellweather",
				Outcome:    payload.AccusationCorrect,
			},
		},
	}
	turnBGot, err := world.EvaluateSalience(rules, turnBFacts, vocabulary.SalienceNone)
	if err != nil {
		t.Fatalf("Turn B solving: %v", err)
	}
	turnARepairedAfterDenouement, err := world.EvaluateSalience(rules, turnAFacts, vocabulary.SalienceNone)
	if err != nil {
		t.Fatalf("Turn A repaired: %v", err)
	}

	if turnALive.Level != vocabulary.SalienceNone || turnALive.Marker != vocabulary.SalienceMarkerNone {
		t.Fatalf("Turn A live = %+v, want {none none}", turnALive)
	}
	if turnARepairedAfterDenouement != turnALive {
		t.Fatalf("Turn A changed after Turn B solved case: live=%+v repaired=%+v",
			turnALive, turnARepairedAfterDenouement)
	}
	if turnBGot.Level != vocabulary.SalienceHigh || turnBGot.Marker != vocabulary.SalienceMarkerCaseMilestone {
		t.Fatalf("Turn B solving = %+v, want {high case-milestone}", turnBGot)
	}
}

// spec: chronicler / Closed scene salience vocabulary and ordered turn-bound pack rule evaluation
func FuzzEvaluateSalienceMatchesReferenceOracle(f *testing.F) {
	f.Add([]byte{1, 2, 3, 0}, uint8(0))
	f.Add([]byte{3, 3, 2, 1}, uint8(3))
	f.Add([]byte{0, 0, 0, 0}, uint8(2))
	f.Add([]byte{1, 3, 3, 2}, uint8(1))

	levels := []vocabulary.SalienceLevel{
		vocabulary.SalienceNone,
		vocabulary.SalienceLow,
		vocabulary.SalienceModerate,
		vocabulary.SalienceHigh,
	}
	markers := []vocabulary.SalienceMarker{
		vocabulary.SalienceMarkerCharacterDeath,
		vocabulary.SalienceMarkerCriticalOutcome,
		vocabulary.SalienceMarkerCaseMilestone,
		vocabulary.SalienceMarkerWorldReaction,
	}

	f.Fuzz(func(t *testing.T, rawRules []byte, narratorIdx uint8) {
		if len(rawRules) > 16 {
			rawRules = rawRules[:16]
		}
		narrator := levels[int(narratorIdx)%len(levels)]

		facts := world.SalienceTurnFacts{
			Verdict: &payload.Verdict{
				TurnID: "turn-fuzz",
				Scalars: payload.VerdictScalars{
					Plausibility: vocabulary.PlausibilityPlausible,
					Risk:         vocabulary.RiskHigh,
					Consequence:  vocabulary.ConsequenceHarm,
				},
			},
		}

		rules := make([]world.SalienceRule, 0, len(rawRules))
		// Independent reference oracle derived straight from the spec requirement:
		// first matching rule at maximum rank wins; strictly higher narrator rank wins narrative-turn.
		oracleRank := 0
		oracleLevel := vocabulary.SalienceNone
		oracleMarker := vocabulary.SalienceMarkerNone

		for i, b := range rawRules {
			matches := (b & 1) == 1
			lvl := levels[1+int((b>>1)%3)] // positive levels: low, moderate, high
			mkr := markers[int((b>>3))%len(markers)]
			wantVal := "low"
			if matches {
				wantVal = "high"
			}
			rules = append(rules, world.SalienceRule{
				ID:     fmt.Sprintf("r%d", i),
				Level:  lvl,
				Marker: mkr,
				Conditions: []expression.ConditionExpression{
					{Field: "verdict.risk", Operator: expression.OpEqual, Value: wantVal},
				},
			})
			if matches && lvl.Rank() > oracleRank {
				oracleRank = lvl.Rank()
				oracleLevel = lvl
				oracleMarker = mkr
			}
		}
		if narrator.Rank() > oracleRank {
			oracleLevel = narrator
			oracleMarker = vocabulary.SalienceMarkerNarrativeTurn
		}

		got1, err := world.EvaluateSalience(rules, facts, narrator)
		if err != nil {
			t.Fatalf("EvaluateSalience: %v", err)
		}
		got2, err := world.EvaluateSalience(rules, facts, narrator)
		if err != nil {
			t.Fatalf("EvaluateSalience replay: %v", err)
		}
		if got1 != got2 {
			t.Fatalf("non-deterministic evaluation: %+v vs %+v", got1, got2)
		}
		if got1.Level != oracleLevel || got1.Marker != oracleMarker {
			t.Fatalf("got %+v, reference oracle want {%q %q}", got1, oracleLevel, oracleMarker)
		}
	})
}
