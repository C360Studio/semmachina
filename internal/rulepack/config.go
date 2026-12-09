package rulepack

import (
	"encoding/json"
	"fmt"

	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/pkg/projection"
	"github.com/c360studio/semengine/processor/rule"
)

// EntityStatesBucket is the only bucket the rule engine's typed entity watcher
// accepts, and the only one this pack needs: the turn's phase is a graph fact.
const EntityStatesBucket = "ENTITY_STATES"

// ProcessorConfigDoc is the SemEngine processor/rule configuration JSON shape
// shared by rulepack.ProcessorConfig and boot rule composition.
type ProcessorConfigDoc struct {
	PackID                 string                `json:"pack_id"`
	Ports                  *component.PortConfig `json:"ports,omitempty"`
	InlineRules            []json.RawMessage     `json:"inline_rules,omitempty"`
	EnableGraphIntegration bool                  `json:"enable_graph_integration,omitempty"`
	ProjectionContracts    []projection.Contract `json:"projection_contracts,omitempty"`
}

// ProcessorConfig returns the SemEngine rule-processor configuration that runs
// the turn-sequencing and case-lifecycle packs.
func ProcessorConfig() (json.RawMessage, error) {
	definitions, err := Definitions()
	if err != nil {
		return nil, err
	}
	caseDefinitions, err := CaseLifecycleDefinitions()
	if err != nil {
		return nil, err
	}
	stallDefinitions, err := StallDeadlineDefinitions()
	if err != nil {
		return nil, err
	}
	definitions = append(definitions, caseDefinitions...)
	definitions = append(definitions, stallDefinitions...)

	inlineRules := make([]json.RawMessage, 0, len(definitions))
	for _, definition := range definitions {
		encoded, marshalErr := json.Marshal(definition)
		if marshalErr != nil {
			return nil, fmt.Errorf("encode inline rule %q: %w", definition.ID, marshalErr)
		}
		inlineRules = append(inlineRules, encoded)
	}

	outputs := make([]component.PortDefinition, 0, len(stagePhases)+5)
	outputs = append(outputs, component.PortDefinition{
		Name: "graph_mutations",
		Config: component.NATSRequestPort{
			Subject: "graph.mutation.>",
			Interface: &component.InterfaceContract{
				Type: "semengine.graph.mutation", Version: "v1",
			},
		},
		Required: true,
	})
	for _, phase := range stagePhases {
		subject, subjectErr := SubjectForPhase(phase)
		if subjectErr != nil {
			return nil, subjectErr
		}
		outputs = append(outputs, stagePort(string(phase), subject))
	}
	outputs = append(outputs, stagePort("resolved", SubjectResolved))
	outputs = append(outputs, stagePort("knowledge", SubjectKnowledge))
	outputs = append(outputs, stagePort("accusation", SubjectAccusation))
	outputs = append(outputs, stagePort("case-progress", SubjectCaseProgress))
	for _, phase := range NonTerminalTurnPhases() {
		subject, subjectErr := StallSubjectForPhase(phase)
		if subjectErr != nil {
			return nil, subjectErr
		}
		outputs = append(outputs, stagePort("stalled-"+string(phase), subject))
	}

	doc := ProcessorConfigDoc{
		PackID: PackID,
		Ports: &component.PortConfig{
			Inputs: []component.PortDefinition{{
				Name:        "entity_states",
				Config:      component.KVWatchPort{Bucket: EntityStatesBucket},
				Description: "Entity watch over ENTITY_STATES; per-rule six-part patterns scope evaluation",
			}},
			Outputs: outputs,
		},
		InlineRules: inlineRules,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("encode the turn-sequencing rule config: %w", err)
	}
	if _, err := rule.DeclarePorts(raw, PackID); err != nil {
		return nil, fmt.Errorf("turn-sequencing rule config: %w", err)
	}
	return raw, nil
}

func stagePort(name, subject string) component.PortDefinition {
	return component.PortDefinition{
		Name:        "semmachina.turn." + name,
		Required:    true,
		Config:      component.JetStreamPort{StreamName: StageStream, Subjects: []string{subject}},
		Description: "Stage trigger for the turn loop's " + name + " hop",
	}
}
