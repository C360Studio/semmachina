package persona

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/model"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

type stubPromptStore struct{}

func (stubPromptStore) AssembleSystemPrompt(context.Context, Role) (string, error) {
	return "system prompt", nil
}

type stubToolExecutor struct {
	def payload.ToolDefinition
}

func (e stubToolExecutor) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{e.def}
}

func (stubToolExecutor) Execute(context.Context, ToolCall) (ToolResult, error) {
	return ToolResult{StopLoop: true}, nil
}

type countingChatClient struct {
	calls atomic.Int32
}

func (c *countingChatClient) ChatCompletion(context.Context, modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
	c.calls.Add(1)
	return nil, errors.New("model provider must not be called for malformed task identity")
}

func validBaseIdentityForRunnerTest() Identity {
	actionID := "act-identity-guard"
	turnID := payload.TurnIDForAction(actionID)
	return Identity{
		TurnID:       turnID,
		TurnEntityID: "semmachina.dev.rpg.world.turn." + turnID,
		ActionID:     actionID,
		SceneID:      "semmachina.dev.rpg.world.scene.market",
	}
}

func encodeRawTaskEnvelope(t *testing.T, task *payload.TaskMessage) []byte {
	t.Helper()
	payloadJSON, err := json.Marshal(task)
	if err != nil {
		t.Fatalf("marshal task payload: %v", err)
	}
	env := map[string]any{
		"id":      "msg-" + task.TaskID,
		"type":    map[string]any{"domain": payload.Domain, "category": payload.CategoryPersonaTask, "version": payload.SchemaVersion},
		"payload": json.RawMessage(payloadJSON),
		"meta":    map[string]any{"created_at": time.Now().UnixMilli(), "received_at": time.Now().UnixMilli(), "source": "test"},
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return raw
}

func newIdentityGuardTestRunner(t *testing.T, chat *countingChatClient) *Runner {
	t.Helper()
	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatalf("RegisterAllPayloads: %v", err)
	}
	tools := NewToolRegistry()
	for _, spec := range Specs() {
		if err := tools.RegisterExecutor(stubToolExecutor{def: spec.Tool}); err != nil {
			t.Fatalf("register tool %s: %v", spec.Tool.Name, err)
		}
	}
	modelReg := &model.Registry{
		Endpoints: map[string]*model.EndpointConfig{
			"mock": {Provider: "openai", URL: "http://127.0.0.1:1", Model: "mock-model", SupportsTools: true},
		},
		Capabilities: map[string]*model.CapabilityConfig{
			CapabilityAdjudication: {Preferred: []string{"mock"}},
			CapabilityNarration:    {Preferred: []string{"mock"}},
			CapabilityCasekeeping:  {Preferred: []string{"mock"}},
			CapabilityCompanion:    {Preferred: []string{"mock"}},
			CapabilityChronicling:  {Preferred: []string{"mock"}},
		},
		Defaults: model.DefaultsConfig{Model: "mock"},
	}
	runner, err := NewRunner(RunnerConfig{
		Client:   &natsclient.Client{},
		Models:   modelReg,
		Decoder:  message.NewDecoder(reg),
		Tools:    tools,
		Store:    stubPromptStore{},
		Dispatch: NewMemoryDispatchStore(),
		ModelClientFactory: func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error) {
			return chat, nil
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	return runner
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunner_ValidateTaskBoundary_RejectsMissingOrMalformedRoleIdentityWithZeroSpend(t *testing.T) {
	chat := &countingChatClient{}
	runner := newIdentityGuardTestRunner(t, chat)

	base := validBaseIdentityForRunnerTest()
	baseMeta := base.metadata()

	caseID := base
	caseID.CaseID = "semmachina.dev.rpg.world.case.bellweather"
	caseID.ActorID = "semmachina.dev.rpg.world.character.rook"

	compID := base
	compID.ContextRef = "semmachina.dev.rpg.world.case.bellweather"
	compID.PlayerID = "semmachina.dev.rpg.world.character.rook"
	compID.CompanionID = "semmachina.dev.rpg.world.character.mira"
	compID.BondID = "semmachina.dev.rpg.world.bond.rook-mira"

	makeTask := func(spec Spec, id string, meta map[string]any) payload.TaskMessage {
		budget := spec.MaxIterations
		return payload.TaskMessage{
			TaskID:        id,
			Role:          string(spec.Role),
			Model:         spec.Capability,
			Prompt:        "Rook inspects the lantern.",
			Tools:         []payload.ToolDefinition{spec.Tool},
			ToolChoice:    &payload.ToolChoice{Mode: "required"},
			MaxIterations: &budget,
			Timeout:       spec.Timeout.String(),
			Metadata:      meta,
		}
	}

	cloneWithout := func(src map[string]any, drop string) map[string]any {
		out := make(map[string]any, len(src))
		maps.Copy(out, src)
		delete(out, drop)
		return out
	}

	cloneWith := func(src map[string]any, k string, v any) map[string]any {
		out := make(map[string]any, len(src)+1)
		maps.Copy(out, src)
		out[k] = v
		return out
	}

	malformed := []struct {
		name string
		task payload.TaskMessage
	}{
		{
			name: "adjudicator nil metadata",
			task: makeTask(Adjudicator(), "adj-nil-meta", nil),
		},
		{
			name: "adjudicator missing turn_id",
			task: makeTask(Adjudicator(), "adj-no-turn-id", cloneWithout(baseMeta, MetadataKeyTurnID)),
		},
		{
			name: "adjudicator mismatched turn_entity_id",
			task: makeTask(Adjudicator(), "adj-bad-entity", cloneWith(baseMeta, MetadataKeyTurnEntityID, "semmachina.dev.rpg.world.turn.other")),
		},
		{
			name: "adjudicator non-canonical scene_id",
			task: makeTask(Adjudicator(), "adj-bad-scene", cloneWith(baseMeta, MetadataKeySceneID, "not-six-parts")),
		},
		{
			name: "narrator missing band",
			task: makeTask(Narrator(), "nar-no-band", baseMeta),
		},
		{
			name: "narrator invalid band",
			task: makeTask(Narrator(), "nar-bad-band", cloneWith(baseMeta, MetadataKeyBand, "not-a-band")),
		},
		{
			name: "casekeeper missing case_id",
			task: makeTask(Casekeeper(), "case-no-case-id", cloneWithout(caseID.metadata(), MetadataKeyCaseID)),
		},
		{
			name: "casekeeper missing actor_id",
			task: makeTask(Casekeeper(), "case-no-actor-id", cloneWithout(caseID.metadata(), MetadataKeyActorID)),
		},
		{
			name: "companion missing bond_id",
			task: makeTask(Companion(), "comp-no-bond-id", cloneWithout(compID.metadata(), MetadataKeyBondID)),
		},
		{
			name: "companion missing context_ref",
			task: makeTask(Companion(), "comp-no-ctx", cloneWithout(compID.metadata(), MetadataKeyContextRef)),
		},
	}

	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			raw := encodeRawTaskEnvelope(t, &tc.task)
			err := runner.HandleTask(t.Context(), raw)
			var permErr *natsclient.PermanentDeliveryError
			if !errors.As(err, &permErr) {
				t.Fatalf("HandleTask err = %v, want PermanentDeliveryError", err)
			}
			if execErr := runner.ExecuteTask(t.Context(), &tc.task); execErr == nil {
				t.Fatalf("ExecuteTask succeeded for malformed identity %q, want error", tc.name)
			}
		})
	}
	if chat.calls.Load() != 0 {
		t.Fatalf("chat provider calls = %d, want 0 for malformed task identities", chat.calls.Load())
	}

	// Positive control: every role constructed via Spec.Task passes validateTaskBoundary.
	validTasks := []struct {
		name string
		spec Spec
		req  TaskRequest
	}{
		{"adjudicator", Adjudicator(), TaskRequest{Identity: base, Prompt: "Rook acts."}},
		{"narrator", Narrator(), TaskRequest{Identity: base, Band: vocabulary.BandFull, Prompt: "Voice the outcome."}},
		{"casekeeper", Casekeeper(), TaskRequest{Identity: caseID, Prompt: "Interpret mystery action."}},
		{"companion", Companion(), TaskRequest{Identity: compID, Prompt: "Consider companion hint."}},
	}
	for _, tc := range validTasks {
		t.Run("valid_"+tc.name, func(t *testing.T) {
			task, err := tc.spec.Task(tc.req)
			if err != nil {
				t.Fatalf("Spec.Task: %v", err)
			}
			if err := runner.validateTaskBoundary(&task); err != nil {
				t.Fatalf("validateTaskBoundary(%s) = %v, want nil", tc.name, err)
			}
		})
	}
}

