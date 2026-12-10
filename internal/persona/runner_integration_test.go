//go:build integration

package persona_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/model"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/storage/objectstore"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/mockmodel"
	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/testinfra"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// spec: runtime-composition / World-scoped persona fragment store
func TestPersonaStore_IsolatesWorldsAndOrdersFragmentsDeterministically(t *testing.T) {
	ctx := t.Context()
	seClient := testinfra.Require(t).Client

	storeA, err := persona.NewStore(seClient, "world-alpha")
	if err != nil {
		t.Fatalf("NewStore alpha: %v", err)
	}
	storeB, err := persona.NewStore(seClient, "world-beta")
	if err != nil {
		t.Fatalf("NewStore beta: %v", err)
	}

	// Insert out of order into world-alpha to prove deterministic (category, priority, id) ordering.
	for _, rec := range []*persona.Record{
		{ID: "alpha/z", Category: 200, Priority: 1, Roles: []string{"adjudicator"}, Content: "third"},
		{ID: "alpha/b", Category: 100, Priority: 20, Roles: []string{"adjudicator"}, Content: "second"},
		{ID: "alpha/a", Category: 100, Priority: 10, Roles: []string{"adjudicator"}, Content: "first"},
		{ID: "alpha/narr", Category: 100, Priority: 10, Roles: []string{"narrator"}, Content: "narrator-only"},
	} {
		if err := storeA.Upsert(ctx, rec); err != nil {
			t.Fatalf("Upsert alpha %s: %v", rec.ID, err)
		}
	}
	if err := storeB.Upsert(ctx, &persona.Record{
		ID: "beta/adj", Category: 100, Priority: 10, Roles: []string{"adjudicator"}, Content: "beta-voice",
	}); err != nil {
		t.Fatalf("Upsert beta: %v", err)
	}

	gotA, err := storeA.AssembleSystemPrompt(ctx, persona.RoleAdjudicator)
	if err != nil {
		t.Fatalf("AssembleSystemPrompt alpha: %v", err)
	}
	if gotA != "first\n\nsecond\n\nthird" {
		t.Fatalf("alpha prompt = %q, want %q", gotA, "first\n\nsecond\n\nthird")
	}

	gotB, err := storeB.AssembleSystemPrompt(ctx, persona.RoleAdjudicator)
	if err != nil {
		t.Fatalf("AssembleSystemPrompt beta: %v", err)
	}
	if gotB != "beta-voice" {
		t.Fatalf("beta prompt = %q, want %q", gotB, "beta-voice")
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_SelfCorrectionSpendAttributionAndCapExhaustion(t *testing.T) {
	ctx := t.Context()
	seClient := testinfra.Require(t).Client

	if _, err := seClient.EnsureStream(ctx, jetstream.StreamConfig{
		Name:      persona.TaskStream,
		Subjects:  persona.AgentStreamSubjects(),
		Storage:   jetstream.MemoryStorage,
		Retention: jetstream.LimitsPolicy,
		MaxAge:    time.Hour,
		MaxBytes:  16 << 20,
		Discard:   jetstream.DiscardOld,
	}); err != nil {
		t.Fatalf("EnsureStream AGENT: %v", err)
	}

	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatalf("RegisterAllPayloads: %v", err)
	}
	decoder := message.NewDecoder(reg)

	store, err := persona.NewStore(seClient, "runner-world")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Upsert(ctx, &persona.Record{
		ID: "runner/adj", Category: 100, Priority: 10, Roles: []string{"adjudicator"}, Content: "Judge fairly.",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	t.Run("self-corrects ToolErrorInvalidArgs and emits spend events", func(t *testing.T) {
		fixture, err := mockmodel.ParseFixture([]byte(`{
			"roles": [{"name": "adjudicator", "match": {"model": "mock-adj"}}],
			"scenarios": [{
				"name": "correct-on-second",
				"scripts": [{
					"role": "adjudicator",
					"steps": [
						{
							"kind": "tool_call",
							"usage": {"prompt_tokens": 100, "completion_tokens": 20},
							"tool_calls": [{"name": "submit_verdict", "arguments": {"scalars": {"plausibility": "vibes", "risk": "none", "consequence": "none", "requires_roll": false}, "bands": {"auto": []}, "rationale": "bad"}}]
						},
						{
							"kind": "tool_call",
							"usage": {"prompt_tokens": 150, "completion_tokens": 25},
							"tool_calls": [{"name": "submit_verdict", "arguments": {"scalars": {"plausibility": "certain", "risk": "none", "consequence": "none", "requires_roll": false}, "bands": {"auto": []}, "rationale": "fixed"}}]
						}
					]
				}]
			}]
		}`))
		if err != nil {
			t.Fatalf("ParseFixture: %v", err)
		}
		handler, err := mockmodel.New(fixture, "correct-on-second")
		if err != nil {
			t.Fatalf("mockmodel.New: %v", err)
		}
		srv := httptest.NewServer(handler)
		defer srv.Close()

		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock-adj": mockmodel.EndpointConfig(srv.URL, "mock-adj"),
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityAdjudication: {Preferred: []string{"mock-adj"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock-adj"},
		}

		journal := &journal{}
		artifacts := newFakeArtifacts(journal)
		graph := newFakeGraph(journal)
		graph.seedTurn()
		tools := persona.NewToolRegistry()
		if err := persona.RegisterTools(tools, persona.DefaultVerdictContract(), artifacts, graph); err != nil {
			t.Fatalf("RegisterTools: %v", err)
		}

		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client:   seClient,
			Models:   models,
			Decoder:  decoder,
			Tools:    tools,
			Store:    store,
			Dispatch: mustKVDispatchStore(t, seClient, "runner-world"),
			ModelClientFactory: func(r *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
				return modelwire.NewClient(r, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}

		task, err := persona.Adjudicator().Task(persona.TaskRequest{
			Identity: testIdentity(),
			Prompt:   "Rook opens the unlocked latch.",
		})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		if err := runner.ExecuteTask(ctx, &task); err != nil {
			t.Fatalf("ExecuteTask: %v", err)
		}
		if len(handler.Calls()) != 2 {
			t.Fatalf("model calls = %d, want 2 (1 invalid + 1 corrected)", len(handler.Calls()))
		}
		if artifacts.verdictPuts != 1 || graph.merges != 1 {
			t.Fatalf("writes = (%d puts, %d merges), want (1, 1)", artifacts.verdictPuts, graph.merges)
		}

		// Verify 2 attributable ModelCallEvents landed on agent.spend.adjudicator.
		events := readSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(events) != 2 {
			t.Fatalf("spend events for task = %d, want 2", len(events))
		}
	})

	t.Run("cap exhaustion publishes LoopFailedEvent with max_iterations", func(t *testing.T) {
		fixture, err := mockmodel.ParseFixture([]byte(`{
			"roles": [{"name": "adjudicator", "match": {"model": "mock-adj"}}],
			"scenarios": [{
				"name": "exhaust",
				"scripts": [{
					"role": "adjudicator",
					"steps": [
						{
							"kind": "text",
							"repeat": true,
							"content": "I refuse to call a tool.",
							"usage": {"prompt_tokens": 50, "completion_tokens": 10}
						}
					]
				}]
			}]
		}`))
		if err != nil {
			t.Fatalf("ParseFixture: %v", err)
		}
		handler, err := mockmodel.New(fixture, "exhaust")
		if err != nil {
			t.Fatalf("mockmodel.New: %v", err)
		}
		srv := httptest.NewServer(handler)
		defer srv.Close()

		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock-adj": mockmodel.EndpointConfig(srv.URL, "mock-adj"),
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityAdjudication: {Preferred: []string{"mock-adj"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock-adj"},
		}
		tools := persona.NewToolRegistry()
		j := &journal{}
		if err := persona.RegisterTools(tools, persona.DefaultVerdictContract(), newFakeArtifacts(j), newFakeGraph(j)); err != nil {
			t.Fatalf("RegisterTools: %v", err)
		}
		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client:   seClient,
			Models:   models,
			Decoder:  decoder,
			Tools:    tools,
			Store:    store,
			Dispatch: mustKVDispatchStore(t, seClient, "runner-world"),
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}

		id := testIdentity()
		id.ActionID = "exhaust-1"
		id.TurnID = "turn-exhaust-1"
		id.TurnEntityID = "c360.local.runner-world.engine.turn." + id.TurnID
		task, err := persona.Adjudicator().Task(persona.TaskRequest{
			Identity: id,
			Prompt:   "Rook stalls.",
		})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		if err := runner.ExecuteTask(ctx, &task); err != nil {
			t.Fatalf("ExecuteTask: %v", err)
		}
		if len(handler.Calls()) != persona.AdjudicatorMaxIterations {
			t.Fatalf("calls = %d, want %d", len(handler.Calls()), persona.AdjudicatorMaxIterations)
		}

		stream, err := seClient.GetStream(ctx, persona.TaskStream)
		if err != nil {
			t.Fatalf("GetStream: %v", err)
		}
		cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
			FilterSubject: persona.LoopFailedSubjectPrefix + "*",
			AckPolicy:     jetstream.AckNonePolicy,
			DeliverPolicy: jetstream.DeliverAllPolicy,
		})
		if err != nil {
			t.Fatalf("CreateOrUpdateConsumer: %v", err)
		}
		batch, err := cons.FetchNoWait(10)
		if err != nil {
			t.Fatalf("FetchNoWait: %v", err)
		}
		var found *payload.LoopFailedEvent
		for msg := range batch.Messages() {
			decoded, decErr := decoder.Decode(msg.Data())
			if decErr != nil {
				t.Fatalf("decode loop failed: %v", decErr)
			}
			if ev, ok := decoded.Payload().(*payload.LoopFailedEvent); ok && ev.TaskID == task.TaskID {
				found = ev
			}
		}
		if found == nil {
			t.Fatal("expected LoopFailedEvent on agent.failed.*, found none")
		}
		if found.Reason != persona.FailureReasonMaxIterations || found.Iterations != persona.AdjudicatorMaxIterations {
			t.Fatalf("LoopFailedEvent = %+v, want reason=%s iterations=%d",
				found, persona.FailureReasonMaxIterations, persona.AdjudicatorMaxIterations)
		}
		if _, err := persona.IdentityFrom(found.Metadata); err != nil {
			t.Fatalf("LoopFailedEvent missing injected turn identity: %v", err)
		}
	})

	t.Run("narrator task cannot dispatch verdict tool outside allowlist", func(t *testing.T) {
		var mu sync.Mutex
		dispatched := 0
		stubExec := &recordingToolExecutor{
			name: persona.VerdictToolName,
			onExec: func() {
				mu.Lock()
				dispatched++
				mu.Unlock()
			},
		}
		tools := persona.NewToolRegistry()
		if err := tools.RegisterExecutor(stubExec); err != nil {
			t.Fatalf("RegisterExecutor verdict: %v", err)
		}
		if err := tools.RegisterExecutor(&recordingToolExecutor{name: persona.NarrationToolName, onExec: func() {}}); err != nil {
			t.Fatalf("RegisterExecutor narration: %v", err)
		}

		fixture, err := mockmodel.ParseFixture([]byte(`{
			"roles": [{"name": "narrator", "match": {"model": "mock-narr"}}],
			"scenarios": [{
				"name": "wrong-tool",
				"scripts": [{
					"role": "narrator",
					"steps": [{
						"kind": "tool_call",
						"repeat": true,
						"usage": {"prompt_tokens": 50, "completion_tokens": 10},
						"tool_calls": [{"name": "submit_verdict", "arguments": {}}]
					}]
				}]
			}]
		}`))
		if err != nil {
			t.Fatalf("ParseFixture: %v", err)
		}
		handler, err := mockmodel.New(fixture, "wrong-tool")
		if err != nil {
			t.Fatalf("mockmodel.New: %v", err)
		}
		srv := httptest.NewServer(handler)
		defer srv.Close()

		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock-narr": mockmodel.EndpointConfig(srv.URL, "mock-narr"),
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityNarration: {Preferred: []string{"mock-narr"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock-narr"},
		}
		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client:   seClient,
			Models:   models,
			Decoder:  decoder,
			Tools:    tools,
			Store:    store,
			Dispatch: mustKVDispatchStore(t, seClient, "runner-world"),
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}

		id := testIdentity()
		id.ActionID = "allowlist-1"
		id.TurnID = "turn-allowlist-1"
		id.TurnEntityID = "c360.local.runner-world.engine.turn." + id.TurnID
		task, err := persona.Narrator().Task(persona.TaskRequest{
			Identity: id,
			Band:     vocabulary.BandAuto,
			Prompt:   "Narrate the turn.",
		})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		if err := runner.ExecuteTask(ctx, &task); err != nil {
			t.Fatalf("ExecuteTask: %v", err)
		}
		mu.Lock()
		gotDispatched := dispatched
		mu.Unlock()
		if gotDispatched != 0 {
			t.Fatalf("verdict tool was dispatched %d times from a narrator task, want 0", gotDispatched)
		}
	})
}

type recordingToolExecutor struct {
	name   string
	onExec func()
}

func (r *recordingToolExecutor) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{{Name: r.name, Description: "test tool"}}
}

func (r *recordingToolExecutor) Execute(_ context.Context, call persona.ToolCall) (persona.ToolResult, error) {
	r.onExec()
	return persona.ToolResult{CallID: call.ID, Name: call.Name, StopLoop: true}, nil
}

// spec: runtime-composition / World-scoped persona fragment store
func TestPersonaStore_RejectsMalformedKVRecordsOnRead(t *testing.T) {
	ctx := t.Context()
	seClient := testinfra.Require(t).Client

	t.Run("unknown field in KV record is rejected", func(t *testing.T) {
		store, err := persona.NewStore(seClient, "bad-unknown-world")
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		bucket, err := seClient.CreateKeyValueBucket(ctx, jetstream.KeyValueConfig{Bucket: store.BucketName()})
		if err != nil {
			t.Fatalf("CreateKeyValueBucket: %v", err)
		}
		if _, err := bucket.Put(ctx, "rogue", []byte(`{"id":"rogue","content":"Voice","roles":["adjudicator"],"model":"gpt-4"}`)); err != nil {
			t.Fatalf("Put: %v", err)
		}
		if _, err := store.ListForRole(ctx, persona.RoleAdjudicator); err == nil {
			t.Fatal("expected unknown field in KV persona record to fail ListForRole")
		}
		if _, err := store.AssembleSystemPrompt(ctx, persona.RoleAdjudicator); err == nil {
			t.Fatal("expected unknown field in KV persona record to fail AssembleSystemPrompt")
		}
	})

	t.Run("role-less KV record is rejected", func(t *testing.T) {
		store, err := persona.NewStore(seClient, "bad-roleless-world")
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		bucket, err := seClient.CreateKeyValueBucket(ctx, jetstream.KeyValueConfig{Bucket: store.BucketName()})
		if err != nil {
			t.Fatalf("CreateKeyValueBucket: %v", err)
		}
		if _, err := bucket.Put(ctx, "roleless", []byte(`{"id":"roleless","content":"Global leak","roles":[]}`)); err != nil {
			t.Fatalf("Put: %v", err)
		}
		if _, err := store.ListForRole(ctx, persona.RoleAdjudicator); err == nil {
			t.Fatal("expected role-less KV persona record to fail ListForRole")
		}
	})
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_PreservesGeminiThoughtSignatureAcrossCorrection(t *testing.T) {
	ctx := t.Context()
	seClient, decoder, store := setupRunnerInfra(t, "gemini-sig-world")

	var mu sync.Mutex
	var capturedBodies [][]byte
	var reqNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Errorf("decode request: %v", err)
		}
		mu.Lock()
		capturedBodies = append(capturedBodies, raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if reqNum.Add(1) == 1 {
			_, _ = w.Write([]byte(`{
				"id": "gemini-1",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"content": null,
						"tool_calls": [{
							"id": "call-sig-1",
							"type": "function",
							"function": {
								"name": "submit_verdict",
								"arguments": "{\"scalars\":{\"plausibility\":\"vibes\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"bad\"}"
							},
							"extra_content": {
								"google": {
									"thought_signature": "SIG_ROUNDTRIP_TOKEN_123"
								}
							}
						}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 90, "completion_tokens": 15, "total_tokens": 105}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"id": "gemini-2",
			"choices": [{
				"index": 0,
				"message": {
					"role": "assistant",
					"content": null,
					"tool_calls": [{
						"id": "call-sig-2",
						"type": "function",
						"function": {
							"name": "submit_verdict",
							"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"fixed\"}"
						}
					}]
				},
				"finish_reason": "tool_calls"
			}],
			"usage": {"prompt_tokens": 140, "completion_tokens": 20, "total_tokens": 160}
		}`))
	}))
	defer srv.Close()

	id := uniqueIdentity("gemini-sig")
	runner, artifacts, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
	task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook tests the latch."})
	if err != nil {
		t.Fatalf("Task: %v", err)
	}
	if err := runner.ExecuteTask(ctx, &task); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}
	if artifacts.verdictPuts != 1 {
		t.Fatalf("verdict puts = %d, want 1", artifacts.verdictPuts)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(capturedBodies) != 2 {
		t.Fatalf("HTTP requests = %d, want 2", len(capturedBodies))
	}
	var second struct {
		Messages []struct {
			Role      string `json:"role"`
			Content   string `json:"content"`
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
	if err := json.Unmarshal(capturedBodies[1], &second); err != nil {
		t.Fatalf("unmarshal second body: %v", err)
	}
	foundSigned := false
	for _, m := range second.Messages {
		if m.Role == "assistant" && len(m.ToolCalls) == 1 {
			if m.Content != " " {
				t.Fatalf("second request assistant content = %q, want single space", m.Content)
			}
			if m.ToolCalls[0].ExtraContent.Google.ThoughtSignature == "SIG_ROUNDTRIP_TOKEN_123" {
				foundSigned = true
			}
		}
	}
	if !foundSigned {
		t.Fatalf("second request dropped Gemini thought_signature: %s", string(capturedBodies[1]))
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_DiscardsTruncatedToolCallFromCorrectionHistory(t *testing.T) {
	ctx := t.Context()
	seClient, decoder, store := setupRunnerInfra(t, "trunc-world")

	var mu sync.Mutex
	var secondReq modelwire.ChatCompletionRequest
	var reqNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req modelwire.ChatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		n := reqNum.Add(1)
		if n == 2 {
			mu.Lock()
			secondReq = req
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = w.Write([]byte(`{
				"id": "trunc-1",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"content": "",
						"tool_calls": [{
							"id": "call-partial",
							"type": "function",
							"function": {"name": "submit_verdict", "arguments": "{\"scalars\":{\"plaus"}
						}]
					},
					"finish_reason": "length"
				}],
				"usage": {"prompt_tokens": 80, "completion_tokens": 50, "total_tokens": 130}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"id": "trunc-2",
			"choices": [{
				"index": 0,
				"message": {
					"role": "assistant",
					"tool_calls": [{
						"id": "call-complete",
						"type": "function",
						"function": {
							"name": "submit_verdict",
							"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"clean\"}"
						}
					}]
				},
				"finish_reason": "tool_calls"
			}],
			"usage": {"prompt_tokens": 90, "completion_tokens": 30, "total_tokens": 120}
		}`))
	}))
	defer srv.Close()

	id := uniqueIdentity("trunc")
	runner, artifacts, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
	task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook opens the gate."})
	if err != nil {
		t.Fatalf("Task: %v", err)
	}
	if err := runner.ExecuteTask(ctx, &task); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}
	if artifacts.verdictPuts != 1 {
		t.Fatalf("verdict puts = %d, want 1", artifacts.verdictPuts)
	}
	mu.Lock()
	defer mu.Unlock()
	for i, msg := range secondReq.Messages {
		if len(msg.ToolCalls) > 0 {
			t.Fatalf("second request message[%d] kept truncated assistant tool_calls without tool result: %+v", i, msg)
		}
		if i > 0 && secondReq.Messages[i-1].Role == msg.Role {
			t.Fatalf("second request has consecutive %q messages at [%d,%d]", msg.Role, i-1, i)
		}
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_RecordsEachHTTPAttemptAndRecoversSpendPublishFailure(t *testing.T) {
	ctx := t.Context()
	seClient, decoder, store := setupRunnerInfra(t, "spend-attempt-world")

	t.Run("503 followed by 200 records two ModelCallEvents", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"transient 503"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "retry-ok",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{
							"id": "call-ok",
							"type": "function",
							"function": {
								"name": "submit_verdict",
								"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"ok\"}"
							}
						}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}
			}`))
		}))
		defer srv.Close()

		id := uniqueIdentity("retry-spend")
		runner, _, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
		task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook tries."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		if err := runner.ExecuteTask(ctx, &task); err != nil {
			t.Fatalf("ExecuteTask: %v", err)
		}
		if hits.Load() != 2 {
			t.Fatalf("HTTP hits = %d, want 2", hits.Load())
		}

		events := readSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(events) != 2 {
			t.Fatalf("spend events = %d, want 2 (1 error + 1 ok)", len(events))
		}
		if events[0].Status != "error" || events[0].Attempt != 1 {
			t.Fatalf("event[0] = %+v, want status=error attempt=1", events[0])
		}
		if events[1].Status != "ok" || events[1].Attempt != 2 || events[1].TotalTokens != 120 {
			t.Fatalf("event[1] = %+v, want status=ok attempt=2 total_tokens=120", events[1])
		}
	})

	t.Run("isolated spend-subject refusal blocks tool and recovers on redelivery without second HTTP call", func(t *testing.T) {
		// Temporarily remove agent.spend.* from AGENT stream subjects so spend
		// publication fails while agent.task.* and agent.failed.* stay valid.
		js, err := seClient.JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		stream, err := seClient.GetStream(ctx, persona.TaskStream)
		if err != nil {
			t.Fatalf("GetStream: %v", err)
		}
		origCfg := stream.CachedInfo().Config
		noSpendCfg := origCfg
		noSpendCfg.Subjects = []string{"agent.task.*", "agent.failed.*"}
		if _, err := js.UpdateStream(ctx, noSpendCfg); err != nil {
			t.Fatalf("update stream without spend subject: %v", err)
		}
		t.Cleanup(func() {
			_, _ = js.UpdateStream(context.Background(), origCfg)
		})

		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "paid-once",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{
							"id": "call-paid-once",
							"type": "function",
							"function": {
								"name": "submit_verdict",
								"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"paid once\"}"
							}
						}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 200, "completion_tokens": 40, "total_tokens": 240}
			}`))
		}))
		defer srv.Close()

		id := uniqueIdentity("spend-outage")
		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock-adj": mockmodel.EndpointConfig(srv.URL, "mock-adj"),
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityAdjudication: {Preferred: []string{"mock-adj"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock-adj"},
		}
		j := &journal{}
		artifacts := newFakeArtifacts(j)
		fakeG := newFakeGraph(j)
		seedTurnEntity(fakeG, id.TurnEntityID)
		tools := persona.NewToolRegistry()
		if err := persona.RegisterTools(tools, persona.DefaultVerdictContract(), artifacts, fakeG); err != nil {
			t.Fatalf("RegisterTools: %v", err)
		}
		var failClientFactory atomic.Bool
		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch: mustKVDispatchStore(t, seClient, "spend-world"),
			ModelClientFactory: func(r *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
				if failClientFactory.Load() {
					return nil, errors.New("replay must not call ModelClientFactory")
				}
				return modelwire.NewClient(r, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook opens the vault."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		encoded, err := json.Marshal(message.NewBaseMessage(task.Schema(), &task, "test"))
		if err != nil {
			t.Fatalf("marshal task: %v", err)
		}

		// Delivery 1: spend subject refused -> must return error (nak) and NOT execute terminal tool.
		if err := runner.HandleTask(ctx, encoded); err == nil {
			t.Fatal("expected HandleTask to fail when agent.spend.* is refused")
		}
		if hits.Load() != 1 {
			t.Fatalf("HTTP hits after delivery 1 = %d, want 1", hits.Load())
		}
		if artifacts.verdictPuts != 0 {
			t.Fatalf("verdict puts after spend refusal = %d, want 0", artifacts.verdictPuts)
		}

		// Restore agent.spend.* and redeliver on the same runner with a failing
		// ModelClientFactory: buffered spend must flush before provider setup and
		// the buffered response must replay without calling ModelClientFactory or
		// repeating the paid HTTP request.
		if _, err := js.UpdateStream(ctx, origCfg); err != nil {
			t.Fatalf("restore stream subjects: %v", err)
		}
		failClientFactory.Store(true)
		if err := runner.HandleTask(ctx, encoded); err != nil {
			t.Fatalf("same-runner HandleTask redelivery after spend restored: %v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("HTTP hits after redelivery = %d, want 1 (must not repeat paid request)", hits.Load())
		}
		if artifacts.verdictPuts != 1 {
			t.Fatalf("verdict puts after recovery = %d, want 1", artifacts.verdictPuts)
		}
		events := readSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(events) != 1 || events[0].TotalTokens != 240 {
			t.Fatalf("recovered spend events = %+v, want 1 event with 240 total tokens", events)
		}
	})

	t.Run("repeated physical delivery and tool-network retry record distinct spend events", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "repeat-call",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{
							"id": "call-repeat",
							"type": "function",
							"function": {
								"name": "submit_verdict",
								"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"ok\"}"
							}
						}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 60, "completion_tokens": 15, "total_tokens": 75}
			}`))
		}))
		defer srv.Close()

		id := uniqueIdentity("repeat-ack-loss")
		runner, _, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
		task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook opens the door."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		encoded, err := json.Marshal(message.NewBaseMessage(task.Schema(), &task, "test"))
		if err != nil {
			t.Fatalf("marshal task: %v", err)
		}

		// Simulate lost final ack: same encoded task delivered twice (same runner + fresh runner) -> three physical HTTP calls.
		if err := runner.HandleTask(ctx, encoded); err != nil {
			t.Fatalf("delivery 1: %v", err)
		}
		if err := runner.HandleTask(ctx, encoded); err != nil {
			t.Fatalf("delivery 2: %v", err)
		}
		freshRunner, _, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
		if err := freshRunner.HandleTask(ctx, encoded); err != nil {
			t.Fatalf("delivery 3 (fresh runner): %v", err)
		}
		if hits.Load() != 3 {
			t.Fatalf("HTTP hits = %d, want 3", hits.Load())
		}
		events := readSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(events) != 3 {
			t.Fatalf("HTTP hits=%d spend records=%d, want 3 distinct spend records", hits.Load(), len(events))
		}

		// Simulate terminal-tool ToolErrorNetwork forcing a redelivery -> two physical HTTP calls.
		netID := uniqueIdentity("tool-net-retry")
		netRunner, netArtifacts, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, netID.TurnEntityID)
		netArtifacts.verdictErr = errors.New("objectstore temporarily unavailable")
		netTask, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: netID, Prompt: "Rook pushes."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		netEncoded, err := json.Marshal(message.NewBaseMessage(netTask.Schema(), &netTask, "test"))
		if err != nil {
			t.Fatalf("marshal netTask: %v", err)
		}
		if err := netRunner.HandleTask(ctx, netEncoded); err == nil {
			t.Fatal("expected ToolErrorNetwork to return error for redelivery")
		}
		netArtifacts.verdictErr = nil
		if err := netRunner.HandleTask(ctx, netEncoded); err != nil {
			t.Fatalf("redelivery after ObjectStore recovery: %v", err)
		}
		netEvents := readSpendEventsForTask(t, ctx, seClient, decoder, netTask.TaskID)
		if len(netEvents) != 2 {
			t.Fatalf("tool-network retry spend records = %d, want 2", len(netEvents))
		}
	})

	t.Run("parent cancellation after observed HTTP attempt retains spend across fresh runner", func(t *testing.T) {
		parentCtx, cancelParent := context.WithCancel(ctx)
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"503 before shutdown"}}`))
				cancelParent()
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "after-restart",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{
							"id": "call-after-restart",
							"type": "function",
							"function": {
								"name": "submit_verdict",
								"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"recovered\"}"
							}
						}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 70, "completion_tokens": 14, "total_tokens": 84}
			}`))
		}))
		defer srv.Close()

		id := uniqueIdentity("cancel-after-503")
		runner, _, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
		task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook leaps."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		encoded, err := json.Marshal(message.NewBaseMessage(task.Schema(), &task, "test"))
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		if err := runner.HandleTask(parentCtx, encoded); !errors.Is(err, context.Canceled) {
			t.Fatalf("HandleTask err = %v, want context.Canceled", err)
		}
		// Fresh runner picks up redelivery on a live context.
		freshRunner, freshArtifacts, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
		if err := freshRunner.HandleTask(ctx, encoded); err != nil {
			t.Fatalf("fresh runner HandleTask: %v", err)
		}
		if freshArtifacts.verdictPuts != 1 {
			t.Fatalf("verdict puts = %d, want 1", freshArtifacts.verdictPuts)
		}
		events := readSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(events) != 2 {
			t.Fatalf("spend events = %d, want 2 (canceled 503 attempt + recovered 200 attempt)", len(events))
		}
		if events[0].Status != "error" || events[1].Status != "ok" {
			t.Fatalf("statuses = [%s, %s], want [error, ok]", events[0].Status, events[1].Status)
		}
	})

	t.Run("malformed, omitted, and valid provider usage all dispatch once and sanitize invalid counters", func(t *testing.T) {
		usageCases := []struct {
			name        string
			usageJSON   string
			wantStatus  string
			wantTokens  int
			wantDiagErr bool
		}{
			{
				name:        "negative-total",
				usageJSON:   `,"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":-1}`,
				wantStatus:  "usage_invalid",
				wantTokens:  0,
				wantDiagErr: true,
			},
			{
				name:        "string-total",
				usageJSON:   `,"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":"bad"}`,
				wantStatus:  "usage_invalid",
				wantTokens:  0,
				wantDiagErr: true,
			},
			{
				name:        "null-total-field",
				usageJSON:   `,"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":null}`,
				wantStatus:  "usage_invalid",
				wantTokens:  0,
				wantDiagErr: true,
			},
			{
				name:        "overflow-total",
				usageJSON:   fmt.Sprintf(`,"usage":{"prompt_tokens":%d,"completion_tokens":1,"total_tokens":1}`, math.MaxInt),
				wantStatus:  "usage_invalid",
				wantTokens:  0,
				wantDiagErr: true,
			},
			{
				name:        "oversized-string-total",
				usageJSON:   `,"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":"` + strings.Repeat("a", 1100*1024) + `"}`,
				wantStatus:  "usage_invalid",
				wantTokens:  0,
				wantDiagErr: true,
			},
			{
				name:       "omitted-usage",
				usageJSON:  ``,
				wantStatus: "ok",
				wantTokens: 0,
			},
			{
				name:       "valid-usage",
				usageJSON:  `,"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}`,
				wantStatus: "ok",
				wantTokens: 120,
			},
		}

		for _, tc := range usageCases {
			t.Run(tc.name, func(t *testing.T) {
				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if hits.Add(1) == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(`{"error":{"message":"transient 503"}}`))
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{
						"id": "usage-case",
						"choices": [{
							"index": 0,
							"message": {
								"role": "assistant",
								"tool_calls": [{
									"id": "call-usage",
									"type": "function",
									"function": {
										"name": "submit_verdict",
										"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"ok\"}"
									}
								}]
							},
							"finish_reason": "tool_calls"
						}]` + tc.usageJSON + `}`))
				}))
				defer srv.Close()

				id := uniqueIdentity("usage-" + tc.name)
				runner, artifacts, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
				task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook checks."})
				if err != nil {
					t.Fatalf("Task: %v", err)
				}
				if err := runner.ExecuteTask(ctx, &task); err != nil {
					t.Fatalf("ExecuteTask: %v", err)
				}
				if artifacts.verdictPuts != 1 {
					t.Fatalf("verdict puts = %d, want 1", artifacts.verdictPuts)
				}
				events := readSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
				if len(events) != 2 {
					t.Fatalf("spend events = %d, want 2 (1 error + 1 %s)", len(events), tc.wantStatus)
				}
				if events[0].Status != "error" {
					t.Fatalf("event[0].Status = %q, want error", events[0].Status)
				}
				if events[1].Status != tc.wantStatus || events[1].TotalTokens != tc.wantTokens {
					t.Fatalf("event[1] = %+v, want status=%s total_tokens=%d", events[1], tc.wantStatus, tc.wantTokens)
				}
				if tc.wantDiagErr && (events[1].Error == "" || len(events[1].Error) > 256 || events[1].PromptTokens != 0 || events[1].CompletionTokens != 0) {
					t.Fatalf("event[1] = %+v, want bounded non-empty diagnostic error (<=256 bytes) and zeroed token counts", events[1])
				}
			})
		}
	})

	t.Run("oversized 1100 KiB HTTP 503 followed by 200 publishes two bounded spends and dispatches one verdict", func(t *testing.T) {
		var hits atomic.Int32
		hugeErrBody := `{"error":{"message":"` + strings.Repeat("E", 1100*1024) + `"}}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(hugeErrBody))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "after-huge-503",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{
							"id": "call-after-huge-503",
							"type": "function",
							"function": {
								"name": "submit_verdict",
								"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"ok\"}"
							}
						}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 90, "completion_tokens": 15, "total_tokens": 105}
			}`))
		}))
		defer srv.Close()

		id := uniqueIdentity("huge-503-retry")
		runner, artifacts, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
		task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook acts."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		if err := runner.ExecuteTask(ctx, &task); err != nil {
			t.Fatalf("ExecuteTask failed on oversized 503 retry: %v", err)
		}
		if hits.Load() != 2 || artifacts.verdictPuts != 1 {
			t.Fatalf("hits=%d verdicts=%d, want 2 and 1", hits.Load(), artifacts.verdictPuts)
		}
		events := readSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(events) != 2 {
			t.Fatalf("spend events = %d, want 2", len(events))
		}
		if events[0].Status != "error" || events[0].Attempt != 1 || events[0].Error == "" || len(events[0].Error) > 256 {
			t.Fatalf("event[0] = %+v, want bounded error attempt=1 (<=256 bytes)", events[0])
		}
		if events[1].Status != "ok" || events[1].Attempt != 2 || events[1].TotalTokens != 105 {
			t.Fatalf("event[1] = %+v, want ok attempt=2 total_tokens=105", events[1])
		}
	})

	t.Run("terminal 1100 KiB HTTP 400 publishes bounded spend and LoopFailedEvent and acks delivery", func(t *testing.T) {
		var hits atomic.Int32
		huge400 := `{"error":{"message":"` + strings.Repeat("B", 1100*1024) + `"}}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(huge400))
		}))
		defer srv.Close()

		id := uniqueIdentity("huge-400-term")
		runner, artifacts, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, id.TurnEntityID)
		task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook acts."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		encoded, err := json.Marshal(message.NewBaseMessage(task.Schema(), &task, "test"))
		if err != nil {
			t.Fatalf("marshal task: %v", err)
		}
		if err := runner.HandleTask(ctx, encoded); err != nil {
			t.Fatalf("HandleTask on terminal 1100 KiB HTTP 400 = %v, want nil (Ack)", err)
		}
		if hits.Load() != 1 || artifacts.verdictPuts != 0 {
			t.Fatalf("hits=%d verdicts=%d, want 1 and 0", hits.Load(), artifacts.verdictPuts)
		}
		events := readSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(events) != 1 || events[0].Status != "error" || events[0].Error == "" || len(events[0].Error) > 256 {
			t.Fatalf("spend events = %+v, want 1 bounded error spend (<=256 bytes)", events)
		}

		stream, err := seClient.GetStream(ctx, persona.TaskStream)
		if err != nil {
			t.Fatalf("GetStream: %v", err)
		}
		cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
			FilterSubject: persona.LoopFailedSubjectPrefix + "*",
			AckPolicy:     jetstream.AckNonePolicy,
			DeliverPolicy: jetstream.DeliverAllPolicy,
		})
		if err != nil {
			t.Fatalf("CreateOrUpdateConsumer: %v", err)
		}
		var failedEv *payload.LoopFailedEvent
		for {
			batch, err := cons.FetchNoWait(100)
			if err != nil {
				t.Fatalf("FetchNoWait: %v", err)
			}
			n := 0
			for msg := range batch.Messages() {
				n++
				dec, decErr := decoder.Decode(msg.Data())
				if decErr != nil {
					t.Fatalf("decode failed event: %v", decErr)
				}
				if ev, ok := dec.Payload().(*payload.LoopFailedEvent); ok && ev.TaskID == task.TaskID {
					failedEv = ev
				}
			}
			if n == 0 {
				break
			}
		}
		if failedEv == nil {
			t.Fatalf("expected LoopFailedEvent for task %s, found none", task.TaskID)
		}
		if failedEv.Reason != persona.FailureReasonModelError || failedEv.Error == "" || len(failedEv.Error) > 256 {
			t.Fatalf("LoopFailedEvent = %+v, want reason=%s with bounded error (<=256 bytes)",
				failedEv, persona.FailureReasonModelError)
		}
	})
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_PendingSlotAdmissionCapAndTaskDigestBinding(t *testing.T) {
	ctx := t.Context()
	seClient, decoder, store := setupRunnerInfra(t, "cap-bind-world")
	if err := store.Upsert(ctx, &persona.Record{
		ID: "cap-bind-world/narr", Category: 100, Priority: 10, Roles: []string{"narrator"}, Content: "Narrate.",
	}); err != nil {
		t.Fatalf("Upsert narrator: %v", err)
	}

	js, err := seClient.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	stream, err := seClient.GetStream(ctx, persona.TaskStream)
	if err != nil {
		t.Fatalf("GetStream: %v", err)
	}
	origCfg := stream.CachedInfo().Config
	setSpendEnabled := func(enabled bool) {
		cfg := origCfg
		if !enabled {
			cfg.Subjects = []string{"agent.task.*", "agent.failed.*"}
		}
		if _, err := js.UpdateStream(ctx, cfg); err != nil {
			t.Fatalf("UpdateStream(enabled=%v): %v", enabled, err)
		}
	}
	t.Cleanup(func() {
		_, _ = js.UpdateStream(context.Background(), origCfg)
	})

	t.Run("fixed pending slot cap refuses new tasks including overlapping last-slot admissions and recovers capacity on drain", func(t *testing.T) {
		var hits atomic.Int32
		gateEntered := make(chan struct{}, 1)
		gateRelease := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := hits.Add(1)
			if n == 2 {
				select {
				case gateEntered <- struct{}{}:
				default:
				}
				<-gateRelease
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "cap-resp",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{
							"id": "call-cap",
							"type": "function",
							"function": {
								"name": "submit_verdict",
								"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"cap ok\"}"
							}
						}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 50, "completion_tokens": 10, "total_tokens": 60}
			}`))
		}))
		defer srv.Close()

		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock-adj": mockmodel.EndpointConfig(srv.URL, "mock-adj"),
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityAdjudication: {Preferred: []string{"mock-adj"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock-adj"},
		}
		j := &journal{}
		artifacts := newFakeArtifacts(j)
		fakeG := newFakeGraph(j)
		ids := []persona.Identity{uniqueIdentity("cap-1"), uniqueIdentity("cap-2"), uniqueIdentity("cap-3")}
		for _, id := range ids {
			seedTurnEntity(fakeG, id.TurnEntityID)
		}
		tools := persona.NewToolRegistry()
		if err := persona.RegisterTools(tools, persona.DefaultVerdictContract(), artifacts, fakeG); err != nil {
			t.Fatalf("RegisterTools: %v", err)
		}
		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch:        mustKVDispatchStore(t, seClient, "spend-world"),
			MaxPendingTurns: 2,
			ModelClientFactory: func(r *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
				return modelwire.NewClient(r, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}

		tasks := make([]payload.TaskMessage, len(ids))
		for i, id := range ids {
			tk, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook acts."})
			if err != nil {
				t.Fatalf("Task %d: %v", i, err)
			}
			tasks[i] = tk
		}

		// Refuse spend: task 1 occupies slot 1/2.
		setSpendEnabled(false)
		if err := runner.ExecuteTask(ctx, &tasks[0]); err == nil {
			t.Fatal("expected task 1 to fail on spend refusal")
		}

		// Task 2 enters slot 2/2 and pauses in-flight; concurrent task 3 MUST be
		// refused BEFORE inference (0 HTTP calls) with ErrPendingCapacityFull.
		errCh := make(chan error, 1)
		go func() {
			errCh <- runner.ExecuteTask(ctx, &tasks[1])
		}()
		<-gateEntered
		if err := runner.ExecuteTask(ctx, &tasks[2]); !errors.Is(err, persona.ErrPendingCapacityFull) {
			t.Fatalf("overlapping task 3 err = %v, want ErrPendingCapacityFull", err)
		}
		close(gateRelease)
		if err := <-errCh; err == nil {
			t.Fatal("expected task 2 to fail on spend refusal")
		}
		if hits.Load() != 2 {
			t.Fatalf("HTTP hits at capacity = %d, want 2 (refused task 3 must make 0 calls)", hits.Load())
		}

		// Restore spend, drain retained task 1 at capacity (0 extra HTTP calls), then admit task 3!
		setSpendEnabled(true)
		if err := runner.ExecuteTask(ctx, &tasks[0]); err != nil {
			t.Fatalf("drain task 1 at capacity: %v", err)
		}
		if hits.Load() != 2 || artifacts.verdictPuts != 1 {
			t.Fatalf("after drain task 1: hits=%d puts=%d, want 2 and 1", hits.Load(), artifacts.verdictPuts)
		}
		if err := runner.ExecuteTask(ctx, &tasks[2]); err != nil {
			t.Fatalf("task 3 after slot freed: %v", err)
		}
		if hits.Load() != 3 || artifacts.verdictPuts != 2 {
			t.Fatalf("after task 3: hits=%d puts=%d, want 3 and 2", hits.Load(), artifacts.verdictPuts)
		}
		// Drain task 2 as well so zero slots remain.
		if err := runner.ExecuteTask(ctx, &tasks[1]); err != nil {
			t.Fatalf("drain task 2: %v", err)
		}
		if hits.Load() != 3 || artifacts.verdictPuts != 3 {
			t.Fatalf("after drain task 2: hits=%d puts=%d, want 3 and 3", hits.Load(), artifacts.verdictPuts)
		}
	})

	t.Run("conflicting metadata or alternate valid role delivery is termed while exact redelivery completes once", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "bound-resp",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{
							"id": "call-bound",
							"type": "function",
							"function": {
								"name": "submit_verdict",
								"arguments": "{\"scalars\":{\"plausibility\":\"certain\",\"risk\":\"none\",\"consequence\":\"none\",\"requires_roll\":false},\"bands\":{\"auto\":[]},\"rationale\":\"bound ok\"}"
							}
						}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 80, "completion_tokens": 15, "total_tokens": 95}
			}`))
		}))
		defer srv.Close()

		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock": mockmodel.EndpointConfig(srv.URL, "mock"),
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityAdjudication: {Preferred: []string{"mock"}, RequiresTools: true},
				persona.CapabilityNarration:    {Preferred: []string{"mock"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock"},
		}
		origID := uniqueIdentity("bind-orig")
		altID := uniqueIdentity("bind-alt")
		j := &journal{}
		artifacts := newFakeArtifacts(j)
		fakeG := newFakeGraph(j)
		seedTurnEntity(fakeG, origID.TurnEntityID)
		seedTurnEntity(fakeG, altID.TurnEntityID)
		tools := persona.NewToolRegistry()
		if err := persona.RegisterTools(tools, persona.DefaultVerdictContract(), artifacts, fakeG); err != nil {
			t.Fatalf("RegisterTools: %v", err)
		}
		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch: mustKVDispatchStore(t, seClient, "spend-world"),
			ModelClientFactory: func(r *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
				return modelwire.NewClient(r, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}

		origTask, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: origID, Prompt: "Rook opens the gate."})
		if err != nil {
			t.Fatalf("origTask: %v", err)
		}
		// Buffer origTask during spend outage.
		setSpendEnabled(false)
		if err := runner.ExecuteTask(ctx, &origTask); err == nil {
			t.Fatal("expected origTask to fail during spend outage")
		}
		setSpendEnabled(true)

		// Conflict 1: same TaskID, valid adjudicator role, different turn/entity metadata -> Term, zero side effects.
		altMetaTask, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: altID, Prompt: "Rook opens the gate."})
		if err != nil {
			t.Fatalf("altMetaTask: %v", err)
		}
		altMetaTask.TaskID = origTask.TaskID
		err = runner.ExecuteTask(ctx, &altMetaTask)
		var permErr *natsclient.PermanentDeliveryError
		if !errors.As(err, &permErr) {
			t.Fatalf("conflicting metadata err = %v, want PermanentDeliveryError", err)
		}

		// Conflict 2: same TaskID, valid alternate narrator role/tool pair -> Term, zero side effects.
		altRoleTask, err := persona.Narrator().Task(persona.TaskRequest{
			Identity: origID, Band: vocabulary.BandAuto, Prompt: "Rook opens the gate.",
		})
		if err != nil {
			t.Fatalf("altRoleTask: %v", err)
		}
		altRoleTask.TaskID = origTask.TaskID
		err = runner.ExecuteTask(ctx, &altRoleTask)
		if !errors.As(err, &permErr) {
			t.Fatalf("conflicting role/tool err = %v, want PermanentDeliveryError", err)
		}

		if hits.Load() != 1 || artifacts.verdictPuts != 0 || artifacts.narrationPuts != 0 {
			t.Fatalf("conflicts caused side effects: hits=%d verdicts=%d narrations=%d",
				hits.Load(), artifacts.verdictPuts, artifacts.narrationPuts)
		}
		if events := readSpendEventsForTask(t, ctx, seClient, decoder, origTask.TaskID); len(events) != 0 {
			t.Fatalf("conflicts flushed %d spend events, want 0", len(events))
		}

		// Exact redelivery completes once for the original turn with 0 extra HTTP calls.
		if err := runner.ExecuteTask(ctx, &origTask); err != nil {
			t.Fatalf("exact redelivery failed: %v", err)
		}
		if hits.Load() != 1 || artifacts.verdictPuts != 1 {
			t.Fatalf("after exact redelivery: hits=%d verdicts=%d, want 1 and 1", hits.Load(), artifacts.verdictPuts)
		}
		events := readSpendEventsForTask(t, ctx, seClient, decoder, origTask.TaskID)
		if len(events) != 1 || events[0].Role != string(persona.RoleAdjudicator) || events[0].TurnID != origID.TurnID {
			t.Fatalf("recovered spend = %+v, want 1 adjudicator spend for turn %s", events, origID.TurnID)
		}
	})
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_AppliesTimeoutPerModelCallAndRedeliversOnParentCancel(t *testing.T) {
	ctx := t.Context()
	seClient, decoder, store := setupRunnerInfra(t, "timeout-world")

	models := &model.Registry{
		Endpoints: map[string]*model.EndpointConfig{
			"mock-adj": {Provider: "openai", URL: "http://127.0.0.1:1/v1", Model: "mock-adj", SupportsTools: true},
		},
		Capabilities: map[string]*model.CapabilityConfig{
			persona.CapabilityAdjudication: {Preferred: []string{"mock-adj"}, RequiresTools: true},
		},
		Defaults: model.DefaultsConfig{Model: "mock-adj"},
	}

	t.Run("two consecutive 60ms calls succeed under 90ms per-call timeout", func(t *testing.T) {
		var calls atomic.Int32
		fakeClient := chatClientFunc(func(callCtx context.Context, _ modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
			n := calls.Add(1)
			select {
			case <-time.After(60 * time.Millisecond):
			case <-callCtx.Done():
				return nil, callCtx.Err()
			}
			args := `{"scalars":{"plausibility":"vibes","risk":"none","consequence":"none","requires_roll":false},"bands":{"auto":[]},"rationale":"bad"}`
			if n == 2 {
				args = `{"scalars":{"plausibility":"certain","risk":"none","consequence":"none","requires_roll":false},"bands":{"auto":[]},"rationale":"ok"}`
			}
			return &modelwire.ChatCompletionResponse{
				Choices: []modelwire.Choice{{
					Message: &modelwire.Message{
						Role: "assistant",
						ToolCalls: []modelwire.ToolCall{{
							ID:       "tc",
							Type:     "function",
							Function: modelwire.Function{Name: persona.VerdictToolName, Arguments: args},
						}},
					},
					FinishReason: "tool_calls",
				}},
			}, nil
		})

		id := uniqueIdentity("per-call-ok")
		j := &journal{}
		artifacts := newFakeArtifacts(j)
		fakeG := newFakeGraph(j)
		seedTurnEntity(fakeG, id.TurnEntityID)
		tools := persona.NewToolRegistry()
		if err := persona.RegisterTools(tools, persona.DefaultVerdictContract(), artifacts, fakeG); err != nil {
			t.Fatalf("RegisterTools: %v", err)
		}
		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch: mustKVDispatchStore(t, seClient, "timeout-world"),
			ModelClientFactory: func(*model.ResolvedEndpoint, *model.EndpointConfig) (persona.ChatClient, error) {
				return fakeClient, nil
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}

		task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook acts."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		task.Timeout = "90ms"
		if err := runner.ExecuteTask(ctx, &task); err != nil {
			t.Fatalf("ExecuteTask: %v", err)
		}
		if calls.Load() != 2 || artifacts.verdictPuts != 1 {
			t.Fatalf("calls=%d puts=%d, want 2 and 1", calls.Load(), artifacts.verdictPuts)
		}
	})

	t.Run("parent cancellation returns error for redelivery without LoopFailedEvent", func(t *testing.T) {
		parentCtx, cancelParent := context.WithCancel(ctx)
		fakeClient := chatClientFunc(func(callCtx context.Context, _ modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
			cancelParent()
			<-callCtx.Done()
			return nil, callCtx.Err()
		})
		j := &journal{}
		tools := persona.NewToolRegistry()
		if err := persona.RegisterTools(tools, persona.DefaultVerdictContract(), newFakeArtifacts(j), newFakeGraph(j)); err != nil {
			t.Fatalf("RegisterTools: %v", err)
		}
		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch: mustKVDispatchStore(t, seClient, "timeout-world"),
			ModelClientFactory: func(*model.ResolvedEndpoint, *model.EndpointConfig) (persona.ChatClient, error) {
				return fakeClient, nil
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		id := uniqueIdentity("parent-cancel")
		task, err := persona.Adjudicator().Task(persona.TaskRequest{Identity: id, Prompt: "Rook acts."})
		if err != nil {
			t.Fatalf("Task: %v", err)
		}
		task.Timeout = "5s"
		err = runner.ExecuteTask(parentCtx, &task)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ExecuteTask err = %v, want context.Canceled", err)
		}
	})
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_EnforcesSingleRoleToolBoundaryOnDecodedDelivery(t *testing.T) {
	ctx := t.Context()
	seClient, decoder, store := setupRunnerInfra(t, "boundary-world")

	var providerHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		providerHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	runner, _, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, testIdentity().TurnEntityID)
	verdictDef := persona.Adjudicator().Tool
	narrationDef := persona.Narrator().Tool
	budget := 2

	cases := []struct {
		name string
		task payload.TaskMessage
	}{
		{
			name: "zero tools",
			task: payload.TaskMessage{
				TaskID: "bad-zero", Role: string(persona.RoleAdjudicator), Model: persona.CapabilityAdjudication,
				Prompt: "hi", Tools: nil, MaxIterations: &budget,
			},
		},
		{
			name: "multiple registered tools",
			task: payload.TaskMessage{
				TaskID: "bad-multi", Role: string(persona.RoleAdjudicator), Model: persona.CapabilityAdjudication,
				Prompt: "hi", Tools: []payload.ToolDefinition{verdictDef, narrationDef}, MaxIterations: &budget,
			},
		},
		{
			name: "wrong-role tool",
			task: payload.TaskMessage{
				TaskID: "bad-role", Role: string(persona.RoleNarrator), Model: persona.CapabilityNarration,
				Prompt: "hi", Tools: []payload.ToolDefinition{verdictDef}, MaxIterations: &budget,
			},
		},
		{
			name: "mismatched tool_choice",
			task: payload.TaskMessage{
				TaskID: "bad-choice", Role: string(persona.RoleAdjudicator), Model: persona.CapabilityAdjudication,
				Prompt: "hi", Tools: []payload.ToolDefinition{verdictDef},
				ToolChoice:    &payload.ToolChoice{Mode: "function", FunctionName: persona.NarrationToolName},
				MaxIterations: &budget,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Build a raw wire envelope directly so invalid payloads reach
			// HandleTask's decode + boundary-validation path as an untrusted
			// NATS message would.
			payloadJSON, err := json.Marshal(&tc.task)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			env := map[string]any{
				"id":      "msg-" + tc.task.TaskID,
				"type":    map[string]any{"domain": payload.Domain, "category": payload.CategoryPersonaTask, "version": payload.SchemaVersion},
				"payload": json.RawMessage(payloadJSON),
				"meta":    map[string]any{"created_at": time.Now().UnixMilli(), "received_at": time.Now().UnixMilli(), "source": "test"},
			}
			raw, err := json.Marshal(env)
			if err != nil {
				t.Fatalf("marshal envelope: %v", err)
			}
			err = runner.HandleTask(ctx, raw)
			var permErr *natsclient.PermanentDeliveryError
			if !errors.As(err, &permErr) {
				t.Fatalf("HandleTask err = %v, want PermanentDeliveryError", err)
			}
		})
	}
	if providerHits.Load() != 0 {
		t.Fatalf("provider received %d calls for invalid tasks, want 0", providerHits.Load())
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_RejectsMissingTurnIdentityWithZeroModelSpendAndPreservesAttribution(t *testing.T) {
	ctx := t.Context()
	seClient, decoder, store := setupRunnerInfra(t, "identity-spend-world")

	var providerHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		providerHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		resp := modelwire.ChatCompletionResponse{
			ID: "chatcmpl-id-guard",
			Choices: []modelwire.Choice{{
				Index:        0,
				FinishReason: "tool_calls",
				Message: &modelwire.Message{
					Role: "assistant",
					ToolCalls: []modelwire.ToolCall{{
						ID:   "call-verdict-1",
						Type: "function",
						Function: modelwire.Function{
							Name: persona.VerdictToolName,
							Arguments: `{"scalars":{"plausibility":"certain","risk":"none","consequence":"none","requires_roll":false},` +
								`"bands":{"auto":[]},"rationale":"clear path"}`,
						},
					}},
				},
			}},
			Usage: &modelwire.Usage{PromptTokens: 12, CompletionTokens: 8, TotalTokens: 20},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	validID := uniqueIdentity("valid-attrib")
	runner, _, _ := newTestAdjudicatorRunner(t, seClient, decoder, store, srv.URL, validID.TurnEntityID)
	budget := persona.AdjudicatorMaxIterations

	badTask := payload.TaskMessage{
		TaskID:        "bad-missing-turn-identity",
		Role:          string(persona.RoleAdjudicator),
		Model:         persona.CapabilityAdjudication,
		Prompt:        "Rook inspects the cellar.",
		Tools:         []payload.ToolDefinition{persona.Adjudicator().Tool},
		ToolChoice:    &payload.ToolChoice{Mode: "required"},
		MaxIterations: &budget,
		Timeout:       persona.AdjudicatorTimeout.String(),
		Metadata:      nil,
	}
	payloadJSON, err := json.Marshal(&badTask)
	if err != nil {
		t.Fatalf("marshal bad task: %v", err)
	}
	env := map[string]any{
		"id":      "msg-" + badTask.TaskID,
		"type":    map[string]any{"domain": payload.Domain, "category": payload.CategoryPersonaTask, "version": payload.SchemaVersion},
		"payload": json.RawMessage(payloadJSON),
		"meta":    map[string]any{"created_at": time.Now().UnixMilli(), "received_at": time.Now().UnixMilli(), "source": "test"},
	}
	rawBad, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal bad envelope: %v", err)
	}
	err = runner.HandleTask(ctx, rawBad)
	var permErr *natsclient.PermanentDeliveryError
	if !errors.As(err, &permErr) {
		t.Fatalf("HandleTask(missing identity) err = %v, want PermanentDeliveryError", err)
	}
	if providerHits.Load() != 0 {
		t.Fatalf("providerHits after malformed task = %d, want 0", providerHits.Load())
	}
	if badSpends := readSpendEventsForTask(t, ctx, seClient, decoder, badTask.TaskID); len(badSpends) != 0 {
		t.Fatalf("spend events for malformed task = %d, want 0", len(badSpends))
	}

	// Valid task succeeds and preserves full M7 turn attribution on ModelCallEvent.
	validTask, err := persona.Adjudicator().Task(persona.TaskRequest{
		Identity: validID,
		Prompt:   "Rook opens the shutter.",
	})
	if err != nil {
		t.Fatalf("Spec.Task: %v", err)
	}
	validRaw, err := json.Marshal(message.NewBaseMessage(validTask.Schema(), &validTask, "test"))
	if err != nil {
		t.Fatalf("marshal valid task: %v", err)
	}
	if err := runner.HandleTask(ctx, validRaw); err != nil {
		t.Fatalf("HandleTask(valid) = %v, want nil", err)
	}
	if providerHits.Load() != 1 {
		t.Fatalf("providerHits after valid task = %d, want 1", providerHits.Load())
	}
	spends := readSpendEventsForTask(t, ctx, seClient, decoder, validTask.TaskID)
	if len(spends) != 1 {
		t.Fatalf("spend events for valid task = %d, want 1", len(spends))
	}
	if spends[0].TurnID != validID.TurnID || spends[0].TurnEntityID != validID.TurnEntityID {
		t.Fatalf("spend attribution = (%q, %q), want (%q, %q)",
			spends[0].TurnID, spends[0].TurnEntityID, validID.TurnID, validID.TurnEntityID)
	}
}

type chatClientFunc func(context.Context, modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error)

func (f chatClientFunc) ChatCompletion(ctx context.Context, req modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
	return f(ctx, req)
}

func setupRunnerInfra(t *testing.T, worldNS string) (*natsclient.Client, *message.Decoder, *persona.Store) {
	t.Helper()
	ctx := t.Context()
	seClient := testinfra.Require(t).Client
	if _, err := seClient.EnsureStream(ctx, jetstream.StreamConfig{
		Name:      persona.TaskStream,
		Subjects:  persona.AgentStreamSubjects(),
		Storage:   jetstream.MemoryStorage,
		Retention: jetstream.LimitsPolicy,
		MaxAge:    time.Hour,
		MaxBytes:  16 << 20,
		Discard:   jetstream.DiscardOld,
	}); err != nil {
		t.Fatalf("EnsureStream AGENT: %v", err)
	}
	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatalf("RegisterAllPayloads: %v", err)
	}
	store, err := persona.NewStore(seClient, worldNS)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Upsert(ctx, &persona.Record{
		ID: worldNS + "/adj", Category: 100, Priority: 10, Roles: []string{"adjudicator"}, Content: "Judge fairly.",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	return seClient, message.NewDecoder(reg), store
}

func newTestAdjudicatorRunner(
	t *testing.T,
	seClient *natsclient.Client,
	decoder *message.Decoder,
	store *persona.Store,
	serverURL string,
	turnEntityID string,
) (*persona.Runner, *fakeArtifacts, *fakeGraph) {
	t.Helper()
	models := &model.Registry{
		Endpoints: map[string]*model.EndpointConfig{
			"mock-adj": mockmodel.EndpointConfig(serverURL, "mock-adj"),
		},
		Capabilities: map[string]*model.CapabilityConfig{
			persona.CapabilityAdjudication: {Preferred: []string{"mock-adj"}, RequiresTools: true},
			persona.CapabilityNarration:    {Preferred: []string{"mock-adj"}, RequiresTools: true},
		},
		Defaults: model.DefaultsConfig{Model: "mock-adj"},
	}
	j := &journal{}
	artifacts := newFakeArtifacts(j)
	fakeG := newFakeGraph(j)
	seedTurnEntity(fakeG, turnEntityID)
	tools := persona.NewToolRegistry()
	if err := persona.RegisterTools(tools, persona.DefaultVerdictContract(), artifacts, fakeG); err != nil {
		t.Fatalf("RegisterTools: %v", err)
	}
	runner, err := persona.NewRunner(persona.RunnerConfig{
		Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
		Dispatch: mustKVDispatchStore(t, seClient, "helper-world"),
		ModelClientFactory: func(r *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
			return modelwire.NewClient(r, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	return runner, artifacts, fakeG
}

func seedTurnEntity(g *fakeGraph, entityID string) {
	g.entities[entityID] = &graph.EntityState{
		ID:          entityID,
		MessageType: message.Type{Domain: payload.Domain, Category: payload.CategoryTurnState, Version: "v1"},
	}
}

func uniqueIdentity(suffix string) persona.Identity {
	id := testIdentity()
	id.ActionID = suffix
	id.TurnID = "turn-" + suffix
	id.TurnEntityID = "c360.local.runner-world.engine.turn." + id.TurnID
	return id
}

func readSpendEventsForTask(
	t *testing.T,
	ctx context.Context,
	seClient *natsclient.Client,
	decoder *message.Decoder,
	taskID string,
) []*payload.ModelCallEvent {
	t.Helper()
	stream, err := seClient.GetStream(ctx, persona.TaskStream)
	if err != nil {
		t.Fatalf("GetStream: %v", err)
	}
	cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		FilterSubject: persona.SpendSubjectPrefix + "adjudicator",
		AckPolicy:     jetstream.AckNonePolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateConsumer: %v", err)
	}
	var out []*payload.ModelCallEvent
	for {
		batch, err := cons.FetchNoWait(100)
		if err != nil {
			t.Fatalf("FetchNoWait: %v", err)
		}
		n := 0
		for msg := range batch.Messages() {
			n++
			decoded, decErr := decoder.Decode(msg.Data())
			if decErr != nil {
				t.Fatalf("decode spend: %v", decErr)
			}
			if ev, ok := decoded.Payload().(*payload.ModelCallEvent); ok && ev.TaskID == taskID {
				out = append(out, ev)
			}
		}
		if n == 0 {
			break
		}
	}
	return out
}

func mustKVDispatchStoreWithBlobs(t *testing.T, seClient *natsclient.Client, worldNS string) (*persona.KVDispatchStore, *objectstore.Store) {
	t.Helper()
	sum := sha256.Sum256([]byte(worldNS))
	bucketName := "DISPATCH_" + hex.EncodeToString(sum[:8])
	objStore, err := objectstore.NewStoreWithConfig(t.Context(), seClient, objectstore.Config{
		BucketName:   bucketName,
		InstanceName: bucketName,
	})
	if err != nil {
		t.Fatalf("NewStoreWithConfig(%q): %v", bucketName, err)
	}
	ds, err := persona.NewKVDispatchStore(seClient, worldNS, objStore)
	if err != nil {
		t.Fatalf("NewKVDispatchStore(%q): %v", worldNS, err)
	}
	return ds, objStore
}

func mustKVDispatchStore(t *testing.T, seClient *natsclient.Client, worldNS string) *persona.KVDispatchStore {
	t.Helper()
	ds, _ := mustKVDispatchStoreWithBlobs(t, seClient, worldNS)
	return ds
}

type transientOnceTool struct {
	def      payload.ToolDefinition
	mu       sync.Mutex
	calls    int
	failNext int
}

func (c *transientOnceTool) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{c.def}
}

func (c *transientOnceTool) Execute(_ context.Context, call persona.ToolCall) (persona.ToolResult, error) {
	c.mu.Lock()
	c.calls++
	fail := c.failNext > 0
	if fail {
		c.failNext--
	}
	c.mu.Unlock()
	if fail {
		return persona.ToolResult{
			CallID: call.ID, Name: call.Name, Error: "transient graph failure", ErrorKind: persona.ToolErrorNetwork,
		}, errors.New("transient graph failure")
	}
	return persona.ToolResult{CallID: call.ID, Name: call.Name, Content: `{"ok":true}`, StopLoop: true}, nil
}

func (c *transientOnceTool) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func readCompanionSpendEventsForTask(
	t *testing.T,
	ctx context.Context,
	seClient *natsclient.Client,
	decoder *message.Decoder,
	taskID string,
) []*payload.ModelCallEvent {
	t.Helper()
	stream, err := seClient.GetStream(ctx, persona.TaskStream)
	if err != nil {
		t.Fatalf("GetStream: %v", err)
	}
	cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		FilterSubject: persona.SpendSubjectPrefix + string(persona.RoleCompanion),
		AckPolicy:     jetstream.AckNonePolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateConsumer: %v", err)
	}
	var out []*payload.ModelCallEvent
	for {
		batch, err := cons.FetchNoWait(100)
		if err != nil {
			t.Fatalf("FetchNoWait: %v", err)
		}
		n := 0
		for msg := range batch.Messages() {
			n++
			decoded, decErr := decoder.Decode(msg.Data())
			if decErr != nil {
				t.Fatalf("decode spend: %v", decErr)
			}
			if ev, ok := decoded.Payload().(*payload.ModelCallEvent); ok && ev.TaskID == taskID {
				out = append(out, ev)
			}
		}
		if n == 0 {
			break
		}
	}
	return out
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CompanionKVDispatchFencing_CrashRecoveryAndRedirectNoReplay(t *testing.T) {
	ctx := t.Context()
	const worldNS = "comp-fence-world"
	seClient, decoder, store := setupRunnerInfra(t, worldNS)
	if err := store.Upsert(ctx, &persona.Record{
		ID: worldNS + "/comp", Category: 100, Priority: 10, Roles: []string{"companion"}, Content: "Assist Rowan.",
	}); err != nil {
		t.Fatalf("Upsert companion prompt: %v", err)
	}
	dispatch := mustKVDispatchStore(t, seClient, worldNS)

	newCompanionTask := func(suffix string, resumeAttempt int) *payload.TaskMessage {
		t.Helper()
		actionID := "act-cf-" + suffix
		turnID := payload.TurnIDForAction(actionID)
		task, err := persona.Companion().Task(persona.TaskRequest{
			Identity: persona.Identity{
				TurnID:       turnID,
				TurnEntityID: "c360.dep1." + worldNS + ".engine.turn." + turnID,
				ActionID:     actionID,
				SceneID:      "c360.dep1." + worldNS + ".world.location.gatehouse",
				ContextRef:   "c360.dep1." + worldNS + ".mystery.case.bellweather",
				PlayerID:     "c360.dep1." + worldNS + ".world.player.rowan",
				CompanionID:  "c360.dep1." + worldNS + ".world.character.kit",
				BondID:       "c360.dep1." + worldNS + ".companion.companion-bond.rowan-kit",
			},
			Prompt:        "Kit evaluates whether to warn Rowan.",
			ResumeAttempt: resumeAttempt,
		})
		if err != nil {
			t.Fatalf("Companion.Task: %v", err)
		}
		return &task
	}

	newRunner := func(srvURL string, tool persona.ToolExecutor, clock func() time.Time) *persona.Runner {
		t.Helper()
		tools := persona.NewToolRegistry()
		if err := tools.RegisterExecutor(tool); err != nil {
			t.Fatalf("RegisterExecutor: %v", err)
		}
		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock-comp": {Provider: "openai", URL: srvURL + "/v1", Model: "mock-comp", SupportsTools: true},
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityCompanion: {Preferred: []string{"mock-comp"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock-comp"},
		}
		r, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch: dispatch, Clock: clock,
			ModelClientFactory: func(res *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
				return modelwire.NewClient(res, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		return r
	}

	toolSuccessBody := []byte(fmt.Sprintf(`{
		"id": "comp-kv-ok",
		"choices": [{
			"index": 0,
			"message": {
				"role": "assistant",
				"tool_calls": [{
					"id": "tc-kv-1",
					"type": "function",
					"function": {"name": %q, "arguments": "{\"kind\":\"silent\",\"evidence_refs\":[]}"}
				}]
			},
			"finish_reason": "tool_calls"
		}],
		"usage": {"prompt_tokens": 30, "completion_tokens": 8, "total_tokens": 38}
	}`, persona.Companion().Tool.Name))

	t.Run("real KV replays persisted response and deduplicates spend MsgID across restart", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(toolSuccessBody)
		}))
		defer srv.Close()

		tool := &transientOnceTool{def: persona.Companion().Tool, failNext: 1}
		task := newCompanionTask("replay", 1)

		// Runner 1 persists response + spend in real NATS KV, flushes spend, then hits transient tool error.
		r1 := newRunner(srv.URL, tool, nil)
		if err := r1.ExecuteTask(ctx, task); err == nil {
			t.Fatal("expected transient tool error on runner 1")
		}
		// Restarted Runner 2 replays saved response + same spend MsgID/payload from KV; JetStream deduplicates spend.
		r2 := newRunner(srv.URL, tool, nil)
		if err := r2.ExecuteTask(ctx, task); err != nil {
			t.Fatalf("runner 2 replay ExecuteTask: %v", err)
		}
		if posts.Load() != 1 || tool.callCount() != 2 {
			t.Fatalf("posts=%d toolCalls=%d, want 1/2", posts.Load(), tool.callCount())
		}
		spends := readCompanionSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(spends) != 1 || spends[0].Status != "ok" || spends[0].TotalTokens != 38 {
			t.Fatalf("deduplicated AGENT spend events = %+v, want 1 ok event (38 tokens)", spends)
		}
		rec, _, err := dispatch.Get(ctx, task.TaskID)
		if err != nil || rec.State != persona.DispatchStateCompleted {
			t.Fatalf("final KV record = %+v err=%v, want Completed", rec, err)
		}
	})

	t.Run("real KV blocks 307 redirect replay across both routes and redelivery", func(t *testing.T) {
		var totalPOSTs, redirectPOSTs atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				totalPOSTs.Add(1)
			}
			if r.URL.Path == "/v1/chat/completions" {
				w.Header().Set("Location", "/alt/chat/completions")
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			redirectPOSTs.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(toolSuccessBody)
		}))
		defer srv.Close()

		tool := &transientOnceTool{def: persona.Companion().Tool}
		task := newCompanionTask("redir-307", 0)
		if err := newRunner(srv.URL, tool, nil).ExecuteTask(ctx, task); err != nil {
			t.Fatalf("runner 1 ExecuteTask: %v", err)
		}
		if err := newRunner(srv.URL, tool, nil).ExecuteTask(ctx, task); err != nil {
			t.Fatalf("runner 2 redelivery ExecuteTask: %v", err)
		}
		if totalPOSTs.Load() != 1 || redirectPOSTs.Load() != 0 {
			t.Fatalf("POSTs total=%d redirect=%d, want 1/0", totalPOSTs.Load(), redirectPOSTs.Load())
		}
	})

	t.Run("real KV abandoned reservation recovers indeterminate without resending", func(t *testing.T) {
		var posts atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			close(entered)
			<-release
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		defer releaseServer()

		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		tool := &transientOnceTool{def: persona.Companion().Tool}
		task := newCompanionTask("abandoned", 0)
		r1 := newRunner(srv.URL, tool, clock)
		callCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- r1.ExecuteTask(callCtx, task) }()
		<-entered
		cancel()
		releaseServer()
		if err := <-done; err == nil {
			t.Fatal("expected cancelled mid-flight send to return error")
		}

		// Active lease blocks concurrent runner2 takeover.
		r2 := newRunner(srv.URL, tool, clock)
		if err := r2.ExecuteTask(ctx, task); !errors.Is(err, persona.ErrDispatchActive) {
			t.Fatalf("active-lease recovery err = %v, want ErrDispatchActive", err)
		}

		// After lease expiry, runner2 marks indeterminate and exits bounded failure with 0 extra POSTs.
		clockMu.Lock()
		now = now.Add(persona.CompanionTimeout + persona.DispatchPersistMargin + time.Second)
		clockMu.Unlock()
		if err := r2.ExecuteTask(ctx, task); err != nil {
			t.Fatalf("post-expiry recovery ExecuteTask: %v", err)
		}
		if posts.Load() != 1 || tool.callCount() != 0 {
			t.Fatalf("posts=%d toolCalls=%d, want 1/0", posts.Load(), tool.callCount())
		}
		spends := readCompanionSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(spends) != 1 || spends[0].Status != "indeterminate" {
			t.Fatalf("abandoned recovery spend = %+v, want 1 indeterminate event", spends)
		}
	})

	t.Run("real KV persists >1 MiB valid response with large prompt overhead and replays cleanly", func(t *testing.T) {
		var posts atomic.Int32
		largeAssistantProse := strings.Repeat("companion-prose-padding-", 60000) // ~1.44 MiB (> NATS 1 MiB KV limit)
		largeBody, err := json.Marshal(map[string]any{
			"id": "comp-kv-large-ok",
			"choices": []map[string]any{{
				"index":         0,
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role":    "assistant",
					"content": largeAssistantProse,
					"tool_calls": []map[string]any{{
						"id":   "tc-kv-large",
						"type": "function",
						"function": map[string]any{
							"name":      persona.Companion().Tool.Name,
							"arguments": `{"kind":"silent","evidence_refs":[]}`,
						},
					}},
				},
			}},
			"usage": map[string]any{"prompt_tokens": 5000, "completion_tokens": 1200, "total_tokens": 6200},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(largeBody) <= 1024*1024 {
			t.Fatalf("fixture HTTP response len = %d, want > 1 MiB", len(largeBody))
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(largeBody)
		}))
		defer srv.Close()

		tool := &transientOnceTool{def: persona.Companion().Tool, failNext: 1}
		task := newCompanionTask("large-resp", 0)
		// Realistic large prompt overhead (> 128 KiB) alongside > 1 MiB HTTP response.
		task.Prompt = "Kit evaluates: " + strings.Repeat("scene-context-block ", 8000)

		// Runner 1 persists compact outcome to real NATS 2.15.3 KV, flushes spend, hits transient tool error.
		r1 := newRunner(srv.URL, tool, nil)
		if err := r1.ExecuteTask(ctx, task); err == nil {
			t.Fatal("expected transient tool error on runner 1")
		}
		// Restarted Runner 2 replays from real NATS KV without a second POST.
		r2 := newRunner(srv.URL, tool, nil)
		if err := r2.ExecuteTask(ctx, task); err != nil {
			t.Fatalf("runner 2 replay ExecuteTask: %v", err)
		}
		if posts.Load() != 1 || tool.callCount() != 2 {
			t.Fatalf("posts=%d toolCalls=%d, want 1/2", posts.Load(), tool.callCount())
		}
		spends := readCompanionSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(spends) != 1 || spends[0].Status != "ok" || spends[0].TotalTokens != 6200 {
			t.Fatalf("deduplicated AGENT spend events = %+v, want 1 ok event (6200 tokens)", spends)
		}
		rec, _, err := dispatch.Get(ctx, task.TaskID)
		if err != nil || rec.State != persona.DispatchStateCompleted {
			t.Fatalf("final KV record = %+v err=%v, want Completed", rec, err)
		}
	})

	t.Run("fresh restarted runner refuses alternate role reusing durable companion TaskID", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(toolSuccessBody)
		}))
		defer srv.Close()

		tool := &transientOnceTool{def: persona.Companion().Tool}
		compTask := newCompanionTask("alt-role-restart", 0)
		if err := newRunner(srv.URL, tool, nil).ExecuteTask(ctx, compTask); err != nil {
			t.Fatalf("initial companion ExecuteTask: %v", err)
		}
		if posts.Load() != 1 {
			t.Fatalf("initial companion posts = %d, want 1", posts.Load())
		}

		// Fresh restarted runner with adjudicator & narrator capabilities + tools.
		tools := persona.NewToolRegistry()
		adjTool := &transientOnceTool{def: persona.Adjudicator().Tool}
		narrTool := &transientOnceTool{def: persona.Narrator().Tool}
		if err := tools.RegisterExecutor(adjTool); err != nil {
			t.Fatal(err)
		}
		if err := tools.RegisterExecutor(narrTool); err != nil {
			t.Fatal(err)
		}
		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock": {Provider: "openai", URL: srv.URL + "/v1", Model: "mock", SupportsTools: true},
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityAdjudication: {Preferred: []string{"mock"}, RequiresTools: true},
				persona.CapabilityNarration:    {Preferred: []string{"mock"}, RequiresTools: true},
				persona.CapabilityCompanion:    {Preferred: []string{"mock"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock"},
		}
		freshRunner, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch: dispatch,
			ModelClientFactory: func(res *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
				return modelwire.NewClient(res, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		altID := uniqueIdentity("alt-role-reuse")
		narrTask, err := persona.Narrator().Task(persona.TaskRequest{
			Identity: altID, Band: vocabulary.BandAuto, Prompt: "Narrate.",
		})
		if err != nil {
			t.Fatal(err)
		}
		narrTask.TaskID = compTask.TaskID
		adjTask, err := persona.Adjudicator().Task(persona.TaskRequest{
			Identity: altID, Prompt: "Judge.",
		})
		if err != nil {
			t.Fatal(err)
		}
		adjTask.TaskID = compTask.TaskID

		for _, alt := range []*payload.TaskMessage{&narrTask, &adjTask} {
			err := freshRunner.ExecuteTask(ctx, alt)
			var permErr *natsclient.PermanentDeliveryError
			if !errors.As(err, &permErr) {
				t.Fatalf("role %s reusing companion TaskID err = %v, want PermanentDeliveryError", alt.Role, err)
			}
		}
		if posts.Load() != 1 || adjTool.callCount() != 0 || narrTool.callCount() != 0 {
			t.Fatalf("alternate role after restart incurred side effects: posts=%d adj=%d narr=%d",
				posts.Load(), adjTool.callCount(), narrTool.callCount())
		}
		if adjSpends := readSpendEventsForTask(t, ctx, seClient, decoder, compTask.TaskID); len(adjSpends) != 0 {
			t.Fatalf("adjudicator spend events for companion TaskID = %d, want 0", len(adjSpends))
		}
	})
}

