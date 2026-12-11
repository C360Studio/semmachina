package persona

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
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

type scriptedChroniclerChat struct {
	mu      sync.Mutex
	calls   atomic.Int32
	handler func(call int, req modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error)
}

func (c *scriptedChroniclerChat) ChatCompletion(
	_ context.Context, req modelwire.ChatCompletionRequest,
) (*modelwire.ChatCompletionResponse, error) {
	n := int(c.calls.Add(1))
	c.mu.Lock()
	h := c.handler
	c.mu.Unlock()
	if h == nil {
		return nil, errors.New("no scripted handler")
	}
	return h(n, req)
}

type chroniclerRecordingPub struct {
	mu       sync.Mutex
	messages []recordedPubMsg
}

type recordedPubMsg struct {
	subject string
	msgID   string
	data    []byte
}

func (p *chroniclerRecordingPub) PublishToStreamWithMsgID(
	_ context.Context, subject string, data []byte, msgID string,
) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = append(p.messages, recordedPubMsg{
		subject: subject, msgID: msgID, data: append([]byte(nil), data...),
	})
	return nil
}

func (p *chroniclerRecordingPub) countPrefix(prefix string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, m := range p.messages {
		if len(m.subject) >= len(prefix) && m.subject[:len(prefix)] == prefix {
			n++
		}
	}
	return n
}

type scriptedChroniclerTool struct {
	def     payload.ToolDefinition
	calls   atomic.Int32
	execute func(n int, call ToolCall) (ToolResult, error)
}

func (t *scriptedChroniclerTool) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{t.def}
}

func (t *scriptedChroniclerTool) Execute(_ context.Context, call ToolCall) (ToolResult, error) {
	n := int(t.calls.Add(1))
	if t.execute != nil {
		return t.execute(n, call)
	}
	return ToolResult{CallID: call.ID, Name: call.Name, Content: `{"ok":true}`, StopLoop: true}, nil
}

