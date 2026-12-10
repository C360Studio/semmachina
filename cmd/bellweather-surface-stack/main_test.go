package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/c360studio/semengine/component"
	ssconfig "github.com/c360studio/semengine/config"
	graphgateway "github.com/c360studio/semengine/gateway/graph-gateway"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/model"
	"github.com/c360studio/semengine/natsclient"
	graphquery "github.com/c360studio/semengine/processor/graph-query"
	"github.com/c360studio/semengine/service"
	"github.com/c360studio/semengine/types"

	"github.com/c360studio/semmachina/internal/boot"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

func TestValidateOptionsRequiresExplicitLoopbackPorts(t *testing.T) {
	base := options{playerAddr: "127.0.0.1:41001", graphAddr: "127.0.0.1:41002", diagnosticAddr: "127.0.0.1:41003"}
	for _, test := range []struct {
		name string
		edit func(*options)
	}{
		{"wildcard player", func(o *options) { o.playerAddr = "0.0.0.0:41001" }},
		{"hostname player", func(o *options) { o.playerAddr = "localhost:41001" }},
		{"ephemeral graph", func(o *options) { o.graphAddr = "127.0.0.1:0" }},
		{"missing diagnostic", func(o *options) { o.diagnosticAddr = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := base
			test.edit(&o)
			if err := validateOptions(o); err == nil {
				t.Fatal("validateOptions() error = nil")
			}
		})
	}
	if err := validateOptions(base); err != nil {
		t.Fatalf("validateOptions(valid) = %v", err)
	}
}

func TestSurfaceStackDefaultsToTheFlashLiteBellweatherInstance(t *testing.T) {
	if defaultConfigPath != "configs/instance.gemini35-flash-lite.bellweather.example.json" {
		t.Fatalf("surface stack default config = %q, want the Flash-Lite instance", defaultConfigPath)
	}
}

// spec: runtime-composition / Read surface derives readiness, required keys, and optional case diagnostics from the loaded world package
func TestRequirePaidOptInDoesNotEchoSecrets(t *testing.T) {
	secret := "super-secret-key"
	err := requirePaidOptIn(func(key string) string {
		if key == "SEMMACHINA_PAID_SMOKE" {
			return "1"
		}
		return ""
	}, []string{"GEMINI_API_KEY"})
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("requirePaidOptIn() = %v", err)
	}
}

// spec: runtime-composition / Read surface derives readiness, required keys, and optional case diagnostics from the loaded world package
func TestRequiredAPIKeyEnvVarsAndPaidOptInHonorSelectedConfig(t *testing.T) {
	customCfg := boot.Config{
		Models: &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"primary":  {Provider: "openai", Model: "m1", APIKeyEnv: "CUSTOM_PROVIDER_KEY"},
				"fallback": {Provider: "openai", Model: "m2", APIKeyEnv: "ALT_KEY"},
				"dup":      {Provider: "openai", Model: "m3", APIKeyEnv: "CUSTOM_PROVIDER_KEY"},
				"local":    {Provider: "openai", Model: "m4"},
			},
		},
	}
	gotKeys, err := requiredAPIKeyEnvVars(customCfg)
	if err != nil {
		t.Fatalf("requiredAPIKeyEnvVars(customCfg) = %v", err)
	}
	if len(gotKeys) != 2 || gotKeys[0] != "ALT_KEY" || gotKeys[1] != "CUSTOM_PROVIDER_KEY" {
		t.Fatalf("requiredAPIKeyEnvVars() = %v, want [ALT_KEY CUSTOM_PROVIDER_KEY]", gotKeys)
	}

	// Succeeds with GEMINI_API_KEY absent when selected config's keys are provided.
	envWithCustom := map[string]string{
		"SEMMACHINA_PAID_SMOKE": "1",
		"CUSTOM_PROVIDER_KEY":   "custom-secret",
		"ALT_KEY":               "alt-secret",
	}
	if err := requirePaidOptIn(func(k string) string { return envWithCustom[k] }, gotKeys); err != nil {
		t.Fatalf("requirePaidOptIn(custom keys, GEMINI_API_KEY absent) = %v", err)
	}

	// Fails when one of the selected config's keys is missing even if GEMINI_API_KEY is set.
	envMissingAlt := map[string]string{
		"SEMMACHINA_PAID_SMOKE": "1",
		"GEMINI_API_KEY":        "unused-gemini-key",
		"CUSTOM_PROVIDER_KEY":   "custom-secret",
	}
	if err := requirePaidOptIn(func(k string) string { return envMissingAlt[k] }, gotKeys); err == nil || !strings.Contains(err.Error(), "ALT_KEY") {
		t.Fatalf("requirePaidOptIn(missing ALT_KEY) = %v, want ALT_KEY error", err)
	}

	// Rejects whitespace-padded, whitespace-only, or malformed api_key_env names without trimming.
	for _, badEnv := range []string{" CUSTOM_PROVIDER_KEY ", "   ", "BAD=KEY", "BAD-KEY"} {
		badCfg := boot.Config{
			Models: &model.Registry{
				Endpoints: map[string]*model.EndpointConfig{
					"bad": {Provider: "openai", Model: "m1", APIKeyEnv: badEnv},
				},
			},
		}
		if _, err := requiredAPIKeyEnvVars(badCfg); err == nil {
			t.Fatalf("requiredAPIKeyEnvVars(%q) = nil, want error", badEnv)
		}
	}

	// Local-only config with no api_key_env succeeds with SEMMACHINA_PAID_SMOKE=1 and zero provider keys.
	localCfg := boot.Config{
		Models: &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"local": {Provider: "openai", Model: "qwen"},
			},
		},
	}
	keys, err := requiredAPIKeyEnvVars(localCfg)
	if err != nil || len(keys) != 0 {
		t.Fatalf("requiredAPIKeyEnvVars(local) = (%v, %v), want empty nil", keys, err)
	}
	if err := requirePaidOptIn(func(k string) string {
		if k == "SEMMACHINA_PAID_SMOKE" {
			return "1"
		}
		return ""
	}, nil); err != nil {
		t.Fatalf("requirePaidOptIn(local no-key config) = %v", err)
	}
}

