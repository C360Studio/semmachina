package boot

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semstreams/model"
	sspersona "github.com/c360studio/semstreams/persona"
	"github.com/c360studio/semstreams/pkg/projection"
	"github.com/c360studio/semstreams/processor/rule"

	"github.com/c360studio/semmachina/fixtures"
	"github.com/c360studio/semmachina/internal/payload"
	enginepersona "github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

func TestRuleProcessorConfig_ComposesOnlySelectedMechanicsAfterFixedEngineRules(t *testing.T) {
	registerRuleSelectionPredicates(t)
	engine := ruleSelectionEngine(t,
		[]string{"rules/20-second.json", "rules/10-first.json"},
		map[string]string{
			"rules/10-first.json":  worldRuleJSON("world-first", "item.attribute.quantity"),
			"rules/20-second.json": worldRuleJSON("world-second", "item.attribute.quantity"),
			// Canonical but undeclared: package preflight accepts its syntax and
			// scope, while rule.ValidateDefinition would reject it if boot read the
			// unselected file into the runtime configuration.
			"rules/unselected.json": worldRuleJSON("unselected-runtime-invalid", "weather.condition.storm"),
		},
	)

	baseline := fixedRuleConfig(t)
	raw, err := engine.ruleProcessorConfig()
	if err != nil {
		t.Fatalf("ruleProcessorConfig: %v", err)
	}
	var got rule.Config
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode composed rule config: %v", err)
	}
	if len(got.InlineRules) != len(baseline.InlineRules)+2 {
		t.Fatalf("inline rules = %d, want %d engine + 2 selected", len(got.InlineRules), len(baseline.InlineRules))
	}
	if !reflect.DeepEqual(got.InlineRules[:len(baseline.InlineRules)], baseline.InlineRules) {
		t.Fatal("composing world mechanics changed or reordered the fixed engine definitions")
	}
	wantPatterns := append(
		append([]string(nil), baseline.EntityWatchBuckets[rulepack.EntityStatesBucket]...),
		"c360.local.mechanics.world.item.*",
	)
	if gotPatterns := got.EntityWatchBuckets[rulepack.EntityStatesBucket]; !reflect.DeepEqual(gotPatterns, wantPatterns) {
		t.Fatalf("entity watch patterns = %v, want fixed patterns then selected world pattern %v",
			gotPatterns, wantPatterns)
	}
	normalized := got
	normalized.InlineRules = baseline.InlineRules
	normalized.EntityWatchBuckets = baseline.EntityWatchBuckets
	if !got.EnableGraphIntegration {
		t.Fatal("selected mechanics projection did not enable graph integration")
	}
	normalized.EnableGraphIntegration = baseline.EnableGraphIntegration
	if len(got.ProjectionContracts) != 1 {
		t.Fatalf("projection contracts = %#v, want one selected-pack contract", got.ProjectionContracts)
	}
	contract := got.ProjectionContracts[0]
	if contract.Name != "mechanics-selected" ||
		contract.EntityPattern != "c360.local.mechanics.*.*.*" {
		t.Fatalf("selected mechanics contract = %#v", contract)
	}
	if len(contract.Groups) != 1 || contract.Groups[0].Mode != projection.ModeReconcile ||
		!reflect.DeepEqual(contract.Groups[0].Predicates, []string{"world.location.current"}) {
		t.Fatalf("selected mechanics groups = %#v", contract.Groups)
	}
	normalized.ProjectionContracts = baseline.ProjectionContracts
	if !reflect.DeepEqual(normalized, baseline) {
		t.Fatal("world mechanics changed fixed processor settings outside inline rules, watch patterns, and the required graph lane")
	}
	if gotIDs := []string{
		got.InlineRules[len(baseline.InlineRules)].ID,
		got.InlineRules[len(baseline.InlineRules)+1].ID,
	}; !reflect.DeepEqual(gotIDs, []string{"world-first", "world-second"}) {
		t.Fatalf("selected world rule order = %v", gotIDs)
	}
	for _, definition := range got.InlineRules {
		if definition.ID == "unselected-runtime-invalid" {
			t.Fatal("an unselected mechanics file entered the runtime rule configuration")
		}
	}
	for _, definition := range got.InlineRules[len(baseline.InlineRules):] {
		if len(definition.OnEnter) != 1 {
			t.Fatalf("selected rule %q on_enter = %#v", definition.ID, definition.OnEnter)
		}
		action := definition.OnEnter[0]
		if action.Type != rule.ActionTypeReconcilePredicates || action.ProjectionContract != contract.Name ||
			action.ProjectionGroup != contract.Groups[0].Name {
			t.Fatalf("selected rule %q action was not bound to its typed projection: %#v", definition.ID, action)
		}
	}
}

