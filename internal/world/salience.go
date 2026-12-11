package world

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/c360studio/semengine/processor/rule/expression"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// SalienceRule is one compiled, ordered turn-bound structural significance rule
// declared under mechanics_packs.<name>.salience_rules in packs.yaml.
type SalienceRule struct {
	ID         string                           `json:"id"`
	Conditions []expression.ConditionExpression `json:"conditions"`
	Logic      string                           `json:"logic,omitempty"`
	Level      vocabulary.SalienceLevel         `json:"level"`
	Marker     vocabulary.SalienceMarker        `json:"marker"`
}

// SalienceTurnFacts bundles the immutable committed artifacts of one completed
// source turn evaluated against ordered pack salience_rules.
type SalienceTurnFacts struct {
	Verdict      *payload.Verdict
	Roll         *payload.RollResult
	Effects      *payload.EffectBatch
	Accusation   *content.AccusationRecord
	CaseProgress *content.CaseProgressRecord
}

// SalienceEvaluation is the deterministic (level, marker) winner for one
// completed turn.
type SalienceEvaluation struct {
	Level  vocabulary.SalienceLevel
	Marker vocabulary.SalienceMarker
}

// allowedSalienceFields is the closed immutable source-turn field surface
// pack salience_rules may match. Live mutable graph state (such as case.phase)
// and redundant aliases (such as case.solved) are excluded by construction.
var allowedSalienceFields = map[string]bool{
	"verdict.plausibility":    true,
	"verdict.risk":            true,
	"verdict.consequence":     true,
	"verdict.requires_roll":   true,
	"roll.present":            true,
	"roll.band":               true,
	"roll.dice":               true,
	"roll.dice_total":         true,
	"roll.modifier_total":     true,
	"roll.total":              true,
	"effects.band":            true,
	"effects.types":           true,
	"effects.statuses":        true,
	"effects.attributes":      true,
	"case.accusation_outcome": true,
	"case.event_kind":         true,
}

type salienceConditionWire struct {
	Field    string `yaml:"field"`
	Operator string `yaml:"operator"`
	Value    any    `yaml:"value"`
	Required bool   `yaml:"required"`
	From     any    `yaml:"from"`
}

type salienceRuleWire struct {
	ID         string                  `yaml:"id"`
	Conditions []salienceConditionWire `yaml:"conditions"`
	Logic      string                  `yaml:"logic"`
	Level      string                  `yaml:"level"`
	Marker     string                  `yaml:"marker"`
}

