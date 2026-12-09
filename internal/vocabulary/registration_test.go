package vocabulary_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/c360studio/semengine/processor/rule"
	"github.com/c360studio/semengine/processor/rule/expression"
	ssvocab "github.com/c360studio/semengine/vocabulary"

	"github.com/c360studio/semmachina/internal/vocabulary"
)

// Every test in this file writes the semstreams PROCESS-GLOBAL predicate
// registry, so none of them may be t.Parallel and every one of them restores
// what it found. A leaked registration would make a later test pass for a
// reason it never stated — which is the exact failure mode this whole
// registration pass exists to make impossible.

func TestRegisterPredicates_DeclaresEveryPredicateTheEngineWrites(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()

	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	for _, predicate := range vocabulary.AllPredicates() {
		if err := ssvocab.RequireDeclaredPredicate(predicate.String()); err != nil {
			t.Errorf("predicate %s is not declared after registration: %v", predicate, err)
		}
	}
}

func TestRegisterPredicates_DeclaresCampaignExperiencePacksAsStrings(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	for _, predicate := range []vocabulary.Predicate{
		vocabulary.CampaignExperiencePersonaPack,
		vocabulary.CampaignExperienceMechanicsPack,
	} {
		metadata := ssvocab.GetPredicateMetadata(predicate.String())
		if metadata == nil || metadata.DataType != "string" {
			t.Fatalf("%s metadata = %+v, want registered string predicate", predicate, metadata)
		}
	}
}

// The anti-vacuity control for the test above: without registration the gate
// rule configuration runs actually REFUSES these predicates, so "declared after
// registration" is a fact about the registration and not about the gate being
// permissive.
func TestRequireDeclaredPredicate_RefusesACanonicalButUnregisteredPredicate(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()

	err := ssvocab.RequireDeclaredPredicate(vocabulary.TurnPhaseCurrent.String())
	if err == nil {
		t.Fatalf("an unregistered %s was accepted; the rule pack's load-time gate proves nothing",
			vocabulary.TurnPhaseCurrent)
	}
	if _, parseErr := ssvocab.ParsePredicate(vocabulary.TurnPhaseCurrent.String()); parseErr != nil {
		t.Fatalf("%s does not even parse, so the refusal above is about syntax rather than declaration: %v",
			vocabulary.TurnPhaseCurrent, parseErr)
	}
}

func TestRegisterPredicates_MarksExactlyTheFictionBearingPredicatesRuleOpaque(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()

	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}

	want := map[vocabulary.Predicate]bool{}
	for _, predicate := range vocabulary.RuleOpaquePredicates() {
		want[predicate] = true
	}
	if len(want) == 0 {
		t.Fatal("no predicate is declared rule-opaque; M1 would then be a review convention again")
	}
	for _, predicate := range vocabulary.AllPredicates() {
		if got := ssvocab.IsRuleOpaque(predicate.String()); got != want[predicate] {
			t.Errorf("predicate %s: rule-opaque = %v, want %v", predicate, got, want[predicate])
		}
	}
}

// A reference is a structural pointer, not the thing it points at. Turn
// sequencing closes the turn by matching the arrival of turn.narration.ref, so
// flagging a reference predicate rule-opaque would fail the whole pack at load.
func TestRegisterPredicates_LeavesEveryStorageReferenceRuleMatchable(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()

	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	refs := vocabulary.StorageRefPredicates()
	if len(refs) == 0 {
		t.Fatal("no storage-reference predicates found; this test would pass vacuously")
	}
	for _, predicate := range refs {
		if ssvocab.IsRuleOpaque(predicate.String()) {
			t.Errorf("reference predicate %s is rule-opaque; the rule pack cannot match a stage's artifact landing",
				predicate)
		}
	}
}

func TestRegisterPredicates_IsIdempotent(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()

	for attempt := range 3 {
		if err := vocabulary.RegisterPredicates(); err != nil {
			t.Fatalf("RegisterPredicates attempt %d: %v", attempt, err)
		}
	}
	for _, predicate := range vocabulary.RuleOpaquePredicates() {
		if !ssvocab.IsRuleOpaque(predicate.String()) {
			t.Errorf("predicate %s lost its rule-opaque flag across repeated registration", predicate)
		}
	}
}