func TestRuleProcessorConfig_RejectsLegacyAppendBecauseItIsNotACompleteDesiredGroup(t *testing.T) {
	registerRuleSelectionPredicates(t)
	engine := ruleSelectionEngine(t, []string{"rules/selected.json"}, map[string]string{
		"rules/selected.json": strings.Replace(
			worldRuleJSON("selected-append", "item.attribute.quantity"),
			`"type":"remove_triple","predicate":"world.location.current"`,
			`"type":"add_triple","predicate":"item.attribute.quantity","object":"1"`, 1),
	})

	_, err := engine.ruleProcessorConfig()
	if err == nil {
		t.Fatal("ruleProcessorConfig accepted append semantics as a complete projection reconcile")
	}
	for _, want := range []string{"rules/selected.json", "selected-append", "add_triple", "complete desired group"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("legacy append refusal %q does not contain %q", err, want)
		}
	}
}

func TestRuleProcessorConfig_RejectsASelectorOutsideTheSelectedPackProjection(t *testing.T) {
	registerRuleSelectionPredicates(t)
	action := `{"type":"reconcile_predicates","predicate":"world.location.current",` +
		`"projection_contract":"another-pack","projection_group":"location","max_iterations":1}`
	definition := fmt.Sprintf(`{"id":"selected-foreign-selector","type":"expression","name":"selected",`+
		`"enabled":true,"entity":{"pattern":"*.*.*.world.item.*"},`+
		`"conditions":[{"field":"item.attribute.quantity","operator":"lte","value":0}],`+
		`"logic":"and","on_enter":[%s]}`, action)
	engine := ruleSelectionEngine(t, []string{"rules/selected.json"}, map[string]string{
		"rules/selected.json": definition,
	})

	_, err := engine.ruleProcessorConfig()
	if err == nil {
		t.Fatal("ruleProcessorConfig accepted a selector outside its selected-pack projection")
	}
	for _, want := range []string{"selected-foreign-selector", "another-pack", "mechanics-selected"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("foreign selector refusal %q does not contain %q", err, want)
		}
	}
}

func TestRuleProcessorConfig_EnablesGraphIntegrationOnlyForGraphMutatingSelectedActions(t *testing.T) {
	registerRuleSelectionPredicates(t)
	for _, tc := range []struct {
		name      string
		action    string
		wantGraph bool
	}{
		{
			name:      "remove triple",
			action:    `{"type":"remove_triple","predicate":"world.location.current","max_iterations":1}`,
			wantGraph: true,
		},
		{
			name:      "bounded deny",
			action:    `{"type":"deny","reason":"gatehouse closed","max_iterations":1}`,
			wantGraph: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			definition := fmt.Sprintf(`{"id":"selected-action","type":"expression","name":"selected action",`+
				`"enabled":true,"entity":{"pattern":"*.*.*.world.item.*"},`+
				`"conditions":[{"field":"item.attribute.quantity","operator":"lte","value":0}],`+
				`"logic":"and","on_enter":[%s]}`, tc.action)
			engine := ruleSelectionEngine(t, []string{"rules/selected.json"}, map[string]string{
				"rules/selected.json": definition,
			})
			raw, err := engine.ruleProcessorConfig()
			if err != nil {
				t.Fatalf("ruleProcessorConfig: %v", err)
			}
			var config rule.Config
			if err := json.Unmarshal(raw, &config); err != nil {
				t.Fatalf("decode composed config: %v", err)
			}
			if config.EnableGraphIntegration != tc.wantGraph {
				t.Fatalf("EnableGraphIntegration = %t, want %t", config.EnableGraphIntegration, tc.wantGraph)
			}
		})
	}
}

