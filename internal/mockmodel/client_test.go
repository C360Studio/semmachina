package mockmodel_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/c360studio/semengine/model"

	"github.com/c360studio/semmachina/internal/mockmodel"
	"github.com/c360studio/semmachina/internal/modelwire"
)

// spec: runtime-composition / Owned bounded persona runner
func TestProductionModelWireClient_ReceivesTheScriptedToolCall(t *testing.T) {
	handler := serve(t, twoRoleFixture(t), "full-band")
	client := newClient(t, handler.endpoint(adjudicatorModel))

	resp, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
	if err != nil {
		t.Fatalf("the production client could not talk to the stub: %v", err)
	}

	choice := resp.Choices[0]
	if choice.FinishReason != "tool_calls" {
		t.Fatalf("finish_reason is %q, want %q", choice.FinishReason, "tool_calls")
	}
	if len(choice.Message.ToolCalls) != 1 {
		t.Fatalf("got %d tool calls, want 1", len(choice.Message.ToolCalls))
	}
	call := choice.Message.ToolCalls[0]
	if call.Function.Name != "submit_verdict" {
		t.Fatalf("tool name is %q, want submit_verdict", call.Function.Name)
	}
	args := modelwire.ParseToolArguments(call.Function.Arguments)
	scalars, ok := args["scalars"].(map[string]any)
	if !ok {
		t.Fatalf("scripted arguments did not survive the wire: %#v", args)
	}
	if scalars["plausibility"] != "plausible" {
		t.Fatalf("plausibility arrived as %#v, want %q", scalars["plausibility"], "plausible")
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestProductionModelWireClient_CarriesScriptedTokenUsage(t *testing.T) {
	handler := serve(t, twoRoleFixture(t), "full-band")
	client := newClient(t, handler.endpoint(adjudicatorModel))

	resp, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
	if err != nil {
		t.Fatalf("chat completion: %v", err)
	}
	if resp.Usage == nil || resp.Usage.PromptTokens != 1200 || resp.Usage.CompletionTokens != 180 {
		t.Fatalf("token usage is %+v, want the scripted 1200/180", resp.Usage)
	}

	totals := handler.Totals()
	if totals.PromptTokens != 1200 || totals.CompletionTokens != 180 || totals.Calls != 1 {
		t.Fatalf("stub totals are %+v, want one call at 1200/180", totals)
	}
	if totals.TotalTokens() != 1380 {
		t.Fatalf("total tokens is %d, want 1380", totals.TotalTokens())
	}
}

// spec: fiction-adjudication / Injected verdict contract and cache-stable tool schema
func TestProductionModelWireClient_DeliversBadOutputUnsanitised(t *testing.T) {
	t.Run("an out-of-vocabulary class arrives verbatim", func(t *testing.T) {
		handler := serve(t, twoRoleFixture(t), "out-of-vocabulary")
		client := newClient(t, handler.endpoint(adjudicatorModel))

		resp, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
		if err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		args := modelwire.ParseToolArguments(resp.Choices[0].Message.ToolCalls[0].Function.Arguments)
		scalars, ok := args["scalars"].(map[string]any)
		if !ok {
			t.Fatalf("arguments arrived as %#v", args)
		}
		if scalars["plausibility"] != "vibes" {
			t.Fatalf("plausibility arrived as %#v; the stub must not sanitise an invalid class", scalars["plausibility"])
		}
	})

	t.Run("arguments that are not JSON parse to an empty object", func(t *testing.T) {
		handler := serve(t, twoRoleFixture(t), "malformed-arguments")
		client := newClient(t, handler.endpoint(adjudicatorModel))

		resp, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
		if err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		if len(resp.Choices[0].Message.ToolCalls) != 1 {
			t.Fatalf("got %d tool calls, want 1", len(resp.Choices[0].Message.ToolCalls))
		}
		args := modelwire.ParseToolArguments(resp.Choices[0].Message.ToolCalls[0].Function.Arguments)
		if len(args) != 0 {
			t.Fatalf("arguments are %#v, want empty map for malformed JSON", args)
		}
	})

	t.Run("a prose answer arrives with no tool call at all", func(t *testing.T) {
		handler := serve(t, twoRoleFixture(t), "prose-instead-of-exit")
		client := newClient(t, handler.endpoint(adjudicatorModel))

		resp, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
		if err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		choice := resp.Choices[0]
		if choice.FinishReason != "stop" {
			t.Fatalf("finish_reason is %q, want stop", choice.FinishReason)
		}
		if len(choice.Message.ToolCalls) != 0 {
			t.Fatalf("a text step produced tool calls: %+v", choice.Message.ToolCalls)
		}
		content, _ := choice.Message.ContentString()
		if !strings.Contains(content, "Roll a 7") {
			t.Fatalf("content is %q, want the scripted prose", content)
		}
	})

	t.Run("a truncated exit reports length finish reason", func(t *testing.T) {
		handler := serve(t, twoRoleFixture(t), "truncated-exit")
		client := newClient(t, handler.endpoint(adjudicatorModel))

		resp, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
		if err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		if resp.Choices[0].FinishReason != "length" {
			t.Fatalf("finish_reason is %q, want length", resp.Choices[0].FinishReason)
		}
	})
}

// spec: runtime-composition / Owned bounded persona runner
func TestProductionModelWireClient_RetriesAScriptedProviderFailure(t *testing.T) {
	handler := serve(t, twoRoleFixture(t), "provider-failure")
	client := newClient(t, handler.endpoint(adjudicatorModel))

	resp, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
	if err != nil {
		t.Fatalf("chat completion: %v", err)
	}
	if resp.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("finish_reason is %q, want tool_calls after retry", resp.Choices[0].FinishReason)
	}

	calls := handler.Calls()
	if len(calls) != 2 {
		t.Fatalf("the stub saw %d calls, want 2 (the failure and the retry)", len(calls))
	}
	if calls[0].Status != http.StatusServiceUnavailable || calls[1].Status != http.StatusOK {
		t.Fatalf("statuses were %d then %d, want 503 then 200", calls[0].Status, calls[1].Status)
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestProductionModelWireClient_SurfacesARefusalWithoutRetrying(t *testing.T) {
	handler := serve(t, twoRoleFixture(t), "full-band")
	client := newClient(t, handler.endpoint("some-model-nobody-scripted"))

	_, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
	if err == nil {
		t.Fatal("expected refusal error, got nil")
	}
	var httpErr *modelwire.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("got error %v, want HTTPError 400", err)
	}
	if !strings.Contains(httpErr.Message, string(mockmodel.FailureUnroutable)) {
		t.Fatalf("the error message is %q; it must carry the failure code", httpErr.Message)
	}
	if calls := handler.Calls(); len(calls) != 1 {
		t.Fatalf("the stub saw %d calls; a refusal must not be retried", len(calls))
	}
	if refusal := handler.Calls()[0].Refusal; refusal != mockmodel.FailureUnroutable {
		t.Fatalf("the recorded refusal is %q, want %q", refusal, mockmodel.FailureUnroutable)
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestProductionModelWireClient_RefusesASecondCallTheScenarioDidNotBudgetFor(t *testing.T) {
	handler := serve(t, twoRoleFixture(t), "full-band")
	client := newClient(t, handler.endpoint(adjudicatorModel))

	if _, err := client.ChatCompletion(t.Context(), adjudicatorRequest()); err != nil {
		t.Fatalf("first call: %v", err)
	}
	_, err := client.ChatCompletion(t.Context(), adjudicatorRequest())
	if err == nil {
		t.Fatal("expected script-exhausted error on second call, got nil")
	}
	if !strings.Contains(err.Error(), string(mockmodel.FailureExhausted)) {
		t.Fatalf("the error is %q, want it to name %q", err.Error(), mockmodel.FailureExhausted)
	}
	if !strings.Contains(err.Error(), "adjudicator") {
		t.Fatalf("the error is %q, want it to name the exhausted role", err.Error())
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestStubEndpoint_IsAValidModelRegistryEntry(t *testing.T) {
	handler := serve(t, twoRoleFixture(t), "full-band")

	registry := &model.Registry{
		Endpoints: map[string]*model.EndpointConfig{
			"mock-adjudicator": handler.endpoint(adjudicatorModel),
			"mock-narrator":    handler.endpoint(narratorModel),
		},
		Capabilities: map[string]*model.CapabilityConfig{
			"casekeeping":          {Preferred: []string{"mock-adjudicator"}, RequiresTools: true},
			"fiction_adjudication": {Preferred: []string{"mock-adjudicator"}, RequiresTools: true},
			"narration":            {Preferred: []string{"mock-narrator"}, RequiresTools: true},
		},
		Defaults: model.DefaultsConfig{Model: "mock-adjudicator"},
	}
	if err := registry.Validate(); err != nil {
		t.Fatalf("the stub's endpoint config is not a valid registry entry: %v", err)
	}

	resolved, err := model.ResolveEndpoint(registry, "fiction_adjudication")
	if err != nil {
		t.Fatalf("resolve the adjudication capability: %v", err)
	}
	if resolved.Model != adjudicatorModel {
		t.Fatalf("the capability resolved to model %q, want %q", resolved.Model, adjudicatorModel)
	}
	if !strings.HasSuffix(resolved.URL, mockmodel.BasePath) {
		t.Fatalf("the resolved URL is %q; it must end at %q", resolved.URL, mockmodel.BasePath)
	}
}

// helpers ------------------------------------------------------------------

const (
	adjudicatorModel = "semmachina-mock-adjudicator"
	narratorModel    = "semmachina-mock-narrator"
)

type stub struct {
	*mockmodel.Handler
	baseURL string
}

func (s *stub) endpoint(name string) *model.EndpointConfig {
	return mockmodel.EndpointConfig(s.baseURL, name)
}

func serve(t *testing.T, fixture *mockmodel.Fixture, scenario string) *stub {
	t.Helper()
	handler, err := mockmodel.New(fixture, scenario)
	if err != nil {
		t.Fatalf("build the stub: %v", err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &stub{Handler: handler, baseURL: server.URL}
}

func newClient(t *testing.T, endpoint *model.EndpointConfig) *modelwire.Client {
	t.Helper()
	client, err := modelwire.NewClient(
		&model.ResolvedEndpoint{URL: endpoint.URL, Model: endpoint.Model},
		endpoint,
		modelwire.WithRetryBaseDelay(time.Millisecond),
	)
	if err != nil {
		t.Fatalf("build the production modelwire client: %v", err)
	}
	return client
}

func adjudicatorRequest() modelwire.ChatCompletionRequest {
	return modelwire.ChatCompletionRequest{
		Messages: []modelwire.Message{
			modelwire.TextMessage("system", "You judge fiction."),
			modelwire.TextMessage("user", "Rook levers the gate with the crowbar."),
		},
		Tools: []modelwire.Tool{{
			Type: "function",
			Function: modelwire.FunctionDefinition{
				Name:        "submit_verdict",
				Description: "Exit with the banded verdict.",
				Parameters:  json.RawMessage(`{"type":"object"}`),
			},
		}},
	}
}