// spec: runtime-composition / Read surface derives readiness, required keys, and optional case diagnostics from the loaded world package
// spec: player-session-surface / A guided local launcher validates prerequisites, configures secrets safely, and requires spend consent
func TestInstanceConfigParsingParityBetweenGoAndNode(t *testing.T) {
	contractPath, err := filepath.Abs(filepath.Join("..", "..", "web", "tests", "bellweather-surface-contract.mjs"))
	if err != nil {
		t.Fatalf("resolve contract path: %v", err)
	}
	nodeScript := `
import { pathToFileURL } from 'node:url';
const {
  parseInstanceSurfaceConfig,
  sanitizeBrowserEnvironment,
  buildPrerequisiteProbeEnvironment,
  buildPreflightProviderKeys,
  buildGoEnvironment,
  requirePaidRunnerEnvironment
} = await import(pathToFileURL(process.argv[1]).href);
try {
  const parsed = parseInstanceSurfaceConfig(process.argv[2]);
  const sampleEnv = Object.create(null);
  sampleEnv.PATH = '/bin';
  sampleEnv.SEMMACHINA_PAID_SMOKE = '1';
  sampleEnv.GEMINI_API_KEY = 'gem';
  sampleEnv.REVIEW_SENTINEL = 'rev';
  sampleEnv.CUSTOM_KEY = 'cust';
  sampleEnv.KEY_MAIN = 'main-secret';
  sampleEnv.KEY_LOWER = 'lower-secret';
  sampleEnv['__proto__'] = 'proto-secret';
  const sanitized = sanitizeBrowserEnvironment(sampleEnv, parsed.requiredKeyEnvVars);
  const probeEnv = buildPrerequisiteProbeEnvironment(sampleEnv, parsed.requiredKeyEnvVars);
  const preflightKeys = buildPreflightProviderKeys(parsed.requiredKeyEnvVars);
  const preflightGoEnv = buildGoEnvironment(sampleEnv, preflightKeys, parsed.requiredKeyEnvVars);
  const paidKeys = requirePaidRunnerEnvironment(sampleEnv, parsed.requiredKeyEnvVars);
  const paidGoEnv = buildGoEnvironment(sampleEnv, paidKeys, parsed.requiredKeyEnvVars);
  process.stdout.write(JSON.stringify({
    ok: true,
    parsed,
    sanitizedKeys: Object.keys(sanitized),
    probeKeys: Object.keys(probeEnv),
    preflightGoEntries: Object.entries(preflightGoEnv),
    paidGoEntries: Object.entries(paidGoEnv)
  }));
} catch (err) {
  process.stdout.write(JSON.stringify({ ok: false, error: err instanceof Error ? err.message : String(err) }));
}
`
	type nodeResult struct {
		ok                 bool
		keys               []string
		bearer             string
		sanitizedKeys      map[string]bool
		probeKeys          map[string]bool
		preflightGoEntries map[string]string
		paidGoEntries      map[string]string
	}
	runNode := func(t *testing.T, rawJSON string) nodeResult {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "node", "--input-type=module", "-e", nodeScript, contractPath, rawJSON)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node parity harness failed: %v\noutput: %s", err, out)
		}
		var res struct {
			OK     bool `json:"ok"`
			Parsed struct {
				PlayerBearer       string   `json:"playerBearer"`
				RequiredKeyEnvVars []string `json:"requiredKeyEnvVars"`
			} `json:"parsed"`
			SanitizedKeys      []string    `json:"sanitizedKeys"`
			ProbeKeys          []string    `json:"probeKeys"`
			PreflightGoEntries [][2]string `json:"preflightGoEntries"`
			PaidGoEntries      [][2]string `json:"paidGoEntries"`
		}
		if err := json.Unmarshal(out, &res); err != nil {
			t.Fatalf("decode node parity output %s: %v", out, err)
		}
		outRes := nodeResult{
			ok:                 res.OK,
			keys:               res.Parsed.RequiredKeyEnvVars,
			bearer:             res.Parsed.PlayerBearer,
			sanitizedKeys:      make(map[string]bool, len(res.SanitizedKeys)),
			probeKeys:          make(map[string]bool, len(res.ProbeKeys)),
			preflightGoEntries: make(map[string]string, len(res.PreflightGoEntries)),
			paidGoEntries:      make(map[string]string, len(res.PaidGoEntries)),
		}
		for _, k := range res.SanitizedKeys {
			outRes.sanitizedKeys[k] = true
		}
		for _, k := range res.ProbeKeys {
			outRes.probeKeys[k] = true
		}
		for _, pair := range res.PreflightGoEntries {
			outRes.preflightGoEntries[pair[0]] = pair[1]
		}
		for _, pair := range res.PaidGoEntries {
			outRes.paidGoEntries[pair[0]] = pair[1]
		}
		return outRes
	}
	runGo := func(rawJSON string) (bool, []string, string, int) {
		if err := validateInstanceConfigJSON([]byte(rawJSON)); err != nil {
			return false, nil, "", 0
		}
		cfg, err := boot.LoadConfig([]byte(rawJSON))
		if err != nil {
			return false, nil, "", 0
		}
		keys, err := requiredAPIKeyEnvVars(cfg)
		if err != nil {
			return false, nil, "", 0
		}
		epCount := 0
		if cfg.Models != nil {
			epCount = len(cfg.Models.Endpoints)
		}
		return true, keys, cfg.Player.Credential, epCount
	}

	validCases := []struct {
		name          string
		rawJSON       string
		wantKeys      []string
		wantBearer    string
		wantEndpoints int
	}{
		{
			name: "alternate casing across player, registry, and endpoint fields",
			rawJSON: `{
				"org": "acme",
				"world_ns": "starter-case",
				"Player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "CREDENTIAL": "alt-case-bearer"},
				"MODEL_REGISTRY": {
					"ENDPOINTS": {
						"alt": {"PROVIDER": "openai", "url": "http://127.0.0.1:11434/v1", "MODEL": "m1", "API_KEY_ENV": "REVIEW_SENTINEL", "max_tokens": 8192}
					},
					"defaults": {"model": "alt"}
				}
			}`,
			wantKeys:      []string{"REVIEW_SENTINEL"},
			wantBearer:    "alt-case-bearer",
			wantEndpoints: 1,
		},
		{
			name: "canonical lowercase fields",
			rawJSON: `{
				"org": "c360",
				"world_ns": "starter-lower",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "lower-bearer"},
				"model_registry": {
					"endpoints": {
						"custom": {"provider": "openai", "url": "http://127.0.0.1:11434/v1", "model": "m1", "api_key_env": "CUSTOM_KEY", "max_tokens": 8192}
					},
					"defaults": {"model": "custom"}
				}
			}`,
			wantKeys:      []string{"CUSTOM_KEY"},
			wantBearer:    "lower-bearer",
			wantEndpoints: 1,
		},
		{
			name: "case-sensitive distinct endpoint map keys Main and main both survive",
			rawJSON: `{
				"org": "c360",
				"world_ns": "starter-case-endpoints",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "dual-bearer"},
				"model_registry": {
					"endpoints": {
						"Main": {"provider": "openai", "url": "http://127.0.0.1:11434/v1", "model": "m1", "api_key_env": "KEY_MAIN", "max_tokens": 8192},
						"main": {"provider": "openai", "url": "http://127.0.0.1:11434/v1", "model": "m2", "API_KEY_ENV": "KEY_LOWER", "max_tokens": 8192}
					},
					"defaults": {"model": "Main"}
				}
			}`,
			wantKeys:      []string{"KEY_LOWER", "KEY_MAIN"},
			wantBearer:    "dual-bearer",
			wantEndpoints: 2,
		},
		{
			name: "proto env var name forwarded as own entry in preflight and paid modes",
			rawJSON: `{
				"org": "c360",
				"world_ns": "starter-proto",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "proto-bearer"},
				"model_registry": {
					"endpoints": {
						"proto": {"provider": "openai", "url": "http://127.0.0.1:11434/v1", "model": "m1", "api_key_env": "__proto__", "max_tokens": 8192}
					},
					"defaults": {"model": "proto"}
				}
			}`,
			wantKeys:      []string{"__proto__"},
			wantBearer:    "proto-bearer",
			wantEndpoints: 1,
		},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			goOK, goKeys, goBearer, goEndpoints := runGo(tc.rawJSON)
			node := runNode(t, tc.rawJSON)
			if !goOK || !node.ok {
				t.Fatalf("parity mismatch: goOK=%v nodeOK=%v", goOK, node.ok)
			}
			if goEndpoints != tc.wantEndpoints {
				t.Fatalf("endpoint count = %d, want %d", goEndpoints, tc.wantEndpoints)
			}
			if goBearer != tc.wantBearer || node.bearer != tc.wantBearer {
				t.Fatalf("bearer mismatch: go=%q node=%q want=%q", goBearer, node.bearer, tc.wantBearer)
			}
			if !slices.Equal(goKeys, tc.wantKeys) || !slices.Equal(node.keys, tc.wantKeys) {
				t.Fatalf("keys mismatch: go=%v node=%v want=%v", goKeys, node.keys, tc.wantKeys)
			}
			for _, key := range tc.wantKeys {
				if node.sanitizedKeys[key] {
					t.Fatalf("sanitized non-stack env leaked %s", key)
				}
				if node.probeKeys[key] {
					t.Fatalf("probe env leaked %s", key)
				}
				if node.preflightGoEntries[key] != "preflight-no-provider-key" {
					t.Fatalf("preflight Go env missing own entry for %s: got %q", key, node.preflightGoEntries[key])
				}
				if node.paidGoEntries[key] == "" {
					t.Fatalf("paid Go env missing own entry for %s", key)
				}
			}
		})
	}

	invalidCases := []struct {
		name    string
		rawJSON string
	}{
		{
			name: "ambiguous api_key_env alias",
			rawJSON: `{
				"org": "c360", "world_ns": "dup",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer"},
				"model_registry": {"endpoints": {"e": {"provider": "openai", "model": "m", "api_key_env": "A", "API_KEY_ENV": "B"}}, "defaults": {"model": "e"}}
			}`,
		},
		{
			name: "ambiguous player alias",
			rawJSON: `{
				"org": "c360", "world_ns": "dup",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer1"},
				"Player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer2"},
				"model_registry": {"endpoints": {"e": {"provider": "openai", "model": "m"}}, "defaults": {"model": "e"}}
			}`,
		},
		{
			name: "duplicate identical raw key on endpoint struct",
			rawJSON: `{
				"org": "c360", "world_ns": "dup-raw",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer"},
				"model_registry": {"endpoints": {"e": {"provider": "openai", "model": "m", "api_key_env": "FIRST_KEY", "api_key_env": "SECOND_KEY"}}, "defaults": {"model": "e"}}
			}`,
		},
		{
			name: "duplicate identical raw key on endpoints map",
			rawJSON: `{
				"org": "c360", "world_ns": "dup-map",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer"},
				"model_registry": {"endpoints": {"main": {"provider": "openai", "model": "m", "api_key_env": "FIRST_KEY"}, "main": {"provider": "openai", "model": "m", "api_key_env": "SECOND_KEY"}}, "defaults": {"model": "main"}}
			}`,
		},
		{
			name: "duplicate identical raw key on root object",
			rawJSON: `{
				"org": "c360", "world_ns": "dup-root",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer1"},
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer2"},
				"model_registry": {"endpoints": {"e": {"provider": "openai", "model": "m"}}, "defaults": {"model": "e"}}
			}`,
		},
		{
			name: "unicode simple case folding U+017F long s on endpoints field",
			rawJSON: `{
				"org": "c360", "world_ns": "unicode-s",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer"},
				"model_registry": {"endpoint\u017f": {"e": {"provider": "openai", "url": "http://127.0.0.1:11434/v1", "model": "m", "api_key_env": "HIDDEN_KEY", "max_tokens": 8192}}, "defaults": {"model": "e"}}
			}`,
		},
		{
			name: "unicode simple case folding U+212A kelvin sign on api_key_env field",
			rawJSON: `{
				"org": "c360", "world_ns": "unicode-k",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer"},
				"model_registry": {"endpoints": {"e": {"provider": "openai", "url": "http://127.0.0.1:11434/v1", "model": "m", "api_\u212aey_env": "HIDDEN_KEY", "max_tokens": 8192}}, "defaults": {"model": "e"}}
			}`,
		},
		{
			name: "whitespace padded api_key_env",
			rawJSON: `{
				"org": "c360", "world_ns": "ws",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer"},
				"model_registry": {"endpoints": {"e": {"provider": "openai", "model": "m", "api_key_env": " REVIEW_SENTINEL "}}, "defaults": {"model": "e"}}
			}`,
		},
		{
			name: "whitespace only api_key_env",
			rawJSON: `{
				"org": "c360", "world_ns": "ws",
				"player": {"local_id": "one", "name": "Rowan", "character": "local:rook", "credential": "bearer"},
				"model_registry": {"endpoints": {"e": {"provider": "openai", "model": "m", "api_key_env": "   "}}, "defaults": {"model": "e"}}
			}`,
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			goOK, _, _, _ := runGo(tc.rawJSON)
			node := runNode(t, tc.rawJSON)
			if goOK || node.ok {
				t.Fatalf("invalid config %s must fail closed in both Go and Node (goOK=%v nodeOK=%v)", tc.name, goOK, node.ok)
			}
		})
	}
}