func buildChroniclerTestRunner(
	t *testing.T,
	chat ChatClient,
	dispatch DispatchStore,
	chroniclerExec ToolExecutor,
) (*Runner, *chroniclerRecordingPub) {
	t.Helper()
	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatalf("RegisterAllPayloads: %v", err)
	}
	tools := NewToolRegistry()
	for _, spec := range Specs() {
		if spec.Role == RoleChronicler && chroniclerExec != nil {
			if err := tools.RegisterExecutor(chroniclerExec); err != nil {
				t.Fatalf("register chronicler tool: %v", err)
			}
			continue
		}
		if err := tools.RegisterExecutor(stubToolExecutor{def: spec.Tool}); err != nil {
			t.Fatalf("register tool %s: %v", spec.Tool.Name, err)
		}
	}
	models := &model.Registry{
		Endpoints: map[string]*model.EndpointConfig{
			"mock": {Provider: "openai", URL: "http://127.0.0.1:1/v1", Model: "mock-large", SupportsTools: true},
		},
		Capabilities: map[string]*model.CapabilityConfig{
			CapabilityCasekeeping:  {Preferred: []string{"mock"}, RequiresTools: true},
			CapabilityCompanion:    {Preferred: []string{"mock"}, RequiresTools: true},
			CapabilityAdjudication: {Preferred: []string{"mock"}, RequiresTools: true},
			CapabilityNarration:    {Preferred: []string{"mock"}, RequiresTools: true},
			CapabilityChronicling:  {Preferred: []string{"mock"}, RequiresTools: true},
		},
		Defaults: model.DefaultsConfig{Model: "mock"},
	}
	runner, err := NewRunner(RunnerConfig{
		Client:   &natsclient.Client{},
		Models:   models,
		Decoder:  message.NewDecoder(reg),
		Tools:    tools,
		Store:    stubPromptStore{},
		Dispatch: dispatch,
		ModelClientFactory: func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error) {
			return chat, nil
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	pub := &chroniclerRecordingPub{}
	runner.publisher = pub
	return runner, pub
}

func makeChroniclerTask(t *testing.T, actionID string) payload.TaskMessage {
	t.Helper()
	turnID := payload.TurnIDForAction(actionID)
	turnEntityID := "c360.local.w1.engine.turn." + turnID
	task, err := Chronicler().Task(TaskRequest{
		Identity: Identity{
			TurnID:       turnID,
			TurnEntityID: turnEntityID,
			ActionID:     actionID,
			SceneID:      "c360.local.w1.world.scene.gatehouse",
		},
		Prompt: "Chronicle the gatehouse turn.",
	})
	if err != nil {
		t.Fatalf("Chronicler().Task: %v", err)
	}
	meta := ChroniclerMetadata{
		Identity: Identity{
			TurnID:       turnID,
			TurnEntityID: turnEntityID,
			ActionID:     actionID,
			SceneID:      "c360.local.w1.world.scene.gatehouse",
		},
		LocationID:     "c360.local.w1.world.location.gatehouse",
		ActorIDs:       []string{"c360.local.w1.world.character.hollis", "c360.local.w1.world.character.rook"},
		LedgerSequence: 1,
		SalienceLevel:  vocabulary.SalienceHigh,
		SalienceMarker: vocabulary.SalienceMarkerCriticalOutcome,
		NarrationRef:   "obj://objectstore/turn/" + turnID + "/narration",
		VerdictRef:     "obj://objectstore/turn/" + turnID + "/verdict",
		EffectsRef:     "obj://objectstore/turn/" + turnID + "/effects",
	}
	if err := meta.StampTo(task.Metadata); err != nil {
		t.Fatalf("StampTo: %v", err)
	}
	return task
}

// spec: chronicler / CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
// spec: chronicler / ObjectStore-first vignette, source-turn accusation routing, and audience-safe fields
func TestChroniclerSpec_FlatStrictSchemaAndMetadataRoundTrip(t *testing.T) {
	spec := Chronicler()
	if spec.Role != RoleChronicler || spec.Slot != SlotLarge || spec.Capability != CapabilityChronicling ||
		spec.MaxIterations != 2 || spec.Timeout != 120*time.Second || spec.Artifact != vocabulary.ChronicleVignetteRef {
		t.Fatalf("unexpected Chronicler spec: %+v", spec)
	}
	if BackgroundTaskSubjectFor(RoleChronicler) != "agent.background.chronicler" {
		t.Fatalf("BackgroundTaskSubjectFor = %q, want agent.background.chronicler", BackgroundTaskSubjectFor(RoleChronicler))
	}
	if !spec.Tool.Strict || spec.Tool.Name != ChroniclerToolName {
		t.Fatalf("Chronicler tool must be strict submit_chronicle: %+v", spec.Tool)
	}
	props, ok := spec.Tool.Parameters["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties type = %T", spec.Tool.Parameters["properties"])
	}
	gotProps := make([]string, 0, len(props))
	for k, raw := range props {
		gotProps = append(gotProps, k)
		m, _ := raw.(map[string]any)
		if m["type"] != "string" {
			t.Fatalf("property %q type = %v, want flat string", k, m["type"])
		}
	}
	slices.Sort(gotProps)
	if !slices.Equal(gotProps, []string{"prose", "summary", "title"}) {
		t.Fatalf("submit_chronicle properties = %v, want [prose summary title]", gotProps)
	}

	task := makeChroniclerTask(t, "act-meta")
	decoded, err := ChroniclerMetadataFrom(task.Metadata)
	if err != nil {
		t.Fatalf("ChroniclerMetadataFrom: %v", err)
	}
	if decoded.LedgerSequence != 1 || decoded.RollRef != "" || len(decoded.ActorIDs) != 2 {
		t.Fatalf("decoded metadata = %+v", decoded)
	}
}

