//go:build integration

package persona_test

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/model"
	"github.com/c360studio/semengine/payloadregistry"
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
	seClient := testinfra.Require(t).SEClient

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
	seClient := testinfra.Require(t).SEClient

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
			Client:  seClient,
			Models:  models,
			Decoder: decoder,
			Tools:   tools,
			Store:   store,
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
		stream, err := seClient.GetStream(ctx, persona.TaskStream)
		if err != nil {
			t.Fatalf("GetStream: %v", err)
		}
		var spendCount int
		cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
			FilterSubject: persona.SpendSubjectPrefix + "adjudicator",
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
		for msg := range batch.Messages() {
			decoded, decErr := decoder.Decode(msg.Data())
			if decErr != nil {
				t.Fatalf("decode spend: %v", decErr)
			}
			ev, ok := decoded.Payload().(*payload.ModelCallEvent)
			if !ok {
				t.Fatalf("spend payload = %T, want *payload.ModelCallEvent", decoded.Payload())
			}
			if ev.TaskID == task.TaskID {
				spendCount++
			}
		}
		if spendCount != 2 {
			t.Fatalf("spend events for task = %d, want 2", spendCount)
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
		runner, err := persona.NewRunner(persona.RunnerConfig{
			Client:  seClient,
			Models:  models,
			Decoder: decoder,
			Tools:   tools,
			Store:   store,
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
			t.Fatalf("RegisterExecutor: %v", err)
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
			Client:  seClient,
			Models:  models,
			Decoder: decoder,
			Tools:   tools,
			Store:   store,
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