// spec: runtime-composition / Read surface derives readiness, required keys, and optional case diagnostics from the loaded world package
func TestResolveWorldSurfaceMetadataDerivesLocationAndOptionalCase(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("register predicates: %v", err)
	}
	cases := []struct {
		name           string
		worldPath      string
		org            string
		platform       string
		worldNS        string
		sceneLocalID   string
		wantLocationID string
		wantCaseID     string
		wantTemplate   string
	}{
		{
			name:           "bellweather mystery package",
			worldPath:      filepath.Join("..", "..", "fixtures", "worlds", "bellweather-maze"),
			org:            "c360",
			platform:       "local",
			worldNS:        "bellweather-test",
			sceneLocalID:   "fete-green",
			wantLocationID: "c360.local.bellweather-test.world.location.fete-green-place",
			wantCaseID:     "c360.local.bellweather-test.mystery.case.bellweather-case",
			wantTemplate:   "bellweather-maze",
		},
		{
			name:           "starter non-mystery package with non-c360 org",
			worldPath:      filepath.Join("..", "..", "fixtures", "worlds", "starter"),
			org:            "acme",
			platform:       "local",
			worldNS:        "starter-test",
			sceneLocalID:   "gatehouse",
			wantLocationID: "acme.local.starter-test.world.location.gatehouse-place",
			wantCaseID:     "",
			wantTemplate:   "starter",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, err := world.OpenPackageDirectory(tc.worldPath)
			if err != nil {
				t.Fatalf("open package %s: %v", tc.worldPath, err)
			}
			defer root.Close() //nolint:errcheck
			pkg, err := world.LoadPackage(root, world.LoadOptions{})
			if err != nil {
				t.Fatalf("load package %s: %v", tc.worldPath, err)
			}
			sceneID := tc.org + "." + tc.platform + "." + tc.worldNS + ".world.scene." + tc.sceneLocalID
			locID, caseID, tmpl, err := resolveWorldSurfaceMetadata(pkg, tc.org, tc.platform, tc.worldNS, sceneID)
			if err != nil {
				t.Fatalf("resolveWorldSurfaceMetadata() = %v", err)
			}
			if locID != tc.wantLocationID || caseID != tc.wantCaseID || tmpl != tc.wantTemplate {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)",
					locID, caseID, tmpl, tc.wantLocationID, tc.wantCaseID, tc.wantTemplate)
			}
		})
	}
}

// spec: runtime-composition / Read surface derives readiness, required keys, and optional case diagnostics from the loaded world package
func TestDiagnosticHandlerSkipsCaseCheckWhenCaseIDEmpty(t *testing.T) {
	obs := &fakeObserver{caseErr: errCasePhaseInvariant}
	h := diagnosticHandler(obs, "acme.local.starter", "")

	readyRec := httptest.NewRecorder()
	h.ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if readyRec.Code != http.StatusOK || strings.TrimSpace(readyRec.Body.String()) != `{"ready":true}` {
		t.Fatalf("GET /ready = %d %q, want 200 {\"ready\":true}", readyRec.Code, readyRec.Body.String())
	}
	if obs.caseCalls != 0 {
		t.Fatalf("GET /ready called casePhase %d times, want 0 when caseID is empty", obs.caseCalls)
	}

	turnRec := httptest.NewRecorder()
	h.ServeHTTP(turnRec, httptest.NewRequest(http.MethodGet, "/turns/turn-42", nil))
	if turnRec.Code != http.StatusOK {
		t.Fatalf("GET /turns/turn-42 = %d %q", turnRec.Code, turnRec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(turnRec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["phase"] != string(vocabulary.PhaseComplete) {
		t.Fatalf("phase = %v, want complete", got["phase"])
	}
	val, present := got["case_phase"]
	if !present || val != nil {
		t.Fatalf("case_phase = %#v (present=%v), want explicit null", val, present)
	}
	if obs.turnCalls != 1 || obs.caseCalls != 0 {
		t.Fatalf("observer calls = turn:%d case:%d, want 1/0", obs.turnCalls, obs.caseCalls)
	}
}

// spec: runtime-composition / Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
func TestProbeGraphQLRequiresKnownLocationAndPathSearchShape(t *testing.T) {
	worldPrefix := "c360.local.run"
	locationPrefix := worldPrefix + ".world.location"
	locationID := locationPrefix + ".fete-green-place"
	neighborID := locationPrefix + ".maze-entry"
	for _, test := range []struct {
		name, pathBody string
	}{
		{
			name:     "connected neighbor",
			pathBody: `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","predicate":"location.relation.connects-to","to":"` + neighborID + `"}]],"truncated":false}}}`,
		},
		{
			name:     "isolated start entity",
			pathBody: `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[]],"truncated":false}}}`,
		},
		{
			name:     "spaced empty start path",
			pathBody: `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[ ]],"truncated":false}}}`,
		},
		{
			name:     "empty errors and zero damagedEntities",
			pathBody: `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[]],"truncated":false}},"errors":[],"extensions":{"damagedEntities":0}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			withGraphQLTransport(t, func(r *http.Request) string {
				var request struct {
					Query string `json:"query"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if strings.Contains(request.Query, "entitiesByPrefix") {
					return `{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null}}}`
				}
				return test.pathBody
			})
			if err := probeGraphQL(context.Background(), "http://graph.invalid/graphql", worldPrefix, locationPrefix, locationID); err != nil {
				t.Fatalf("probeGraphQL() = %v", err)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// spec: runtime-composition / Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
func TestProbeGraphQLRefusesAbsentNullTruncatedDamagedAndErrors(t *testing.T) {
	worldPrefix := "c360.local.run"
	locationPrefix := worldPrefix + ".world.location"
	locationID := locationPrefix + ".fete-green-place"
	validPath := `{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[]],"truncated":false}`
	for _, test := range []struct{ name, pathBody string }{
		{"absent", `{"data":{}}`},
		{"null", `{"data":{"pathSearch":null}}`},
		{"graphql error", `{"errors":[{"message":"broken"}],"data":{"pathSearch":` + validPath + `}}`},
		{"truncated", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[]],"truncated":true}}}`},
		{"missing truncated", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[]]}}}`},
		{"null truncated", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[]],"truncated":null}}}`},
		{"null errors", `{"data":{"pathSearch":` + validPath + `},"errors":null}`},
		{"null extensions", `{"data":{"pathSearch":` + validPath + `},"extensions":null}`},
		{"null damaged entities", `{"data":{"pathSearch":` + validPath + `},"extensions":{"damagedEntities":null}}`},
		{"damaged entities", `{"data":{"pathSearch":` + validPath + `},"extensions":{"damagedEntities":1}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			withGraphQLTransport(t, func(r *http.Request) string {
				var request struct {
					Query string `json:"query"`
				}
				_ = json.NewDecoder(r.Body).Decode(&request)
				if strings.Contains(request.Query, "entitiesByPrefix") {
					return `{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null}}}`
				}
				return test.pathBody
			})
			if err := probeGraphQL(context.Background(), "http://graph.invalid/graphql", worldPrefix, locationPrefix, locationID); err == nil {
				t.Fatal("probeGraphQL() error = nil")
			}
		})
	}
}