func readLoopFailedEventsForTask(
	t *testing.T,
	ctx context.Context,
	seClient *natsclient.Client,
	decoder *message.Decoder,
	taskID string,
) []*payload.LoopFailedEvent {
	t.Helper()
	stream, err := seClient.GetStream(ctx, persona.TaskStream)
	if err != nil {
		t.Fatalf("GetStream: %v", err)
	}
	cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		FilterSubject: persona.LoopFailedSubjectPrefix + "*",
		AckPolicy:     jetstream.AckNonePolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateConsumer: %v", err)
	}
	var out []*payload.LoopFailedEvent
	for {
		batch, err := cons.FetchNoWait(100)
		if err != nil {
			t.Fatalf("FetchNoWait: %v", err)
		}
		n := 0
		for msg := range batch.Messages() {
			n++
			decoded, decErr := decoder.Decode(msg.Data())
			if decErr != nil {
				t.Fatalf("decode loop failed: %v", decErr)
			}
			if ev, ok := decoded.Payload().(*payload.LoopFailedEvent); ok && ev.TaskID == taskID {
				out = append(out, ev)
			}
		}
		if n == 0 {
			break
		}
	}
	return out
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CompanionKVDispatchFencing_WireEdgeCasesAndNonKVTaskIDs(t *testing.T) {
	ctx := t.Context()
	const worldNS = "comp-wire-edge-world"
	seClient, decoder, store := setupRunnerInfra(t, worldNS)
	for _, rec := range []*persona.Record{
		{ID: worldNS + "/comp", Category: 100, Priority: 10, Roles: []string{"companion"}, Content: "Assist Rowan."},
		{ID: worldNS + "/narr", Category: 100, Priority: 10, Roles: []string{"narrator"}, Content: "Narrate clearly."},
	} {
		if err := store.Upsert(ctx, rec); err != nil {
			t.Fatalf("Upsert %s: %v", rec.ID, err)
		}
	}
	dispatch := mustKVDispatchStore(t, seClient, worldNS)

	newCompanionTask := func(suffix, overrideTaskID string) *payload.TaskMessage {
		t.Helper()
		actionID := "act-we-" + suffix
		turnID := payload.TurnIDForAction(actionID)
		task, err := persona.Companion().Task(persona.TaskRequest{
			Identity: persona.Identity{
				TurnID:       turnID,
				TurnEntityID: "c360.dep1." + worldNS + ".engine.turn." + turnID,
				ActionID:     actionID,
				SceneID:      "c360.dep1." + worldNS + ".world.location.gatehouse",
				ContextRef:   "c360.dep1." + worldNS + ".mystery.case.bellweather",
				PlayerID:     "c360.dep1." + worldNS + ".world.player.rowan",
				CompanionID:  "c360.dep1." + worldNS + ".world.character.kit",
				BondID:       "c360.dep1." + worldNS + ".companion.companion-bond.rowan-kit",
			},
			Prompt: "Kit evaluates whether to warn Rowan.",
		})
		if err != nil {
			t.Fatalf("Companion.Task: %v", err)
		}
		if overrideTaskID != "" {
			task.TaskID = overrideTaskID
		}
		return &task
	}

	newMultiRoleRunner := func(srvURL string, extraTools ...persona.ToolExecutor) *persona.Runner {
		t.Helper()
		tools := persona.NewToolRegistry()
		for _, tool := range extraTools {
			if err := tools.RegisterExecutor(tool); err != nil {
				t.Fatalf("RegisterExecutor: %v", err)
			}
		}
		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock": {Provider: "openai", URL: srvURL + "/v1", Model: "mock", SupportsTools: true},
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityCompanion:    {Preferred: []string{"mock"}, RequiresTools: true},
				persona.CapabilityAdjudication: {Preferred: []string{"mock"}, RequiresTools: true},
				persona.CapabilityNarration:    {Preferred: []string{"mock"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock"},
		}
		r, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch: dispatch,
			ModelClientFactory: func(res *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
				return modelwire.NewClient(res, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		return r
	}

	t.Run("600 KiB HTTP 400 body persists bounded CallErr and replays as model_error without indeterminate", func(t *testing.T) {
		var posts atomic.Int32
		errBody := strings.Repeat("bad-request-detail-", 33000) // ~627 KiB (> 600 KiB)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(errBody))
		}))
		defer srv.Close()

		tool := &transientOnceTool{def: persona.Companion().Tool}
		task := newCompanionTask("http-400-600k", "")
		if err := newMultiRoleRunner(srv.URL, tool).ExecuteTask(ctx, task); err != nil {
			t.Fatalf("runner 1 ExecuteTask on 600 KiB 400: %v", err)
		}
		// Fresh runner replay on Completed record is a zero-POST no-op.
		if err := newMultiRoleRunner(srv.URL, tool).ExecuteTask(ctx, task); err != nil {
			t.Fatalf("runner 2 redelivery ExecuteTask: %v", err)
		}
		if posts.Load() != 1 || tool.callCount() != 0 {
			t.Fatalf("posts=%d toolCalls=%d, want 1/0", posts.Load(), tool.callCount())
		}
		spends := readCompanionSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(spends) != 1 || spends[0].Status != "error" {
			t.Fatalf("spends = %+v, want 1 error spend (never indeterminate)", spends)
		}
		fails := readLoopFailedEventsForTask(t, ctx, seClient, decoder, task.TaskID)
		if len(fails) != 1 || fails[0].Reason != persona.FailureReasonModelError {
			t.Fatalf("LoopFailedEvents = %+v, want 1 model_error failure", fails)
		}
		rec, _, err := dispatch.Get(ctx, task.TaskID)
		if err != nil || rec.State != persona.DispatchStateCompleted {
			t.Fatalf("final KV record = %+v err=%v, want Completed", rec, err)
		}
	})

	t.Run("600 KiB Gemini extra_content and 600 KiB JSON whitespace both persist and replay valid tool calls", func(t *testing.T) {
		cases := []struct {
			name   string
			suffix string
			body   []byte
		}{
			{
				name:   "600 KiB Gemini extra_content",
				suffix: "extra-content-600k",
				body: []byte(fmt.Sprintf(`{
					"id": "comp-extra-600k",
					"choices": [{
						"index": 0,
						"finish_reason": "tool_calls",
						"message": {
							"role": "assistant",
							"tool_calls": [{
								"id": "tc-ec-1",
								"type": "function",
								"extra_content": {"google":{"thought_signature":%q}},
								"function": {"name": %q, "arguments": "{\"kind\":\"silent\",\"evidence_refs\":[]}"}
							}]
						}
					}],
					"usage": {"prompt_tokens": 50, "completion_tokens": 12, "total_tokens": 62}
				}`, strings.Repeat("S", 620*1024), persona.Companion().Tool.Name)),
			},
			{
				name:   "600 KiB insignificant JSON whitespace in arguments",
				suffix: "json-ws-600k",
				body: func() []byte {
					paddedArgs := "{\n" + strings.Repeat(" ", 620*1024) + `"kind":"silent","evidence_refs":[]}`
					raw, mErr := json.Marshal(map[string]any{
						"id": "comp-ws-600k",
						"choices": []map[string]any{{
							"index":         0,
							"finish_reason": "tool_calls",
							"message": map[string]any{
								"role": "assistant",
								"tool_calls": []map[string]any{{
									"id":   "tc-ws-1",
									"type": "function",
									"function": map[string]any{
										"name":      persona.Companion().Tool.Name,
										"arguments": paddedArgs,
									},
								}},
							},
						}},
						"usage": map[string]any{"prompt_tokens": 55, "completion_tokens": 14, "total_tokens": 69},
					})
					if mErr != nil {
						t.Fatal(mErr)
					}
					return raw
				}(),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var posts atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					posts.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(tc.body)
				}))
				defer srv.Close()

				tool := &transientOnceTool{def: persona.Companion().Tool, failNext: 1}
				task := newCompanionTask(tc.suffix, "")
				// Runner 1 persists compact Responded record to real NATS KV, flushes spend, hits transient tool error.
				if err := newMultiRoleRunner(srv.URL, tool).ExecuteTask(ctx, task); err == nil {
					t.Fatal("expected transient tool error on runner 1")
				}
				// Fresh Runner 2 replays from real NATS KV and commits the valid tool call with 0 extra POSTs.
				if err := newMultiRoleRunner(srv.URL, tool).ExecuteTask(ctx, task); err != nil {
					t.Fatalf("runner 2 replay ExecuteTask: %v", err)
				}
				if posts.Load() != 1 || tool.callCount() != 2 {
					t.Fatalf("posts=%d toolCalls=%d, want 1/2", posts.Load(), tool.callCount())
				}
				spends := readCompanionSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
				if len(spends) != 1 || spends[0].Status != "ok" {
					t.Fatalf("spends = %+v, want 1 ok spend", spends)
				}
				rec, _, err := dispatch.Get(ctx, task.TaskID)
				if err != nil || rec.State != persona.DispatchStateCompleted {
					t.Fatalf("final KV record = %+v err=%v, want Completed", rec, err)
				}
			})
		}
	})

	t.Run("non-KV-alphabet TaskIDs succeed across roles and enforce post-restart conflict refusal on real KV", func(t *testing.T) {
		var posts atomic.Int32
		narrBody := []byte(fmt.Sprintf(`{
			"id": "narr-ok",
			"choices": [{
				"index": 0, "finish_reason": "tool_calls",
				"message": {"role": "assistant", "tool_calls": [{"id": "tc-n", "type": "function",
					"function": {"name": %q, "arguments": "{\"prose\":\"Rain falls over the maze.\"}"}}]}
			}],
			"usage": {"prompt_tokens": 20, "completion_tokens": 8, "total_tokens": 28}
		}`, persona.Narrator().Tool.Name))
		compBody := []byte(fmt.Sprintf(`{
			"id": "comp-ok",
			"choices": [{
				"index": 0, "finish_reason": "tool_calls",
				"message": {"role": "assistant", "tool_calls": [{"id": "tc-c", "type": "function",
					"function": {"name": %q, "arguments": "{\"kind\":\"silent\",\"evidence_refs\":[]}"}}]}
			}],
			"usage": {"prompt_tokens": 20, "completion_tokens": 8, "total_tokens": 28}
		}`, persona.Companion().Tool.Name))

		var serveNarr atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if serveNarr.Load() {
				_, _ = w.Write(narrBody)
				return
			}
			_, _ = w.Write(compBody)
		}))
		defer srv.Close()

		// 1. Companion with non-KV-alphabet TaskID succeeds and populates real NATS KV bucket.
		const specialCompID = "companion:colon / space * > .."
		compTool := &transientOnceTool{def: persona.Companion().Tool}
		narrTool := &transientOnceTool{def: persona.Narrator().Tool}
		compTask := newCompanionTask("special-comp", specialCompID)
		if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, compTask); err != nil {
			t.Fatalf("companion with non-KV TaskID failed: %v", err)
		}
		if posts.Load() != 1 || compTool.callCount() != 1 {
			t.Fatalf("after companion special ID: posts=%d compCalls=%d, want 1/1", posts.Load(), compTool.callCount())
		}

		// 2. Ordinary narrator tasks with non-KV-alphabet TaskIDs succeed against the populated bucket.
		serveNarr.Store(true)
		for idx, tid := range []string{"narrator:round2", "narrator/turn 1", " narrator-spaces ", "enc_literal", "a..b"} {
			id := uniqueIdentity(fmt.Sprintf("nonkv-%d", idx))
			nt, err := persona.Narrator().Task(persona.TaskRequest{
				Identity: id, Band: vocabulary.BandAuto, Prompt: "Narrate.",
			})
			if err != nil {
				t.Fatalf("Narrator.Task %q: %v", tid, err)
			}
			nt.TaskID = tid
			if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, &nt); err != nil {
				t.Fatalf("narrator with TaskID %q failed: %v", tid, err)
			}
		}
		if narrTool.callCount() != 5 {
			t.Fatalf("narrTool calls = %d, want 5", narrTool.callCount())
		}
		postsBeforeConflict := posts.Load()

		// 3. Fresh restarted runner permanently refuses BOTH alternate role AND mismatched companion
		//    digest reusing the non-KV-alphabet companion TaskID, with 0 extra HTTP POSTs.
		conflictNarr, err := persona.Narrator().Task(persona.TaskRequest{
			Identity: uniqueIdentity("conflict-nonkv"), Band: vocabulary.BandAuto, Prompt: "Narrate.",
		})
		if err != nil {
			t.Fatal(err)
		}
		conflictNarr.TaskID = specialCompID
		conflictComp := newCompanionTask("special-comp-diff", specialCompID)

		for _, alt := range []*payload.TaskMessage{&conflictNarr, conflictComp} {
			err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, alt)
			var permErr *natsclient.PermanentDeliveryError
			if !errors.As(err, &permErr) {
				t.Fatalf("role %s reusing non-KV companion TaskID err = %v, want PermanentDeliveryError", alt.Role, err)
			}
		}
		if posts.Load() != postsBeforeConflict {
			t.Fatalf("conflict reuse sent %d extra HTTP POSTs, want 0", posts.Load()-postsBeforeConflict)
		}
	})
}