type fakeRunnerStopHandle struct {
	stopCount atomic.Int32
}

func (h *fakeRunnerStopHandle) Stop() {
	h.stopCount.Add(1)
}

// spec: runtime-composition / Durable consumers stop on lost delivery ownership
func TestRunner_StaleStartDoesNotStopOrOverwriteReplacementHandle(t *testing.T) {
	chat := &countingChatClient{}
	runner := newIdentityGuardTestRunner(t, chat)

	handleA := &fakeRunnerStopHandle{}
	handleB := &fakeRunnerStopHandle{}
	aBound := make(chan struct{})
	releaseA := make(chan struct{})
	var bindCalls atomic.Int32

	runner.bindConsumer = func(_ context.Context, _ natsclient.StreamConsumerConfig, _ natsclient.HeartbeatDeliveryPolicy) (interface{ Stop() }, error) {
		switch bindCalls.Add(1) {
		case 1:
			// Simulate Start A losing ownership and pausing before handle publication.
			handleA.Stop()
			close(aBound)
			<-releaseA
			return handleA, nil
		case 2:
			return handleB, nil
		default:
			return nil, errors.New("unexpected bind call")
		}
	}

	aDone := make(chan error, 1)
	go func() {
		aDone <- runner.Start(t.Context())
	}()
	<-aBound

	if err := runner.Start(t.Context()); err != nil {
		t.Fatalf("Start B: %v", err)
	}

	close(releaseA)
	if err := <-aDone; err != nil {
		t.Fatalf("Start A: %v", err)
	}

	if handleB.stopCount.Load() != 0 {
		t.Fatalf("stale Start A stopped replacement handle B (%d times), want 0", handleB.stopCount.Load())
	}
	if handleA.stopCount.Load() == 0 {
		t.Fatal("stale Start A handle was never stopped")
	}

	// Stopping the runner must stop handle B, proving B remained installed.
	runner.Stop()
	if handleB.stopCount.Load() != 1 {
		t.Fatalf("Runner.Stop stop count on handle B = %d, want 1", handleB.stopCount.Load())
	}
}

