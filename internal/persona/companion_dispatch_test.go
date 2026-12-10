package persona

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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
)

type publishedMsg struct {
	subject string
	msgID   string
	data    []byte
}

type recordingPublisher struct {
	mu       sync.Mutex
	msgs     []publishedMsg
	failNext map[string]int
}

func (p *recordingPublisher) PublishToStreamWithMsgID(_ context.Context, subject string, data []byte, msgID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failNext[subject] > 0 {
		p.failNext[subject]--
		return errors.New("injected stream publish failure")
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	p.msgs = append(p.msgs, publishedMsg{subject: subject, msgID: msgID, data: cp})
	return nil
}

func (p *recordingPublisher) byPrefix(prefix string) []publishedMsg {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []publishedMsg
	for _, m := range p.msgs {
		if len(m.subject) >= len(prefix) && m.subject[:len(prefix)] == prefix {
			out = append(out, m)
		}
	}
	return out
}

type controllableTool struct {
	def      payload.ToolDefinition
	mu       sync.Mutex
	calls    int
	failNext int
}

func (c *controllableTool) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{c.def}
}

func (c *controllableTool) Execute(_ context.Context, call ToolCall) (ToolResult, error) {
	c.mu.Lock()
	c.calls++
	fail := c.failNext > 0
	if fail {
		c.failNext--
	}
	c.mu.Unlock()
	if fail {
		return ToolResult{CallID: call.ID, Name: call.Name, Error: "transient graph outage", ErrorKind: ToolErrorNetwork},
			errors.New("transient graph outage")
	}
	return ToolResult{CallID: call.ID, Name: call.Name, Content: `{"ok":true}`, StopLoop: true}, nil
}

func (c *controllableTool) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func validCompanionTaskForDispatchTest(t *testing.T, suffix string) *payload.TaskMessage {
	t.Helper()
	actionID := "act-comp-" + suffix
	turnID := payload.TurnIDForAction(actionID)
	task, err := Companion().Task(TaskRequest{
		Identity: Identity{
			TurnID:       turnID,
			TurnEntityID: "c360.dep1.world1.engine.turn." + turnID,
			ActionID:     actionID,
			SceneID:      "c360.dep1.world1.world.location.gatehouse",
			ContextRef:   "c360.dep1.world1.mystery.case.bellweather",
			PlayerID:     "c360.dep1.world1.world.player.rowan",
			CompanionID:  "c360.dep1.world1.world.character.kit",
			BondID:       "c360.dep1.world1.companion.companion-bond.rowan-kit",
		},
		Prompt: "Kit considers whether to warn Rowan.",
	})
	if err != nil {
		t.Fatalf("build companion task: %v", err)
	}
	return &task
}

func companionToolSuccessJSON() []byte {
	return []byte(fmt.Sprintf(`{
		"id": "comp-ok",
		"choices": [{
			"index": 0,
			"message": {
				"role": "assistant",
				"tool_calls": [{
					"id": "tc-1",
					"type": "function",
					"function": {
						"name": %q,
						"arguments": "{\"kind\":\"silent\",\"evidence_refs\":[]}"
					}
				}]
			},
			"finish_reason": "tool_calls"
		}],
		"usage": {"prompt_tokens": 42, "completion_tokens": 9, "total_tokens": 51}
	}`, Companion().Tool.Name))
}

func newCompanionDispatchRunner(
	t *testing.T, srvURL string, dispatch DispatchStore, pub *recordingPublisher, tool *controllableTool,
) (*Runner, *message.Decoder) {
	return newCompanionDispatchRunnerWithClock(t, srvURL, dispatch, pub, tool, nil)
}