// spec: chronicler / CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
func TestRunner_ChroniclerPersonaDispatchSuppressesPreBirthDuplicateAndPostFailureRedelivery(t *testing.T) {
	t.Run("two copies queued before entity birth buy 1 provider call total", func(t *testing.T) {
		dispatch := NewMemoryDispatchStore()
		chat := &scriptedChroniclerChat{
			handler: func(_ int, _ modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
				return &modelwire.ChatCompletionResponse{
					ID:    "resp-1",
					Model: "mock-large",
					Usage: &modelwire.Usage{PromptTokens: 100, CompletionTokens: 40, TotalTokens: 140},
					Choices: []modelwire.Choice{{
						FinishReason: "tool_calls",
						Message: &modelwire.Message{
							Role: "assistant",
							ToolCalls: []modelwire.ToolCall{{
								ID:   "call-1",
								Type: "function",
								Function: modelwire.Function{
									Name:      ChroniclerToolName,
									Arguments: `{"title":"Gatehouse","summary":"The gate yielded.","prose":"Iron gave way."}`,
								},
							}},
						},
					}},
				}, nil
			},
		}
		exec := &scriptedChroniclerTool{def: Chronicler().Tool}
		runner, pub := buildChroniclerTestRunner(t, chat, dispatch, exec)
		task := makeChroniclerTask(t, "act-dup-1")

		if err := runner.ExecuteTask(t.Context(), &task); err != nil {
			t.Fatalf("first delivery ExecuteTask: %v", err)
		}
		if err := runner.ExecuteTask(t.Context(), &task); err != nil {
			t.Fatalf("second delivery ExecuteTask: %v", err)
		}

		if got := chat.calls.Load(); got != 1 {
			t.Fatalf("provider calls across two deliveries = %d, want 1", got)
		}
		if got := exec.calls.Load(); got != 1 {
			t.Fatalf("submit_chronicle executions across two deliveries = %d, want 1", got)
		}
		if got := pub.countPrefix("agent.spend.chronicler"); got != 1 {
			t.Fatalf("agent.spend.chronicler events = %d, want 1", got)
		}
		rec, _, err := dispatch.Get(t.Context(), task.TaskID)
		if err != nil || rec.State != DispatchStateCompleted {
			t.Fatalf("persisted dispatch record = (%+v, %v), want state=completed", rec, err)
		}
	})

	t.Run("terminal max_iterations exhaustion consumes task identity so duplicate makes 0 extra calls", func(t *testing.T) {
		dispatch := NewMemoryDispatchStore()
		chat := &scriptedChroniclerChat{
			handler: func(_ int, _ modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
				return &modelwire.ChatCompletionResponse{
					ID:    "resp-bad",
					Model: "mock-large",
					Usage: &modelwire.Usage{PromptTokens: 50, CompletionTokens: 10, TotalTokens: 60},
					Choices: []modelwire.Choice{{
						FinishReason: "stop",
						Message:      &modelwire.Message{Role: "assistant", Content: json.RawMessage(`"plain text without tool"`)},
					}},
				}, nil
			},
		}
		exec := &scriptedChroniclerTool{def: Chronicler().Tool}
		runner, pub := buildChroniclerTestRunner(t, chat, dispatch, exec)
		task := makeChroniclerTask(t, "act-exhaust-1")

		if err := runner.ExecuteTask(t.Context(), &task); err != nil {
			t.Fatalf("first exhausting delivery ExecuteTask: %v", err)
		}
		if got := chat.calls.Load(); got != ChroniclerMaxIterations {
			t.Fatalf("first delivery provider calls = %d, want %d", got, ChroniclerMaxIterations)
		}
		if got := pub.countPrefix(LoopFailedSubjectPrefix); got != 1 {
			t.Fatalf("loop failed events = %d, want 1", got)
		}

		// Second delivery after terminal failure (with no chronicle entity created!) must make 0 calls.
		if err := runner.ExecuteTask(t.Context(), &task); err != nil {
			t.Fatalf("second delivery after terminal failure ExecuteTask: %v", err)
		}
		if got := chat.calls.Load(); got != ChroniclerMaxIterations {
			t.Fatalf("provider calls after post-failure duplicate = %d, want %d (0 extra)", got, ChroniclerMaxIterations)
		}
		if got := pub.countPrefix("agent.spend.chronicler"); got != ChroniclerMaxIterations {
			t.Fatalf("spend events after post-failure duplicate = %d, want %d (0 extra)", got, ChroniclerMaxIterations)
		}
	})

	t.Run("transient tool network error replays responded record without re-calling provider", func(t *testing.T) {
		dispatch := NewMemoryDispatchStore()
		chat := &scriptedChroniclerChat{
			handler: func(_ int, _ modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
				return &modelwire.ChatCompletionResponse{
					ID:    "resp-replay",
					Model: "mock-large",
					Usage: &modelwire.Usage{PromptTokens: 80, CompletionTokens: 30, TotalTokens: 110},
					Choices: []modelwire.Choice{{
						FinishReason: "tool_calls",
						Message: &modelwire.Message{
							Role: "assistant",
							ToolCalls: []modelwire.ToolCall{{
								ID:   "call-replay",
								Type: "function",
								Function: modelwire.Function{
									Name:      ChroniclerToolName,
									Arguments: `{"title":"Gatehouse","summary":"Summary.","prose":"Prose."}`,
								},
							}},
						},
					}},
				}, nil
			},
		}
		transientErr := errors.New("temporary graph timeout")
		exec := &scriptedChroniclerTool{
			def: Chronicler().Tool,
			execute: func(n int, call ToolCall) (ToolResult, error) {
				if n == 1 {
					return ToolResult{CallID: call.ID, Name: call.Name, ErrorKind: ToolErrorNetwork, Error: transientErr.Error()}, transientErr
				}
				return ToolResult{CallID: call.ID, Name: call.Name, Content: `{"ok":true}`, StopLoop: true}, nil
			},
		}
		runner, _ := buildChroniclerTestRunner(t, chat, dispatch, exec)
		task := makeChroniclerTask(t, "act-net-1")

		if err := runner.ExecuteTask(t.Context(), &task); !errors.Is(err, transientErr) {
			t.Fatalf("first delivery err = %v, want transientErr", err)
		}
		if err := runner.ExecuteTask(t.Context(), &task); err != nil {
			t.Fatalf("redelivery ExecuteTask: %v", err)
		}
		if got := chat.calls.Load(); got != 1 {
			t.Fatalf("provider calls across transient tool retry = %d, want 1", got)
		}
		if got := exec.calls.Load(); got != 2 {
			t.Fatalf("tool calls across transient tool retry = %d, want 2", got)
		}
	})
}