func TestDefinitionMutatesGraph_InspectsEveryExecutableActionList(t *testing.T) {
	graphActions := []string{
		rule.ActionTypeAddTriple,
		rule.ActionTypeRemoveTriple,
		rule.ActionTypeUpdateTriple,
		rule.ActionTypeReconcilePredicates,
	}
	for _, actionType := range graphActions {
		action := rule.Action{Type: actionType}
		for _, tc := range []struct {
			name string
			set  func(*rule.Definition)
		}{
			{"on_enter", func(def *rule.Definition) { def.OnEnter = []rule.Action{action} }},
			{"on_exit", func(def *rule.Definition) { def.OnExit = []rule.Action{action} }},
			{"while_true", func(def *rule.Definition) { def.WhileTrue = []rule.Action{action} }},
			{"on_recovery", func(def *rule.Definition) { def.OnRecovery = []rule.Action{action} }},
			{"cron actions", func(def *rule.Definition) { def.Actions = []rule.Action{action} }},
		} {
			t.Run(actionType+"/"+tc.name, func(t *testing.T) {
				var definition rule.Definition
				tc.set(&definition)
				if !definitionMutatesGraph(definition) {
					t.Fatal("graph-mutating action was missed")
				}
			})
		}
	}
	if definitionMutatesGraph(rule.Definition{
		OnEnter: []rule.Action{{Type: rule.ActionTypePublish}},
		OnExit:  []rule.Action{{Type: rule.ActionTypeUpdateKV}},
	}) {
		t.Fatal("non-graph actions enabled graph integration")
	}
}

func TestRuleProcessorConfig_UsesConstructionBoundMechanicsAfterFileMutation(t *testing.T) {
	registerRuleSelectionPredicates(t)
	engine := ruleSelectionEngine(t,
		[]string{"rules/selected.json"},
		map[string]string{
			"rules/selected.json": worldRuleJSON("selected-safe", "item.attribute.quantity"),
		},
	)
	worldFS := engine.cfg.World.(fstest.MapFS)
	worldFS["rules/selected.json"] = &fstest.MapFile{Data: []byte(
		worldRuleJSON("selected-mutated", "item.attribute.quantity"))}

	raw, err := engine.ruleProcessorConfig()
	if err != nil {
		t.Fatalf("ruleProcessorConfig: %v", err)
	}
	var config rule.Config
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("decode composed config: %v", err)
	}
	seen := make(map[string]bool)
	for _, definition := range config.InlineRules {
		seen[definition.ID] = true
	}
	if !seen["selected-safe"] || seen["selected-mutated"] {
		t.Fatalf("construction-bound rules changed after file mutation: ids=%v", seen)
	}
}

func TestRuleProcessorConfig_RejectsRuntimeInvalidSelectedDefinitionWithFileContext(t *testing.T) {
	registerRuleSelectionPredicates(t)
	const file = "rules/runtime-invalid.json"
	const ruleID = "selected-runtime-invalid"
	engine := ruleSelectionEngine(t, []string{file}, map[string]string{
		file: worldRuleJSON(ruleID, "weather.condition.storm"),
	})

	_, err := engine.ruleProcessorConfig()
	if err == nil {
		t.Fatal("ruleProcessorConfig accepted a runtime-invalid selected definition")
	}
	for _, want := range []string{file, ruleID, "ValidateDefinition", "not declared"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("runtime validation refusal %q does not contain %q", err, want)
		}
	}
}

func TestRuleProcessorConfig_RefusesSelectedRuleIDCollisions(t *testing.T) {
	registerRuleSelectionPredicates(t)
	engineRuleID := fixedRuleConfig(t).InlineRules[0].ID
	for name, tc := range map[string]struct {
		selected []string
		files    map[string]string
		id       string
	}{
		"between selected files": {
			selected: []string{"rules/a.json", "rules/b.json"},
			files: map[string]string{
				"rules/a.json": worldRuleJSON("duplicate-world-rule", "item.attribute.quantity"),
				"rules/b.json": worldRuleJSON("duplicate-world-rule", "item.attribute.quantity"),
			},
			id: "duplicate-world-rule",
		},
		"against fixed engine rule": {
			selected: []string{"rules/collision.json"},
			files: map[string]string{
				"rules/collision.json": worldRuleJSON(engineRuleID, "item.attribute.quantity"),
			},
			id: engineRuleID,
		},
	} {
		t.Run(name, func(t *testing.T) {
			engine := ruleSelectionEngine(t, tc.selected, tc.files)
			_, err := engine.ruleProcessorConfig()
			if err == nil {
				t.Fatal("ruleProcessorConfig accepted a duplicate selected rule id")
			}
			for _, want := range []string{"duplicate", tc.id} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("collision refusal %q does not name %q", err, want)
				}
			}
		})
	}
}