// spec: runtime-composition / Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
func TestProbeGraphQLRequiresExplicitEntityPageNextCursor(t *testing.T) {
	worldPrefix := "c360.local.run"
	locationPrefix := worldPrefix + ".world.location"
	locationID := locationPrefix + ".fete-green-place"
	otherID := locationPrefix + ".maze-entry"
	validPath := `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[]],"truncated":false}}}`

	for _, test := range []struct {
		name    string
		pages   []string
		wantErr bool
	}{
		{
			name:    "explicit null terminal page accepted",
			pages:   []string{`{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null}}}`},
			wantErr: false,
		},
		{
			name: "non-empty continuation cursor then explicit null accepted",
			pages: []string{
				`{"data":{"entitiesByPrefix":{"entities":[{"id":"` + otherID + `"}],"next_cursor":"opaque-2"}}}`,
				`{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null}}}`,
			},
			wantErr: false,
		},
		{
			name:    "omitted next_cursor on isolated valid location rejected",
			pages:   []string{`{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}]}}}`},
			wantErr: true,
		},
		{
			name:    "empty string next_cursor on isolated valid location rejected",
			pages:   []string{`{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":""}}}`},
			wantErr: true,
		},
		{
			name:    "non-string next_cursor rejected",
			pages:   []string{`{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":7}}}`},
			wantErr: true,
		},
		{
			name: "omitted next_cursor on later page rejected",
			pages: []string{
				`{"data":{"entitiesByPrefix":{"entities":[{"id":"` + otherID + `"}],"next_cursor":"opaque-2"}}}`,
				`{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}]}}}`,
			},
			wantErr: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			pageIdx := 0
			withGraphQLTransport(t, func(r *http.Request) string {
				var request struct {
					Query string `json:"query"`
				}
				_ = json.NewDecoder(r.Body).Decode(&request)
				if strings.Contains(request.Query, "entitiesByPrefix") {
					if pageIdx >= len(test.pages) {
						t.Fatalf("unexpected extra entitiesByPrefix request %d", pageIdx)
					}
					body := test.pages[pageIdx]
					pageIdx++
					return body
				}
				return validPath
			})
			err := probeGraphQL(context.Background(), "http://graph.invalid/graphql", worldPrefix, locationPrefix, locationID)
			if test.wantErr && err == nil {
				t.Fatalf("probeGraphQL() accepted %s", test.name)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("probeGraphQL() rejected %s: %v", test.name, err)
			}
		})
	}
}

// spec: runtime-composition / Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
func TestProbeGraphQLRefusesMalformedPathSearchMembers(t *testing.T) {
	worldPrefix := "c360.local.run"
	locationPrefix := worldPrefix + ".world.location"
	locationID := locationPrefix + ".fete-green-place"
	neighborID := locationPrefix + ".maze-entry"
	foreignID := "c360.local.run2.world.location.maze-entry"

	// Build a 501-node payload (> maxPathSearchNodes = 500).
	overCapEntities := make([]string, 0, maxPathSearchNodes+1)
	overCapPaths := make([]string, 0, maxPathSearchNodes+1)
	overCapEntities = append(overCapEntities, `{"id":"`+locationID+`","depth":0}`)
	overCapPaths = append(overCapPaths, `[]`)
	for i := 1; i <= maxPathSearchNodes; i++ {
		id := fmt.Sprintf("%s.place-%03d", locationPrefix, i)
		overCapEntities = append(overCapEntities, `{"id":"`+id+`","depth":1}`)
		overCapPaths = append(overCapPaths, `[{"from":"`+locationID+`","to":"`+id+`","predicate":"location.relation.connects-to"}]`)
	}
	overCapBody := `{"data":{"pathSearch":{"entities":[` + strings.Join(overCapEntities, ",") + `],"paths":[` + strings.Join(overCapPaths, ",") + `],"truncated":false}}}`

	for _, test := range []struct{ name, body string }{
		{"empty entities", `{"data":{"pathSearch":{"entities":[],"paths":[],"truncated":false}}}`},
		{"wrong start entity", `{"data":{"pathSearch":{"entities":[{"id":"` + neighborID + `","depth":0}],"paths":[[]],"truncated":false}}}`},
		{"omitted start depth", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `"}],"paths":[[]],"truncated":false}}}`},
		{"null start depth", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":null}],"paths":[[]],"truncated":false}}}`},
		{"null start path", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[null],"truncated":false}}}`},
		{"omitted neighbor depth", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `"}],"paths":[[],[{"from":"` + locationID + `","to":"` + neighborID + `","predicate":"location.relation.connects-to"}]],"truncated":false}}}`},
		{"null neighbor depth", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":null}],"paths":[[],[{"from":"` + locationID + `","to":"` + neighborID + `","predicate":"location.relation.connects-to"}]],"truncated":false}}}`},
		{"empty edge object", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{}]],"truncated":false}}}`},
		{"missing predicate", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + neighborID + `"}]],"truncated":false}}}`},
		{"non-canonical predicate", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + neighborID + `","predicate":"not_canonical"}]],"truncated":false}}}`},
		{"foreign neighbor scope", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + foreignID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + foreignID + `","predicate":"location.relation.connects-to"}]],"truncated":false}}}`},
		{"repeated start entity at depth 1", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + locationID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + locationID + `","predicate":"location.relation.connects-to"}]],"truncated":false}}}`},
		{"duplicate neighbor", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + neighborID + `","predicate":"location.relation.connects-to"}],[{"from":"` + locationID + `","to":"` + neighborID + `","predicate":"world.relation.knows"}]],"truncated":false}}}`},
		{"retired beta159 edge", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{"from_entity_id":"` + locationID + `","to_entity_id":"` + neighborID + `","edge_type":"location.relation.connects-to"}]],"truncated":false}}}`},
		{"extra edge key", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + neighborID + `","predicate":"location.relation.connects-to","extra":"x"}]],"truncated":false}}}`},
		{"uppercase depth key", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","DEPTH":0}],"paths":[[]],"truncated":false}}}`},
		{"uppercase truncated key", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0}],"paths":[[]],"TRUNCATED":false}}}`},
		{"surface-invalid entity id on connected edge", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + locationPrefix + `.Side_Door","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + locationPrefix + `.Side_Door","predicate":"location.relation.connects-to"}]],"truncated":false}}}`},
		{"surface-invalid entity id on unrelated edge", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + locationPrefix + `.Side_Door","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + locationPrefix + `.Side_Door","predicate":"world.relation.knows"}]],"truncated":false}}}`},
		{"trailing-hyphen predicate", `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + neighborID + `","predicate":"world.relation.knows-"}]],"truncated":false}}}`},
		{"over 500 node cap", overCapBody},
	} {
		t.Run(test.name, func(t *testing.T) {
			withGraphQLTransport(t, func(r *http.Request) string {
				var request struct {
					Query string `json:"query"`
				}
				_ = json.NewDecoder(r.Body).Decode(&request)
				if strings.Contains(request.Query, "entitiesByPrefix") {
					return `{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null}}}`
				}
				return test.body
			})
			if err := probeGraphQL(context.Background(), "http://graph.invalid/graphql", worldPrefix, locationPrefix, locationID); err == nil {
				t.Fatalf("probeGraphQL() accepted %s", test.name)
			}
		})
	}
}