// spec: chronicler / CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
func TestRunner_ChroniclerYieldsToInFlightInteractiveTurn(t *testing.T) {
	dispatch := NewMemoryDispatchStore()
	interactiveEntered := make(chan struct{})
	releaseInteractive := make(chan struct{})
	var eventsMu sync.Mutex
	var order []string

	chat := &scriptedChroniclerChat{
		handler: func(_ int, req modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
			toolName := req.Tools[0].Function.Name
			if toolName == NarrationToolName {
				eventsMu.Lock()
				order = append(order, "interactive-start")
				eventsMu.Unlock()
				close(interactiveEntered)
				<-releaseInteractive
				eventsMu.Lock()
				order = append(order, "interactive-end")
				eventsMu.Unlock()
				return &modelwire.ChatCompletionResponse{
					ID: "narr-1", Model: "mock-large",
					Choices: []modelwire.Choice{{
						FinishReason: "tool_calls",
						Message: &modelwire.Message{
							Role: "assistant",
							ToolCalls: []modelwire.ToolCall{{
								ID: "c1", Type: "function",
								Function: modelwire.Function{Name: NarrationToolName, Arguments: `{"prose":"Live turn.","salience":"none"}`},
							}},
						},
					}},
				}, nil
			}
			eventsMu.Lock()
			order = append(order, "chronicler-call")
			eventsMu.Unlock()
			return &modelwire.ChatCompletionResponse{
				ID: "chron-1", Model: "mock-large",
				Choices: []modelwire.Choice{{
					FinishReason: "tool_calls",
					Message: &modelwire.Message{
						Role: "assistant",
						ToolCalls: []modelwire.ToolCall{{
							ID: "c2", Type: "function",
							Function: modelwire.Function{Name: ChroniclerToolName, Arguments: `{"title":"T","summary":"S","prose":"P"}`},
						}},
					},
				}},
			}, nil
		},
	}

	runner, _ := buildChroniclerTestRunner(t, chat, dispatch, nil)
	narrTask, err := Narrator().Task(TaskRequest{
		Identity: Identity{
			TurnID:       "turn-act-live",
			TurnEntityID: "c360.local.w1.engine.turn.turn-act-live",
			ActionID:     "act-live",
			SceneID:      "c360.local.w1.world.scene.gatehouse",
		},
		Band:   vocabulary.BandFull,
		Prompt: "Narrate live turn.",
	})
	if err != nil {
		t.Fatalf("Narrator().Task: %v", err)
	}
	chronTask := makeChroniclerTask(t, "act-bg")

	narrErrCh := make(chan error, 1)
	go func() {
		narrErrCh <- runner.ExecuteTask(t.Context(), &narrTask)
	}()
	<-interactiveEntered

	chronErrCh := make(chan error, 1)
	go func() {
		chronErrCh <- runner.ExecuteTask(t.Context(), &chronTask)
	}()

	// Give the background goroutine a brief moment to reach waitForInteractiveIdle,
	// then confirm it has NOT called the provider while the interactive turn holds its slot.
	time.Sleep(25 * time.Millisecond)
	eventsMu.Lock()
	snapshot := slices.Clone(order)
	eventsMu.Unlock()
	if !slices.Equal(snapshot, []string{"interactive-start"}) {
		t.Fatalf("chronicler ran while interactive turn was in flight: %v", snapshot)
	}

	close(releaseInteractive)
	if err := <-narrErrCh; err != nil {
		t.Fatalf("interactive ExecuteTask: %v", err)
	}
	if err := <-chronErrCh; err != nil {
		t.Fatalf("chronicler ExecuteTask: %v", err)
	}

	eventsMu.Lock()
	finalOrder := slices.Clone(order)
	eventsMu.Unlock()
	wantOrder := []string{"interactive-start", "interactive-end", "chronicler-call"}
	if !slices.Equal(finalOrder, wantOrder) {
		t.Fatalf("execution order = %v, want %v", finalOrder, wantOrder)
	}
}