func compileSalienceRules(packName string, raw []salienceRuleWire) ([]SalienceRule, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	ops := expression.RegisteredOperators()
	seenIDs := make(map[string]bool, len(raw))
	out := make([]SalienceRule, 0, len(raw))

	for idx, wire := range raw {
		fieldPath := fmt.Sprintf("mechanics_packs.%s.salience_rules[%d]", packName, idx)
		if err := vocabulary.ValidateIDSegment(wire.ID); err != nil {
			return nil, catalogError(fieldPath+".id", err)
		}
		if seenIDs[wire.ID] {
			return nil, catalogError(fieldPath+".id", fmt.Errorf("duplicate salience rule id %q", wire.ID))
		}
		seenIDs[wire.ID] = true

		level, err := vocabulary.ParseSalienceLevel(wire.Level)
		if err != nil {
			return nil, catalogError(fieldPath+".level", err)
		}
		if !level.Positive() {
			return nil, catalogError(fieldPath+".level",
				fmt.Errorf("salience rule %q must declare a positive level (low, moderate, high), got %q", wire.ID, wire.Level))
		}

		marker, err := vocabulary.ParseSalienceMarker(wire.Marker)
		if err != nil {
			return nil, catalogError(fieldPath+".marker", err)
		}
		if marker == vocabulary.SalienceMarkerNone || marker == vocabulary.SalienceMarkerNarrativeTurn {
			return nil, catalogError(fieldPath+".marker",
				fmt.Errorf("salience rule %q must declare a structural marker, got %q", wire.ID, wire.Marker))
		}

		switch wire.Logic {
		case "", expression.LogicAnd, expression.LogicOr:
		default:
			return nil, catalogError(fieldPath+".logic",
				fmt.Errorf("salience rule %q unsupported logic %q (allowed: and, or)", wire.ID, wire.Logic))
		}

		if len(wire.Conditions) == 0 {
			return nil, catalogError(fieldPath+".conditions",
				fmt.Errorf("salience rule %q must declare at least one condition", wire.ID))
		}

		conds := make([]expression.ConditionExpression, len(wire.Conditions))
		for cIdx, cWire := range wire.Conditions {
			condPath := fmt.Sprintf("%s.conditions[%d]", fieldPath, cIdx)
			val, err := sanitizeSalienceLiteral(cWire.Value)
			if err != nil {
				return nil, catalogError(condPath+".value", fmt.Errorf("rule %q: %w", wire.ID, err))
			}
			fromVal, err := sanitizeSalienceLiteral(cWire.From)
			if err != nil {
				return nil, catalogError(condPath+".from", fmt.Errorf("rule %q: %w", wire.ID, err))
			}
			cond := expression.ConditionExpression{
				Field:    cWire.Field,
				Operator: cWire.Operator,
				Value:    val,
				Required: cWire.Required,
				From:     fromVal,
			}
			if err := expression.EnsureStatelessResolvable(cond, false); err != nil {
				return nil, catalogError(condPath, fmt.Errorf("rule %q: %w", wire.ID, err))
			}
			if _, ok := ops[cond.Operator]; !ok {
				return nil, catalogError(condPath+".operator",
					fmt.Errorf("rule %q uses unregistered operator %q", wire.ID, cond.Operator))
			}
			canonicalField := strings.TrimPrefix(cond.Field, "$message.")
			if !allowedSalienceFields[canonicalField] {
				return nil, catalogError(condPath+".field",
					fmt.Errorf("rule %q references undeclared or non-turn-bound field %q", wire.ID, cond.Field))
			}
			conds[cIdx] = cond
		}
		if err := expression.Compile(conds); err != nil {
			return nil, catalogError(fieldPath+".conditions", fmt.Errorf("rule %q: %w", wire.ID, err))
		}

		out = append(out, SalienceRule{
			ID:         wire.ID,
			Conditions: conds,
			Logic:      wire.Logic,
			Level:      level,
			Marker:     marker,
		})
	}
	return out, nil
}

// sanitizeSalienceLiteral rejects YAML map values inside ConditionExpression
// literals so Plan sealing over JSON remains deterministic.
func sanitizeSalienceLiteral(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		return nil, errors.New("map values are not permitted in salience condition literals")
	case reflect.Slice:
		out := make([]any, rv.Len())
		for i := range out {
			elem, err := sanitizeSalienceLiteral(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = elem
		}
		return out, nil
	default:
		return v, nil
	}
}

func cloneSalienceRules(in []SalienceRule) []SalienceRule {
	if len(in) == 0 {
		return nil
	}
	out := make([]SalienceRule, len(in))
	for i, r := range in {
		conds := make([]expression.ConditionExpression, len(r.Conditions))
		for j, c := range r.Conditions {
			cloned := c
			if s, ok := c.Value.([]any); ok {
				cp := make([]any, len(s))
				copy(cp, s)
				cloned.Value = cp
			}
			conds[j] = cloned
		}
		_ = expression.Compile(conds)
		out[i] = SalienceRule{
			ID:         r.ID,
			Conditions: conds,
			Logic:      r.Logic,
			Level:      r.Level,
			Marker:     r.Marker,
		}
	}
	return out
}