func TestRuleProcessorConfig_AcceptsEmptySelectedMechanicsPack(t *testing.T) {
	registerRuleSelectionPredicates(t)
	engine := ruleSelectionEngine(t, nil, map[string]string{
		"rules/unselected.json": worldRuleJSON("unselected-runtime-invalid", "weather.condition.storm"),
	})

	raw, err := engine.ruleProcessorConfig()
	if err != nil {
		t.Fatalf("empty selected mechanics pack: %v", err)
	}
	var got rule.Config
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode composed rule config: %v", err)
	}
	if want := fixedRuleConfig(t); !reflect.DeepEqual(got, want) {
		t.Fatal("empty mechanics pack changed the fixed engine rule configuration")
	}
}

// spec: world-loading / World rules may not author the turn loop, dispatch personas, or write engine state
func TestNarrowWorldDefinition_ProducesDisjointInstancePatterns(t *testing.T) {
	authored := rule.Definition{
		ID:   "world-scoped",
		Type: "expression",
		Entity: rule.EntityConfig{
			Pattern: "*.*.*.world.item.*",
		},
		RelatedPatterns: []string{
			"*.*.*.world.location.*",
			"c360.*.*.world.character.rook",
		},
	}

	for _, tc := range []struct {
		platform string
		worldNS  string
		primary  string
		related  []string
	}{
		{
			platform: "dep1",
			worldNS:  "one",
			primary:  "c360.dep1.one.world.item.*",
			related: []string{
				"c360.dep1.one.world.location.*",
				"c360.dep1.one.world.character.rook",
			},
		},
		{
			platform: "staging",
			worldNS:  "two",
			primary:  "c360.staging.two.world.item.*",
			related: []string{
				"c360.staging.two.world.location.*",
				"c360.staging.two.world.character.rook",
			},
		},
	} {
		t.Run(tc.worldNS, func(t *testing.T) {
			plan := &world.Plan{Org: "c360", Platform: tc.platform, WorldNS: tc.worldNS, TemplateID: "starter"}
			got, err := narrowWorldDefinition(plan, authored)
			if err != nil {
				t.Fatalf("narrowWorldDefinition: %v", err)
			}
			if got.Entity.Pattern != tc.primary || !reflect.DeepEqual(got.RelatedPatterns, tc.related) {
				t.Fatalf("narrowed patterns = primary %q related %v, want %q and %v",
					got.Entity.Pattern, got.RelatedPatterns, tc.primary, tc.related)
			}
		})
	}
}

// Exercises a real package-authored starter rule against a configured
// deployment platform other than "semmachina" (ADR-102).
// spec: world-loading / Deterministic template-to-instance ID mapping
// spec: experience-packs / Selected world reactions cannot own engine orchestration
// spec: world-loading / Deterministic template-to-instance ID mapping
func TestSelectedStarterRule_NarrowsAndMatchesNonSemmachinaPlatform(t *testing.T) {
	starterFS, err := fixtures.StarterWorld()
	if err != nil {
		t.Fatalf("fixtures.StarterWorld: %v", err)
	}
	pkg, err := world.LoadPackage(starterFS, world.LoadOptions{})
	if err != nil {
		t.Fatalf("LoadPackage(starter): %v", err)
	}
	plan, err := pkg.Resolve(world.InstanceConfig{
		Org:      "c360",
		Platform: "tabletop-west",
		WorldNS:  "campaign-7",
		Player:   world.PlayerBinding{LocalID: "p1", Name: "Rook", Character: "local:rook"},
	})
	if err != nil {
		t.Fatalf("Resolve(starter): %v", err)
	}
	raw, err := fs.ReadFile(starterFS, "rules/10-wounded-earns-mercy.json")
	if err != nil {
		t.Fatalf("read starter rule: %v", err)
	}
	var mercy rule.Definition
	if err := json.Unmarshal(raw, &mercy); err != nil {
		t.Fatalf("decode starter rule: %v", err)
	}
	narrowed, err := narrowWorldDefinition(plan, mercy)
	if err != nil {
		t.Fatalf("narrowWorldDefinition(starter_wounded_earns_mercy): %v", err)
	}
	wantPattern := "c360.tabletop-west.campaign-7.world.character.rook"
	if narrowed.Entity.Pattern != wantPattern {
		t.Fatalf("narrowed pattern = %q, want %q", narrowed.Entity.Pattern, wantPattern)
	}
	rookID := ""
	for _, entity := range plan.Entities {
		if entity.Template.LocalID == "rook" {
			rookID = entity.ID
		}
	}
	if rookID != wantPattern {
		t.Fatalf("resolved rook ID = %q, want exact match with narrowed starter rule pattern %q", rookID, wantPattern)
	}
}

