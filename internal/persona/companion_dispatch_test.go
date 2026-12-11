package persona

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/model"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/storage"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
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
		now = now.Add(CompanionTimeout + DispatchPersistMargin + time.Second)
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

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CompanionLeaseBoundsSendAndSaveBudget(t *testing.T) {
	t.Run("clock advance past callTimeout during Create aborts before HTTP send", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(companionToolSuccessJSON())
		}))
		defer srv.Close()

		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		dispatch := NewMemoryDispatchStore()
		dispatch.onCreate = func() {
			clockMu.Lock()
			now = now.Add(CompanionTimeout + 50*time.Millisecond)
			clockMu.Unlock()
		}
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		task := validCompanionTaskForDispatchTest(t, "lease-create-stall")
		runner1, _ := newCompanionDispatchRunnerWithClock(t, srv.URL, dispatch, pub, tool, clock)

		if err := runner1.ExecuteTask(t.Context(), task); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("post-Create exhausted sendBudget err = %v, want context.DeadlineExceeded", err)
		}
		if posts.Load() != 0 {
			t.Fatalf("posts = %d, want 0 (must not send HTTP after send budget exhausted)", posts.Load())
		}
		// Still inside DispatchPersistMargin: contender cannot take over yet.
		runner2, _ := newCompanionDispatchRunnerWithClock(t, srv.URL, dispatch, pub, tool, clock)
		if err := runner2.ExecuteTask(t.Context(), task); !errors.Is(err, ErrDispatchActive) {
			t.Fatalf("contender within persist margin err = %v, want ErrDispatchActive", err)
		}
		// Once LeaseUntil expires, recovery completes cleanly with 0 POSTs.
		clockMu.Lock()
		now = now.Add(DispatchPersistMargin + time.Second)
		clockMu.Unlock()
		if err := runner2.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("post-expiry recovery err = %v", err)
		}
		if posts.Load() != 0 {
			t.Fatalf("total posts after recovery = %d, want 0", posts.Load())
		}
	})

	t.Run("partial clock advance during Create bounds live HTTP timeout inside lease so contender cannot steal reservation", func(t *testing.T) {
		var posts atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(companionToolSuccessJSON())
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

		const callBudget = 200 * time.Millisecond
		dispatch := NewMemoryDispatchStore()
		dispatch.onCreate = func() {
			clockMu.Lock()
			// Consume 160ms during Create so only 40ms of send budget remains before
			// LeaseUntil - DispatchPersistMargin.
			now = now.Add(160 * time.Millisecond)
			clockMu.Unlock()
		}
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		task := validCompanionTaskForDispatchTest(t, "lease-partial-create")
		task.Timeout = callBudget.String()
		runner1, _ := newCompanionDispatchRunnerWithClock(t, srv.URL, dispatch, pub, tool, clock)
		runner2, _ := newCompanionDispatchRunnerWithClock(t, srv.URL, dispatch, pub, tool, clock)

		done1 := make(chan error, 1)
		go func() { done1 <- runner1.ExecuteTask(t.Context(), task) }()
		<-entered

		// Advance clock to callBudget (past sendDeadline, still inside DispatchPersistMargin):
		// runner2 MUST be refused with ErrDispatchActive while runner1's bounded HTTP times out
		// and persists Responded cleanly without CAS conflict.
		clockMu.Lock()
		now = now.Add(40 * time.Millisecond)
		clockMu.Unlock()
		if err := runner2.ExecuteTask(t.Context(), task); !errors.Is(err, ErrDispatchActive) {
			t.Fatalf("contender at callTimeout boundary err = %v, want ErrDispatchActive", err)
		}
		if err := <-done1; err != nil {
			t.Fatalf("owner bounded-timeout completion err = %v, want nil", err)
		}
		releaseServer()
		if posts.Load() != 1 {
			t.Fatalf("posts = %d, want 1", posts.Load())
		}
		rec, _, err := dispatch.Get(t.Context(), task.TaskID)
		if err != nil || rec.State != DispatchStateCompleted {
			t.Fatalf("final record = %+v err=%v, want Completed", rec, err)
		}
	})

	t.Run("owner stalled past LeaseUntil stops before Update or tool commit", func(t *testing.T) {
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

		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		dispatch := NewMemoryDispatchStore()
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		task := validCompanionTaskForDispatchTest(t, "lease-stalled-past-expiry")
		runner1, _ := newCompanionDispatchRunnerWithClock(t, srv.URL, dispatch, pub, tool, clock)
		runner2, _ := newCompanionDispatchRunnerWithClock(t, srv.URL, dispatch, pub, tool, clock)

		done1 := make(chan error, 1)
		go func() { done1 <- runner1.ExecuteTask(t.Context(), task) }()
		<-entered

		// Simulate owner stalled past LeaseUntil; contender takes over cleanly.
		clockMu.Lock()
		now = now.Add(CompanionTimeout + DispatchPersistMargin + time.Second)
		clockMu.Unlock()
		if err := runner2.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("post-expiry contender recovery err = %v", err)
		}
		releaseServer()
		if err := <-done1; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stalled owner err = %v, want context.DeadlineExceeded", err)
		}
		if posts.Load() != 1 || tool.callCount() != 0 {
			t.Fatalf("posts=%d toolCalls=%d, want 1/0", posts.Load(), tool.callCount())
		}
	})
}

