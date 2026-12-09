package rulepack

import (
	"encoding/json"
	"fmt"

	"github.com/c360studio/semengine/processor/rule"
	"github.com/c360studio/semengine/processor/rule/expression"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

// CaseEntityPattern is the exact case lifecycle watch scope.
const CaseEntityPattern = "*.*.*." + vocabulary.DomainMystery + ".case.*"

type caseEdge struct {
	id   string
	kind vocabulary.CaseLifecycleEventKind
	from vocabulary.CasePhase
	to   vocabulary.CasePhase
}

// caseEdges declares the four legal case lifecycle transitions.
//
// There is deliberately NO edge out of CasePhaseAccusation on an incorrect
// accusation (openspec/specs/mystery-case/spec.md: "A wrong accusation SHALL
// remain in `accusation`, and a correct accusation SHALL enter terminal
// `denouement`"). Staying in `accusation` lets the player continue
// investigating or submit a corrected accusation without revealing partial
// dimensions, until a correct accusation unlocks `denouement`.
var caseEdges = []caseEdge{
	{"case-body-observed-enters-discovery", vocabulary.CaseEventBodyObserved, vocabulary.CasePhaseColdOpen, vocabulary.CasePhaseDiscovery},
	{"case-investigation-started-enters-investigation", vocabulary.CaseEventInvestigationStarted, vocabulary.CasePhaseDiscovery, vocabulary.CasePhaseInvestigation},
	{"case-accusation-submitted-enters-accusation", vocabulary.CaseEventAccusationSubmitted, vocabulary.CasePhaseInvestigation, vocabulary.CasePhaseAccusation},
	{"case-correct-accusation-enters-denouement", vocabulary.CaseEventAccusationCorrect, vocabulary.CasePhaseAccusation, vocabulary.CasePhaseDenouement},
}

// CaseLifecycleDefinitions returns one built-in rule for each legal case edge.
func CaseLifecycleDefinitions() ([]rule.Definition, error) {
	handlers, err := rule.NewHandlers(nil, rule.HandlerConfig{LifecycleActions: true})
	if err != nil {
		return nil, fmt.Errorf("build case lifecycle rule handlers: %w", err)
	}
	definitions := make([]rule.Definition, 0, len(caseEdges))
	for _, edge := range caseEdges {
		rawAction, err := json.Marshal(struct {
			Type     string `json:"type"`
			Workflow string `json:"workflow"`
			Phase    string `json:"phase"`
		}{
			Type:     rule.ActionTypeLifecycleTransition,
			Workflow: vocabulary.CaseWorkflowName,
			Phase:    string(edge.to),
		})
		if err != nil {
			return nil, fmt.Errorf("encode case lifecycle action %q: %w", edge.id, err)
		}
		var action rule.Action
		if err := json.Unmarshal(rawAction, &action); err != nil {
			return nil, fmt.Errorf("decode case lifecycle action %q: %w", edge.id, err)
		}
		definition := rule.Definition{
			ID:          edge.id,
			Type:        "expression",
			Name:        edge.id,
			Description: "Advance the case only from a complete structural event receipt.",
			Enabled:     true,
			Logic:       "and",
			Entity:      rule.EntityConfig{Pattern: CaseEntityPattern},
			Conditions: []expression.ConditionExpression{
				{Field: vocabulary.CaseLifecyclePhase.String(), Operator: "eq", Value: string(edge.from)},
				{Field: vocabulary.CaseLifecycleEventID.String(), Operator: "ne", Value: ""},
				{Field: vocabulary.CaseLifecycleEventKindPredicate.String(), Operator: "eq", Value: string(edge.kind)},
				{Field: vocabulary.CaseLifecycleFromPhase.String(), Operator: "eq", Value: string(edge.from)},
				{Field: vocabulary.CaseLifecycleToPhase.String(), Operator: "eq", Value: string(edge.to)},
			},
			OnEnter:    []rule.Action{action},
			OnRecovery: []rule.Action{action},
		}
		if _, err := rule.Load(definition, "case-lifecycle", handlers); err != nil {
			return nil, fmt.Errorf("case lifecycle rule %q: %w", definition.ID, err)
		}
		definitions = append(definitions, definition)
	}
	return definitions, nil
}