// spec: chronicler / CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
func TestRunner_ChroniclerRespondedReplaySucceedsWithFailingClientFactory(t *testing.T) {
	dispatch := NewMemoryDispatchStore()
	task := makeChroniclerTask(t, "act-crash-replay")
	digest, err := taskMessageDigest(&task)
	if err != nil {
		t.Fatalf("taskMessageDigest: %v", err)
	}
	spendEvent := &payload.ModelCallEvent{
		LoopID:       task.TaskID,
		TaskID:       task.TaskID,
		TurnID:       stringMeta(task.Metadata, MetadataKeyTurnID),
		TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID),
		Role:         task.Role,
		Capability:   task.Model,
		Model:        "mock-large",
		Iteration:    1,
		Attempt:      1,
		Status:       "ok",
		RecordedAt:   time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC),
	}
	spendBytes, err := json.Marshal(message.NewBaseMessage(spendEvent.Schema(), spendEvent, RunnerSource))
	if err != nil {
		t.Fatalf("marshal spend event: %v", err)
	}

	// Seed a durably persisted DispatchStateResponded record simulating a crash
	// right after the paid model response landed in PERSONA_DISPATCH and before
	// spend flush or submit_chronicle execution ran.
	if _, err := dispatch.Create(t.Context(), task.TaskID, DispatchRecord{
		TaskID:     task.TaskID,
		LoopID:     task.TaskID,
		Role:       task.Role,
		TaskDigest: encodeDigest(digest),
		OwnerID:    "crashed-instance",
		State:      DispatchStateResponded,
		Iteration:  1,
		Spends: []pendingSpend{{
			MsgID: newSpendMsgID(task.TaskID, 1, 1),
			Data:  spendBytes,
		}},
		Resp: &modelwire.ChatCompletionResponse{
			ID:    "resp-paid",
			Model: "mock-large",
			Choices: []modelwire.Choice{{
				FinishReason: "tool_calls",
				Message: &modelwire.Message{
					Role: "assistant",
					ToolCalls: []modelwire.ToolCall{{
						ID:   "call-paid",
						Type: "function",
						Function: modelwire.Function{
							Name:      ChroniclerToolName,
							Arguments: `{"title":"Paid Vignette","summary":"Saved summary.","prose":"Saved prose."}`,
						},
					}},
				},
			}},
		},
	}); err != nil {
		t.Fatalf("seed DispatchStateResponded: %v", err)
	}

	var clientCreations atomic.Int32
	exec := &scriptedChroniclerTool{def: Chronicler().Tool}
	runner, pub := buildChroniclerTestRunner(t, nil, dispatch, exec)
	runner.newClient = func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error) {
		clientCreations.Add(1)
		return nil, errors.New("provider client factory offline during crash recovery")
	}

	rawTask, err := json.Marshal(message.NewBaseMessage(task.Schema(), &task, "chronicler-intake"))
	if err != nil {
		t.Fatalf("marshal TaskMessage envelope: %v", err)
	}
	if err := runner.HandleTask(t.Context(), rawTask); err != nil {
		t.Fatalf("HandleTask replay failed when client factory was unavailable: %v", err)
	}

	if got := clientCreations.Load(); got != 0 {
		t.Fatalf("client creations during DispatchStateResponded replay = %d, want 0", got)
	}
	if got := exec.calls.Load(); got != 1 {
		t.Fatalf("submit_chronicle tool executions = %d, want 1", got)
	}
	if got := pub.countPrefix("agent.spend.chronicler"); got != 1 {
		t.Fatalf("flushed agent.spend.chronicler events = %d, want 1", got)
	}
	if got := pub.countPrefix(LoopFailedSubjectPrefix); got != 0 {
		t.Fatalf("unexpected loop failed events = %d, want 0", got)
	}
	rec, _, err := dispatch.Get(t.Context(), task.TaskID)
	if err != nil || rec.State != DispatchStateCompleted {
		t.Fatalf("dispatch state after replay = (%+v, %v), want completed", rec, err)
	}
}

