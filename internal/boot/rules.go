package boot

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/c360studio/semengine/pkg/projection"
	"github.com/c360studio/semengine/processor/rule"
	ssvocab "github.com/c360studio/semengine/vocabulary"

	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/world"
)

// ruleProcessorConfig composes the selected world mechanics after the fixed
// engine rules in one SemEngine rule-processor configuration. The resolved Plan
// is the sole inventory: Package.RuleFiles is intentionally never consulted.
//
// Because SemEngine's rule processor follows ENTITY_STATES through one
// unfiltered kv-watch input, every effective six-position entity.pattern (fixed
// engine/case rules and selected world mechanics alike) binds its first three
// positions to the selected instance while retaining its narrowed suffix.
func (e *Engine) ruleProcessorConfig() (json.RawMessage, error) {
	if e.plan == nil {
		return nil, errors.New("compose rule configuration: the world has no resolved plan")
	}
	raw, err := rulepack.ProcessorConfig()
	if err != nil {
		return nil, fmt.Errorf("build the fixed turn-sequencing rule configuration: %w", err)
	}
	var doc rulepack.ProcessorConfigDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode the fixed turn-sequencing rule configuration: %w", err)
	}

	seenIDs := make(map[string]string, len(doc.InlineRules)+len(e.mechanics))
	narrowedInline := make([]json.RawMessage, 0, len(doc.InlineRules)+len(e.mechanics))
	for index, rawRule := range doc.InlineRules {
		definition, decErr := rule.DecodeDefinition(rawRule, fmt.Sprintf("fixed[%d]", index))
		if decErr != nil {
			return nil, fmt.Errorf("decode fixed engine rule %d: %w", index, decErr)
		}
		if previous, duplicate := seenIDs[definition.ID]; duplicate {
			return nil, fmt.Errorf("fixed engine rule %q duplicates %s", definition.ID, previous)
		}
		seenIDs[definition.ID] = fmt.Sprintf("fixed engine rule at inline index %d", index)

		narrowed, narrowErr := narrowWorldDefinition(e.plan, definition)
		if narrowErr != nil {
			return nil, fmt.Errorf("narrow fixed engine rule %q: %w", definition.ID, narrowErr)
		}
		encoded, encErr := json.Marshal(narrowed)
		if encErr != nil {
			return nil, fmt.Errorf("encode narrowed fixed engine rule %q: %w", definition.ID, encErr)
		}
		narrowedInline = append(narrowedInline, encoded)
	}

	selectedDefinitions := make([]rule.Definition, 0, len(e.mechanics))
	for _, selected := range e.mechanics {
		definition := selected.definition
		if previous, duplicate := seenIDs[definition.ID]; duplicate {
			return nil, fmt.Errorf(
				"duplicate rule id %q in selected mechanics file %s; already declared by %s",
				definition.ID, selected.file, previous)
		}
		seenIDs[definition.ID] = fmt.Sprintf("selected mechanics file %s", selected.file)
		if err := rejectReactiveWallClockTimers(definition, selected.file); err != nil {
			return nil, err
		}
		if err := validateSelectedMechanicsPredicates(definition, selected.file); err != nil {
			return nil, err
		}
		if err := bindSelectedMechanicsActions(
			&definition,
			selected.file,
			selectedMechanicsContractName(e.plan.Experience.MechanicsPack),
		); err != nil {
			return nil, err
		}
		encoded, encErr := json.Marshal(definition)
		if encErr != nil {
			return nil, fmt.Errorf("encode selected mechanics rule %q: %w", definition.ID, encErr)
		}
		redecoded, decErr := rule.DecodeDefinition(encoded, selected.file)
		if decErr != nil {
			return nil, fmt.Errorf(
				"selected mechanics file %s rule %q failed strict decode after projection binding: %w",
				selected.file, definition.ID, decErr)
		}
		if definitionMutatesGraph(redecoded) {
			doc.EnableGraphIntegration = true
		}
		narrowedInline = append(narrowedInline, encoded)
		selectedDefinitions = append(selectedDefinitions, redecoded)
	}

	doc.InlineRules = narrowedInline
	contract, err := selectedMechanicsProjection(e.plan, selectedDefinitions)
	if err != nil {
		return nil, err
	}
	if contract != nil {
		doc.ProjectionContracts = []projection.Contract{*contract}
	}
	raw, err = json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("encode the composed rule configuration: %w", err)
	}
	if _, err := rule.DeclarePorts(raw, doc.PackID); err != nil {
		return nil, fmt.Errorf("composed engine and selected world rule configuration: %w", err)
	}
	return raw, nil
}