func makeValidPendingSpendForTest(t *testing.T, taskID, loopID, role string) pendingSpend {
	t.Helper()
	ev := &payload.ModelCallEvent{
		LoopID:     loopID,
		TaskID:     taskID,
		Role:       role,
		Capability: CapabilityCompanion,
		Model:      "mock-companion",
		Iteration:  1,
		Attempt:    1,
		Status:     "ok",
		RecordedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
	}
	data, err := json.Marshal(message.NewBaseMessage(ev.Schema(), ev, RunnerSource))
	if err != nil {
		t.Fatalf("marshal valid spend: %v", err)
	}
	return pendingSpend{MsgID: newSpendMsgID(loopID, 1, 1), Data: data}
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CorruptDurableDispatchRecordTerminatesBeforeSpendOrEffects(t *testing.T) {
	task := validCompanionTaskForDispatchTest(t, "corrupt-kv")
	digest, err := taskMessageDigest(task)
	if err != nil {
		t.Fatal(err)
	}
	digestHex := encodeDigest(digest)

	mustJSON := func(v any) []byte {
		b, mErr := json.Marshal(v)
		if mErr != nil {
			t.Fatal(mErr)
		}
		return b
	}
	validSpend := []pendingSpend{makeValidPendingSpendForTest(t, task.TaskID, task.TaskID, task.Role)}
	validToolResp := &modelwire.ChatCompletionResponse{
		ID: "r1",
		Choices: []modelwire.Choice{{
			Index:        0,
			FinishReason: "tool_calls",
			Message: &modelwire.Message{
				Role: "assistant",
				ToolCalls: []modelwire.ToolCall{{
					ID:       "tc-1",
					Type:     "function",
					Function: modelwire.Function{Name: Companion().Tool.Name, Arguments: `{"kind":"silent","evidence_refs":[]}`},
				}},
			},
		}},
	}
	cases := []struct {
		name string
		raw  []byte
	}{
		{name: "invalid JSON", raw: []byte("{not-json")},
		{name: "responded nil resp and empty call_err", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
		})},
		{name: "responded empty choices", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
			Resp: &modelwire.ChatCompletionResponse{ID: "r1"},
		})},
		{name: "responded nil first message", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
			Resp: &modelwire.ChatCompletionResponse{ID: "r1", Choices: []modelwire.Choice{{Index: 0}}},
		})},
		{name: "responded success missing spends", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Resp: validToolResp,
		})},
		{name: "responded failure missing spends", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, CallErr: "provider 400",
		})},
		{name: "responded success non-JSON spend bytes", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Resp: validToolResp,
			Spends: []pendingSpend{{MsgID: "spend-1", Data: []byte("arbitrary-non-json")}},
		})},
		{name: "responded success wrong JSON object spend", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Resp: validToolResp,
			Spends: []pendingSpend{{MsgID: "spend-1", Data: []byte(`{"id":"not-a-spend-event"}`)}},
		})},
		{name: "responded success spend mismatched task_id", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Resp: validToolResp,
			Spends: []pendingSpend{makeValidPendingSpendForTest(t, "other-task-id", task.TaskID, task.Role)},
		})},
		{name: "responded success spend mismatched loop_id", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Resp: validToolResp,
			Spends: []pendingSpend{makeValidPendingSpendForTest(t, task.TaskID, "other-loop-id", task.Role)},
		})},
		{name: "responded failure spend mismatched role", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, CallErr: "provider 400",
			Spends: []pendingSpend{makeValidPendingSpendForTest(t, task.TaskID, task.TaskID, string(RoleNarrator))},
		})},
		{name: "unknown dispatch state", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchState("bogus"), Iteration: 1,
		})},
		{name: "missing task digest", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role,
			State: DispatchStateCompleted, Iteration: 1,
		})},
		{name: "malformed spend missing msg_id", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, CallErr: "err",
			Spends: []pendingSpend{{MsgID: "", Data: validSpend[0].Data}},
		})},
		{name: "malformed spend empty data", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, CallErr: "err",
			Spends: []pendingSpend{{MsgID: "spend-1", Data: nil}},
		})},
		{name: "responded resp_ref missing object", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
			RespRef: &DispatchBlobRef{
				Key: dispatchRespObjectPrefix("testworld") + strings.Repeat("a", 64), SHA256: strings.Repeat("a", 64), Bytes: 128,
			},
		})},
		{name: "responded dual inline resp and resp_ref", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
			Resp: validToolResp,
			RespRef: &DispatchBlobRef{
				Key: dispatchRespObjectPrefix("testworld") + strings.Repeat("b", 64), SHA256: strings.Repeat("b", 64), Bytes: 128,
			},
		})},
		{name: "responded resp_ref wrong world prefix", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
			RespRef: &DispatchBlobRef{
				Key: dispatchRespObjectPrefix("otherworld") + strings.Repeat("d", 64), SHA256: strings.Repeat("d", 64), Bytes: 128,
			},
		})},
		{name: "responded resp_ref exceeds max wire bytes", raw: mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
			RespRef: &DispatchBlobRef{
				Key: dispatchRespObjectPrefix("testworld") + strings.Repeat("e", 64), SHA256: strings.Repeat("e", 64), Bytes: modelwire.MaxResponseBytes + 1,
			},
		})},
		{name: "record_ref missing object", raw: mustJSON(dispatchKVEnvelope{
			RecordRef: &DispatchBlobRef{
				Key: dispatchRecordObjectPrefix("testworld") + strings.Repeat("f", 64), SHA256: strings.Repeat("f", 64), Bytes: 256,
			},
		})},
		{name: "record_ref mixed with inline fields", raw: []byte(fmt.Sprintf(
			`{"task_id":%q,"record_ref":{"key":%q,"sha256":%q,"bytes":128}}`,
			task.TaskID, dispatchRecordObjectPrefix("testworld")+strings.Repeat("1", 64), strings.Repeat("1", 64),
		))},
	}

	t.Run("responded resp_ref invalid modelwire JSON", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		badWire := []byte(`{"id":"bad","choices":[]}`)
		sum := sha256.Sum256(badWire)
		blobDigest := hex.EncodeToString(sum[:])
		objKey := dispatchRespObjectPrefix("testworld") + blobDigest
		dispatch := NewMemoryDispatchStore()
		dispatch.memBlobs.putRawObject(objKey, badWire)
		dispatch.putRaw(task.TaskID, mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
			RespRef: &DispatchBlobRef{Key: objKey, SHA256: blobDigest, Bytes: len(badWire)},
		}))
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		runner, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		err := runner.ExecuteTask(t.Context(), task)
		var permErr *natsclient.PermanentDeliveryError
		if !errors.As(err, &permErr) || !errors.Is(err, ErrDispatchCorrupt) {
			t.Fatalf("bad wire object err = %v, want PermanentDeliveryError wrapping ErrDispatchCorrupt", err)
		}
		if posts.Load() != 0 || tool.callCount() != 0 || len(pub.byPrefix(SpendSubjectPrefix)) != 0 {
			t.Fatalf("side effects on bad wire object: posts=%d tools=%d spends=%d",
				posts.Load(), tool.callCount(), len(pub.byPrefix(SpendSubjectPrefix)))
		}
	})

	t.Run("responded resp_ref sha256 mismatch and truncated/oversized object", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		digestHexBlob := strings.Repeat("c", 64)
		objKey := dispatchRespObjectPrefix("testworld") + digestHexBlob
		validWireBody := companionToolSuccessJSON()
		for _, tc := range []struct {
			name     string
			stored   []byte
			refBytes int
		}{
			{name: "sha256 mismatch on valid wire JSON", stored: validWireBody, refBytes: len(validWireBody)},
			{name: "truncated", stored: []byte(`{"short":1}`), refBytes: 64},
			{name: "oversized", stored: []byte(`{"longer_than_declared":true}`), refBytes: 8},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dispatch := NewMemoryDispatchStore()
				dispatch.memBlobs.putRawObject(objKey, tc.stored)
				dispatch.putRaw(task.TaskID, mustJSON(DispatchRecord{
					TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
					State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
					RespRef: &DispatchBlobRef{Key: objKey, SHA256: digestHexBlob, Bytes: tc.refBytes},
				}))
				pub := &recordingPublisher{failNext: map[string]int{}}
				tool := &controllableTool{def: Companion().Tool}
				runner, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
				err := runner.ExecuteTask(t.Context(), task)
				var permErr *natsclient.PermanentDeliveryError
				if !errors.As(err, &permErr) || !errors.Is(err, ErrDispatchCorrupt) {
					t.Fatalf("%s err = %v, want PermanentDeliveryError wrapping ErrDispatchCorrupt", tc.name, err)
				}
				if posts.Load() != 0 || tool.callCount() != 0 || len(pub.byPrefix(SpendSubjectPrefix)) != 0 {
					t.Fatalf("side effects on %s: posts=%d tools=%d spends=%d",
						tc.name, posts.Load(), tool.callCount(), len(pub.byPrefix(SpendSubjectPrefix)))
				}
			})
		}
	})

	t.Run("transient ObjectStore open error is retryable without resending", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		rawWire := companionToolSuccessJSON()
		sum := sha256.Sum256(rawWire)
		blobDigest := hex.EncodeToString(sum[:])
		objKey := dispatchRespObjectPrefix("testworld") + blobDigest
		dispatch := NewMemoryDispatchStore()
		dispatch.memBlobs.putRawObject(objKey, rawWire)
		dispatch.memBlobs.openErr = func(string) error { return errors.New("temporary objectstore network blip") }
		dispatch.putRaw(task.TaskID, mustJSON(DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
			RespRef: &DispatchBlobRef{Key: objKey, SHA256: blobDigest, Bytes: len(rawWire)},
		}))
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		runner, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		err := runner.ExecuteTask(t.Context(), task)
		if err == nil {
			t.Fatal("expected retryable error on transient ObjectStore failure")
		}
		var permErr *natsclient.PermanentDeliveryError
		if errors.As(err, &permErr) || errors.Is(err, ErrDispatchCorrupt) {
			t.Fatalf("transient ObjectStore error must stay retryable, got %v", err)
		}
		// Clear transient fault and retry: completes cleanly with 0 HTTP POSTs.
		dispatch.memBlobs.openErr = nil
		if err := runner.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("retry after transient ObjectStore fault: %v", err)
		}
		if posts.Load() != 0 || tool.callCount() != 1 || len(pub.byPrefix(SpendSubjectPrefix)) != 1 {
			t.Fatalf("posts=%d tools=%d spends=%d, want 0/1/1", posts.Load(), tool.callCount(), len(pub.byPrefix(SpendSubjectPrefix)))
		}
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				posts.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			dispatch := NewMemoryDispatchStore()
			dispatch.putRaw(task.TaskID, tc.raw)
			pub := &recordingPublisher{failNext: map[string]int{}}
			tool := &controllableTool{def: Companion().Tool}
			runner, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)

			err := runner.ExecuteTask(t.Context(), task)
			var permErr *natsclient.PermanentDeliveryError
			if !errors.As(err, &permErr) {
				t.Fatalf("corrupt record err = %v, want PermanentDeliveryError", err)
			}
			if !errors.Is(err, ErrDispatchCorrupt) {
				t.Fatalf("corrupt record err = %v, want ErrDispatchCorrupt", err)
			}
			if posts.Load() != 0 || tool.callCount() != 0 || len(pub.byPrefix(SpendSubjectPrefix)) != 0 {
				t.Fatalf("side effects on corrupt record: posts=%d tools=%d spends=%d",
					posts.Load(), tool.callCount(), len(pub.byPrefix(SpendSubjectPrefix)))
			}
		})
	}
}