// spec: chronicler / CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
func TestRunner_HandleTaskRefusesMalformedChroniclerTasksBeforeReservationOrBilling(t *testing.T) {
	malformedCases := map[string]func(*payload.TaskMessage){
		"missing ledger_sequence": func(tm *payload.TaskMessage) {
			delete(tm.Metadata, MetadataKeyLedgerSequence)
		},
		"missing location_id": func(tm *payload.TaskMessage) {
			delete(tm.Metadata, MetadataKeyLocationID)
		},
		"mismatched chronicler task_id": func(tm *payload.TaskMessage) {
			tm.TaskID = "chronicler-foreign-turn"
		},
		"resumed task_id suffix on chronicler": func(tm *payload.TaskMessage) {
			tm.TaskID = "chronicler/" + stringMeta(tm.Metadata, MetadataKeyTurnID) + "/resume/1"
		},
		"wrongly typed actor_ids slice": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyActorIDs] = []any{"c360.local.w1.world.character.rook"}
		},
		"nil actor_ids": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyActorIDs] = nil
		},
		"empty entry in actor_ids": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyActorIDs] = "c360.local.w1.world.character.rook,"
		},
		"wrongly typed numeric roll_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyRollRef] = 42
		},
		"explicit empty roll_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyRollRef] = ""
		},
		"wrongly typed bool effects_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyEffectsRef] = true
		},
		"nil effects_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyEffectsRef] = nil
		},
		"forbidden cross-role outcome band": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyBand] = "full"
		},
		"verdict_ref supplied as narration_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyNarrationRef] = tm.Metadata[MetadataKeyVerdictRef]
		},
		"narration_ref supplied as verdict_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyVerdictRef] = tm.Metadata[MetadataKeyNarrationRef]
		},
		"effects_ref supplied as roll_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyRollRef] = tm.Metadata[MetadataKeyEffectsRef]
		},
		"roll_ref supplied as effects_ref": func(tm *payload.TaskMessage) {
			turnID := stringMeta(tm.Metadata, MetadataKeyTurnID)
			tm.Metadata[MetadataKeyEffectsRef] = "obj://objectstore/turn/" + turnID + "/roll"
		},
		"vignette subject ref supplied as narration_ref": func(tm *payload.TaskMessage) {
			turnID := stringMeta(tm.Metadata, MetadataKeyTurnID)
			tm.Metadata[MetadataKeyNarrationRef] = "obj://objectstore/chronicle/" + turnID + "/vignette"
		},
		"foreign turn narration_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyNarrationRef] = "obj://objectstore/turn/turn-foreign/narration"
		},
		"foreign turn verdict_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyVerdictRef] = "obj://objectstore/turn/turn-foreign/verdict"
		},
		"foreign turn roll_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyRollRef] = "obj://objectstore/turn/turn-foreign/roll"
		},
		"foreign turn effects_ref": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyEffectsRef] = "obj://objectstore/turn/turn-foreign/effects"
		},
		"mismatched storage instance across narration_ref and verdict_ref": func(tm *payload.TaskMessage) {
			turnID := stringMeta(tm.Metadata, MetadataKeyTurnID)
			tm.Metadata[MetadataKeyVerdictRef] = "obj://foreignstore/turn/" + turnID + "/verdict"
		},
		"turn_entity_id supplied as location_id": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyLocationID] = tm.Metadata[MetadataKeyTurnEntityID]
		},
		"scene_id supplied as location_id": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyLocationID] = tm.Metadata[MetadataKeySceneID]
		},
		"location_id supplied as scene_id": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeySceneID] = tm.Metadata[MetadataKeyLocationID]
		},
		"location_id supplied in actor_ids": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyActorIDs] = "c360.local.w1.world.character.rook,c360.local.w1.world.location.gatehouse"
		},
		"item entity supplied in actor_ids": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyActorIDs] = "c360.local.w1.world.item.crowbar"
		},
		"player entity supplied in actor_ids": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyActorIDs] = "c360.local.w1.world.player.one"
		},
		"foreign world_ns on scene_id": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeySceneID] = "c360.local.w2.world.scene.gatehouse"
		},
		"foreign world_ns on location_id": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyLocationID] = "c360.local.w2.world.location.gatehouse"
		},
		"foreign world_ns in actor_ids": func(tm *payload.TaskMessage) {
			tm.Metadata[MetadataKeyActorIDs] = "c360.local.w2.world.character.rook"
		},
		"wrong domain on turn_entity_id": func(tm *payload.TaskMessage) {
			turnID := stringMeta(tm.Metadata, MetadataKeyTurnID)
			tm.Metadata[MetadataKeyTurnEntityID] = "c360.local.w1.world.turn." + turnID
		},
	}

	for name, mutate := range malformedCases {
		t.Run(name, func(t *testing.T) {
			dispatch := NewMemoryDispatchStore()
			var clientCreations atomic.Int32
			chat := &scriptedChroniclerChat{}
			exec := &scriptedChroniclerTool{def: Chronicler().Tool}
			runner, pub := buildChroniclerTestRunner(t, chat, dispatch, exec)
			runner.newClient = func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error) {
				clientCreations.Add(1)
				return chat, nil
			}

			task := makeChroniclerTask(t, "act-bad-meta")
			mutate(&task)
			rawTask, err := json.Marshal(message.NewBaseMessage(task.Schema(), &task, "chronicler-intake"))
			if err != nil {
				t.Fatalf("marshal TaskMessage envelope: %v", err)
			}

			handleErr := runner.HandleTask(t.Context(), rawTask)
			var permErr *natsclient.PermanentDeliveryError
			if !errors.As(handleErr, &permErr) {
				t.Fatalf("HandleTask(%s) err = %v, want PermanentDeliveryError", name, handleErr)
			}
			if got := clientCreations.Load(); got != 0 {
				t.Fatalf("client creations for malformed task (%s) = %d, want 0", name, got)
			}
			if got := chat.calls.Load(); got != 0 {
				t.Fatalf("model calls for malformed task (%s) = %d, want 0", name, got)
			}
			if got := exec.calls.Load(); got != 0 {
				t.Fatalf("tool executions for malformed task (%s) = %d, want 0", name, got)
			}
			if len(pub.messages) != 0 {
				t.Fatalf("published %d message(s) for malformed task (%s), want 0", len(pub.messages), name)
			}
			if _, _, getErr := dispatch.Get(t.Context(), task.TaskID); !errors.Is(getErr, ErrDispatchNotFound) {
				t.Fatalf("malformed task (%s) reserved PERSONA_DISPATCH key %q (err=%v)", name, task.TaskID, getErr)
			}
		})
	}

	// Positive control: genuinely absent optional keys (actor_ids, roll_ref, effects_ref)
	// remain valid and execute normally.
	dispatch := NewMemoryDispatchStore()
	chat := &scriptedChroniclerChat{
		handler: func(_ int, _ modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error) {
			return &modelwire.ChatCompletionResponse{
				ID: "resp-absent-opt", Model: "mock-large",
				Choices: []modelwire.Choice{{
					FinishReason: "tool_calls",
					Message: &modelwire.Message{
						Role: "assistant",
						ToolCalls: []modelwire.ToolCall{{
							ID: "c-opt", Type: "function",
							Function: modelwire.Function{
								Name:      ChroniclerToolName,
								Arguments: `{"title":"No Roll","summary":"Clean.","prose":"Prose."}`,
							},
						}},
					},
				}},
			}, nil
		},
	}
	exec := &scriptedChroniclerTool{def: Chronicler().Tool}
	runner, pub := buildChroniclerTestRunner(t, chat, dispatch, exec)
	validTask := makeChroniclerTask(t, "act-absent-opt")
	delete(validTask.Metadata, MetadataKeyActorIDs)
	delete(validTask.Metadata, MetadataKeyRollRef)
	delete(validTask.Metadata, MetadataKeyEffectsRef)
	rawValid, err := json.Marshal(message.NewBaseMessage(validTask.Schema(), &validTask, "chronicler-intake"))
	if err != nil {
		t.Fatalf("marshal valid TaskMessage: %v", err)
	}
	if err := runner.HandleTask(t.Context(), rawValid); err != nil {
		t.Fatalf("HandleTask with absent optional keys failed: %v", err)
	}
	if exec.calls.Load() != 1 || pub.countPrefix("agent.spend.chronicler") != 1 {
		t.Fatalf("absent-optional control calls=%d spends=%d, want 1 and 1",
			exec.calls.Load(), pub.countPrefix("agent.spend.chronicler"))
	}
}