func rejectReactiveWallClockTimers(definition rule.Definition, file string) error {
	if definition.Type == "cron" || definition.Schedule != "" {
		return fmt.Errorf(
			"selected mechanics file %s rule %q uses wall-clock cron scheduling, which is refused under reactive pacing",
			file, definition.ID)
	}
	if definition.Deadline != "" || len(definition.OnDeadline) > 0 {
		return fmt.Errorf(
			"selected mechanics file %s rule %q declares wall-clock deadline/on_deadline, which is refused under reactive pacing",
			file, definition.ID)
	}
	return nil
}

func validateSelectedMechanicsPredicates(definition rule.Definition, file string) error {
	for index, condition := range definition.Conditions {
		if condition.Field == "" || strings.HasPrefix(condition.Field, "$") {
			continue
		}
		if err := ssvocab.RequireDeclaredPredicate(condition.Field); err != nil {
			return fmt.Errorf(
				"selected mechanics file %s rule %q failed runtime validation: condition[%d]: %w",
				file, definition.ID, index, err)
		}
		if ssvocab.IsRuleOpaque(condition.Field) {
			return fmt.Errorf(
				"selected mechanics file %s rule %q failed runtime validation: condition[%d]: predicate %q is rule-opaque",
				file, definition.ID, index, condition.Field)
		}
	}
	for _, list := range []struct {
		name    string
		actions []rule.Action
	}{
		{"on_enter", definition.OnEnter},
		{"on_exit", definition.OnExit},
		{"while_true", definition.WhileTrue},
		{"on_recovery", definition.OnRecovery},
		{"on_deadline", definition.OnDeadline},
		{"actions", definition.Actions},
	} {
		for index, action := range list.actions {
			for guardIdx, guard := range action.When {
				if guard.Field == "" || strings.HasPrefix(guard.Field, "$") {
					continue
				}
				if err := ssvocab.RequireDeclaredPredicate(guard.Field); err != nil {
					return fmt.Errorf(
						"selected mechanics file %s rule %q failed runtime validation: %s[%d].when[%d]: %w",
						file, definition.ID, list.name, index, guardIdx, err)
				}
			}
			switch action.Type {
			case rule.ActionTypeAddTriple, rule.ActionTypeRemoveTriple,
				rule.ActionTypeUpdateTriple, rule.ActionTypeReconcilePredicates:
				var meta struct {
					Predicate string `json:"predicate"`
				}
				if err := json.Unmarshal(action.Body, &meta); err != nil {
					return fmt.Errorf("selected mechanics file %s rule %q %s[%d]: %w",
						file, definition.ID, list.name, index, err)
				}
				if err := ssvocab.RequireDeclaredPredicate(meta.Predicate); err != nil {
					return fmt.Errorf(
						"selected mechanics file %s rule %q failed runtime validation: %s[%d]: %w",
						file, definition.ID, list.name, index, err)
				}
			}
		}
	}
	return nil
}

func selectedMechanicsContractName(pack string) string {
	return "mechanics-" + pack
}

func selectedMechanicsGroupName(predicate string) string {
	// Canonical predicates cannot contain underscores, while projection group
	// names may. Replacing their two dots is therefore a reversible,
	// collision-free encoding rather than a heuristic slug or truncated hash.
	return "predicate_" + strings.ReplaceAll(predicate, ".", "_")
}

