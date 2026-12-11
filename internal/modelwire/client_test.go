package modelwire_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/model"

	"github.com/c360studio/semmachina/internal/modelwire"
)

// spec: runtime-composition / Owned bounded persona runner
func TestClient_RetriesTransient5xxAndNeverRetries4xx(t *testing.T) {
	t.Run("retries 503 and succeeds", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ok","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
		}))
		defer srv.Close()

		client, err := modelwire.NewClient(
			&model.ResolvedEndpoint{URL: srv.URL + "/v1", Model: "test-model"},
			nil,
			modelwire.WithRetryBaseDelay(time.Millisecond),
		)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		resp, err := client.ChatCompletion(t.Context(), modelwire.ChatCompletionRequest{
			Messages: []modelwire.Message{modelwire.TextMessage("user", "hello")},
		})
		if err != nil {
			t.Fatalf("ChatCompletion: %v", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		if got, ok := resp.Choices[0].Message.ContentString(); !ok || got != "hi" {
			t.Fatalf("content = %q (ok=%v), want hi", got, ok)
		}
	})

	t.Run("does not retry 400", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"mockmodel [script_exhausted]: done","type":"mockmodel_refusal","code":"script_exhausted"}}`))
		}))
		defer srv.Close()

		client, err := modelwire.NewClient(
			&model.ResolvedEndpoint{URL: srv.URL + "/v1", Model: "test-model"},
			nil,
			modelwire.WithRetryBaseDelay(time.Millisecond),
		)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		_, err = client.ChatCompletion(t.Context(), modelwire.ChatCompletionRequest{
			Messages: []modelwire.Message{modelwire.TextMessage("user", "hello")},
		})
		if err == nil {
			t.Fatal("expected 400 error, got nil")
		}
		var httpErr *modelwire.HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusBadRequest || httpErr.Code != "script_exhausted" {
			t.Fatalf("got err %v, want HTTPError 400 script_exhausted", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1 (400 must never be retried)", attempts.Load())
		}
	})
}

// spec: runtime-composition / Owned bounded persona runner
func TestParseToolArguments_HandlesValidAndMalformedJSON(t *testing.T) {
	got := modelwire.ParseToolArguments(`{"prose":"hello"}`)
	if got["prose"] != "hello" {
		t.Fatalf("valid parse = %#v, want prose=hello", got)
	}
	for _, bad := range []string{"", "not-json", `["array"]`, "null", `{"truncated":`} {
		if m := modelwire.ParseToolArguments(bad); len(m) != 0 {
			t.Fatalf("ParseToolArguments(%q) = %#v, want empty map", bad, m)
		}
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestWire_PreservesGeminiThoughtSignatureOnEcho(t *testing.T) {
	// Matches pinned SemStreams fixture response_gemini_thought_signature.json.
	const geminiResp = `{
		"id": "chatcmpl-gemini-fixture",
		"object": "chat.completion",
		"created": 1700000000,
		"model": "gemini-3-pro-preview",
		"choices": [{
			"index": 0,
			"message": {
				"role": "assistant",
				"content": null,
				"tool_calls": [{
					"id": "function-call-1",
					"type": "function",
					"function": {
						"name": "submit_verdict",
						"arguments": "{\"rationale\":\"bad\"}"
					},
					"extra_content": {
						"google": {
							"thought_signature": "BASE64_ENCODED_REASONING_BLOB_PLACEHOLDER"
						}
					}
				}]
			},
			"finish_reason": "tool_calls"
		}]
	}`

	var resp modelwire.ChatCompletionResponse
	if err := json.Unmarshal([]byte(geminiResp), &resp); err != nil {
		t.Fatalf("unmarshal gemini fixture: %v", err)
	}
	if len(resp.Choices) != 1 || resp.Choices[0].Message == nil || len(resp.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("unexpected decoded choices: %+v", resp.Choices)
	}

	req := modelwire.ChatCompletionRequest{
		Model: "gemini-3-pro-preview",
		Messages: modelwire.NormalizeMessages([]modelwire.Message{
			modelwire.TextMessage("user", "act"),
			*resp.Choices[0].Message,
			{Role: "tool", ToolCallID: "function-call-1", Content: json.RawMessage(`"invalid args"`)},
		}),
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal echoed request: %v", err)
	}

	var wireBody struct {
		Messages []struct {
			Role      string `json:"role"`
			Content   string `json:"content"`
			Name      string `json:"name"`
			ToolCalls []struct {
				ID           string `json:"id"`
				ExtraContent struct {
					Google struct {
						ThoughtSignature string `json:"thought_signature"`
					} `json:"google"`
				} `json:"extra_content"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &wireBody); err != nil {
		t.Fatalf("unmarshal echoed request: %v", err)
	}
	if len(wireBody.Messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(wireBody.Messages))
	}
	assistant := wireBody.Messages[1]
	if assistant.Content != " " {
		t.Fatalf("normalized assistant content = %q, want single space for Gemini", assistant.Content)
	}
	if len(assistant.ToolCalls) != 1 ||
		assistant.ToolCalls[0].ExtraContent.Google.ThoughtSignature != "BASE64_ENCODED_REASONING_BLOB_PLACEHOLDER" {
		t.Fatalf("thought_signature lost on echo: %s", string(raw))
	}
	if wireBody.Messages[2].Name == "" {
		t.Fatalf("tool message name must be populated for Gemini: %s", string(raw))
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestClient_ObservesEveryHTTPAttempt(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15}}`))
	}))
	defer srv.Close()

	client, err := modelwire.NewClient(
		&model.ResolvedEndpoint{URL: srv.URL + "/v1", Model: "test-model"},
		nil,
		modelwire.WithRetryBaseDelay(time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	var observed []modelwire.AttemptRecord
	_, err = client.ChatCompletion(t.Context(), modelwire.ChatCompletionRequest{
		Messages: []modelwire.Message{modelwire.TextMessage("user", "hello")},
		OnAttempt: func(rec modelwire.AttemptRecord) {
			observed = append(observed, rec)
		},
	})
	if err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	if len(observed) != 2 {
		t.Fatalf("observed attempts = %d, want 2 (503 + 200)", len(observed))
	}
	if observed[0].Attempt != 1 || observed[0].Err == nil {
		t.Fatalf("attempt 1 = %+v, want error", observed[0])
	}
	if observed[1].Attempt != 2 || observed[1].Err != nil || observed[1].Response == nil || observed[1].Response.Usage.TotalTokens != 15 {
		t.Fatalf("attempt 2 = %+v, want ok with 15 total tokens", observed[1])
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestClient_AppliesConfiguredEndpointGenerationSettings(t *testing.T) {
	var captured []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		captured = append(captured, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	epCfg := &model.EndpointConfig{
		Provider:        "openai",
		URL:             srv.URL + "/v1",
		Model:           "configured-model",
		MaxOutputTokens: 2048,
		ReasoningEffort: "medium",
		Options: map[string]any{
			"enable_thinking": true,
			"thinking_budget": 1024,
		},
	}
	client, err := modelwire.NewClient(
		&model.ResolvedEndpoint{URL: epCfg.URL, Model: epCfg.Model},
		epCfg,
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	// Default request inherits endpoint MaxOutputTokens, ReasoningEffort, and Options.
	if _, err := client.ChatCompletion(t.Context(), modelwire.ChatCompletionRequest{
		Messages: []modelwire.Message{modelwire.TextMessage("user", "hi")},
	}); err != nil {
		t.Fatalf("ChatCompletion default: %v", err)
	}

	// Explicit per-request MaxTokens overrides endpoint MaxOutputTokens.
	explicitMax := 512
	if _, err := client.ChatCompletion(t.Context(), modelwire.ChatCompletionRequest{
		Messages:  []modelwire.Message{modelwire.TextMessage("user", "hi")},
		MaxTokens: &explicitMax,
	}); err != nil {
		t.Fatalf("ChatCompletion override: %v", err)
	}

	if len(captured) != 2 {
		t.Fatalf("captured = %d, want 2", len(captured))
	}
	first := captured[0]
	if got, _ := first["max_tokens"].(float64); got != 2048 {
		t.Fatalf("max_tokens = %v, want 2048", first["max_tokens"])
	}
	if got, _ := first["reasoning_effort"].(string); got != "medium" {
		t.Fatalf("reasoning_effort = %v, want medium", first["reasoning_effort"])
	}
	kwargs, ok := first["chat_template_kwargs"].(map[string]any)
	if !ok || kwargs["enable_thinking"] != true || kwargs["thinking_budget"] != float64(1024) {
		t.Fatalf("chat_template_kwargs = %#v, want enable_thinking=true thinking_budget=1024", first["chat_template_kwargs"])
	}
	if got, _ := captured[1]["max_tokens"].(float64); got != 512 {
		t.Fatalf("override max_tokens = %v, want 512", captured[1]["max_tokens"])
	}
}

// spec: runtime-composition / Owned model wire client
func TestClient_DecodesUsageIndependentlyOfChoices(t *testing.T) {
	cases := []struct {
		name         string
		body         string
		wantDecode   bool
		wantUsageErr bool
		wantUsage    *modelwire.Usage
	}{
		{
			name:         "string counter preserves choices and flags usage error",
			body:         `{"id":"str","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":"bad"}}`,
			wantUsageErr: true,
		},
		{
			name:         "null counter field preserves choices and flags usage error",
			body:         `{"id":"null-field","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":null}}`,
			wantUsageErr: true,
		},
		{
			name:         "negative counter preserves choices and flags usage error",
			body:         `{"id":"neg","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":-1}}`,
			wantUsageErr: true,
		},
		{
			name:         "inconsistent total preserves choices and flags usage error",
			body:         `{"id":"inconsistent","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":50}}`,
			wantUsageErr: true,
		},
		{
			name:         "signed int overflow in prompt plus completion flags usage error",
			body:         fmt.Sprintf(`{"id":"overflow","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":1,"total_tokens":1}}`, math.MaxInt),
			wantUsageErr: true,
		},
		{
			name:         "explicit zero total with nonzero prompt flags usage error",
			body:         `{"id":"zero-total","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":0}}`,
			wantUsageErr: true,
		},
		{
			name:         "oversized malformed counter string keeps diagnostic bounded",
			body:         `{"id":"huge-bad","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":"` + strings.Repeat("x", 1100*1024) + `"}}`,
			wantUsageErr: true,
		},
		{
			name:      "valid partial usage without total_tokens decodes cleanly",
			body:      `{"id":"partial","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`,
			wantUsage: &modelwire.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 0},
		},
		{
			name: "omitted usage stays clean",
			body: `{"id":"omitted","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`,
		},
		{
			name: "top-level null usage stays clean",
			body: `{"id":"top-null","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":null}`,
		},
		{
			name:      "valid counts decode cleanly",
			body:      `{"id":"valid","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}}`,
			wantUsage: &modelwire.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120},
		},
		{
			name:       "malformed choices still returns DecodeError",
			body:       `{"id":"bad-choices","choices":"not-an-array","usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
			wantDecode: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			client, err := modelwire.NewClient(
				&model.ResolvedEndpoint{URL: srv.URL + "/v1", Model: "m"},
				nil,
			)
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			resp, err := client.ChatCompletion(t.Context(), modelwire.ChatCompletionRequest{
				Messages: []modelwire.Message{modelwire.TextMessage("user", "hi")},
			})
			if tc.wantDecode {
				var decErr *modelwire.DecodeError
				if !errors.As(err, &decErr) {
					t.Fatalf("err = %v, want *modelwire.DecodeError", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(resp.Choices) != 1 || resp.Choices[0].Message == nil {
				t.Fatalf("choices not preserved: %+v", resp.Choices)
			}
			if tc.wantUsageErr {
				if resp.UsageError == "" || resp.Usage != nil {
					t.Fatalf("got Usage=%+v UsageError=%q, want nil Usage and non-empty UsageError", resp.Usage, resp.UsageError)
				}
				if len(resp.UsageError) > 128 {
					t.Fatalf("UsageError len = %d, want <= 128 (bounded fixed diagnostic)", len(resp.UsageError))
				}
				return
			}
			if resp.UsageError != "" {
				t.Fatalf("unexpected UsageError: %q", resp.UsageError)
			}
			if tc.wantUsage == nil {
				if resp.Usage != nil {
					t.Fatalf("got Usage=%+v, want nil", resp.Usage)
				}
				return
			}
			if resp.Usage == nil || *resp.Usage != *tc.wantUsage {
				t.Fatalf("got Usage=%+v, want %+v", resp.Usage, tc.wantUsage)
			}
		})
	}
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestClient_SingleAttemptNoRedirect_Blocks307And308POSTReplayWhileDefaultPreservesBehavior(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var totalPOSTs, primaryPOSTs, redirectedPOSTs atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					totalPOSTs.Add(1)
				}
				switch r.URL.Path {
				case "/v1/chat/completions":
					primaryPOSTs.Add(1)
					w.Header().Set("Location", "/redirected/chat/completions")
					w.WriteHeader(status)
				case "/redirected/chat/completions":
					redirectedPOSTs.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"redir-ok","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			baseClient, err := modelwire.NewClient(
				&model.ResolvedEndpoint{URL: srv.URL + "/v1", Model: "m"},
				nil,
				modelwire.WithRetryBaseDelay(time.Millisecond),
			)
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}

			// Single-attempt no-redirect client must receive exactly one POST across both routes.
			strictClient := baseClient.SingleAttemptNoRedirect()
			_, err = strictClient.ChatCompletion(t.Context(), modelwire.ChatCompletionRequest{
				Messages: []modelwire.Message{modelwire.TextMessage("user", "hi")},
			})
			var httpErr *modelwire.HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != status {
				t.Fatalf("strictClient err = %v, want *HTTPError(%d)", err, status)
			}
			if totalPOSTs.Load() != 1 || primaryPOSTs.Load() != 1 || redirectedPOSTs.Load() != 0 {
				t.Fatalf("strictClient POST counts = total:%d primary:%d redirected:%d, want 1/1/0",
					totalPOSTs.Load(), primaryPOSTs.Load(), redirectedPOSTs.Load())
			}

			// Ordinary client preserves default redirect-following behavior.
			totalPOSTs.Store(0)
			primaryPOSTs.Store(0)
			redirectedPOSTs.Store(0)
			resp, err := baseClient.ChatCompletion(t.Context(), modelwire.ChatCompletionRequest{
				Messages: []modelwire.Message{modelwire.TextMessage("user", "hi")},
			})
			if err != nil || resp == nil || resp.ID != "redir-ok" {
				t.Fatalf("baseClient resp=%+v err=%v, want redir-ok", resp, err)
			}
			if totalPOSTs.Load() != 2 || primaryPOSTs.Load() != 1 || redirectedPOSTs.Load() != 1 {
				t.Fatalf("baseClient POST counts = total:%d primary:%d redirected:%d, want 2/1/1",
					totalPOSTs.Load(), primaryPOSTs.Load(), redirectedPOSTs.Load())
			}
		})
	}
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestDecodeChatCompletionResponse_BoundsAndPreservesRawJSON(t *testing.T) {
	raw := []byte(`{"id":"raw-1","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"tc-1","type":"function","function":{"name":"submit_companion_decision","arguments":"{\"kind\":\"silent\",\"note\":\"<>&\"}"}}]}}],"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16}}`)
	resp, err := modelwire.DecodeChatCompletionResponse(raw)
	if err != nil {
		t.Fatalf("DecodeChatCompletionResponse: %v", err)
	}
	if string(resp.RawJSON) != string(raw) {
		t.Fatalf("RawJSON mismatch: got %d bytes, want %d bytes", len(resp.RawJSON), len(raw))
	}
	if resp.Usage == nil || resp.Usage.TotalTokens != 16 {
		t.Fatalf("Usage = %+v, want total=16", resp.Usage)
	}

	oversized := make([]byte, modelwire.MaxResponseBytes+1)
	_, err = modelwire.DecodeChatCompletionResponse(oversized)
	var decodeErr *modelwire.DecodeError
	if !errors.As(err, &decodeErr) {
		t.Fatalf("oversized decode err = %v, want *DecodeError", err)
	}
}