// BuildSalienceMessageFields projects a source turn's committed immutable
// artifacts onto the closed nested MessageFields surface evaluated by
// SemEngine's expression.Evaluator.
func BuildSalienceMessageFields(facts SalienceTurnFacts) expression.MessageFields {
	verdictMap := map[string]any{}
	if facts.Verdict != nil {
		verdictMap["plausibility"] = string(facts.Verdict.Scalars.Plausibility)
		verdictMap["risk"] = string(facts.Verdict.Scalars.Risk)
		verdictMap["consequence"] = string(facts.Verdict.Scalars.Consequence)
		verdictMap["requires_roll"] = facts.Verdict.Scalars.RequiresRoll
	}

	rollMap := map[string]any{"present": false}
	if facts.Roll != nil {
		dice := make([]int, len(facts.Roll.Dice))
		diceTotal := 0
		for i, d := range facts.Roll.Dice {
			dice[i] = d
			diceTotal += d
		}
		rollMap["present"] = true
		rollMap["band"] = string(facts.Roll.Band)
		rollMap["dice"] = dice
		rollMap["dice_total"] = diceTotal
		rollMap["modifier_total"] = facts.Roll.ModifierTotal
		rollMap["total"] = facts.Roll.Total
	}

	effectTypes := make([]string, 0)
	effectStatuses := make([]string, 0)
	effectAttributes := make([]string, 0)
	effectBand := ""
	if facts.Effects != nil {
		effectBand = string(facts.Effects.Band)
		for _, intent := range facts.Effects.Intents {
			effectTypes = append(effectTypes, string(intent.Type))
			if intent.Status != "" {
				effectStatuses = append(effectStatuses, string(intent.Status))
			}
			if intent.Attribute != "" {
				effectAttributes = append(effectAttributes, string(intent.Attribute))
			}
		}
	}
	effectsMap := map[string]any{
		"band":       effectBand,
		"types":      effectTypes,
		"statuses":   effectStatuses,
		"attributes": effectAttributes,
	}

	accusationOutcome := ""
	if facts.Accusation != nil && facts.Accusation.Status == content.AccusationResultRecorded &&
		facts.Accusation.Result != nil {
		accusationOutcome = string(facts.Accusation.Result.Outcome)
	}
	eventKind := ""
	if facts.CaseProgress != nil && facts.CaseProgress.Status == content.CaseProgressEventRecorded {
		eventKind = string(facts.CaseProgress.EventKind)
	}
	caseMap := map[string]any{
		"accusation_outcome": accusationOutcome,
		"event_kind":         eventKind,
	}

	return expression.MessageFields{
		"verdict": verdictMap,
		"roll":    rollMap,
		"effects": effectsMap,
		"case":    caseMap,
	}
}

var salienceEvaluator = expression.NewExpressionEvaluator()

// EvaluateSalience evaluates ordered pack salience_rules over immutable
// source-turn facts and combines the result with the narrator's closed salience
// mark:
//   - chooses the first matching pack rule at the highest level;
//   - upgrades to narrative-turn only when narratorSalience is strictly higher;
//   - returns (none, none) when no positive mark matches.
func EvaluateSalience(
	rules []SalienceRule,
	facts SalienceTurnFacts,
	narratorSalience vocabulary.SalienceLevel,
) (SalienceEvaluation, error) {
	if narratorSalience == "" {
		narratorSalience = vocabulary.SalienceNone
	}
	if _, err := vocabulary.ParseSalienceLevel(string(narratorSalience)); err != nil {
		return SalienceEvaluation{}, err
	}

	fields := BuildSalienceMessageFields(facts)
	bestLevel := vocabulary.SalienceNone
	bestMarker := vocabulary.SalienceMarkerNone

	for _, r := range rules {
		conds := r.Conditions
		if err := expression.Compile(conds); err != nil {
			return SalienceEvaluation{}, fmt.Errorf("compile salience rule %q: %w", r.ID, err)
		}
		matched, err := salienceEvaluator.EvaluateWithStateAndMessage(
			nil, nil, fields, expression.LogicalExpression{Conditions: conds, Logic: r.Logic},
		)
		if err != nil {
			if errors.Is(err, expression.ErrRequiredFieldMissing) {
				continue
			}
			return SalienceEvaluation{}, fmt.Errorf("evaluate salience rule %q: %w", r.ID, err)
		}
		if matched && r.Level.Rank() > bestLevel.Rank() {
			bestLevel = r.Level
			bestMarker = r.Marker
		}
	}

	if narratorSalience.Rank() > bestLevel.Rank() {
		bestLevel = narratorSalience
		bestMarker = vocabulary.SalienceMarkerNarrativeTurn
	}

	return SalienceEvaluation{Level: bestLevel, Marker: bestMarker}, nil
}
