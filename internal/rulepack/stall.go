package rulepack

import (
	"encoding/json"
	"fmt"

	"github.com/c360studio/semengine/processor/rule"
	"github.com/c360studio/semengine/processor/rule/expression"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

// DefaultTurnPhaseDeadline is the wall-clock duration a turn may remain in one
// non-terminal phase before SemEngine's operational deadline rule triggers a
// live stalled-turn check.
const DefaultTurnPhaseDeadline = "5m"

// StallDeadlineDefinitions returns one operational SemEngine deadline rule per
// non-terminal turn phase, publishing semmachina.turn.stalled.<phase> onto
// TURN_STAGES when a turn stays in that phase past DefaultTurnPhaseDeadline.
//
// Kept outside turn-sequencing.json so sequencing hops remain pure edge rules
// with zero wall-clock timers (pack.go:122).
func StallDeadlineDefinitions() ([]rule.Definition, error) {
	handlers, err := rule.NewHandlers(nil, rule.HandlerConfig{})
	if err != nil {
		return nil, fmt.Errorf("build stall deadline rule handlers: %w", err)
	}
	phases := NonTerminalTurnPhases()
	definitions := make([]rule.Definition, 0, len(phases))
	for _, phase := range phases {
		subject, err := StallSubjectForPhase(phase)
		if err != nil {
			return nil, err
		}
		rawAction, err := json.Marshal(struct {
			Type          string `json:"type"`
			Subject       string `json:"subject"`
			MaxIterations int    `json:"max_iterations"`
		}{
			Type:          rule.ActionTypePublish,
			Subject:       subject,
			MaxIterations: 1,
		})
		if err != nil {
			return nil, fmt.Errorf("encode stall deadline action for %q: %w", phase, err)
		}
		var action rule.Action
		if err := json.Unmarshal(rawAction, &action); err != nil {
			return nil, fmt.Errorf("decode stall deadline action for %q: %w", phase, err)
		}
		id := "turn-stalled-" + string(phase)
		definition := rule.Definition{
			ID:          id,
			Type:        "expression",
			Name:        "A turn parked in " + string(phase) + " triggers a live stall check",
			Description: "Operational wall-clock deadline for live stalled-turn detection; leaving the phase cancels the timer.",
			Enabled:     true,
			Logic:       "and",
			Entity:      rule.EntityConfig{Pattern: EntityPattern},
			Conditions: []expression.ConditionExpression{
				{Field: vocabulary.TurnPhaseCurrent.String(), Operator: "eq", Value: string(phase)},
			},
			Deadline:   DefaultTurnPhaseDeadline,
			OnDeadline: []rule.Action{action},
		}
		if _, err := rule.Load(definition, PackID, handlers); err != nil {
			return nil, fmt.Errorf("stall deadline rule %q: %w", definition.ID, err)
		}
		definitions = append(definitions, definition)
	}
	return definitions, nil
}