// spec: runtime-composition / Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
func TestProbeGraphQLOmitsUnexpectedUpstreamKeyFromError(t *testing.T) {
	worldPrefix := "c360.local.run"
	locationPrefix := worldPrefix + ".world.location"
	locationID := locationPrefix + ".fete-green-place"
	neighborID := locationPrefix + ".maze-entry"
	const canary = "review-canary"

	for _, test := range []struct {
		name, pageBody, pathBody string
	}{
		{
			name:     "root key",
			pageBody: `{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null}},"` + canary + `":1}`,
		},
		{
			name:     "page key",
			pageBody: `{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null,"` + canary + `":1}}}`,
		},
		{
			name:     "node key",
			pageBody: `{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null}}}`,
			pathBody: `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0,"` + canary + `":1}],"paths":[[]],"truncated":false}}}`,
		},
		{
			name:     "edge key",
			pageBody: `{"data":{"entitiesByPrefix":{"entities":[{"id":"` + locationID + `"}],"next_cursor":null}}}`,
			pathBody: `{"data":{"pathSearch":{"entities":[{"id":"` + locationID + `","depth":0},{"id":"` + neighborID + `","depth":1}],"paths":[[],[{"from":"` + locationID + `","to":"` + neighborID + `","predicate":"location.relation.connects-to","` + canary + `":1}]],"truncated":false}}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			withGraphQLTransport(t, func(r *http.Request) string {
				var request struct {
					Query string `json:"query"`
				}
				_ = json.NewDecoder(r.Body).Decode(&request)
				if strings.Contains(request.Query, "entitiesByPrefix") {
					return test.pageBody
				}
				return test.pathBody
			})
			err := probeGraphQL(context.Background(), "http://graph.invalid/graphql", worldPrefix, locationPrefix, locationID)
			if err == nil {
				t.Fatalf("probeGraphQL() accepted unexpected key in %s", test.name)
			}
			if strings.Contains(err.Error(), canary) {
				t.Fatalf("probeGraphQL() leaked unexpected key canary in error: %v", err)
			}
		})
	}
}

// spec: runtime-composition / Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
func TestMountSingleGatewayHandlerServesRealPostAndRefusesIntrospection(t *testing.T) {
	client, err := natsclient.NewClient("nats://127.0.0.1:4222")
	if err != nil {
		t.Fatalf("new nats client: %v", err)
	}
	queryRaw, err := json.Marshal(graphquery.DefaultConfig())
	if err != nil {
		t.Fatalf("marshal query config: %v", err)
	}
	gatewayRaw, err := json.Marshal(graphgateway.DefaultConfig())
	if err != nil {
		t.Fatalf("marshal gateway config: %v", err)
	}
	reg := component.NewRegistry()
	if err := graphquery.Register(reg); err != nil {
		t.Fatalf("register graph-query: %v", err)
	}
	if err := graphgateway.Register(reg); err != nil {
		t.Fatalf("register graph-gateway: %v", err)
	}
	configManager, err := ssconfig.NewConfigManager(&ssconfig.Config{
		Version:  "1.1.0",
		Platform: ssconfig.PlatformConfig{Org: "c360", ID: "surface-unit", Type: "application", Environment: "test"},
		Components: ssconfig.ComponentConfigs{
			"graph-query":   componentConfig("graph-query", types.ComponentTypeProcessor, queryRaw),
			"graph-gateway": componentConfig("graph-gateway", types.ComponentTypeGateway, gatewayRaw),
		},
	}, client, nil)
	if err != nil {
		t.Fatalf("new config manager: %v", err)
	}
	constructed, err := service.NewComponentManager(nil, &service.Dependencies{
		NATSClient:        client,
		Manager:           configManager,
		ComponentRegistry: reg,
	})
	if err != nil {
		t.Fatalf("new component manager: %v", err)
	}
	manager := constructed.(*service.ComponentManager)
	services := service.NewServiceManager(service.NewServiceRegistry())
	if err := services.RegisterInstance("component-manager", manager); err != nil {
		t.Fatalf("register component-manager: %v", err)
	}

	mux, err := mountSingleGatewayHandler(services)
	if err != nil {
		t.Fatalf("mountSingleGatewayHandler() = %v", err)
	}
	gateways := service.ComponentsImplementing[*graphgateway.Component](services)
	if len(gateways) != 1 {
		t.Fatalf("admitted graph-gateway count = %d, want 1", len(gateways))
	}
	if err := gateways[0].Start(context.Background()); err != nil {
		t.Fatalf("start graph-gateway: %v", err)
	}
	defer func() { _ = gateways[0].Stop(context.Background()) }()

	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/graphql", "application/json", strings.NewReader(`{"query":"{ __typename }"}`))
	if err != nil {
		t.Fatalf("POST /graphql __typename: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"__typename":"Query"`) {
		t.Fatalf("__typename response = %d %s", resp.StatusCode, body)
	}

	introspectResp, err := http.Post(srv.URL+"/graphql", "application/json", strings.NewReader(`{"query":"{ __schema { types { name } } }"}`))
	if err != nil {
		t.Fatalf("POST /graphql __schema: %v", err)
	}
	_ = introspectResp.Body.Close()
	if introspectResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("__schema status = %d, want 400", introspectResp.StatusCode)
	}
}

type stubConn struct{ net.Conn }

func (stubConn) Close() error { return nil }

func TestAwaitEngineReadyDialsExplicitPlayerAddress(t *testing.T) {
	original := playerDialContext
	var addresses []string
	playerDialContext = func(_ context.Context, network, address string) (net.Conn, error) {
		addresses = append(addresses, network+":"+address)
		if len(addresses) == 1 {
			return nil, errors.New("not ready")
		}
		return stubConn{}, nil
	}
	defer func() { playerDialContext = original }()
	if err := awaitEngineReady(context.Background(), "127.0.0.1:43101"); err != nil {
		t.Fatalf("awaitEngineReady() = %v", err)
	}
	if got := addresses[len(addresses)-1]; got != "tcp:127.0.0.1:43101" {
		t.Fatalf("dial = %q", got)
	}
}

func TestPostGraphQLFailureBoundaries(t *testing.T) {
	t.Run("non-200", func(t *testing.T) {
		original := graphqlHTTPClient
		graphqlHTTPClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("bad")), Header: make(http.Header)}, nil
		})}
		defer func() { graphqlHTTPClient = original }()
		if err := postGraphQL(context.Background(), "http://graph.invalid", "query{x}", nil, &map[string]any{}); err == nil {
			t.Fatal("error = nil")
		}
	})
	t.Run("body limit", func(t *testing.T) {
		withGraphQLTransport(t, func(*http.Request) string { return strings.Repeat("x", maxProbeBody+1) })
		if err := postGraphQL(context.Background(), "http://graph.invalid", "query{x}", nil, &map[string]any{}); err == nil {
			t.Fatal("error = nil")
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		original := graphqlHTTPClient
		graphqlHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })}
		defer func() { graphqlHTTPClient = original }()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := postGraphQL(ctx, "http://graph.invalid", "query{x}", nil, &map[string]any{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v", err)
		}
	})
}

