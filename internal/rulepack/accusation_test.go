package rulepack_test

import (
	"encoding/json"
	"testing"

	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/processor/rule"
	"github.com/c360studio/semengine/processor/rule/expression"

	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: turn-sequencing / Rule-chain sequencing with conditional roll
func TestAccusationUniversalBarrierIsRoutedAndRequiredBeforeNarration(t *testing.T) {
	declare(t)
	raw, err := rulepack.ProcessorConfig()
	if err != nil {
		t.Fatal(err)
	}
	var cfg rulepack.ProcessorConfigDoc
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	portFound, interpretationFound, applicationFound := false, false, false
	for _, port := range cfg.Ports.Outputs {
		stream, ok := port.Config.(component.JetStreamPort)
		if ok && stream.StreamName == rulepack.StageStream &&
			len(stream.Subjects) == 1 && stream.Subjects[0] == rulepack.SubjectAccusation {
			portFound = true
		}
	}
	for _, rawRule := range cfg.InlineRules {
		definition, err := rule.DecodeDefinition(rawRule, "inline")
		if err != nil {
			t.Fatal(err)
		}
		switch definition.ID {
		case "turn-interpretation-enters-adjudication":
			interpretationFound = true
			if len(definition.Conditions) != 2 {
				t.Fatalf("interpretation conditions = %#v", definition.Conditions)
			}
			for _, actions := range [][]rule.Action{definition.OnEnter, definition.OnRecovery} {
				found := false
				for _, action := range actions {
					subj, err := rulepack.PublishSubject(action)
					if err != nil {
						t.Fatal(err)
					}
					found = found || subj == rulepack.SubjectAccusation
				}
				if !found {
					t.Fatalf("every committed interpretation does not publish accusation: %#v", actions)
				}
			}
		case "turn-committed-effects-enter-companion":
			applicationFound = true
			fields := map[string]bool{}
			for _, condition := range definition.Conditions {
				fields[condition.Field] = true
			}
			for _, required := range []string{
				vocabulary.TurnEffectsBatch.String(), vocabulary.TurnKnowledgeRef.String(),
				vocabulary.TurnAccusationRef.String(), vocabulary.TurnCaseProgressRef.String(),
			} {
				if !fields[required] {
					t.Fatalf("narration can race missing barrier %s: %#v", required, definition.Conditions)
				}
			}
		}
	}
	if !portFound || !interpretationFound || !applicationFound {
		t.Fatalf("wiring missing: port=%v interpretation=%v application=%v",
			portFound, interpretationFound, applicationFound)
	}
}

func TestApplyingRuleDoesNotMatchUntilUniversalArtifactsLand(t *testing.T) {
	declare(t)
	definitions, err := rulepack.Definitions()
	if err != nil {
		t.Fatal(err)
	}
	var applying rule.Definition
	for _, definition := range definitions {
		if definition.ID == "turn-committed-effects-enter-companion" {
			applying = definition
		}
	}
	if applying.ID == "" {
		t.Fatal("missing applying rule")
	}
	entityID := "c360.semmachina.test.starter.turn.turn-one"
	state := &graph.EntityState{ID: entityID, Triples: []message.Triple{
		{Subject: entityID, Predicate: vocabulary.TurnPhaseCurrent.String(), Object: string(vocabulary.PhaseApplying)},
		{Subject: entityID, Predicate: vocabulary.TurnEffectsBatch.String(), Object: "batch-one"},
		{Subject: entityID, Predicate: vocabulary.TurnKnowledgeRef.String(), Object: "obj://TEST/turn/turn-one/knowledge"},
	}}
	evaluator := expression.NewExpressionEvaluator()
	expr := expression.LogicalExpression{Conditions: applying.Conditions, Logic: applying.Logic}
	matched, err := evaluator.Evaluate(state, expr)
	if err != nil {
		t.Fatal(err)
	}
	if matched {
		t.Fatal("applying rule matched before turn.accusation.ref landed")
	}
	state.Triples = append(state.Triples, message.Triple{Subject: entityID,
		Predicate: vocabulary.TurnAccusationRef.String(), Object: "obj://TEST/turn/turn-one/accusation"})
	matched, err = evaluator.Evaluate(state, expr)
	if err != nil {
		t.Fatal(err)
	}
	if matched {
		t.Fatal("applying rule matched before turn.case-progress.ref landed")
	}
	state.Triples = append(state.Triples, message.Triple{Subject: entityID,
		Predicate: vocabulary.TurnCaseProgressRef.String(), Object: "obj://TEST/turn/turn-one/case-progress"})
	matched, err = evaluator.Evaluate(state, expr)
	if err != nil || !matched {
		t.Fatalf("applying rule after all universal artifacts = %v, %v", matched, err)
	}
}
