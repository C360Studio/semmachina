package rulepack_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/processor/rule"

	"github.com/c360studio/semmachina/internal/caseflow"
	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: runtime-composition / Activation barriers use registered upstream component managers
func TestCaseLifecycleRulesAreExactAndRecoverySafe(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatal(err)
	}
	definitions, err := rulepack.CaseLifecycleDefinitions()
	if err != nil {
		t.Fatal(err)
	}
	if len(definitions) != 4 {
		t.Fatalf("definitions = %d, want 4", len(definitions))
	}
	for _, definition := range definitions {
		if definition.Entity.Pattern != rulepack.CaseEntityPattern || len(definition.Conditions) != 5 {
			t.Fatalf("rule %q has pattern %q and %d conditions", definition.ID, definition.Entity.Pattern, len(definition.Conditions))
		}
		if !reflect.DeepEqual(definition.OnEnter, definition.OnRecovery) {
			t.Fatalf("rule %q entry/recovery actions differ", definition.ID)
		}
		if len(definition.OnEnter) != 1 || definition.OnEnter[0].Type != rule.ActionTypeLifecycleTransition {
			t.Fatalf("rule %q actions = %+v", definition.ID, definition.OnEnter)
		}
		if caseflow.WorkflowName != vocabulary.CaseWorkflowName {
			t.Fatalf("caseflow workflow alias = %q, vocabulary = %q",
				caseflow.WorkflowName, vocabulary.CaseWorkflowName)
		}
		var body struct {
			Workflow string `json:"workflow"`
		}
		if err := json.Unmarshal(definition.OnEnter[0].Body, &body); err != nil {
			t.Fatalf("decode lifecycle action body for %q: %v", definition.ID, err)
		}
		if body.Workflow != vocabulary.CaseWorkflowName {
			t.Fatalf("rule %q workflow = %q; want %q", definition.ID,
				body.Workflow, vocabulary.CaseWorkflowName)
		}
	}
}

// spec: runtime-composition / Runtime ports, readiness, and storage resolution are exact
func TestProcessorConfigWatchesEntityStatesWithNoLegacyBuckets(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatal(err)
	}
	raw, err := rulepack.ProcessorConfig()
	if err != nil {
		t.Fatal(err)
	}
	var doc rulepack.ProcessorConfigDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Ports == nil || len(doc.Ports.Inputs) != 1 {
		t.Fatalf("inputs = %+v, want exactly 1 ENTITY_STATES kv-watch input", doc.Ports)
	}
	watch, ok := doc.Ports.Inputs[0].Config.(component.KVWatchPort)
	if !ok || watch.Bucket != rulepack.EntityStatesBucket || len(watch.Keys) != 0 || watch.History {
		t.Fatalf("entity input = %#v, want unfiltered no-history kv-watch of %s", doc.Ports.Inputs[0].Config, rulepack.EntityStatesBucket)
	}
	hasCaseRule := false
	for _, rawRule := range doc.InlineRules {
		def, err := rule.DecodeDefinition(rawRule, "inline")
		if err != nil {
			t.Fatalf("decode inline rule: %v", err)
		}
		if def.Entity.Pattern == rulepack.CaseEntityPattern {
			hasCaseRule = true
		}
	}
	if !hasCaseRule {
		t.Fatal("processor config includes no case lifecycle rule")
	}
}