func bindSelectedMechanicsActions(
	definition *rule.Definition,
	file string,
	contract string,
) error {
	lists := []struct {
		name    string
		actions *[]rule.Action
	}{
		{"on_enter", &definition.OnEnter},
		{"on_exit", &definition.OnExit},
		{"while_true", &definition.WhileTrue},
		{"on_recovery", &definition.OnRecovery},
		{"on_deadline", &definition.OnDeadline},
		{"actions", &definition.Actions},
	}
	for _, list := range lists {
		for index := range *list.actions {
			action := &(*list.actions)[index]
			switch action.Type {
			case rule.ActionTypeAddTriple:
				return fmt.Errorf(
					"selected mechanics file %s rule %q %s[%d] uses add_triple; append semantics do not declare a complete desired group and cannot be migrated implicitly to reconcile_predicates",
					file, definition.ID, list.name, index,
				)
			case rule.ActionTypeRemoveTriple, rule.ActionTypeUpdateTriple, rule.ActionTypeReconcilePredicates:
			default:
				continue
			}

			if action.Type == rule.ActionTypeRemoveTriple {
				if err := world.DiscardRemoveTripleObject(action); err != nil {
					return fmt.Errorf("selected mechanics file %s rule %q %s[%d]: %w",
						file, definition.ID, list.name, index, err)
				}
			}

			var rawFields map[string]json.RawMessage
			if err := json.Unmarshal(action.Body, &rawFields); err != nil {
				return fmt.Errorf("selected mechanics file %s rule %q %s[%d] decode action body: %w",
					file, definition.ID, list.name, index, err)
			}
			var meta struct {
				Predicate          string `json:"predicate"`
				ProjectionContract string `json:"projection_contract"`
				ProjectionGroup    string `json:"projection_group"`
			}
			if err := json.Unmarshal(action.Body, &meta); err != nil {
				return fmt.Errorf("selected mechanics file %s rule %q %s[%d] decode action fields: %w",
					file, definition.ID, list.name, index, err)
			}

			group := selectedMechanicsGroupName(meta.Predicate)
			if (meta.ProjectionContract == "") != (meta.ProjectionGroup == "") {
				return fmt.Errorf(
					"selected mechanics file %s rule %q %s[%d] must omit both projection selectors for derivation or declare both",
					file, definition.ID, list.name, index,
				)
			}
			if meta.ProjectionContract != "" &&
				(meta.ProjectionContract != contract || meta.ProjectionGroup != group) {
				return fmt.Errorf(
					"selected mechanics file %s rule %q %s[%d] declares projection %q/%q; selected pack requires %q/%q",
					file, definition.ID, list.name, index,
					meta.ProjectionContract, meta.ProjectionGroup, contract, group,
				)
			}

			// Bind remove_triple as reconcile_predicates with an empty desired set
			// (no "object" key); preserve update_triple's desired "object" value.
			if action.Type == rule.ActionTypeRemoveTriple {
				delete(rawFields, "object")
			}
			typeRaw, _ := json.Marshal(rule.ActionTypeReconcilePredicates)
			contractRaw, _ := json.Marshal(contract)
			groupRaw, _ := json.Marshal(group)
			rawFields["type"] = typeRaw
			rawFields["projection_contract"] = contractRaw
			rawFields["projection_group"] = groupRaw

			updatedBody, err := json.Marshal(rawFields)
			if err != nil {
				return fmt.Errorf("selected mechanics file %s rule %q %s[%d] encode action body: %w",
					file, definition.ID, list.name, index, err)
			}
			var bound rule.Action
			if err := json.Unmarshal(updatedBody, &bound); err != nil {
				return fmt.Errorf("selected mechanics file %s rule %q %s[%d] re-decode action: %w",
					file, definition.ID, list.name, index, err)
			}
			*action = bound
		}
	}
	return nil
}

func selectedMechanicsProjection(plan *world.Plan, definitions []rule.Definition) (*projection.Contract, error) {
	if plan == nil {
		return nil, errors.New("selected mechanics projection requires a resolved world plan")
	}
	predicates := make(map[string]string)
	for _, definition := range definitions {
		for _, actions := range [][]rule.Action{
			definition.OnEnter, definition.OnExit, definition.WhileTrue, definition.OnRecovery,
			definition.OnDeadline, definition.Actions,
		} {
			for _, action := range actions {
				if action.Type != rule.ActionTypeReconcilePredicates {
					continue
				}
				var meta struct {
					Predicate       string `json:"predicate"`
					ProjectionGroup string `json:"projection_group"`
				}
				if err := json.Unmarshal(action.Body, &meta); err != nil {
					return nil, fmt.Errorf("decode reconcile action body for rule %q: %w", definition.ID, err)
				}
				predicates[meta.Predicate] = meta.ProjectionGroup
			}
		}
	}
	if len(predicates) == 0 {
		return nil, nil
	}
	predicateNames := make([]string, 0, len(predicates))
	for predicate := range predicates {
		predicateNames = append(predicateNames, predicate)
	}
	sort.Strings(predicateNames)
	groups := make([]projection.PredicateGroup, 0, len(predicateNames))
	for _, predicate := range predicateNames {
		groups = append(groups, projection.PredicateGroup{
			Name: predicates[predicate], Mode: projection.ModeReconcile, Predicates: []string{predicate},
		})
	}
	contract := projection.Contract{
		Name: selectedMechanicsContractName(plan.Experience.MechanicsPack),
		EntityPattern: strings.Join(
			[]string{plan.Org, plan.Platform, plan.WorldNS, "*", "*", "*"}, ".",
		),
		Groups: groups,
	}
	if err := contract.Validate(); err != nil {
		return nil, fmt.Errorf("validate selected mechanics projection: %w", err)
	}
	return &contract, nil
}

func definitionMutatesGraph(definition rule.Definition) bool {
	for _, actions := range [][]rule.Action{
		definition.OnEnter,
		definition.OnExit,
		definition.WhileTrue,
		definition.OnRecovery,
		definition.OnDeadline,
		definition.Actions,
	} {
		for _, action := range actions {
			switch action.Type {
			case rule.ActionTypeAddTriple,
				rule.ActionTypeRemoveTriple,
				rule.ActionTypeUpdateTriple,
				rule.ActionTypeReconcilePredicates:
				return true
			}
		}
	}
	return false
}