func TestRuleProcessorConfig_WatchesOnlyNarrowedPrimaryWorldPatterns(t *testing.T) {
	registerRuleSelectionPredicates(t)
	definition := strings.Replace(
		worldRuleJSON("world-related", "item.attribute.quantity"),
		`"conditions":`,
		`"related_patterns":["*.*.*.world.location.*"],"conditions":`,
		1,
	)
	engine := ruleSelectionEngine(t, []string{"rules/selected.json"}, map[string]string{
		"rules/selected.json": definition,
	})
	raw, err := engine.ruleProcessorConfig()
	if err != nil {
		t.Fatalf("ruleProcessorConfig: %v", err)
	}
	var config rule.Config
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	worldDefinition := config.InlineRules[len(config.InlineRules)-1]
	if got, want := worldDefinition.RelatedPatterns,
		[]string{"c360.local.mechanics.world.location.*"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("narrowed related patterns = %v, want %v", got, want)
	}
	patterns := config.EntityWatchBuckets[rulepack.EntityStatesBucket]
	if slices.Contains(patterns, "c360.local.mechanics.world.location.*") {
		t.Fatalf("related pattern entered primary entity watchers: %v", patterns)
	}
	if !slices.Contains(patterns, "c360.local.mechanics.world.item.*") {
		t.Fatalf("narrowed primary pattern missing from entity watchers: %v", patterns)
	}
}

func TestBindSelectedExperience_RechecksAggregatePersonaRoles(t *testing.T) {
	plan := &world.Plan{Experience: world.ResolvedExperience{
		PersonaPack:  "voices",
		PersonaFiles: []string{"personas/a.json", "personas/b.json"},
	}}
	fsys := fstest.MapFS{
		"personas/a.json": {Data: []byte(
			`{"id":"a","category":100,"roles":["adjudicator"],"content":"Judge A."}`)},
		"personas/b.json": {Data: []byte(
			`{"id":"b","category":100,"roles":["adjudicator"],"content":"Judge B."}`)},
	}
	_, _, err := bindSelectedExperience(fsys, plan)
	if err == nil {
		t.Fatal("bindSelectedExperience accepted a cache without a narrator")
	}
	for _, want := range []string{"voices", "narrator"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("aggregate role refusal %q does not name %q", err, want)
		}
	}
}

func TestValidateCachedPersonas_RejectsEveryRecordBeforePersistence(t *testing.T) {
	plan := &world.Plan{Experience: world.ResolvedExperience{
		PersonaFiles: []string{"personas/valid.json", "personas/invalid.json"},
	}}
	records := []sspersona.Persona{
		{ID: "valid", Roles: []string{"narrator"}, Content: "Narrate."},
		{ID: "invalid", Content: "Global prompt injection."},
	}
	err := validateCachedPersonas(plan, records)
	if err == nil || !strings.Contains(err.Error(), "personas/invalid.json") ||
		!strings.Contains(err.Error(), "declares no roles") {
		t.Fatalf("cached persona validation = %v", err)
	}
}

func TestNarrowWorldDefinition_RefusesUnscopeableOrIncompatibleRules(t *testing.T) {
	plan := &world.Plan{Org: "c360", WorldNS: "one", TemplateID: "starter"}
	for name, definition := range map[string]rule.Definition{
		"incompatible primary literal": {
			ID: "bad-primary", Type: "expression",
			Entity: rule.EntityConfig{Pattern: "other.semmachina.*.*.item.*"},
		},
		"invalid primary shape": {
			ID: "invalid-primary", Type: "expression",
			Entity: rule.EntityConfig{Pattern: "*.*.*.item.*"},
		},
		"incompatible related literal": {
			ID: "bad-related", Type: "expression",
			Entity:          rule.EntityConfig{Pattern: "*.*.*.*.item.*"},
			RelatedPatterns: []string{"*.semmachina.other.*.location.*"},
		},
		"invalid related shape": {
			ID: "invalid-related", Type: "expression",
			Entity:          rule.EntityConfig{Pattern: "*.*.*.*.item.*"},
			RelatedPatterns: []string{"*.*.*.location.*"},
		},
		"expression without entity pattern": {
			ID: "global-expression", Type: "expression",
		},
		"cron has no instance entity scope": {
			ID: "global-cron", Type: "cron",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := narrowWorldDefinition(plan, definition)
			if err == nil {
				t.Fatal("narrowWorldDefinition accepted an unscoped world rule")
			}
			if !strings.Contains(err.Error(), definition.ID) {
				t.Fatalf("scope refusal %q does not name rule %q", err, definition.ID)
			}
		})
	}
}