// spec: runtime-composition / Durable consumers stop on lost delivery ownership
func TestRunner_FailedCompetingStartLeavesHealthyConsumerRunning(t *testing.T) {
	chat := &countingChatClient{}
	runner := newIdentityGuardTestRunner(t, chat)

	handleA := &fakeRunnerStopHandle{}
	aBound := make(chan struct{})
	releaseA := make(chan struct{})
	var bindCalls atomic.Int32
	dupErr := errors.New("consumer already active")

	runner.bindConsumer = func(_ context.Context, _ natsclient.StreamConsumerConfig, _ natsclient.HeartbeatDeliveryPolicy) (interface{ Stop() }, error) {
		switch bindCalls.Add(1) {
		case 1:
			close(aBound)
			<-releaseA
			return handleA, nil
		case 2:
			return nil, dupErr
		default:
			return nil, errors.New("unexpected bind call")
		}
	}

	aDone := make(chan error, 1)
	go func() {
		aDone <- runner.Start(t.Context())
	}()
	<-aBound

	if err := runner.Start(t.Context()); !errors.Is(err, dupErr) {
		t.Fatalf("Start B err = %v, want %v", err, dupErr)
	}

	close(releaseA)
	if err := <-aDone; err != nil {
		t.Fatalf("Start A: %v", err)
	}
	if handleA.stopCount.Load() != 0 {
		t.Fatalf("failed competing bind stopped sole healthy handle %d times, want 0", handleA.stopCount.Load())
	}

	runner.Stop()
	if handleA.stopCount.Load() != 1 {
		t.Fatalf("Runner.Stop stop count on handle A = %d, want 1", handleA.stopCount.Load())
	}
}
