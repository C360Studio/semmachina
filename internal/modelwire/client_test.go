package modelwire_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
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