type validatingTransientTool struct {
	def         payload.ToolDefinition
	mu          sync.Mutex
	failValidOn int
	validSeen   int
	committed   []string
}

func (v *validatingTransientTool) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{v.def}
}

func (v *validatingTransientTool) Execute(_ context.Context, call persona.ToolCall) (persona.ToolResult, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, hasPadding := call.Arguments["padding"]; hasPadding {
		return persona.ToolResult{
			CallID: call.ID, Name: call.Name, Error: "unknown field padding", ErrorKind: persona.ToolErrorInvalidArgs,
		}, nil
	}
	v.validSeen++
	if v.failValidOn > 0 && v.validSeen == v.failValidOn {
		return persona.ToolResult{
			CallID: call.ID, Name: call.Name, Error: "transient graph outage before commit", ErrorKind: persona.ToolErrorNetwork,
		}, errors.New("transient graph outage before commit")
	}
	v.committed = append(v.committed, call.ID)
	return persona.ToolResult{CallID: call.ID, Name: call.Name, Content: `{"ok":true}`, StopLoop: true}, nil
}

func (v *validatingTransientTool) committedIDs() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]string, len(v.committed))
	copy(out, v.committed)
	return out
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CompanionKVDispatchFencing_ChunkedMultiToolCallsAndWhitespaceTaskIDs(t *testing.T) {
	ctx := t.Context()
	const worldNS = "comp-chunk-ws-world"
	seClient, decoder, store := setupRunnerInfra(t, worldNS)
	for _, rec := range []*persona.Record{
		{ID: worldNS + "/comp", Category: 100, Priority: 10, Roles: []string{"companion"}, Content: "Assist Rowan."},
		{ID: worldNS + "/narr", Category: 100, Priority: 10, Roles: []string{"narrator"}, Content: "Narrate clearly."},
	} {
		if err := store.Upsert(ctx, rec); err != nil {
			t.Fatalf("Upsert %s: %v", rec.ID, err)
		}
	}
	dispatch, objStore := mustKVDispatchStoreWithBlobs(t, seClient, worldNS)

	newCompanionTask := func(suffix, overrideTaskID string) *payload.TaskMessage {
		t.Helper()
		actionID := "act-cw-" + suffix
		turnID := payload.TurnIDForAction(actionID)
		task, err := persona.Companion().Task(persona.TaskRequest{
			Identity: persona.Identity{
				TurnID:       turnID,
				TurnEntityID: "c360.dep1." + worldNS + ".engine.turn." + turnID,
				ActionID:     actionID,
				SceneID:      "c360.dep1." + worldNS + ".world.location.gatehouse",
				ContextRef:   "c360.dep1." + worldNS + ".mystery.case.bellweather",
				PlayerID:     "c360.dep1." + worldNS + ".world.player.rowan",
				CompanionID:  "c360.dep1." + worldNS + ".world.character.kit",
				BondID:       "c360.dep1." + worldNS + ".companion.companion-bond.rowan-kit",
			},
			Prompt: "Kit evaluates whether to warn Rowan.",
		})
		if err != nil {
			t.Fatalf("Companion.Task: %v", err)
		}
		if overrideTaskID != "" {
			task.TaskID = overrideTaskID
		}
		return &task
	}

	newMultiRoleRunner := func(srvURL string, extraTools ...persona.ToolExecutor) *persona.Runner {
		t.Helper()
		tools := persona.NewToolRegistry()
		for _, tool := range extraTools {
			if err := tools.RegisterExecutor(tool); err != nil {
				t.Fatalf("RegisterExecutor: %v", err)
			}
		}
		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock": {Provider: "openai", URL: srvURL + "/v1", Model: "mock", SupportsTools: true},
			},
			Capabilities: map[string]*model.CapabilityConfig{
				persona.CapabilityCompanion: {Preferred: []string{"mock"}, RequiresTools: true},
				persona.CapabilityNarration: {Preferred: []string{"mock"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock"},
		}
		r, err := persona.NewRunner(persona.RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			Dispatch: dispatch,
			ModelClientFactory: func(res *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
				return modelwire.NewClient(res, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		return r
	}

	hugeInvalidArgs := `{"kind":"silent","padding":"` + strings.Repeat("x", 800*1024) + `"}`
	// 4 MiB of literal '<', '>', '&' stays ~4 MiB on the HTTP wire (within
	// modelwire.MaxResponseBytes = 8 MiB) while Go's default json.Marshal would
	// expand every byte 6x (~24 MiB) if re-marshaled.
	htmlHugeInvalidArgs := `{"kind":"silent","padding":"` + strings.Repeat("<<<<", 1024*1024) + `<>&&"}`
	validSilentArgs := `{"kind":"silent","evidence_refs":[]}`
	manyValidCalls := make([]map[string]any, 9000)
	for i := range manyValidCalls {
		manyValidCalls[i] = map[string]any{
			"id": fmt.Sprintf("tc-many-%05d", i), "type": "function",
			"function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": validSilentArgs},
		}
	}

	chunkCases := []struct {
		name           string
		suffix         string
		toolCalls      []map[string]any
		wantCommitID   string
		wantLiteralLT  bool
		wantMinWireLen int
	}{
		{
			name:   "valid first plus 800 KiB unused trailing call survives restart on real KV",
			suffix: "kv-valid-first",
			toolCalls: []map[string]any{
				{"id": "tc-first-ok", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": validSilentArgs}},
				{"id": "tc-second-huge", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": hugeInvalidArgs}},
			},
			wantCommitID: "tc-first-ok",
		},
		{
			name:         ">1 MiB response of individually valid silent calls survives restart on real KV",
			suffix:       "kv-many-valid",
			toolCalls:    manyValidCalls,
			wantCommitID: "tc-many-00000",
		},
		{
			name:   "invalid 800 KiB first plus valid second preserves ordered dispatch across restart on real KV",
			suffix: "kv-invalid-first",
			toolCalls: []map[string]any{
				{"id": "tc-first-huge-bad", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": hugeInvalidArgs}},
				{"id": "tc-second-ok", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": validSilentArgs}},
			},
			wantCommitID: "tc-second-ok",
		},
		{
			name:   "valid first plus 4 MiB literal HTML-sensitive trailing call survives restart on real KV with original usage",
			suffix: "kv-html-valid-first",
			toolCalls: []map[string]any{
				{"id": "tc-html-first-ok", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": validSilentArgs}},
				{"id": "tc-html-second-4m", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": htmlHugeInvalidArgs}},
			},
			wantCommitID:   "tc-html-first-ok",
			wantLiteralLT:  true,
			wantMinWireLen: 4 << 20,
		},
		{
			name:   "invalid 4 MiB literal HTML-sensitive first call plus valid second preserves order across restart on real KV",
			suffix: "kv-html-invalid-first",
			toolCalls: []map[string]any{
				{"id": "tc-html-first-4m-bad", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": htmlHugeInvalidArgs}},
				{"id": "tc-html-second-ok", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": validSilentArgs}},
			},
			wantCommitID:   "tc-html-second-ok",
			wantLiteralLT:  true,
			wantMinWireLen: 4 << 20,
		},
	}

	for _, tc := range chunkCases {
		t.Run(tc.name, func(t *testing.T) {
			var bodyBuf bytes.Buffer
			enc := json.NewEncoder(&bodyBuf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(map[string]any{
				"id": "comp-multi-kv",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{"role": "assistant", "tool_calls": tc.toolCalls},
				}},
				"usage": map[string]any{"prompt_tokens": 80, "completion_tokens": 30, "total_tokens": 110},
			}); err != nil {
				t.Fatal(err)
			}
			body := bytes.TrimSpace(bodyBuf.Bytes())
			if len(body) > modelwire.MaxResponseBytes {
				t.Fatalf("fixture wire body %d exceeds MaxResponseBytes %d", len(body), modelwire.MaxResponseBytes)
			}
			if tc.wantLiteralLT && (!bytes.Contains(body, []byte("<<<<")) || !bytes.Contains(body, []byte("<>&&"))) {
				t.Fatal("fixture wire body must contain literal unescaped HTML-sensitive bytes")
			}
			if tc.wantMinWireLen > 0 && len(body) < tc.wantMinWireLen {
				t.Fatalf("fixture wire body len = %d, want >= %d", len(body), tc.wantMinWireLen)
			}
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				posts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer srv.Close()

			tool := &validatingTransientTool{def: persona.Companion().Tool, failValidOn: 1}
			task := newCompanionTask(tc.suffix, "")
			// Runner 1 persists chunked Responded record, flushes spend, then hits transient failure before commit.
			if err := newMultiRoleRunner(srv.URL, tool).ExecuteTask(ctx, task); err == nil {
				t.Fatal("expected transient tool error before commit on runner 1")
			}
			// Fresh restarted Runner 2 reads SHA-256-verified chunks from real NATS KV and commits exact target call.
			if err := newMultiRoleRunner(srv.URL, tool).ExecuteTask(ctx, task); err != nil {
				t.Fatalf("restarted runner 2 ExecuteTask: %v", err)
			}
			if posts.Load() != 1 {
				t.Fatalf("posts = %d, want 1", posts.Load())
			}
			committed := tool.committedIDs()
			if len(committed) != 1 || committed[0] != tc.wantCommitID {
				t.Fatalf("committed = %v, want [%s]", committed, tc.wantCommitID)
			}
			spends := readCompanionSpendEventsForTask(t, ctx, seClient, decoder, task.TaskID)
			if len(spends) != 1 || spends[0].Status != "ok" ||
				spends[0].PromptTokens != 80 || spends[0].CompletionTokens != 30 || spends[0].TotalTokens != 110 {
				t.Fatalf("spends = %+v, want 1 ok spend with original usage 80/30/110", spends)
			}
			rec, _, err := dispatch.Get(ctx, task.TaskID)
			if err != nil || rec.State != persona.DispatchStateCompleted {
				t.Fatalf("final KV record = %+v err=%v, want Completed", rec, err)
			}
		})
	}

	t.Run("three-space TaskID succeeds for narrator and deduplicates or rejects conflicts for companion on real KV", func(t *testing.T) {
		var posts atomic.Int32
		var serveNarr atomic.Bool
		narrBody := []byte(fmt.Sprintf(`{
			"id": "narr-ws",
			"choices": [{"index": 0, "finish_reason": "tool_calls",
				"message": {"role": "assistant", "tool_calls": [{"id": "tc-n", "type": "function",
					"function": {"name": %q, "arguments": "{\"prose\":\"Fog hangs over the green.\"}"}}]}}],
			"usage": {"prompt_tokens": 15, "completion_tokens": 7, "total_tokens": 22}
		}`, persona.Narrator().Tool.Name))
		compBody := []byte(fmt.Sprintf(`{
			"id": "comp-ws",
			"choices": [{"index": 0, "finish_reason": "tool_calls",
				"message": {"role": "assistant", "tool_calls": [{"id": "tc-c", "type": "function",
					"function": {"name": %q, "arguments": "{\"kind\":\"silent\",\"evidence_refs\":[]}"}}]}}],
			"usage": {"prompt_tokens": 15, "completion_tokens": 7, "total_tokens": 22}
		}`, persona.Companion().Tool.Name))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if serveNarr.Load() {
				_, _ = w.Write(narrBody)
				return
			}
			_, _ = w.Write(compBody)
		}))
		defer srv.Close()

		const threeSpaces = "   "
		compTool := &transientOnceTool{def: persona.Companion().Tool}
		narrTool := &transientOnceTool{def: persona.Narrator().Tool}

		// 1. Three-space narrator delivery succeeds end-to-end against populated bucket.
		serveNarr.Store(true)
		narrTask, err := persona.Narrator().Task(persona.TaskRequest{
			Identity: uniqueIdentity("ws-narr"), Band: vocabulary.BandAuto, Prompt: "Narrate.",
		})
		if err != nil {
			t.Fatal(err)
		}
		narrTask.TaskID = threeSpaces
		if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, &narrTask); err != nil {
			t.Fatalf("three-space narrator failed: %v", err)
		}
		if narrTool.callCount() != 1 {
			t.Fatalf("narrator calls = %d, want 1", narrTool.callCount())
		}

		// 2. Three-space companion survives Create + restart with matching replay deduplicated (1 POST).
		serveNarr.Store(false)
		postsBeforeComp := posts.Load()
		compTask := newCompanionTask("ws-comp", threeSpaces)
		if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, compTask); err != nil {
			t.Fatalf("three-space companion runner 1 failed: %v", err)
		}
		if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, compTask); err != nil {
			t.Fatalf("three-space companion restart replay failed: %v", err)
		}
		if posts.Load()-postsBeforeComp != 1 || compTool.callCount() != 1 {
			t.Fatalf("three-space companion posts=%d calls=%d, want 1/1", posts.Load()-postsBeforeComp, compTool.callCount())
		}

		// 3. Conflicting role (narrator) and mismatched companion digest with three-space TaskID refuse permanently with 0 new POSTs.
		conflictComp := newCompanionTask("ws-comp-other", threeSpaces)
		postsBeforeConflict := posts.Load()
		for _, alt := range []*payload.TaskMessage{&narrTask, conflictComp} {
			err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, alt)
			var permErr *natsclient.PermanentDeliveryError
			if !errors.As(err, &permErr) {
				t.Fatalf("role %s conflicting three-space TaskID err = %v, want PermanentDeliveryError", alt.Role, err)
			}
		}
		if posts.Load() != postsBeforeConflict {
			t.Fatalf("conflicting three-space deliveries sent %d extra POSTs, want 0", posts.Load()-postsBeforeConflict)
		}
	})

	t.Run("8000-byte plain, slash, non-KV, and literal sha_ TaskIDs succeed on real NATS after bucket exists", func(t *testing.T) {
		var posts atomic.Int32
		var serveNarr atomic.Bool
		narrBody := []byte(fmt.Sprintf(`{
			"id": "narr-long",
			"choices": [{"index": 0, "finish_reason": "tool_calls",
				"message": {"role": "assistant", "tool_calls": [{"id": "tc-nl", "type": "function",
					"function": {"name": %q, "arguments": "{\"prose\":\"Rain patters on the slate.\"}"}}]}}],
			"usage": {"prompt_tokens": 18, "completion_tokens": 9, "total_tokens": 27}
		}`, persona.Narrator().Tool.Name))
		compBody := []byte(fmt.Sprintf(`{
			"id": "comp-long",
			"choices": [{"index": 0, "finish_reason": "tool_calls",
				"message": {"role": "assistant", "tool_calls": [{"id": "tc-cl", "type": "function",
					"function": {"name": %q, "arguments": "{\"kind\":\"silent\",\"evidence_refs\":[]}"}}]}}],
			"usage": {"prompt_tokens": 18, "completion_tokens": 9, "total_tokens": 27}
		}`, persona.Companion().Tool.Name))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if serveNarr.Load() {
				_, _ = w.Write(narrBody)
				return
			}
			_, _ = w.Write(compBody)
		}))
		defer srv.Close()

		longPlain := strings.Repeat("abcd", 2000)
		longSlash := strings.Repeat("abc/", 2000)
		longNonKV := strings.Repeat("a:b ", 2000)
		longPlainSum := sha256.Sum256([]byte(longPlain))
		literalMatchingSha := "sha_" + hex.EncodeToString(longPlainSum[:])
		literalLongSha := "sha_" + strings.Repeat("9", 200)

		// Bucket PERSONA_DISPATCH_<worldNS> already exists from earlier subtests.
		// 1. Ordinary narrator delivery succeeds with 8000-byte plain, slash, and non-KV TaskIDs.
		serveNarr.Store(true)
		for i, longID := range []string{longPlain, longSlash, longNonKV, literalMatchingSha, literalLongSha} {
			narrTool := &transientOnceTool{def: persona.Narrator().Tool}
			compTool := &transientOnceTool{def: persona.Companion().Tool}
			narrTask, err := persona.Narrator().Task(persona.TaskRequest{
				Identity: uniqueIdentity(fmt.Sprintf("long-narr-%d", i)), Band: vocabulary.BandAuto, Prompt: "Narrate.",
			})
			if err != nil {
				t.Fatal(err)
			}
			narrTask.TaskID = longID
			if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, &narrTask); err != nil {
				t.Fatalf("narrator long TaskID[%d] (len=%d) failed: %v", i, len(longID), err)
			}
			if narrTool.callCount() != 1 {
				t.Fatalf("narrator long TaskID[%d] tool calls = %d, want 1", i, narrTool.callCount())
			}
		}

		// 2. Companion reservation, completion, restart dedup (1 POST), and cross-role/digest conflict refusal (0 extra POSTs).
		serveNarr.Store(false)
		for i, longID := range []string{longPlain, longSlash, longNonKV, literalMatchingSha, literalLongSha} {
			compTool := &transientOnceTool{def: persona.Companion().Tool}
			narrTool := &transientOnceTool{def: persona.Narrator().Tool}
			postsBefore := posts.Load()
			compTask := newCompanionTask(fmt.Sprintf("long-comp-%d", i), longID)
			if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, compTask); err != nil {
				t.Fatalf("companion long TaskID[%d] runner 1 failed: %v", i, err)
			}
			if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, compTask); err != nil {
				t.Fatalf("companion long TaskID[%d] restart replay failed: %v", i, err)
			}
			if posts.Load()-postsBefore != 1 || compTool.callCount() != 1 {
				t.Fatalf("companion long TaskID[%d] posts=%d calls=%d, want 1/1", i, posts.Load()-postsBefore, compTool.callCount())
			}

			// Conflicting narrator and mismatched companion digest reusing the exact long TaskID must terminate with 0 POSTs.
			conflictNarr, err := persona.Narrator().Task(persona.TaskRequest{
				Identity: uniqueIdentity(fmt.Sprintf("long-conflict-narr-%d", i)), Band: vocabulary.BandAuto, Prompt: "Narrate.",
			})
			if err != nil {
				t.Fatal(err)
			}
			conflictNarr.TaskID = longID
			conflictComp := newCompanionTask(fmt.Sprintf("long-conflict-comp-%d", i), longID)
			postsBeforeConflict := posts.Load()
			for _, alt := range []*payload.TaskMessage{&conflictNarr, conflictComp} {
				err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, alt)
				var permErr *natsclient.PermanentDeliveryError
				if !errors.As(err, &permErr) {
					t.Fatalf("long TaskID[%d] conflicting role %s err = %v, want PermanentDeliveryError", i, alt.Role, err)
				}
			}
			if posts.Load() != postsBeforeConflict {
				t.Fatalf("long TaskID[%d] conflicts sent %d extra POSTs, want 0", i, posts.Load()-postsBeforeConflict)
			}
		}
	})

	t.Run("260 KiB TaskID spills metadata to real ObjectStore and missing/tampered vs transient faults classify accurately", func(t *testing.T) {
		var posts atomic.Int32
		var serveNarr atomic.Bool
		narrBody := []byte(fmt.Sprintf(`{
			"id": "narr-260k",
			"choices": [{"index": 0, "finish_reason": "tool_calls",
				"message": {"role": "assistant", "tool_calls": [{"id": "tc-n260", "type": "function",
					"function": {"name": %q, "arguments": "{\"prose\":\"Lamps flicker along the wall.\"}"}}]}}],
			"usage": {"prompt_tokens": 20, "completion_tokens": 10, "total_tokens": 30}
		}`, persona.Narrator().Tool.Name))
		compBody := []byte(fmt.Sprintf(`{
			"id": "comp-260k",
			"choices": [{"index": 0, "finish_reason": "tool_calls",
				"message": {"role": "assistant", "tool_calls": [{"id": "tc-c260", "type": "function",
					"function": {"name": %q, "arguments": "{\"kind\":\"silent\",\"evidence_refs\":[]}"}}]}}],
			"usage": {"prompt_tokens": 20, "completion_tokens": 10, "total_tokens": 30}
		}`, persona.Companion().Tool.Name))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if serveNarr.Load() {
				_, _ = w.Write(narrBody)
				return
			}
			_, _ = w.Write(compBody)
		}))
		defer srv.Close()

		// 280 KiB TaskID: TaskID + LoopID alone exceeds 512 KiB KV cap, spilling Reserved/Responded/Completed
		// metadata into real JetStream ObjectStore while remaining broker-admissible (< 1 MiB JetStream message).
		hugeTaskID := strings.Repeat("huge-meta/", 28000)

		// 1. Ordinary narrator delivery succeeds against populated KV + ObjectStore.
		serveNarr.Store(true)
		narrTool := &transientOnceTool{def: persona.Narrator().Tool}
		compTool := &transientOnceTool{def: persona.Companion().Tool, failNext: 1}
		narrTask, err := persona.Narrator().Task(persona.TaskRequest{
			Identity: uniqueIdentity("huge-narr"), Band: vocabulary.BandAuto, Prompt: "Narrate.",
		})
		if err != nil {
			t.Fatal(err)
		}
		narrTask.TaskID = hugeTaskID
		if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, &narrTask); err != nil {
			t.Fatalf("280 KiB narrator failed: %v", err)
		}
		if narrTool.callCount() != 1 {
			t.Fatalf("280 KiB narrator tool calls = %d, want 1", narrTool.callCount())
		}

		// 2. Companion with 280 KiB TaskID spills Reserved + Responded + Completed into real ObjectStore,
		// replays across restart with 1 POST and 1 ok spend, and refuses conflicting roles/digests with 0 POSTs.
		serveNarr.Store(false)
		postsBefore := posts.Load()
		compTask := newCompanionTask("huge-meta-comp", hugeTaskID)
		if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, compTask); err == nil {
			t.Fatal("expected transient tool error on runner 1")
		}
		if err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, compTask); err != nil {
			t.Fatalf("280 KiB companion restart replay failed: %v", err)
		}
		if posts.Load()-postsBefore != 1 || compTool.callCount() != 2 {
			t.Fatalf("280 KiB companion posts=%d calls=%d, want 1/2", posts.Load()-postsBefore, compTool.callCount())
		}
		spends := readCompanionSpendEventsForTask(t, ctx, seClient, decoder, hugeTaskID)
		if len(spends) != 1 || spends[0].Status != "ok" || spends[0].TotalTokens != 30 {
			t.Fatalf("280 KiB companion spends = %+v, want 1 ok spend (30 tokens)", spends)
		}
		conflictComp := newCompanionTask("huge-meta-comp-conflict", hugeTaskID)
		postsBeforeConflict := posts.Load()
		for _, alt := range []*payload.TaskMessage{&narrTask, conflictComp} {
			err := newMultiRoleRunner(srv.URL, compTool, narrTool).ExecuteTask(ctx, alt)
			var permErr *natsclient.PermanentDeliveryError
			if !errors.As(err, &permErr) {
				t.Fatalf("280 KiB conflict role %s err = %v, want PermanentDeliveryError", alt.Role, err)
			}
		}
		if posts.Load() != postsBeforeConflict {
			t.Fatalf("280 KiB conflicts sent %d extra POSTs, want 0", posts.Load()-postsBeforeConflict)
		}

		// 3. Real JetStream ObjectStore fault classification on spilled response:
		// transient Open error -> retryable (0 POSTs); tampered bytes -> ErrDispatchCorrupt (0 POSTs);
		// deleted object -> ErrDispatchCorrupt (0 POSTs).
		var faultOpen atomic.Bool
		faultBlobs := &faultableBlobStore{inner: objStore, failOpen: &faultOpen}
		faultDispatch, err := persona.NewKVDispatchStore(seClient, worldNS, faultBlobs)
		if err != nil {
			t.Fatal(err)
		}
		newFaultRunner := func(tool persona.ToolExecutor) *persona.Runner {
			tools := persona.NewToolRegistry()
			if err := tools.RegisterExecutor(tool); err != nil {
				t.Fatal(err)
			}
			models := &model.Registry{
				Endpoints: map[string]*model.EndpointConfig{
					"mock": {Provider: "openai", URL: srv.URL + "/v1", Model: "mock", SupportsTools: true},
				},
				Capabilities: map[string]*model.CapabilityConfig{
					persona.CapabilityCompanion: {Preferred: []string{"mock"}, RequiresTools: true},
				},
				Defaults: model.DefaultsConfig{Model: "mock"},
			}
			r, err := persona.NewRunner(persona.RunnerConfig{
				Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
				Dispatch: faultDispatch,
				ModelClientFactory: func(res *model.ResolvedEndpoint, ep *model.EndpointConfig) (persona.ChatClient, error) {
					return modelwire.NewClient(res, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			return r
		}

		bigRespBody, err := json.Marshal(map[string]any{
			"id": "comp-obj-fault",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{
						{"id": "tc-ok", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": `{"kind":"silent","evidence_refs":[]}`}},
						{"id": "tc-pad", "type": "function", "function": map[string]any{"name": persona.Companion().Tool.Name, "arguments": `{"kind":"silent","padding":"` + strings.Repeat("z", 600*1024) + `"}`}},
					},
				},
			}},
			"usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 8, "total_tokens": 20},
		})
		if err != nil {
			t.Fatal(err)
		}
		var faultPosts atomic.Int32
		faultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			faultPosts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(bigRespBody)
		}))
		defer faultSrv.Close()
		origURL := srv.URL
		srv.URL = faultSrv.URL
		defer func() { srv.URL = origURL }()

		// Seed Responded record pointing to real ObjectStore object, stopping before Completed.
		faultTask := newCompanionTask("obj-fault-classify", "")
		faultTool := &transientOnceTool{def: persona.Companion().Tool, failNext: 1}
		if err := newFaultRunner(faultTool).ExecuteTask(ctx, faultTask); err == nil {
			t.Fatal("expected initial transient tool failure to keep record in Responded")
		}
		if faultPosts.Load() != 1 {
			t.Fatalf("faultPosts after seed = %d, want 1", faultPosts.Load())
		}
		// Compute the exact spilled response object key.
		respSum := sha256.Sum256(bigRespBody)
		respObjKey := "persona_dispatch/" + worldNS + "/resp/" + hex.EncodeToString(respSum[:])

		// 3a. Transient ObjectStore error stays retryable (not PermanentDeliveryError) with 0 extra POSTs.
		faultOpen.Store(true)
		err = newFaultRunner(faultTool).ExecuteTask(ctx, faultTask)
		faultOpen.Store(false)
		var permErr *natsclient.PermanentDeliveryError
		if err == nil || errors.As(err, &permErr) || errors.Is(err, persona.ErrDispatchCorrupt) {
			t.Fatalf("transient ObjectStore error = %v, want retryable non-corrupt error", err)
		}
		if faultPosts.Load() != 1 {
			t.Fatalf("transient ObjectStore error resent HTTP POST: posts=%d", faultPosts.Load())
		}

		// 3b. Tampered ObjectStore bytes (valid wire JSON of the exact same length, mutated payload byte)
		// fails permanently with ErrDispatchCorrupt and 0 POSTs.
		tampered := bytes.Clone(bigRespBody)
		idx := bytes.Index(tampered, []byte("zzzz"))
		if idx < 0 {
			t.Fatal("padding marker missing from bigRespBody")
		}
		tampered[idx] = 'y'
		if err := objStore.Put(ctx, respObjKey, tampered); err != nil {
			t.Fatalf("tamper real ObjectStore object: %v", err)
		}
		err = newFaultRunner(faultTool).ExecuteTask(ctx, faultTask)
		if !errors.As(err, &permErr) || !errors.Is(err, persona.ErrDispatchCorrupt) {
			t.Fatalf("tampered ObjectStore object err = %v, want PermanentDeliveryError wrapping ErrDispatchCorrupt", err)
		}
		if faultPosts.Load() != 1 {
			t.Fatalf("tampered ObjectStore object resent HTTP POST: posts=%d", faultPosts.Load())
		}

		// 3c. Definitively deleted ObjectStore object fails permanently with ErrDispatchCorrupt and 0 POSTs.
		if err := objStore.Delete(ctx, respObjKey); err != nil {
			t.Fatalf("delete real ObjectStore object: %v", err)
		}
		err = newFaultRunner(faultTool).ExecuteTask(ctx, faultTask)
		if !errors.As(err, &permErr) || !errors.Is(err, persona.ErrDispatchCorrupt) {
			t.Fatalf("deleted ObjectStore object err = %v, want PermanentDeliveryError wrapping ErrDispatchCorrupt", err)
		}
		if faultPosts.Load() != 1 {
			t.Fatalf("deleted ObjectStore object resent HTTP POST: posts=%d", faultPosts.Load())
		}
	})
}

type faultableBlobStore struct {
	inner    persona.DispatchBlobStore
	failOpen *atomic.Bool
}

func (f *faultableBlobStore) Put(ctx context.Context, key string, data []byte) error {
	return f.inner.Put(ctx, key, data)
}

func (f *faultableBlobStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if f.failOpen.Load() {
		return nil, errors.New("injected transient objectstore open error")
	}
	return f.inner.Open(ctx, key)
}
