package persona_test

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: fiction-adjudication / Injected verdict contract and cache-stable tool schema
func TestVerdictContract_100IterationByteIdenticalToolDefinitionJSON(t *testing.T) {
	var baseline []byte
	for i := range 100 {
		contract := persona.DefaultVerdictContract()
		def, err := persona.VerdictToolDefinition(contract)
		if err != nil {
			t.Fatalf("iteration %d: VerdictToolDefinition: %v", i, err)
		}
		encoded, err := json.Marshal(def)
		if err != nil {
			t.Fatalf("iteration %d: marshal ToolDefinition: %v", i, err)
		}
		if i == 0 {
			baseline = encoded
			continue
		}
		if !bytes.Equal(baseline, encoded) {
			t.Fatalf("iteration %d produced different ToolDefinition JSON bytes (prompt-cache drift)", i)
		}
	}

	// Anti-vacuity: a narrowed contract must produce different serialized bytes.
	narrowed := persona.DefaultVerdictContract()
	narrowed.Plausibilities = []string{string(vocabulary.PlausibilityPlausible), string(vocabulary.PlausibilityUnlikely)}
	altDef, err := persona.VerdictToolDefinition(narrowed)
	if err != nil {
		t.Fatalf("narrowed VerdictToolDefinition: %v", err)
	}
	altBytes, err := json.Marshal(altDef)
	if err != nil {
		t.Fatalf("marshal narrowed ToolDefinition: %v", err)
	}
	if bytes.Equal(baseline, altBytes) {
		t.Fatal("distinct VerdictContract produced identical ToolDefinition JSON bytes")
	}
}

// spec: fiction-adjudication / Injected verdict contract and cache-stable tool schema
func TestVerdictContract_InjectedContractGovernsBothSchemaAndExecutor(t *testing.T) {
	narrowed := persona.DefaultVerdictContract()
	narrowed.Plausibilities = []string{string(vocabulary.PlausibilityPlausible), string(vocabulary.PlausibilityUnlikely)}

	def, err := persona.VerdictToolDefinition(narrowed)
	if err != nil {
		t.Fatalf("VerdictToolDefinition: %v", err)
	}
	props := def.Parameters["properties"].(map[string]any)
	scalars := props["scalars"].(map[string]any)["properties"].(map[string]any)
	plausEnum := scalars["plausibility"].(map[string]any)["enum"].([]string)
	if slices.Contains(plausEnum, string(vocabulary.PlausibilityCertain)) {
		t.Fatalf("narrowed schema still advertises omitted plausibility %q: %v", vocabulary.PlausibilityCertain, plausEnum)
	}

	journal := &journal{}
	artifacts := newFakeArtifacts(journal)
	graph := newFakeGraph(journal)
	exec, err := persona.NewVerdictExecutor(narrowed, artifacts, graph)
	if err != nil {
		t.Fatalf("NewVerdictExecutor: %v", err)
	}

	// "certain" is valid in the global vocabulary, but excluded from the injected contract.
	args := map[string]any{
		"scalars": map[string]any{
			"plausibility":  string(vocabulary.PlausibilityCertain),
			"risk":          string(vocabulary.RiskNone),
			"consequence":   string(vocabulary.ConsequenceNone),
			"requires_roll": false,
		},
		"bands":     map[string]any{"auto": []any{}},
		"rationale": "Routine step.",
	}
	res, err := exec.Execute(context.Background(), call(persona.VerdictToolName, args, injected(t, persona.Adjudicator(), "")))
	if err != nil {
		t.Fatalf("Execute returned unexpected Go error: %v", err)
	}
	if res.ErrorKind != persona.ToolErrorInvalidArgs {
		t.Fatalf("ErrorKind = %q, want %q for value outside injected VerdictContract", res.ErrorKind, persona.ToolErrorInvalidArgs)
	}
	if artifacts.verdictPuts != 0 || graph.merges != 0 {
		t.Fatal("rejected verdict must not write to content store or graph")
	}
}

// spec: fiction-adjudication / Injected verdict contract and cache-stable tool schema
func TestVerdictContract_RejectsUnsortedOrInvalidContracts(t *testing.T) {
	unsorted := persona.DefaultVerdictContract()
	unsorted.Risks = []string{"high", "low"}
	slices.Reverse(unsorted.Risks) // ["low", "high"]
	if err := unsorted.Validate(); err == nil {
		t.Fatal("expected unsorted contract enum to fail validation")
	}

	dup := persona.DefaultVerdictContract()
	dup.Statuses = []string{"healthy", "healthy"}
	if err := dup.Validate(); err == nil {
		t.Fatal("expected duplicate contract enum to fail validation")
	}

	empty := persona.VerdictContract{}
	if err := empty.Validate(); err == nil {
		t.Fatal("expected zero VerdictContract to fail validation")
	}
}

// spec: fiction-adjudication / Injected verdict contract and cache-stable tool schema
func TestPersonaPackage_HasZeroPackageGlobalVocabularySetsReads(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	scanned := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		file, parseErr := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", name, parseErr)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if ok && ident.Name == "vocabulary" && sel.Sel.Name == "Sets" {
				t.Errorf("%s references package-global vocabulary.Sets(); VerdictContract must be injected", name)
			}
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("scanned zero production Go files in internal/persona")
	}
}

// spec: runtime-composition / World-scoped persona fragment store
func TestPersonaStore_BucketNameValidatesWorldNS(t *testing.T) {
	got, err := persona.BucketName("starter-world")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}
	if got != "PERSONAS_starter-world" {
		t.Fatalf("BucketName = %q, want PERSONAS_starter-world", got)
	}
	for _, bad := range []string{"", "bad.ns", "bad space", "bad/ns"} {
		if _, err := persona.BucketName(bad); err == nil {
			t.Fatalf("BucketName(%q) succeeded, want error", bad)
		}
	}
}