func registerRuleSelectionPredicates(t *testing.T) {
	t.Helper()
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("register predicates: %v", err)
	}
}

func fixedRuleConfig(t *testing.T) rule.Config {
	t.Helper()
	raw, err := rulepack.ProcessorConfig()
	if err != nil {
		t.Fatalf("fixed rule config: %v", err)
	}
	var config rule.Config
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("decode fixed rule config: %v", err)
	}
	return config
}

func ruleSelectionEngine(t *testing.T, selected []string, files map[string]string) *Engine {
	t.Helper()
	source, err := fixtures.StarterWorld()
	if err != nil {
		t.Fatalf("StarterWorld: %v", err)
	}
	worldFS := make(fstest.MapFS)
	if err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(source, name)
		if readErr != nil {
			return readErr
		}
		worldFS[name] = &fstest.MapFile{Data: data}
		return nil
	}); err != nil {
		t.Fatalf("copy starter world: %v", err)
	}
	for name, data := range files {
		worldFS[name] = &fstest.MapFile{Data: []byte(data)}
	}
	worldFS[world.PacksFile] = &fstest.MapFile{Data: []byte(ruleSelectionCatalog(selected, files))}

	registry := payloadregistry.New()
	if err := payload.RegisterAllPayloads(registry); err != nil {
		t.Fatalf("register payloads: %v", err)
	}
	models := &model.Registry{
		Endpoints: map[string]*model.EndpointConfig{
			"stub": {
				Provider: "openai", URL: "http://127.0.0.1:1/v1", Model: "stub",
				MaxTokens: 128_000, SupportsTools: true,
			},
		},
		Capabilities: make(map[string]*model.CapabilityConfig),
		Defaults:     model.DefaultsConfig{Model: "stub"},
	}
	for _, spec := range enginepersona.Specs() {
		models.Capabilities[spec.Capability] = &model.CapabilityConfig{Preferred: []string{"stub"}}
	}
	engine, err := New(Config{
		Org: "c360", WorldNS: "mechanics",
		Player: PlayerConfig{
			LocalID: "one", Name: "Player", Character: "local:rook", Credential: "secret",
		},
		Models: models, World: worldFS, Registry: registry,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return engine
}

func ruleSelectionCatalog(selected []string, files map[string]string) string {
	selectedSet := make(map[string]bool, len(selected))
	for _, name := range selected {
		selectedSet[name] = true
	}
	var unselected []string
	for name := range files {
		if !selectedSet[name] {
			unselected = append(unselected, name)
		}
	}
	// Catalog loading sorts each file list, so intentionally leave the selected
	// input in caller order: the resolved Plan, not map or authoring order, is the
	// deterministic runtime contract under test.
	var catalog strings.Builder
	catalog.WriteString("version: 1\ndefaults:\n  persona_pack: selected\n  mechanics_pack: selected\n")
	catalog.WriteString("persona_packs:\n  selected:\n    files:\n")
	catalog.WriteString("      - personas/adjudicator.json\n      - personas/narrator.json\n")
	catalog.WriteString("mechanics_packs:\n  selected:\n    files:")
	if len(selected) == 0 {
		catalog.WriteString(" []\n")
	} else {
		catalog.WriteByte('\n')
		for _, name := range selected {
			fmt.Fprintf(&catalog, "      - %s\n", name)
		}
	}
	if len(unselected) != 0 {
		catalog.WriteString("  unselected:\n    files:\n")
		for _, name := range unselected {
			fmt.Fprintf(&catalog, "      - %s\n", name)
		}
	}
	return catalog.String()
}

func worldRuleJSON(id, condition string) string {
	return fmt.Sprintf(`{"id":%q,"type":"expression","name":%q,"enabled":true,`+
		`"entity":{"pattern":"*.*.*.world.item.*"},"conditions":[`+
		`{"field":%q,"operator":"lte","value":0}],"logic":"and","on_enter":[`+
		`{"type":"remove_triple","predicate":"world.location.current","max_iterations":1}]}`,
		id, id, condition)
}