func withGraphQLTransport(t *testing.T, body func(*http.Request) string) {
	t.Helper()
	original := graphqlHTTPClient
	graphqlHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body(r))), Header: make(http.Header)}, nil
	})}
	t.Cleanup(func() { graphqlHTTPClient = original })
}

type recordingStopper struct {
	name  string
	order *[]string
}

func (s recordingStopper) Stop(context.Context) error {
	*s.order = append(*s.order, s.name)
	return nil
}

// spec: runtime-composition / Read surface composes SemEngine graph-query and strict graph-gateway without semstreams
func TestStopReadSurfaceDelegatesInReverseOrder(t *testing.T) {
	var order []string
	stopReadSurface(&readSurfaceHandle{
		server:        &fallbackServer{},
		manager:       recordingStopper{"manager", &order},
		configManager: recordingStopper{"config", &order},
	})
	if strings.Join(order, ",") != "manager,config" {
		t.Fatalf("order = %v", order)
	}
}

type fallbackServer struct{ closed bool }

func (*fallbackServer) Shutdown(context.Context) error { return context.DeadlineExceeded }
func (s *fallbackServer) Close() error                 { s.closed = true; return nil }

func TestShutdownDiagnosticFallsBackToClose(t *testing.T) {
	server := &fallbackServer{}
	shutdownDiagnostic(server, time.Millisecond)
	if !server.closed {
		t.Fatal("Close was not called")
	}
}

func TestStopEngineSupervisorTimesOutWithoutAStopCallback(t *testing.T) {
	done := make(chan struct{})
	cancelled := false
	err := stopEngineSupervisor(func(error) { cancelled = true }, done, time.Millisecond)
	if !cancelled {
		t.Fatal("runtime was not cancelled")
	}
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("error = %v", err)
	}
}

type fakeObserver struct {
	turnCalls, caseCalls int
	lastTurnEntityID     string
	turnErr, caseErr     error
	blockTurn            bool
}

func (o *fakeObserver) observeTurn(ctx context.Context, entityID string) (turnObservation, error) {
	o.turnCalls++
	o.lastTurnEntityID = entityID
	if o.blockTurn {
		<-ctx.Done()
		return turnObservation{}, ctx.Err()
	}
	return turnObservation{
		Phase:           vocabulary.PhaseComplete,
		PhaseRecordedAt: time.Date(2026, time.August, 3, 12, 34, 56, 789, time.UTC),
		HintProof: hintProof{
			Proved: true, CaseDecisionKind: string(payload.CaseDecisionRequestHint),
			TriggerKind:   string(vocabulary.CompanionTriggerPlayerHint),
			TriggerSource: string(vocabulary.CompanionTriggerSourceCaseDecision),
		},
	}, o.turnErr
}

func (o *fakeObserver) casePhase(context.Context, string) (vocabulary.CasePhase, error) {
	o.caseCalls++
	return vocabulary.CasePhaseDiscovery, o.caseErr
}