func newCompanionDispatchRunnerWithClock(
	t *testing.T, srvURL string, dispatch DispatchStore, pub *recordingPublisher, tool *controllableTool, clock func() time.Time,
) (*Runner, *message.Decoder) {
	t.Helper()
	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatalf("RegisterAllPayloads: %v", err)
	}
	tools := NewToolRegistry()
	if err := tools.RegisterExecutor(tool); err != nil {
		t.Fatalf("RegisterExecutor: %v", err)
	}
	models := &model.Registry{
		Endpoints: map[string]*model.EndpointConfig{
			"mock": {Provider: "openai", URL: srvURL + "/v1", Model: "mock-companion", SupportsTools: true},
		},
		Capabilities: map[string]*model.CapabilityConfig{
			CapabilityCompanion: {Preferred: []string{"mock"}, RequiresTools: true},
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
		Clock:    clock,
		ModelClientFactory: func(r *model.ResolvedEndpoint, ep *model.EndpointConfig) (ChatClient, error) {
			return modelwire.NewClient(r, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
		},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.publisher = pub
	return runner, message.NewDecoder(reg)
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_NewRunnerRequiresDispatchStore(t *testing.T) {
	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatal(err)
	}
	_, err := NewRunner(RunnerConfig{
		Client:  &natsclient.Client{},
		Models:  &model.Registry{},
		Decoder: message.NewDecoder(reg),
		Tools:   NewToolRegistry(),
		Store:   stubPromptStore{},
	})
	if err == nil {
		t.Fatal("NewRunner succeeded without a durable DispatchStore")
	}
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CompanionRedirect307And308_CountsOnePOSTAcrossBothRoutesIncludingRedelivery(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var totalPOSTs, primaryPOSTs, redirectPOSTs atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					totalPOSTs.Add(1)
				}
				switch r.URL.Path {
				case "/v1/chat/completions":
					primaryPOSTs.Add(1)
					w.Header().Set("Location", "/alt/chat/completions")
					w.WriteHeader(status)
				case "/alt/chat/completions":
					redirectPOSTs.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(companionToolSuccessJSON())
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			dispatch := NewMemoryDispatchStore()
			pub := &recordingPublisher{failNext: map[string]int{}}
			tool := &controllableTool{def: Companion().Tool}
			runner1, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
			task := validCompanionTaskForDispatchTest(t, strconv.Itoa(status))

			if err := runner1.ExecuteTask(t.Context(), task); err != nil {
				t.Fatalf("first ExecuteTask: %v", err)
			}
			// Simulate restart + JetStream redelivery after redirect failure.
			runner2, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
			if err := runner2.ExecuteTask(t.Context(), task); err != nil {
				t.Fatalf("redelivery ExecuteTask: %v", err)
			}

			if totalPOSTs.Load() != 1 || primaryPOSTs.Load() != 1 || redirectPOSTs.Load() != 0 {
				t.Fatalf("POST counts = total:%d primary:%d redirect:%d, want 1/1/0",
					totalPOSTs.Load(), primaryPOSTs.Load(), redirectPOSTs.Load())
			}
			if fails := pub.byPrefix(LoopFailedSubjectPrefix); len(fails) != 1 {
				t.Fatalf("LoopFailedEvent count = %d, want 1", len(fails))
			}
		})
	}
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CompanionCrashBoundaries_AtMostOnePOSTAndReusesSpendPair(t *testing.T) {
	t.Run("crash before reservation sends once on recovery", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(companionToolSuccessJSON())
		}))
		defer srv.Close()

		dispatch := NewMemoryDispatchStore()
		dispatch.failCreateOnce = true
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		runner1, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		task := validCompanionTaskForDispatchTest(t, "before-reserve")

		if err := runner1.ExecuteTask(t.Context(), task); err == nil {
			t.Fatal("expected failure before reservation")
		}
		if posts.Load() != 0 {
			t.Fatalf("posts before reservation = %d, want 0", posts.Load())
		}

		runner2, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := runner2.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("recovery ExecuteTask: %v", err)
		}
		if posts.Load() != 1 || tool.callCount() != 1 {
			t.Fatalf("posts=%d toolCalls=%d, want 1/1", posts.Load(), tool.callCount())
		}
	})

	t.Run("abandoned reservation before send takes bounded failure with 0 POSTs", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(companionToolSuccessJSON())
		}))
		defer srv.Close()

		dispatch := NewMemoryDispatchStore()
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		task := validCompanionTaskForDispatchTest(t, "abandoned-before-send")
		digest, _ := taskMessageDigest(task)
		if _, err := dispatch.Create(t.Context(), task.TaskID, DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role,
			TaskDigest: encodeDigest(digest), OwnerID: "crashed-runner",
			State: DispatchStateReserved, Iteration: 1,
		}); err != nil {
			t.Fatal(err)
		}

		runner, decoder := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := runner.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("recovery ExecuteTask: %v", err)
		}
		if posts.Load() != 0 || tool.callCount() != 0 {
			t.Fatalf("posts=%d toolCalls=%d, want 0/0 (never resend abandoned reservation)", posts.Load(), tool.callCount())
		}
		spends := pub.byPrefix(SpendSubjectPrefix)
		if len(spends) != 1 {
			t.Fatalf("indeterminate spend count = %d, want 1", len(spends))
		}
		msg, err := decoder.Decode(spends[0].data)
		if err != nil {
			t.Fatalf("decode spend: %v", err)
		}
		if ev := msg.Payload().(*payload.ModelCallEvent); ev.Status != "indeterminate" {
			t.Fatalf("spend status = %q, want indeterminate", ev.Status)
		}
		if fails := pub.byPrefix(LoopFailedSubjectPrefix); len(fails) != 1 {
			t.Fatalf("LoopFailedEvent count = %d, want 1", len(fails))
		}
	})

	t.Run("abandoned reservation after send without durable outcome takes bounded failure with 1 POST", func(t *testing.T) {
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

		dispatch := NewMemoryDispatchStore()
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		task := validCompanionTaskForDispatchTest(t, "abandoned-after-send")

		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		runner1, _ := newCompanionDispatchRunnerWithClock(t, srv.URL, dispatch, pub, tool, clock)
		callCtx, cancel := context.WithCancel(t.Context())
		done1 := make(chan error, 1)
		go func() {
			done1 <- runner1.ExecuteTask(callCtx, task)
		}()
		<-entered
		cancel() // simulate crash mid-flight before any response bytes arrive
		releaseServer()
		if err := <-done1; err == nil {
			t.Fatal("expected cancelled mid-flight execution to return error")
		}
		if rec, _, err := dispatch.Get(t.Context(), task.TaskID); err != nil || rec.State != DispatchStateReserved {
			t.Fatalf("post-crash dispatch record = %+v err=%v, want Reserved", rec, err)
		}

		// Before lease expiry, another runner refuses to take over the reservation.
		runner2, decoder := newCompanionDispatchRunnerWithClock(t, srv.URL, dispatch, pub, tool, clock)
		if err := runner2.ExecuteTask(t.Context(), task); !errors.Is(err, ErrDispatchActive) {
			t.Fatalf("pre-expiry recovery err = %v, want ErrDispatchActive", err)
		}
		if posts.Load() != 1 {
			t.Fatalf("posts during active lease = %d, want 1", posts.Load())
		}

		// Once the reservation lease expires, restarted runner recovers without resending.
		clockMu.Lock()
		now = now.Add(CompanionTimeout + time.Second)
		clockMu.Unlock()
		if err := runner2.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("recovery ExecuteTask: %v", err)
		}
		if posts.Load() != 1 {
			t.Fatalf("total POSTs = %d, want 1 (must not resend)", posts.Load())
		}
		spends := pub.byPrefix(SpendSubjectPrefix)
		if len(spends) != 1 {
			t.Fatalf("indeterminate spend count = %d, want 1", len(spends))
		}
		msg, err := decoder.Decode(spends[0].data)
		if err != nil {
			t.Fatalf("decode spend: %v", err)
		}
		if ev := msg.Payload().(*payload.ModelCallEvent); ev.Status != "indeterminate" {
			t.Fatalf("spend status = %q, want indeterminate", ev.Status)
		}
		if fails := pub.byPrefix(LoopFailedSubjectPrefix); len(fails) != 1 {
			t.Fatalf("LoopFailedEvent count = %d, want 1", len(fails))
		}
	})

	t.Run("crash after response persists exact spend MsgID+payload and replays without second POST", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(companionToolSuccessJSON())
		}))
		defer srv.Close()

		dispatch := NewMemoryDispatchStore()
		pub := &recordingPublisher{failNext: map[string]int{SpendSubjectPrefix + "companion": 3}}
		tool := &controllableTool{def: Companion().Tool, failNext: 1}
		task := validCompanionTaskForDispatchTest(t, "replay-spend-and-tool")

		// Attempt 1: POST succeeds, response + spend pair persisted in KV, spend flush fails.
		runner1, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := runner1.ExecuteTask(t.Context(), task); err == nil {
			t.Fatal("expected spend flush error on attempt 1")
		}
		rec, _, err := dispatch.Get(t.Context(), task.TaskID)
		if err != nil || rec.State != DispatchStateResponded || len(rec.Spends) != 1 {
			t.Fatalf("persisted record = %+v err=%v, want Responded with 1 spend", rec, err)
		}
		savedSpend := rec.Spends[0]

		// Attempt 2 (restarted runner): spend flush succeeds with saved MsgID+payload, tool fails transiently.
		runner2, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := runner2.ExecuteTask(t.Context(), task); err == nil {
			t.Fatal("expected transient tool error on attempt 2")
		}

		// Attempt 3 (restarted runner): replays saved spend pair + idempotent tool commit, marks Completed.
		runner3, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := runner3.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("attempt 3 ExecuteTask: %v", err)
		}

		// Attempt 4 (redelivery after completion before AGENT ack): instant no-op.
		runner4, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := runner4.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("attempt 4 ExecuteTask: %v", err)
		}

		if posts.Load() != 1 {
			t.Fatalf("total POSTs across 4 deliveries = %d, want 1", posts.Load())
		}
		spends := pub.byPrefix(SpendSubjectPrefix)
		if len(spends) != 2 {
			t.Fatalf("published spend attempts = %d, want 2 (attempt 2 + attempt 3 idempotent replay)", len(spends))
		}
		for i, got := range spends {
			if got.msgID != savedSpend.MsgID || !bytes.Equal(got.data, savedSpend.Data) {
				t.Fatalf("spend[%d] drifted from persisted pair: got (%q, %dB) want (%q, %dB)",
					i, got.msgID, len(got.data), savedSpend.MsgID, len(savedSpend.Data))
			}
		}
	})

	t.Run("concurrent delivery cannot take over active send and conflicting digest terminates", func(t *testing.T) {
		var posts atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			close(entered)
			<-release
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(companionToolSuccessJSON())
		}))
		defer srv.Close()
		defer releaseServer()

		dispatch := NewMemoryDispatchStore()
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		task := validCompanionTaskForDispatchTest(t, "concurrent")
		runner, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)

		done1 := make(chan error, 1)
		go func() {
			done1 <- runner.ExecuteTask(t.Context(), task)
		}()
		<-entered

		// Concurrent delivery on active send (same runner AND separate runner) must be refused without taking over or sending.
		if err := runner.ExecuteTask(t.Context(), task); err == nil {
			t.Fatal("same-runner concurrent delivery during active send succeeded")
		}
		runner2, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := runner2.ExecuteTask(t.Context(), task); !errors.Is(err, ErrDispatchActive) {
			t.Fatalf("separate-runner concurrent delivery err = %v, want ErrDispatchActive", err)
		}
		releaseServer()
		if err := <-done1; err != nil {
			t.Fatalf("active send failed: %v", err)
		}
		if posts.Load() != 1 || tool.callCount() != 1 {
			t.Fatalf("posts=%d toolCalls=%d, want 1/1", posts.Load(), tool.callCount())
		}

		// Conflicting task digest on the same TaskID must terminate permanently with 0 extra POSTs.
		conflict := validCompanionTaskForDispatchTest(t, "conflict-alt")
		conflict.TaskID = task.TaskID
		err := runner.ExecuteTask(t.Context(), conflict)
		var permErr *natsclient.PermanentDeliveryError
		if !errors.As(err, &permErr) {
			t.Fatalf("conflicting digest err = %v, want PermanentDeliveryError", err)
		}
		if posts.Load() != 1 {
			t.Fatalf("posts after conflict = %d, want 1", posts.Load())
		}
	})
}