// Registration OVERWRITES rather than amends, so a prior declaration of one of
// our predicates cannot leave it rule-matchable behind our back.
func TestRegisterPredicates_OverridesAPriorContradictoryDeclaration(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()

	opaque := vocabulary.RuleOpaquePredicates()[0]
	ssvocab.Register(opaque.String(), ssvocab.WithRuleOpaque(false))
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	if !ssvocab.IsRuleOpaque(opaque.String()) {
		t.Errorf("%s stayed rule-matchable after a contradictory earlier declaration", opaque)
	}
}

// The two directions that matter, run through the REAL rule-config validator
// rather than through IsRuleOpaque: this is the gate the rule pack actually
// faces at load.

// spec: world-loading / Protected truth cannot be authored by package rules
func TestRuleValidation_RefusesAConditionOnAFictionBearingPredicate(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	handlers, err := rule.NewHandlers(nil, rule.HandlerConfig{})
	if err != nil {
		t.Fatalf("NewHandlers: %v", err)
	}

	for _, opaque := range vocabulary.RuleOpaquePredicates() {
		_, err := rule.Load(definitionMatching(opaque, "anything"), "test", handlers)
		if err == nil {
			t.Errorf("a rule branching on %s loaded; M1 is not enforced by the substrate", opaque)
			continue
		}
		if !strings.Contains(err.Error(), "rule-opaque") && !strings.Contains(err.Error(), "opaque") {
			t.Errorf("%s was refused for the wrong reason: %v", opaque, err)
		}
	}
}

// spec: turn-sequencing / Rule-chain sequencing with conditional roll
func TestRuleValidation_AcceptsAConditionOnANarrationReference(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	handlers, err := rule.NewHandlers(nil, rule.HandlerConfig{})
	if err != nil {
		t.Fatalf("NewHandlers: %v", err)
	}

	definition := definitionMatching(vocabulary.TurnNarrationRef, "")
	definition.Conditions[0].Operator = "ne"
	if _, err := rule.Load(definition, "test", handlers); err != nil {
		t.Fatalf("a rule matching %s did not load: %v", vocabulary.TurnNarrationRef, err)
	}
}

// spec: world-loading / Protected truth cannot be authored by package rules
func TestRuleValidation_RefusesAConditionOnAnUnregisteredPredicate(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	handlers, err := rule.NewHandlers(nil, rule.HandlerConfig{})
	if err != nil {
		t.Fatalf("NewHandlers: %v", err)
	}

	// Canonical three-segment lower-kebab, and nobody declared it.
	_, err = rule.Load(definitionMatching("turn.phase.previous", "accepted"), "test", handlers)
	if err == nil {
		t.Fatal("a rule branching on an undeclared predicate loaded; registration would then be optional")
	}
	if !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("undeclared predicate refused for the wrong reason: %v", err)
	}
}

// A rule ACTION that writes an undeclared predicate is refused on the same
// gate, which is why the registration pass covers every predicate the engine
// writes rather than only the ones it matches on.
// spec: world-loading / Protected truth cannot be authored by package rules
func TestRuleValidation_RefusesAnActionWritingAnUndeclaredPredicate(t *testing.T) {
	defer ssvocab.SnapshotRegistry()()
	ssvocab.ClearRegistry()
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	handlers, err := rule.NewHandlers(nil, rule.HandlerConfig{TripleWrites: true})
	if err != nil {
		t.Fatalf("NewHandlers: %v", err)
	}

	definition := definitionMatching(vocabulary.TurnPhaseCurrent, "accepted")
	var action rule.Action
	if err := json.Unmarshal([]byte(`{"type":"add_triple","predicate":"turn.phase.previous","object":"accepted"}`), &action); err != nil {
		t.Fatalf("decode action: %v", err)
	}
	definition.OnEnter = []rule.Action{action}
	_, err = rule.Load(definition, "test", handlers)
	if err == nil {
		t.Fatal("a rule writing an undeclared predicate loaded")
	}
	if !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("undeclared action predicate refused for the wrong reason: %v", err)
	}
}

func definitionMatching(field vocabulary.Predicate, value string) rule.Definition {
	return rule.Definition{
		ID:      "registration-test",
		Type:    "expression",
		Enabled: true,
		Logic:   "and",
		Entity:  rule.EntityConfig{Pattern: "*.*.*.engine.turn.*"},
		Conditions: []expression.ConditionExpression{{
			Field:    field.String(),
			Operator: "eq",
			Value:    value,
			Required: true,
		}},
	}
}