// spec: world-loading / Deterministic canonical entity ID derivation
func TestDiagnosticTurnIsSafeAuthoritativeJSON(t *testing.T) {
	obs := &fakeObserver{}
	h := diagnosticHandler(obs, "c360.local.run", "case-id")
	req := httptest.NewRequest(http.MethodGet, "/turns/turn-42", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if obs.lastTurnEntityID != "c360.local.run.engine.turn.turn-42" {
		t.Fatalf("observed turn entity = %q, want ADR-102 c360.local.run.engine.turn.turn-42", obs.lastTurnEntityID)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["phase"] != string(vocabulary.PhaseComplete) || got["case_phase"] != string(vocabulary.CasePhaseDiscovery) ||
		got["phase_recorded_at"] != "2026-08-03T12:34:56.000000789Z" {
		t.Fatalf("response = %v", got)
	}
	if len(got) != 6 || got["failure"] != nil {
		t.Fatalf("diagnostic response is not closed: %v", got)
	}
	proof, ok := got["kit_hint_proof"].(map[string]any)
	if !ok || len(proof) != 4 || proof["proved"] != true ||
		proof["case_decision_kind"] != string(payload.CaseDecisionRequestHint) ||
		proof["trigger_kind"] != string(vocabulary.CompanionTriggerPlayerHint) ||
		proof["trigger_source"] != string(vocabulary.CompanionTriggerSourceCaseDecision) {
		t.Fatalf("kit_hint_proof = %#v, want exact canonical proof tuple", got["kit_hint_proof"])
	}
	for _, obsolete := range []string{"turn_version", "turn_updated_at"} {
		if _, exists := got[obsolete]; exists {
			t.Fatalf("response retained obsolete entity progress field %q: %v", obsolete, got)
		}
	}
	if _, exists := got["pending"]; exists {
		t.Fatalf("response mislabeled global queue state as per-turn pending: %v", got)
	}
	if _, exists := got["queue_position"]; exists {
		t.Fatalf("response retained the heavyweight queue cursor: %v", got)
	}
	if obs.turnCalls != 1 || obs.caseCalls != 1 {
		t.Fatalf("observer reads = turn:%d case:%d, want exactly one each", obs.turnCalls, obs.caseCalls)
	}
	if timing := rec.Header().Get("Server-Timing"); !regexp.MustCompile(`^observation;dur=\d+\.\d{3}$`).MatchString(timing) {
		t.Fatalf("sanitized observation timing = %q", timing)
	}
	for _, forbidden := range []string{"credential", "bearer", "api_key", "provider_body"} {
		if strings.Contains(strings.ToLower(rec.Body.String()), forbidden) {
			t.Fatalf("response leaked %s", forbidden)
		}
	}
}

func TestDiagnosticReadyExercisesObserverDependencyWithoutATurn(t *testing.T) {
	obs := &fakeObserver{}
	h := diagnosticHandler(obs, "prefix", "case-id")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"ready":true}` {
		t.Fatalf("ready response = %d %s", rec.Code, rec.Body.String())
	}
	if obs.caseCalls != 1 || obs.turnCalls != 0 {
		t.Fatalf("ready reads = turn:%d case:%d, want imported case only", obs.turnCalls, obs.caseCalls)
	}
}

func TestDiagnosticClassifiesClosedFailuresExactly(t *testing.T) {
	for _, test := range []struct {
		name, path, body, retryAfter, cacheControl string
		obs                                        *fakeObserver
		status                                     int
	}{
		{name: "invalid id", path: "/turns/not.valid", status: http.StatusBadRequest,
			body: `{"error":"invalid_turn_id"}`, obs: &fakeObserver{}},
		{name: "accepted turn invariant", path: "/turns/turn-42", status: http.StatusNotFound,
			body: `{"error":"accepted_turn_invariant"}`, obs: &fakeObserver{turnErr: errAcceptedTurnInvariant}},
		{name: "failure state invariant", path: "/turns/turn-42", status: http.StatusInternalServerError,
			body: `{"error":"failure_state_invariant"}`, obs: &fakeObserver{turnErr: errFailureStateInvariant}},
		{name: "turn not materialized", path: "/turns/turn-42", status: http.StatusNotFound,
			body: `{"error":"turn_not_materialized"}`, retryAfter: "1", cacheControl: "no-store",
			obs: &fakeObserver{turnErr: errTurnNotMaterialized}},
		{name: "observer unavailable", path: "/turns/turn-42", status: http.StatusServiceUnavailable,
			body: `{"error":"observer_unavailable"}`, retryAfter: "1", obs: &fakeObserver{turnErr: errors.New("down")}},
		{name: "ready unavailable", path: "/ready", status: http.StatusServiceUnavailable,
			body: `{"error":"observer_unavailable"}`, retryAfter: "1", obs: &fakeObserver{caseErr: errors.New("down")}},
		{name: "ready case invariant", path: "/ready", status: http.StatusInternalServerError,
			body: `{"error":"case_phase_invariant"}`, obs: &fakeObserver{caseErr: errCasePhaseInvariant}},
		{name: "turn case invariant", path: "/turns/turn-42", status: http.StatusInternalServerError,
			body: `{"error":"case_phase_invariant"}`, obs: &fakeObserver{caseErr: errCasePhaseInvariant}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			diagnosticHandler(test.obs, "prefix", "case-id").ServeHTTP(rec,
				httptest.NewRequest(http.MethodGet, test.path, nil))
			if rec.Code != test.status || strings.TrimSpace(rec.Body.String()) != test.body ||
				rec.Header().Get("Retry-After") != test.retryAfter ||
				rec.Header().Get("Cache-Control") != test.cacheControl {
				t.Fatalf("response = %d retry=%q cache=%q body=%q", rec.Code,
					rec.Header().Get("Retry-After"), rec.Header().Get("Cache-Control"), rec.Body.String())
			}
		})
	}
}

func TestDiagnosticObservationBudgetCancelsBeforeClientDeadline(t *testing.T) {
	obs := &fakeObserver{blockTurn: true}
	h := diagnosticHandlerWithTimeout(obs, "prefix", "case-id", 20*time.Millisecond)
	clientCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	started := time.Now()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/turns/turn-42", nil).WithContext(clientCtx))
	if elapsed := time.Since(started); elapsed >= 250*time.Millisecond {
		t.Fatalf("server observation took %s, want cancellation well before client deadline", elapsed)
	}
	if rec.Code != http.StatusGatewayTimeout || strings.TrimSpace(rec.Body.String()) != `{"error":"observation_timeout"}` {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
}

type recordingEntityReader struct {
	states map[string]*graph.EntityState
	errs   map[string]error
	reads  map[string]int
}

func (r *recordingEntityReader) GetEntity(ctx context.Context, id string) (*graph.EntityState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.reads[id]++
	if err := r.errs[id]; err != nil {
		return nil, err
	}
	return r.states[id], nil
}

func TestProductionObserverReturnsPhaseTripleProgressWithZeroEntityUpdatedAt(t *testing.T) {
	turnID, caseID := "prefix.engine.turn.turn-42", "prefix.case.main"
	at := time.Date(2026, time.August, 3, 13, 0, 0, 0, time.FixedZone("test-offset", -5*60*60))
	reader := &recordingEntityReader{
		reads: map[string]int{}, errs: map[string]error{}, states: map[string]*graph.EntityState{
			turnID: {ID: turnID, Triples: []message.Triple{
				{Predicate: vocabulary.TurnPhaseCurrent.String(), Object: string(vocabulary.PhaseFailed), Timestamp: at},
				{Predicate: vocabulary.TurnFailureReason.String(), Object: string(vocabulary.FailureEffectInvalid)},
			}},
			caseID: {ID: caseID, Triples: []message.Triple{{
				Predicate: vocabulary.CaseLifecyclePhase.String(), Object: string(vocabulary.CasePhaseDiscovery),
			}}},
		},
	}
	obs := &productionObserver{graph: reader}
	rec := httptest.NewRecorder()
	diagnosticHandler(obs, "prefix", caseID).ServeHTTP(rec,
		httptest.NewRequest(http.MethodGet, "/turns/turn-42", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["phase"] != string(vocabulary.PhaseFailed) || body["phase_recorded_at"] != at.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("response = %v", body)
	}
	if reader.reads[turnID] != 1 || reader.reads[caseID] != 1 {
		t.Fatalf("entity reads = turn:%d case:%d", reader.reads[turnID], reader.reads[caseID])
	}
}

func TestProductionObserverClassifiesReturnedEntityAnomaliesAsAcceptedTurnInvariant(t *testing.T) {
	for _, test := range []struct {
		name   string
		states map[string]*graph.EntityState
		errs   map[string]error
	}{
		{name: "nil entity", states: map[string]*graph.EntityState{
			"prefix.engine.turn.turn-42": nil,
		}, errs: map[string]error{}},
		{name: "phase missing", states: map[string]*graph.EntityState{
			"prefix.engine.turn.turn-42": {ID: "prefix.engine.turn.turn-42"},
		}, errs: map[string]error{}},
		{name: "phase invalid", states: map[string]*graph.EntityState{
			"prefix.engine.turn.turn-42": {
				ID: "prefix.engine.turn.turn-42", Triples: []message.Triple{{Predicate: vocabulary.TurnPhaseCurrent.String(), Object: "not-a-phase", Timestamp: time.Now()}},
			},
		}, errs: map[string]error{}},
		{name: "phase duplicated", states: map[string]*graph.EntityState{
			"prefix.engine.turn.turn-42": {
				ID: "prefix.engine.turn.turn-42", Triples: []message.Triple{
					{Predicate: vocabulary.TurnPhaseCurrent.String(), Object: string(vocabulary.PhaseAdjudicating), Timestamp: time.Now()},
					{Predicate: vocabulary.TurnPhaseCurrent.String(), Object: string(vocabulary.PhaseResolving), Timestamp: time.Now()},
				},
			},
		}, errs: map[string]error{}},
		{name: "phase is not a string", states: map[string]*graph.EntityState{
			"prefix.engine.turn.turn-42": {
				ID: "prefix.engine.turn.turn-42", Triples: []message.Triple{{Predicate: vocabulary.TurnPhaseCurrent.String(), Object: 42, Timestamp: time.Now()}},
			},
		}, errs: map[string]error{}},
		{name: "phase timestamp is zero", states: map[string]*graph.EntityState{
			"prefix.engine.turn.turn-42": {
				ID: "prefix.engine.turn.turn-42", Triples: []message.Triple{{Predicate: vocabulary.TurnPhaseCurrent.String(), Object: string(vocabulary.PhaseAdjudicating)}},
			},
		}, errs: map[string]error{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader := &recordingEntityReader{
				states: test.states, errs: test.errs, reads: map[string]int{},
			}
			rec := httptest.NewRecorder()
			diagnosticHandler(&productionObserver{graph: reader}, "prefix", "prefix.case.main").ServeHTTP(rec,
				httptest.NewRequest(http.MethodGet, "/turns/turn-42", nil))
			if rec.Code != http.StatusNotFound ||
				strings.TrimSpace(rec.Body.String()) != `{"error":"accepted_turn_invariant"}` {
				t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
			}
			if reader.reads["prefix.engine.turn.turn-42"] != 1 || reader.reads["prefix.case.main"] != 0 {
				t.Fatalf("entity reads = turn:%d case:%d, want 1/0",
					reader.reads["prefix.engine.turn.turn-42"], reader.reads["prefix.case.main"])
			}
		})
	}
}

func TestProductionObserverClassifiesOnlyTypedMissingEntityAsTransitional(t *testing.T) {
	turnID, caseID := "prefix.engine.turn.turn-42", "prefix.case.main"
	reader := &recordingEntityReader{
		states: map[string]*graph.EntityState{},
		errs:   map[string]error{turnID: fmt.Errorf("read graph: %w", graphio.ErrEntityNotFound)},
		reads:  map[string]int{},
	}
	rec := httptest.NewRecorder()
	diagnosticHandler(&productionObserver{graph: reader}, "prefix", caseID).ServeHTTP(rec,
		httptest.NewRequest(http.MethodGet, "/turns/turn-42", nil))
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `{"error":"turn_not_materialized"}` {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") != "1" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("retry=%q cache=%q", rec.Header().Get("Retry-After"), rec.Header().Get("Cache-Control"))
	}
	if reader.reads[turnID] != 1 || reader.reads[caseID] != 0 {
		t.Fatalf("entity reads = turn:%d case:%d, want 1/0", reader.reads[turnID], reader.reads[caseID])
	}
}

func TestProductionObserverAllowsIdenticalCasePhaseDuplicates(t *testing.T) {
	caseID := "prefix.case.main"
	reader := &recordingEntityReader{
		states: map[string]*graph.EntityState{caseID: {
			ID: caseID, Triples: []message.Triple{
				{Predicate: vocabulary.CaseLifecyclePhase.String(), Object: string(vocabulary.CasePhaseDiscovery)},
				{Predicate: vocabulary.CaseLifecyclePhase.String(), Object: string(vocabulary.CasePhaseDiscovery)},
			},
		}}, errs: map[string]error{}, reads: map[string]int{},
	}
	rec := httptest.NewRecorder()
	diagnosticHandler(&productionObserver{graph: reader}, "prefix", caseID).ServeHTTP(rec,
		httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"ready":true}` {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") != "" || rec.Header().Get("Cache-Control") != "" {
		t.Fatalf("retry=%q cache=%q", rec.Header().Get("Retry-After"), rec.Header().Get("Cache-Control"))
	}
	if reader.reads[caseID] != 1 {
		t.Fatalf("case reads = %d, want one", reader.reads[caseID])
	}
}

func TestProductionObserverClassifiesCasePhaseAnomaliesAsTerminal(t *testing.T) {
	caseID := "prefix.case.main"
	for _, test := range []struct {
		name  string
		state *graph.EntityState
		err   error
	}{
		{name: "phase conflicts", state: &graph.EntityState{ID: caseID, Triples: []message.Triple{
			{Predicate: vocabulary.CaseLifecyclePhase.String(), Object: string(vocabulary.CasePhaseDiscovery)},
			{Predicate: vocabulary.CaseLifecyclePhase.String(), Object: string(vocabulary.CasePhaseDenouement)},
		}}},
		{name: "phase types are mixed", state: &graph.EntityState{ID: caseID, Triples: []message.Triple{
			{Predicate: vocabulary.CaseLifecyclePhase.String(), Object: string(vocabulary.CasePhaseDiscovery)},
			{Predicate: vocabulary.CaseLifecyclePhase.String(), Object: 42},
		}}},
		{name: "phase is missing", state: &graph.EntityState{ID: caseID}},
		{name: "phase is unknown", state: &graph.EntityState{ID: caseID, Triples: []message.Triple{
			{Predicate: vocabulary.CaseLifecyclePhase.String(), Object: "not-a-case-phase"},
		}}},
		{name: "phase is empty", state: &graph.EntityState{ID: caseID, Triples: []message.Triple{
			{Predicate: vocabulary.CaseLifecyclePhase.String(), Object: ""},
		}}},
		{name: "case is nil", state: nil},
		{name: "case entity is missing", err: graphio.ErrEntityNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader := &recordingEntityReader{
				states: map[string]*graph.EntityState{caseID: test.state},
				errs:   map[string]error{caseID: test.err}, reads: map[string]int{},
			}
			rec := httptest.NewRecorder()
			diagnosticHandler(&productionObserver{graph: reader}, "prefix", caseID).ServeHTTP(rec,
				httptest.NewRequest(http.MethodGet, "/ready", nil))
			if rec.Code != http.StatusInternalServerError ||
				strings.TrimSpace(rec.Body.String()) != `{"error":"case_phase_invariant"}` ||
				rec.Header().Get("Retry-After") != "" || rec.Header().Get("Cache-Control") != "" {
				t.Fatalf("response = %d retry=%q cache=%q body=%q", rec.Code,
					rec.Header().Get("Retry-After"), rec.Header().Get("Cache-Control"), rec.Body.String())
			}
			if reader.reads[caseID] != 1 {
				t.Fatalf("case reads = %d, want one", reader.reads[caseID])
			}
		})
	}
}