type validatingCompanionTool struct {
	def       payload.ToolDefinition
	mu        sync.Mutex
	calls     int
	committed []string
}

func (v *validatingCompanionTool) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{v.def}
}

func (v *validatingCompanionTool) Execute(_ context.Context, call ToolCall) (ToolResult, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	if _, hasPadding := call.Arguments["padding"]; hasPadding {
		return ToolResult{
			CallID: call.ID, Name: call.Name, Error: "unknown field padding", ErrorKind: ToolErrorInvalidArgs,
		}, nil
	}
	v.committed = append(v.committed, call.ID)
	return ToolResult{CallID: call.ID, Name: call.Name, Content: `{"ok":true}`, StopLoop: true}, nil
}

func (v *validatingCompanionTool) snapshot() (int, []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]string, len(v.committed))
	copy(out, v.committed)
	return v.calls, out
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CompanionChunkedMultiToolCallPreservesExactOrderAcrossRestart(t *testing.T) {
	newValidatingRunner := func(t *testing.T, srvURL string, dispatch DispatchStore, pub *recordingPublisher, tool ToolExecutor) *Runner {
		t.Helper()
		reg := payloadregistry.New()
		if err := payload.RegisterAllPayloads(reg); err != nil {
			t.Fatal(err)
		}
		tools := NewToolRegistry()
		if err := tools.RegisterExecutor(tool); err != nil {
			t.Fatal(err)
		}
		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock": {Provider: "openai", URL: srvURL + "/v1", Model: "mock", SupportsTools: true},
			},
			Capabilities: map[string]*model.CapabilityConfig{
				CapabilityCompanion: {Preferred: []string{"mock"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock"},
		}
		r, err := NewRunner(RunnerConfig{
			Client: &natsclient.Client{}, Models: models, Decoder: message.NewDecoder(reg),
			Tools: tools, Store: stubPromptStore{}, Dispatch: dispatch,
			ModelClientFactory: func(res *model.ResolvedEndpoint, ep *model.EndpointConfig) (ChatClient, error) {
				return modelwire.NewClient(res, ep, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		r.publisher = pub
		return r
	}

	hugeInvalidArgs := `{"kind":"silent","padding":"` + strings.Repeat("x", 800*1024) + `"}`
	// 4 MiB of literal HTML-sensitive characters (<, >, &) stays ~4 MiB on the
	// HTTP wire (within modelwire.MaxResponseBytes = 8 MiB) but would expand to
	// ~24 MiB if re-encoded via default Go json.Marshal.
	htmlHugeInvalidArgs := `{"kind":"silent","padding":"` + strings.Repeat("<>&&", 1024*1024) + `"}`
	validSilentArgs := `{"kind":"silent","evidence_refs":[]}`
	cases := []struct {
		name           string
		suffix         string
		toolCalls      []map[string]any
		wantCommitID   string
		wantFails      int
		wantLiteralLT  bool
		wantMinWireLen int
	}{
		{
			name:   "valid first plus 800 KiB trailing call commits first",
			suffix: "chunk-valid-first",
			toolCalls: []map[string]any{
				{"id": "tc-valid-1", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": validSilentArgs}},
				{"id": "tc-huge-2", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": hugeInvalidArgs}},
			},
			wantCommitID: "tc-valid-1",
		},
		{
			name:   "invalid 800 KiB first plus valid second commits second",
			suffix: "chunk-invalid-first",
			toolCalls: []map[string]any{
				{"id": "tc-huge-1", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": hugeInvalidArgs}},
				{"id": "tc-valid-2", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": validSilentArgs}},
			},
			wantCommitID: "tc-valid-2",
		},
		{
			name:   "single invalid 800 KiB call reaches bounded failure with 1 spend",
			suffix: "chunk-only-invalid",
			toolCalls: []map[string]any{
				{"id": "tc-huge-only", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": hugeInvalidArgs}},
			},
			wantFails: 1,
		},
		{
			name:   "valid first plus 4 MiB literal HTML-sensitive trailing call commits first with original usage",
			suffix: "chunk-html-valid-first",
			toolCalls: []map[string]any{
				{"id": "tc-html-valid-1", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": validSilentArgs}},
				{"id": "tc-html-huge-2", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": htmlHugeInvalidArgs}},
			},
			wantCommitID:   "tc-html-valid-1",
			wantLiteralLT:  true,
			wantMinWireLen: 4 << 20,
		},
		{
			name:   "invalid 4 MiB literal HTML-sensitive first call plus valid second commits second with original usage",
			suffix: "chunk-html-invalid-first",
			toolCalls: []map[string]any{
				{"id": "tc-html-huge-1", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": htmlHugeInvalidArgs}},
				{"id": "tc-html-valid-2", "type": "function", "function": map[string]any{"name": Companion().Tool.Name, "arguments": validSilentArgs}},
			},
			wantCommitID:   "tc-html-valid-2",
			wantLiteralLT:  true,
			wantMinWireLen: 4 << 20,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			var bodyBuf bytes.Buffer
			enc := json.NewEncoder(&bodyBuf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(map[string]any{
				"id": "comp-chunk",
				"choices": []map[string]any{{
					"index":         0,
					"finish_reason": "tool_calls",
					"message":       map[string]any{"role": "assistant", "tool_calls": tc.toolCalls},
				}},
				"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 200, "total_tokens": 300},
			}); err != nil {
				t.Fatal(err)
			}
			body := bytes.TrimSpace(bodyBuf.Bytes())
			if len(body) > modelwire.MaxResponseBytes {
				t.Fatalf("fixture wire body %d exceeds MaxResponseBytes %d", len(body), modelwire.MaxResponseBytes)
			}
			if tc.wantLiteralLT && !bytes.Contains(body, []byte("<>&&")) {
				t.Fatal("fixture wire body must carry literal unescaped <>&& bytes")
			}
			if tc.wantMinWireLen > 0 && len(body) < tc.wantMinWireLen {
				t.Fatalf("fixture wire body len = %d, want >= %d", len(body), tc.wantMinWireLen)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				posts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer srv.Close()

			dispatch := NewMemoryDispatchStore()
			pub := &recordingPublisher{failNext: map[string]int{SpendSubjectPrefix + "companion": 3}}
			tool := &validatingCompanionTool{def: Companion().Tool}
			task := validCompanionTaskForDispatchTest(t, tc.suffix)

			// Attempt 1: persists chunked Responded record, fails spend flush before effects.
			if err := newValidatingRunner(t, srv.URL, dispatch, pub, tool).ExecuteTask(t.Context(), task); err == nil {
				t.Fatal("expected spend flush error on attempt 1")
			}
			// Attempt 2 (restarted runner): replays chunks in exact order with 0 extra POSTs.
			if err := newValidatingRunner(t, srv.URL, dispatch, pub, tool).ExecuteTask(t.Context(), task); err != nil {
				t.Fatalf("restarted replay ExecuteTask: %v", err)
			}
			_, committed := tool.snapshot()
			spends := pub.byPrefix(SpendSubjectPrefix)
			if posts.Load() != 1 || len(spends) != 1 {
				t.Fatalf("posts=%d spends=%d, want 1/1", posts.Load(), len(spends))
			}
			decodedSpend, err := spendEnvelopeDecoder.Decode(spends[0].data)
			if err != nil {
				t.Fatalf("decode spend: %v", err)
			}
			ev, ok := decodedSpend.Payload().(*payload.ModelCallEvent)
			if !ok || ev.Status != "ok" || ev.PromptTokens != 100 || ev.CompletionTokens != 200 || ev.TotalTokens != 300 {
				t.Fatalf("spend event = %+v, want status=ok usage=100/200/300", ev)
			}
			if tc.wantCommitID != "" {
				if len(committed) != 1 || committed[0] != tc.wantCommitID {
					t.Fatalf("committed = %v, want [%s]", committed, tc.wantCommitID)
				}
			}
			if len(pub.byPrefix(LoopFailedSubjectPrefix)) != tc.wantFails {
				t.Fatalf("fails = %d, want %d", len(pub.byPrefix(LoopFailedSubjectPrefix)), tc.wantFails)
			}
		})
	}
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_AlternateRoleReusingDurableCompanionTaskIDTerminatesAfterRestart(t *testing.T) {
	for _, state := range []DispatchState{DispatchStateReserved, DispatchStateResponded, DispatchStateCompleted} {
		t.Run(string(state), func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				posts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(companionToolSuccessJSON())
			}))
			defer srv.Close()

			compTask := validCompanionTaskForDispatchTest(t, "alt-role-"+string(state))
			digest, err := taskMessageDigest(compTask)
			if err != nil {
				t.Fatal(err)
			}
			rec := DispatchRecord{
				TaskID: compTask.TaskID, LoopID: compTask.TaskID, Role: compTask.Role,
				TaskDigest: encodeDigest(digest), OwnerID: "prior-runner",
				State: state, Iteration: 1,
			}
			if state == DispatchStateResponded {
				rec.CallErr = "prior timeout"
				rec.Spends = []pendingSpend{makeValidPendingSpendForTest(t, compTask.TaskID, compTask.TaskID, compTask.Role)}
			}
			dispatch := NewMemoryDispatchStore()
			if _, err := dispatch.Create(t.Context(), compTask.TaskID, rec); err != nil {
				t.Fatal(err)
			}

			// Fresh restarted runner with adjudicator & narrator endpoints + tools registered.
			reg := payloadregistry.New()
			if err := payload.RegisterAllPayloads(reg); err != nil {
				t.Fatal(err)
			}
			tools := NewToolRegistry()
			adjTool := &controllableTool{def: Adjudicator().Tool}
			narrTool := &controllableTool{def: Narrator().Tool}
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
					CapabilityAdjudication: {Preferred: []string{"mock"}, RequiresTools: true},
					CapabilityNarration:    {Preferred: []string{"mock"}, RequiresTools: true},
					CapabilityCompanion:    {Preferred: []string{"mock"}, RequiresTools: true},
				},
				Defaults: model.DefaultsConfig{Model: "mock"},
			}
			pub := &recordingPublisher{failNext: map[string]int{}}
			freshRunner, err := NewRunner(RunnerConfig{
				Client: &natsclient.Client{}, Models: models, Decoder: message.NewDecoder(reg),
				Tools: tools, Store: stubPromptStore{}, Dispatch: dispatch,
			})
			if err != nil {
				t.Fatal(err)
			}
			freshRunner.publisher = pub

			baseID := Identity{
				TurnID:       payload.TurnIDForAction("act-alt-" + string(state)),
				TurnEntityID: "c360.dep1.world1.engine.turn." + payload.TurnIDForAction("act-alt-"+string(state)),
				ActionID:     "act-alt-" + string(state),
				SceneID:      "c360.dep1.world1.world.location.gatehouse",
			}
			narrTask, err := Narrator().Task(TaskRequest{Identity: baseID, Band: vocabulary.BandAuto, Prompt: "Narrate."})
			if err != nil {
				t.Fatal(err)
			}
			narrTask.TaskID = compTask.TaskID
			adjTask, err := Adjudicator().Task(TaskRequest{Identity: baseID, Prompt: "Judge."})
			if err != nil {
				t.Fatal(err)
			}
			adjTask.TaskID = compTask.TaskID

			for _, alt := range []*payload.TaskMessage{&narrTask, &adjTask} {
				err := freshRunner.ExecuteTask(t.Context(), alt)
				var permErr *natsclient.PermanentDeliveryError
				if !errors.As(err, &permErr) {
					t.Fatalf("role %s reusing companion TaskID err = %v, want PermanentDeliveryError", alt.Role, err)
				}
			}
			if posts.Load() != 0 || adjTool.callCount() != 0 || narrTool.callCount() != 0 || len(pub.byPrefix(SpendSubjectPrefix)) != 0 {
				t.Fatalf("alternate role incurred side effects: posts=%d adj=%d narr=%d spends=%d",
					posts.Load(), adjTool.callCount(), narrTool.callCount(), len(pub.byPrefix(SpendSubjectPrefix)))
			}
		})
	}
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestDispatchKVKey_BijectiveAndSafeForAllTaskIDs(t *testing.T) {
	longPlain := strings.Repeat("abcd", 2000)
	longSlash := strings.Repeat("abc/", 2000)
	longNonKV := strings.Repeat("a:b ", 2000)
	hugeID := strings.Repeat("huge-id/", 35000) // ~280 KiB
	longPlainSum := sha256.Sum256([]byte(longPlain))
	literalMatchingHex := hex.EncodeToString(longPlainSum[:])

	ids := []string{
		"companion-turn-1",
		"companion/turn-1/resume/1",
		"narrator:round2",
		"adjudicator/turn 1",
		"   ",
		"  ",
		" ",
		" task-with-spaces ",
		"task-with-spaces",
		".leading-dot",
		"trailing-dot.",
		"double..dot",
		"wild*card>key",
		"enc_bmFycmF0b3I6cm91bmQy",
		"blob_abcd_0",
		"sha_short",
		literalMatchingHex,
		longPlain,
		longSlash,
		longNonKV,
		hugeID,
	}
	seen := make(map[string]string, len(ids))
	for _, id := range ids {
		kvKey, err := dispatchKVKey(id)
		if err != nil {
			t.Fatalf("dispatchKVKey(%q): %v", clip(id, 40), err)
		}
		if !isLowerHex64(kvKey) {
			t.Fatalf("dispatchKVKey(%q) = %q, want 64-char lowercase hex sha256", clip(id, 40), kvKey)
		}
		if prev, dup := seen[kvKey]; dup {
			t.Fatalf("dispatchKVKey collision: %q and %q both mapped to %q", clip(prev, 40), clip(id, 40), kvKey)
		}
		seen[kvKey] = id
	}
	if _, err := dispatchKVKey(""); err == nil {
		t.Fatal("dispatchKVKey(\"\") succeeded, want error")
	}
	if got := sanitizeSubjectToken(hugeID); len(got) > maxSubjectTokenBytes {
		t.Fatalf("sanitizeSubjectToken(hugeID) len = %d, exceeds %d", len(got), maxSubjectTokenBytes)
	}
	if got := boundedMsgIDToken(hugeID); len(got) > maxSubjectTokenBytes {
		t.Fatalf("boundedMsgIDToken(hugeID) len = %d, exceeds %d", len(got), maxSubjectTokenBytes)
	}
	if got := boundedMsgIDToken("line1\r\nline2"); strings.ContainsAny(got, "\r\n") {
		t.Fatalf("boundedMsgIDToken allowed CR/LF: %q", got)
	}
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestDispatchStore_ObjectStoreSpillBoundariesAndCrashOrdering(t *testing.T) {
	ctx := t.Context()

	t.Run("inline vs ObjectStore spill across 512 KiB boundary and unreferenced object on failed CAS", func(t *testing.T) {
		dispatch := NewMemoryDispatchStore()
		task := validCompanionTaskForDispatchTest(t, "boundary-inline")
		digest, err := taskMessageDigest(task)
		if err != nil {
			t.Fatal(err)
		}
		digestHex := encodeDigest(digest)
		spends := []pendingSpend{makeValidPendingSpendForTest(t, task.TaskID, task.TaskID, task.Role)}

		// 1. Just below 512 KiB stays inline in KV with 0 ObjectStore objects.
		smallArgs := `{"kind":"silent","pad":"` + strings.Repeat("a", 200*1024) + `"}`
		smallRec := DispatchRecord{
			TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
			OwnerID: "r1", State: DispatchStateResponded, Iteration: 1, Spends: spends,
			Resp: &modelwire.ChatCompletionResponse{
				ID: "small", Choices: []modelwire.Choice{{Index: 0, Message: &modelwire.Message{
					Role: "assistant", ToolCalls: []modelwire.ToolCall{{
						ID: "tc1", Type: "function", Function: modelwire.Function{Name: Companion().Tool.Name, Arguments: smallArgs},
					}},
				}}},
			},
		}
		rev, err := dispatch.Create(ctx, task.TaskID, smallRec)
		if err != nil {
			t.Fatalf("Create inline record: %v", err)
		}
		if len(dispatch.memBlobs.objects) != 0 {
			t.Fatalf("inline record wrote %d objects to ObjectStore, want 0", len(dispatch.memBlobs.objects))
		}

		// 2. Just above 512 KiB spills response to ObjectStore before KV CAS Update.
		// Simulate crash between ObjectStore.Put and KV CAS Update (failUpdateOnce):
		// ObjectStore gets the unreferenced object, KV stays at rev, proving no durable outcome alone.
		bigArgs := `{"kind":"silent","pad":"` + strings.Repeat("b", 530*1024) + `"}`
		bigRec := smallRec
		bigRec.Resp = &modelwire.ChatCompletionResponse{
			ID: "big", Choices: []modelwire.Choice{{Index: 0, Message: &modelwire.Message{
				Role: "assistant", ToolCalls: []modelwire.ToolCall{{
					ID: "tc2", Type: "function", Function: modelwire.Function{Name: Companion().Tool.Name, Arguments: bigArgs},
				}},
			}}},
		}
		dispatch.failUpdateOnce = true
		if _, err := dispatch.Update(ctx, task.TaskID, bigRec, rev); err == nil {
			t.Fatal("expected injected KV update failure after ObjectStore.Put")
		}
		if len(dispatch.memBlobs.objects) != 1 {
			t.Fatalf("ObjectStore objects after pre-CAS crash = %d, want 1 unreferenced object", len(dispatch.memBlobs.objects))
		}
		loadedBefore, revBefore, err := dispatch.Get(ctx, task.TaskID)
		if err != nil || revBefore != rev || loadedBefore.Resp.ID != "small" {
			t.Fatalf("KV state mutated despite failed CAS: rev=%d/%d id=%q err=%v", revBefore, rev, loadedBefore.Resp.ID, err)
		}

		// Retry CAS Update succeeds and KV value holds a small RespRef header (< 512 KiB).
		if _, err := dispatch.Update(ctx, task.TaskID, bigRec, rev); err != nil {
			t.Fatalf("retry Update big record: %v", err)
		}
		rawKV, ok := dispatch.rawKV(task.TaskID)
		if !ok || len(rawKV) > dispatchInlineMaxBytes {
			t.Fatalf("spilled KV header size = %d (ok=%t), want <= %d", len(rawKV), ok, dispatchInlineMaxBytes)
		}
		loadedAfter, _, err := dispatch.Get(ctx, task.TaskID)
		if err != nil || loadedAfter.Resp == nil || loadedAfter.Resp.Choices[0].Message.ToolCalls[0].ID != "tc2" {
			t.Fatalf("loaded spilled record = %+v err=%v", loadedAfter, err)
		}
	})

	t.Run("huge 280 KiB TaskID spills Reserved, Responded, and Completed metadata to ObjectStore", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(companionToolSuccessJSON())
		}))
		defer srv.Close()

		hugeTaskID := strings.Repeat("huge-task-id/", 22000) // ~286 KiB -> TaskID+LoopID > 512 KiB
		task := validCompanionTaskForDispatchTest(t, "huge-meta")
		task.TaskID = hugeTaskID
		dispatch := NewMemoryDispatchStore()
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool, failNext: 1}

		// Runner 1: spills Reserved & Responded metadata to ObjectStore, fails tool once before Completed.
		r1, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := r1.ExecuteTask(ctx, task); err == nil {
			t.Fatal("expected transient tool error on runner 1")
		}
		rawKV, ok := dispatch.rawKV(hugeTaskID)
		if !ok || len(rawKV) > 512 {
			t.Fatalf("spilled metadata KV pointer size = %d (ok=%t), want tiny pointer <= 512 bytes", len(rawKV), ok)
		}
		// Runner 2: replays from ObjectStore without a second POST and spills Completed metadata cleanly.
		r2, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := r2.ExecuteTask(ctx, task); err != nil {
			t.Fatalf("runner 2 replay on huge TaskID: %v", err)
		}
		if posts.Load() != 1 || tool.callCount() != 2 || len(pub.byPrefix(SpendSubjectPrefix)) != 2 {
			t.Fatalf("posts=%d tools=%d spends=%d", posts.Load(), tool.callCount(), len(pub.byPrefix(SpendSubjectPrefix)))
		}
		rec, _, err := dispatch.Get(ctx, hugeTaskID)
		if err != nil || rec.State != DispatchStateCompleted || rec.TaskID != hugeTaskID {
			t.Fatalf("final huge record state=%s taskIDMatch=%t err=%v", rec.State, rec.TaskID == hugeTaskID, err)
		}
	})
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_CompanionWireCompaction_BoundsCallErrAndStripsExtraContentAndWhitespace(t *testing.T) {
	t.Run("800 KiB HTTP 400 body clips CallErr and persists Responded", func(t *testing.T) {
		var posts atomic.Int32
		errBody := strings.Repeat("bad-request-", 70000) // ~840 KiB (> 768 KiB KV limit)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(errBody))
		}))
		defer srv.Close()

		dispatch := NewMemoryDispatchStore()
		pub := &recordingPublisher{failNext: map[string]int{}}
		tool := &controllableTool{def: Companion().Tool}
		task := validCompanionTaskForDispatchTest(t, "clip-400")
		runner, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
		if err := runner.ExecuteTask(t.Context(), task); err != nil {
			t.Fatalf("ExecuteTask on 800 KiB 400 failed: %v", err)
		}
		if posts.Load() != 1 || len(pub.byPrefix(SpendSubjectPrefix)) != 1 || len(pub.byPrefix(LoopFailedSubjectPrefix)) != 1 {
			t.Fatalf("posts=%d spends=%d fails=%d, want 1/1/1",
				posts.Load(), len(pub.byPrefix(SpendSubjectPrefix)), len(pub.byPrefix(LoopFailedSubjectPrefix)))
		}
	})

	t.Run("800 KiB Gemini extra_content and 800 KiB JSON whitespace both commit tool call", func(t *testing.T) {
		bodies := [][]byte{
			[]byte(fmt.Sprintf(`{"id":"ec","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"tc1","type":"function","extra_content":{"google":{"thought_signature":%q}},"function":{"name":%q,"arguments":"{\"kind\":\"silent\",\"evidence_refs\":[]}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
				strings.Repeat("S", 820*1024), Companion().Tool.Name)),
			func() []byte {
				raw, err := json.Marshal(map[string]any{
					"id": "ws",
					"choices": []map[string]any{{
						"index": 0, "finish_reason": "tool_calls",
						"message": map[string]any{
							"role": "assistant",
							"tool_calls": []map[string]any{{
								"id": "tc2", "type": "function",
								"function": map[string]any{
									"name":      Companion().Tool.Name,
									"arguments": "{" + strings.Repeat(" ", 820*1024) + `"kind":"silent","evidence_refs":[]}`,
								},
							}},
						},
					}},
					"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
				})
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}(),
		}
		for i, body := range bodies {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				posts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			dispatch := NewMemoryDispatchStore()
			pub := &recordingPublisher{failNext: map[string]int{}}
			tool := &controllableTool{def: Companion().Tool}
			task := validCompanionTaskForDispatchTest(t, fmt.Sprintf("compact-%d", i))
			runner, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)
			err := runner.ExecuteTask(t.Context(), task)
			srv.Close()
			if err != nil {
				t.Fatalf("case %d ExecuteTask: %v", i, err)
			}
			if posts.Load() != 1 || tool.callCount() != 1 {
				t.Fatalf("case %d posts=%d toolCalls=%d, want 1/1", i, posts.Load(), tool.callCount())
			}
		}
	})
}

type scriptedBlobStore struct {
	openFn func(ctx context.Context, key string) (io.ReadCloser, error)
}

func (s *scriptedBlobStore) Put(context.Context, string, []byte) error {
	return errors.New("unexpected Put during read recovery test")
}

func (s *scriptedBlobStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	return s.openFn(ctx, key)
}

// spec: companion-support / Companion initiative is capped and idempotent
func TestRunner_ObjectStoreBlobErrorClassificationAcrossBothSpillForms(t *testing.T) {
	task := validCompanionTaskForDispatchTest(t, "blob-err-classify")
	digest, err := taskMessageDigest(task)
	if err != nil {
		t.Fatal(err)
	}
	digestHex := encodeDigest(digest)
	validSpend := []pendingSpend{makeValidPendingSpendForTest(t, task.TaskID, task.TaskID, task.Role)}
	mustJSON := func(v any) []byte {
		b, mErr := json.Marshal(v)
		if mErr != nil {
			t.Fatal(mErr)
		}
		return b
	}

	respDigest := strings.Repeat("a", 64)
	respKV := mustJSON(DispatchRecord{
		TaskID: task.TaskID, LoopID: task.TaskID, Role: task.Role, TaskDigest: digestHex,
		State: DispatchStateResponded, Iteration: 1, Spends: validSpend,
		RespRef: &DispatchBlobRef{
			Key: dispatchRespObjectPrefix("testworld") + respDigest, SHA256: respDigest, Bytes: 256,
		},
	})
	recDigest := strings.Repeat("b", 64)
	recKV := mustJSON(dispatchKVEnvelope{
		RecordRef: &DispatchBlobRef{
			Key: dispatchRecordObjectPrefix("testworld") + recDigest, SHA256: recDigest, Bytes: 512,
		},
	})

	spillForms := []struct {
		name  string
		rawKV []byte
	}{
		{name: "RespRef", rawKV: respKV},
		{name: "RecordRef", rawKV: recKV},
	}

	type faultCase struct {
		name        string
		site        string // "open" or "read"
		err         error
		wantCorrupt bool
		checkCause  func(t *testing.T, got error)
	}

	definitiveCases := []faultCase{
		{
			name: "open_storage_ErrObjectNotFound", site: "open",
			err: fmt.Errorf("Store.Open wrapped: %w", storage.ErrObjectNotFound), wantCorrupt: true,
			checkCause: func(t *testing.T, got error) {
				if !errors.Is(got, storage.ErrObjectNotFound) {
					t.Fatalf("missing wrapped cause storage.ErrObjectNotFound in %v", got)
				}
			},
		},
		{
			name: "open_jetstream_ErrObjectNotFound", site: "open",
			err: fmt.Errorf("wrapped: %w", jetstream.ErrObjectNotFound), wantCorrupt: true,
			checkCause: func(t *testing.T, got error) {
				if !errors.Is(got, jetstream.ErrObjectNotFound) {
					t.Fatalf("missing wrapped cause jetstream.ErrObjectNotFound in %v", got)
				}
			},
		},
		{
			name: "open_jetstream_ErrBadObjectMeta", site: "open",
			err: fmt.Errorf("semengine transient wrapper: %w", jetstream.ErrBadObjectMeta), wantCorrupt: true,
			checkCause: func(t *testing.T, got error) {
				if !errors.Is(got, jetstream.ErrBadObjectMeta) {
					t.Fatalf("missing wrapped cause jetstream.ErrBadObjectMeta in %v", got)
				}
			},
		},
		{
			name: "open_jetstream_ErrCantGetBucket", site: "open",
			err: fmt.Errorf("semengine transient wrapper: %w", jetstream.ErrCantGetBucket), wantCorrupt: true,
			checkCause: func(t *testing.T, got error) {
				if !errors.Is(got, jetstream.ErrCantGetBucket) {
					t.Fatalf("missing wrapped cause jetstream.ErrCantGetBucket in %v", got)
				}
			},
		},
		{
			name: "open_jetstream_ErrInvalidStoreName", site: "open",
			err: fmt.Errorf("semengine transient wrapper: %w", jetstream.ErrInvalidStoreName), wantCorrupt: true,
			checkCause: func(t *testing.T, got error) {
				if !errors.Is(got, jetstream.ErrInvalidStoreName) {
					t.Fatalf("missing wrapped cause jetstream.ErrInvalidStoreName in %v", got)
				}
			},
		},
		{
			name: "read_jetstream_ErrDigestMismatch", site: "read",
			err: jetstream.ErrDigestMismatch, wantCorrupt: true,
			checkCause: func(t *testing.T, got error) {
				if !errors.Is(got, jetstream.ErrDigestMismatch) {
					t.Fatalf("missing cause jetstream.ErrDigestMismatch in %v", got)
				}
			},
		},
		{
			name: "read_jetstream_ErrInvalidDigestFormat", site: "read",
			err: fmt.Errorf("wrapped: %w", jetstream.ErrInvalidDigestFormat), wantCorrupt: true,
			checkCause: func(t *testing.T, got error) {
				if !errors.Is(got, jetstream.ErrInvalidDigestFormat) {
					t.Fatalf("missing cause jetstream.ErrInvalidDigestFormat in %v", got)
				}
			},
		},
		{
			name: "read_base64_CorruptInputError", site: "read",
			err: fmt.Errorf("wrapped: %w", base64.CorruptInputError(4)), wantCorrupt: true,
			checkCause: func(t *testing.T, got error) {
				var b64Err base64.CorruptInputError
				if !errors.As(got, &b64Err) || b64Err != base64.CorruptInputError(4) {
					t.Fatalf("missing cause base64.CorruptInputError(4) in %v", got)
				}
			},
		},
	}

	transientCases := []faultCase{
		{
			name: "open_jetstream_ErrBucketNotFound", site: "open",
			err: fmt.Errorf("wrapped: %w", jetstream.ErrBucketNotFound), wantCorrupt: false,
		},
		{
			name: "open_io_ErrUnexpectedEOF", site: "open",
			err: io.ErrUnexpectedEOF, wantCorrupt: false,
		},
		{
			name: "open_context_DeadlineExceeded", site: "open",
			err: context.DeadlineExceeded, wantCorrupt: false,
		},
		{
			name: "open_context_Canceled", site: "open",
			err: context.Canceled, wantCorrupt: false,
		},
		{
			name: "read_io_ErrUnexpectedEOF", site: "read",
			err: io.ErrUnexpectedEOF, wantCorrupt: false,
		},
		{
			name: "read_context_DeadlineExceeded", site: "read",
			err: context.DeadlineExceeded, wantCorrupt: false,
		},
		{
			name: "read_context_Canceled", site: "read",
			err: context.Canceled, wantCorrupt: false,
		},
	}

	allCases := append(definitiveCases, transientCases...)
	for _, form := range spillForms {
		for _, tc := range allCases {
			t.Run(form.name+"/"+tc.name, func(t *testing.T) {
				var posts atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					posts.Add(1)
					w.WriteHeader(http.StatusOK)
				}))
				defer srv.Close()

				dispatch := NewMemoryDispatchStore()
				dispatch.putRaw(task.TaskID, form.rawKV)
				dispatch.blobs = &scriptedBlobStore{
					openFn: func(context.Context, string) (io.ReadCloser, error) {
						if tc.site == "open" {
							return nil, tc.err
						}
						// Emit partial prefix bytes followed by EOF/stream error (mirroring JetStream objResult.Read).
						return io.NopCloser(io.MultiReader(bytes.NewReader([]byte(`{"partial":`)), iotest.ErrReader(tc.err))), nil
					},
				}

				pub := &recordingPublisher{failNext: map[string]int{}}
				tool := &controllableTool{def: Companion().Tool}
				runner, _ := newCompanionDispatchRunner(t, srv.URL, dispatch, pub, tool)

				gotErr := runner.ExecuteTask(t.Context(), task)
				if gotErr == nil {
					t.Fatal("ExecuteTask returned nil, want error")
				}
				var permErr *natsclient.PermanentDeliveryError
				if tc.wantCorrupt {
					if !errors.As(gotErr, &permErr) || !errors.Is(gotErr, ErrDispatchCorrupt) {
						t.Fatalf("err = %v, want PermanentDeliveryError wrapping ErrDispatchCorrupt", gotErr)
					}
					if tc.checkCause != nil {
						tc.checkCause(t, gotErr)
					}
				} else {
					if errors.As(gotErr, &permErr) || errors.Is(gotErr, ErrDispatchCorrupt) {
						t.Fatalf("transient err = %v, must remain retryable (not PermanentDeliveryError / ErrDispatchCorrupt)", gotErr)
					}
				}
				if posts.Load() != 0 || tool.callCount() != 0 ||
					len(pub.byPrefix(SpendSubjectPrefix)) != 0 || len(pub.byPrefix(LoopFailedSubjectPrefix)) != 0 {
					t.Fatalf("side effects on %s/%s: posts=%d tools=%d spends=%d fails=%d",
						form.name, tc.name, posts.Load(), tool.callCount(),
						len(pub.byPrefix(SpendSubjectPrefix)), len(pub.byPrefix(LoopFailedSubjectPrefix)))
				}
			})
		}
	}
}