func TestDiagnosticTurnMapsCasePhaseInvariantAfterOneTurnAndCaseRead(t *testing.T) {
	obs := &fakeObserver{caseErr: errCasePhaseInvariant}
	rec := httptest.NewRecorder()
	diagnosticHandler(obs, "prefix", "case-id").ServeHTTP(rec,
		httptest.NewRequest(http.MethodGet, "/turns/turn-42", nil))
	if rec.Code != http.StatusInternalServerError ||
		strings.TrimSpace(rec.Body.String()) != `{"error":"case_phase_invariant"}` ||
		rec.Header().Get("Retry-After") != "" || rec.Header().Get("Cache-Control") != "" {
		t.Fatalf("response = %d retry=%q cache=%q body=%q", rec.Code,
			rec.Header().Get("Retry-After"), rec.Header().Get("Cache-Control"), rec.Body.String())
	}
	if obs.turnCalls != 1 || obs.caseCalls != 1 {
		t.Fatalf("observer reads = turn:%d case:%d, want 1/1", obs.turnCalls, obs.caseCalls)
	}
}

// spec: world-loading / Deterministic canonical entity ID derivation
// spec: runtime-composition / Read surface derives readiness, required keys, and optional case diagnostics from the loaded world package
func TestReadyManifest_AcceptedByWebSurfaceContractRunner(t *testing.T) {
	opts := options{
		playerAddr:     "127.0.0.1:43101",
		graphAddr:      "127.0.0.1:43102",
		diagnosticAddr: "127.0.0.1:43103",
	}
	contractPath, err := filepath.Abs(filepath.Join("..", "..", "web", "tests", "bellweather-surface-contract.mjs"))
	if err != nil {
		t.Fatalf("resolve contract path: %v", err)
	}
	script := `
import { pathToFileURL } from 'node:url';
const { parseStackManifest, buildWebServerEnvironment } = await import(pathToFileURL(process.argv[1]).href);
const manifest = parseStackManifest(process.argv[2]);
const env = buildWebServerEnvironment(manifest);
process.stdout.write(JSON.stringify({ manifest, env }));
`
	for _, tc := range []struct {
		name              string
		worldPrefix       string
		worldTemplate     string
		playerID          string
		locationID        string
		campaignID        string
		wantOrg           string
		wantPlatform      string
		wantWorldNS       string
		wantWorldTemplate string
	}{
		{
			name:              "bellweather default",
			worldPrefix:       "c360.local.bellweather-run-1",
			worldTemplate:     "bellweather-maze",
			playerID:          "c360.local.bellweather-run-1.world.player.rowan",
			locationID:        "c360.local.bellweather-run-1.world.location.fete-green-place",
			campaignID:        "c360.local.bellweather-run-1.engine.campaign.main",
			wantOrg:           "c360",
			wantPlatform:      "local",
			wantWorldNS:       "bellweather-run-1",
			wantWorldTemplate: "bellweather-maze",
		},
		{
			name:              "starter with non-c360 organization",
			worldPrefix:       "acme.staging.gatehouse-run-1",
			worldTemplate:     "starter",
			playerID:          "acme.staging.gatehouse-run-1.world.player.one",
			locationID:        "acme.staging.gatehouse-run-1.world.location.gatehouse-place",
			campaignID:        "acme.staging.gatehouse-run-1.engine.campaign.main",
			wantOrg:           "acme",
			wantPlatform:      "staging",
			wantWorldNS:       "gatehouse-run-1",
			wantWorldTemplate: "starter",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := buildReadyManifest(
				opts,
				"/play",
				"http://127.0.0.1:43102/graphql",
				tc.worldPrefix,
				tc.worldTemplate,
				tc.playerID,
				tc.locationID,
				tc.campaignID,
			)
			line, err := json.Marshal(ready)
			if err != nil {
				t.Fatalf("marshal manifest: %v", err)
			}
			cmd := exec.CommandContext(t.Context(), "node", "--input-type=module", "-e", script, contractPath, string(line))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("web runner rejected Go-emitted manifest %s: %v\noutput: %s", line, err, out)
			}
			var parsed struct {
				Env map[string]string `json:"env"`
			}
			if err := json.Unmarshal(out, &parsed); err != nil {
				t.Fatalf("decode node output %s: %v", out, err)
			}
			if parsed.Env["SEMMACHINA_WORLD_ORG"] != tc.wantOrg ||
				parsed.Env["SEMMACHINA_WORLD_PLATFORM"] != tc.wantPlatform ||
				parsed.Env["SEMMACHINA_WORLD_NAMESPACE"] != tc.wantWorldNS ||
				parsed.Env["SEMMACHINA_WORLD_TEMPLATE"] != tc.wantWorldTemplate ||
				parsed.Env["SEMMACHINA_PLAYER_ID"] != tc.playerID {
				t.Fatalf("unexpected web server env from Go manifest: %+v", parsed.Env)
			}
		})
	}
}
