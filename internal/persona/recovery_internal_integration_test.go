//go:build integration

package persona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/model"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/mockmodel"
	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/testinfra"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

type stubTerminalTool struct {
	name      string
	mu        sync.Mutex
	calls     int
	lastProse string
}

func (s *stubTerminalTool) ListTools() []payload.ToolDefinition {
	return []payload.ToolDefinition{{Name: s.name, Description: "test terminal tool"}}
}

func (s *stubTerminalTool) Execute(_ context.Context, call ToolCall) (ToolResult, error) {
	s.mu.Lock()
	s.calls++
	if prose, ok := call.Arguments["prose"].(string); ok {
		s.lastProse = prose
	}
	s.mu.Unlock()
	return ToolResult{CallID: call.ID, Name: call.Name, StopLoop: true}, nil
}

func (s *stubTerminalTool) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

type wrappingRecoveryStore struct {
	inner  recoveryStore
	onLoad func(ctx context.Context, taskID string, validate func([]byte) error) ([]byte, string, uint64, bool, bool, error)
	onSave func(ctx context.Context, taskID string, expectedRev uint64, data []byte) (string, uint64, error)
}

func (w *wrappingRecoveryStore) Load(ctx context.Context, taskID string, validate func([]byte) error) ([]byte, string, uint64, bool, bool, error) {
	if w.onLoad != nil {
		return w.onLoad(ctx, taskID, validate)
	}
	return w.inner.Load(ctx, taskID, validate)
}

func (w *wrappingRecoveryStore) Save(ctx context.Context, taskID string, expectedRev uint64, data []byte) (string, uint64, error) {
	if w.onSave != nil {
		return w.onSave(ctx, taskID, expectedRev, data)
	}
	return w.inner.Save(ctx, taskID, expectedRev, data)
}

func (w *wrappingRecoveryStore) Retire(ctx context.Context, taskID, expectedVersion string) error {
	return w.inner.Retire(ctx, taskID, expectedVersion)
}

// spec: runtime-composition / Owned bounded persona runner
func TestRunnerRecovery_InterruptionsLargeNarratorFailClosedAndBoundedStorage(t *testing.T) {
	ctx := t.Context()
	seClient := testinfra.Require(t).SEClient
	js, err := seClient.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := seClient.EnsureStream(ctx, jetstream.StreamConfig{
		Name:      TaskStream,
		Subjects:  AgentStreamSubjects(),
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
	store, err := NewStore(seClient, "recovery-audit-world")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	for _, rec := range []*Record{
		{ID: "rec/adj", Category: 100, Priority: 10, Roles: []string{"adjudicator"}, Content: "Judge."},
		{ID: "rec/narr", Category: 100, Priority: 10, Roles: []string{"narrator"}, Content: "Narrate."},
	} {
		if err := store.Upsert(ctx, rec); err != nil {
			t.Fatalf("Upsert %s: %v", rec.ID, err)
		}
	}

	newRunner := func(t *testing.T, serverURL string, tool *stubTerminalTool) *Runner {
		t.Helper()
		models := &model.Registry{
			Endpoints: map[string]*model.EndpointConfig{
				"mock": mockmodel.EndpointConfig(serverURL, "mock"),
			},
			Capabilities: map[string]*model.CapabilityConfig{
				CapabilityAdjudication: {Preferred: []string{"mock"}, RequiresTools: true},
				CapabilityNarration:    {Preferred: []string{"mock"}, RequiresTools: true},
			},
			Defaults: model.DefaultsConfig{Model: "mock"},
		}
		tools := NewToolRegistry()
		if err := tools.RegisterExecutor(tool); err != nil {
			t.Fatalf("RegisterExecutor: %v", err)
		}
		r, err := NewRunner(RunnerConfig{
			Client: seClient, Models: models, Decoder: decoder, Tools: tools, Store: store,
			ModelClientFactory: func(ep *model.ResolvedEndpoint, cfg *model.EndpointConfig) (ChatClient, error) {
				return modelwire.NewClient(ep, cfg, modelwire.WithRetryBaseDelay(time.Millisecond))
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		return r
	}

	setSpendSubject := func(t *testing.T, enabled bool) {
		t.Helper()
		stream, err := seClient.GetStream(ctx, TaskStream)
		if err != nil {
			t.Fatalf("GetStream: %v", err)
		}
		cfg := stream.CachedInfo().Config
		if enabled {
			cfg.Subjects = AgentStreamSubjects()
		} else {
			cfg.Subjects = []string{"agent.task.*", "agent.failed.*"}
		}
		if _, err := js.UpdateStream(ctx, cfg); err != nil {
			t.Fatalf("UpdateStream(enabled=%v): %v", enabled, err)
		}
	}
	t.Cleanup(func() {
		if stream, err := seClient.GetStream(context.Background(), TaskStream); err == nil {
			cfg := stream.CachedInfo().Config
			cfg.Subjects = AgentStreamSubjects()
			_, _ = js.UpdateStream(context.Background(), cfg)
		}
	})

	recoveryStreamCount := func(t *testing.T) uint64 {
		t.Helper()
		stream, err := js.Stream(ctx, RunnerRecoveryStream)
		if err != nil {
			if errors.Is(err, jetstream.ErrStreamNotFound) {
				return 0
			}
			t.Fatalf("Stream %s: %v", RunnerRecoveryStream, err)
		}
		info, err := stream.Info(ctx)
		if err != nil {
			t.Fatalf("Stream.Info %s: %v", RunnerRecoveryStream, err)
		}
		return info.State.Msgs
	}

	readSpends := func(t *testing.T, role, taskID string) []*payload.ModelCallEvent {
		t.Helper()
		stream, err := seClient.GetStream(ctx, TaskStream)
		if err != nil {
			t.Fatalf("GetStream: %v", err)
		}
		cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
			FilterSubject: SpendSubjectPrefix + role,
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
				dec, decErr := decoder.Decode(msg.Data())
				if decErr != nil {
					t.Fatalf("decode spend: %v", decErr)
				}
				if ev, ok := dec.Payload().(*payload.ModelCallEvent); ok && ev.TaskID == taskID {
					out = append(out, ev)
				}
			}
			if n == 0 {
				break
			}
		}
		return out
	}

	makeTask := func(t *testing.T, spec Spec, suffix string, band vocabulary.OutcomeBand) (payload.TaskMessage, []byte) {
		t.Helper()
		id := Identity{
			ActionID:     suffix,
			TurnID:       "turn-" + suffix,
			TurnEntityID: "c360.local.recovery-audit-world.engine.turn.turn-" + suffix,
			SceneID:      "c360.local.recovery-audit-world.scene.location.gate",
		}
		task, err := spec.Task(TaskRequest{Identity: id, Band: band, Prompt: "Act."})
		if err != nil {
			t.Fatalf("Spec.Task: %v", err)
		}
		raw, err := json.Marshal(message.NewBaseMessage(task.Schema(), &task, "test"))
		if err != nil {
			t.Fatalf("marshal task: %v", err)
		}
		return task, raw
	}

	t.Run("interruption after load before flush and after partial multi-event flush preserves saved IDs", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"transient 503"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "multi-event-ok",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{"id": "tc-1", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 110, "completion_tokens": 22, "total_tokens": 132}
			}`))
		}))
		defer srv.Close()

		task, raw := makeTask(t, Adjudicator(), "partial-flush", "")

		// Delivery 1: spend outage -> 503 + 200 persisted as 2 pending spend events in ObjectStore.
		setSpendSubject(t, false)
		tool1 := &stubTerminalTool{name: VerdictToolName}
		r1 := newRunner(t, srv.URL, tool1)
		if err := r1.HandleTask(ctx, raw); err == nil {
			t.Fatal("expected delivery 1 to fail during spend outage")
		}
		if hits.Load() != 2 || tool1.count() != 0 {
			t.Fatalf("delivery 1: hits=%d tool=%d, want 2 and 0", hits.Load(), tool1.count())
		}

		// Restore spend subject.
		setSpendSubject(t, true)

		// Delivery 2 (runner 2): interrupt immediately after load, BEFORE flushing spend[0].
		var seenBeforeFlush []string
		tool2 := &stubTerminalTool{name: VerdictToolName}
		r2 := newRunner(t, srv.URL, tool2)
		r2.beforeSpend = func(idx int, msgID string) error {
			seenBeforeFlush = append(seenBeforeFlush, msgID)
			if idx == 0 {
				return errors.New("simulated crash right after load before flush")
			}
			return nil
		}
		if err := r2.HandleTask(ctx, raw); err == nil {
			t.Fatal("expected delivery 2 to stop before spend[0]")
		}
		if hits.Load() != 2 || tool2.count() != 0 {
			t.Fatalf("delivery 2: hits=%d tool=%d, want 2 and 0", hits.Load(), tool2.count())
		}

		// Delivery 3 (runner 3): flush spend[0], then interrupt BEFORE spend[1].
		var seenPartial []string
		tool3 := &stubTerminalTool{name: VerdictToolName}
		r3 := newRunner(t, srv.URL, tool3)
		r3.beforeSpend = func(idx int, msgID string) error {
			seenPartial = append(seenPartial, msgID)
			if idx == 1 {
				return errors.New("simulated crash after partial multi-event flush")
			}
			return nil
		}
		if err := r3.HandleTask(ctx, raw); err == nil {
			t.Fatal("expected delivery 3 to stop before spend[1]")
		}
		if len(seenPartial) != 2 || seenPartial[0] != seenBeforeFlush[0] {
			t.Fatalf("delivery 3 did not reuse saved spend[0] ID: before=%v partial=%v", seenBeforeFlush, seenPartial)
		}
		if hits.Load() != 2 || tool3.count() != 0 {
			t.Fatalf("delivery 3: hits=%d tool=%d, want 2 and 0", hits.Load(), tool3.count())
		}

		// Delivery 4 (runner 4): completes flush with the exact same saved IDs and retires recovery object.
		var seenFinal []string
		tool4 := &stubTerminalTool{name: VerdictToolName}
		r4 := newRunner(t, srv.URL, tool4)
		r4.beforeSpend = func(_ int, msgID string) error {
			seenFinal = append(seenFinal, msgID)
			return nil
		}
		if err := r4.HandleTask(ctx, raw); err != nil {
			t.Fatalf("delivery 4 recovery failed: %v", err)
		}
		if len(seenFinal) != 2 || seenFinal[0] != seenPartial[0] || seenFinal[1] != seenPartial[1] {
			t.Fatalf("delivery 4 did not reuse saved spend IDs: partial=%v final=%v", seenPartial, seenFinal)
		}
		if hits.Load() != 2 {
			t.Fatalf("total HTTP hits = %d, want 2 (no repeated paid calls)", hits.Load())
		}
		if tool4.count() != 1 {
			t.Fatalf("terminal tool dispatches = %d, want 1", tool4.count())
		}
		events := readSpends(t, string(RoleAdjudicator), task.TaskID)
		if len(events) != 2 {
			t.Fatalf("spend events = %d, want 2 (deduplicated across partial flush)", len(events))
		}
		if got := recoveryStreamCount(t); got != 0 {
			t.Fatalf("recovery stream messages after retirement = %d, want 0", got)
		}
	})

	t.Run("2 MiB narrator response recovers via ObjectStore without KV and refused write propagates", func(t *testing.T) {
		largeProse := strings.Repeat("The bell tower tolls across the wet slate roof. ", 45000) // > 2 MiB
		argsJSON, err := json.Marshal(map[string]any{"prose": largeProse})
		if err != nil {
			t.Fatalf("marshal args: %v", err)
		}
		respPayload, err := json.Marshal(modelwire.ChatCompletionResponse{
			ID: "large-narr",
			Choices: []modelwire.Choice{{
				Index: 0,
				Message: &modelwire.Message{
					Role: "assistant",
					ToolCalls: []modelwire.ToolCall{{
						ID:       "tc-narr",
						Type:     "function",
						Function: modelwire.Function{Name: NarrationToolName, Arguments: string(argsJSON)},
					}},
				},
				FinishReason: "tool_calls",
			}},
			Usage: &modelwire.Usage{PromptTokens: 400, CompletionTokens: 50000, TotalTokens: 50400},
		})
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		if len(respPayload) < 2<<20 {
			t.Fatalf("test fixture size = %d bytes, want >= 2 MiB", len(respPayload))
		}

		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(respPayload)
		}))
		defer srv.Close()

		task, raw := makeTask(t, Narrator(), "large-narrator", vocabulary.BandAuto)

		// Delivery 1: spend outage -> 2+ MiB narrator response saved in chunked ObjectStore.
		setSpendSubject(t, false)
		tool1 := &stubTerminalTool{name: NarrationToolName}
		r1 := newRunner(t, srv.URL, tool1)
		if err := r1.HandleTask(ctx, raw); err == nil {
			t.Fatal("expected delivery 1 to fail during spend outage")
		}
		// Verify narrator prose is chunked in the single recovery stream and only a tiny locator sits on the locator subject (M3).
		if _, kvErr := seClient.GetKeyValueBucket(ctx, "PERSONA_RUNNER_CHECKPOINTS"); !errors.Is(kvErr, jetstream.ErrBucketNotFound) {
			t.Fatalf("legacy KV checkpoint bucket must not exist, got err=%v", kvErr)
		}
		recStream, err := js.Stream(ctx, RunnerRecoveryStream)
		if err != nil {
			t.Fatalf("Stream %s: %v", RunnerRecoveryStream, err)
		}
		locMsg, err := recStream.GetLastMsgForSubject(ctx, recoveryLocatorSubject(task.TaskID))
		if err != nil {
			t.Fatalf("locator missing in %s: %v", RunnerRecoveryStream, err)
		}
		if len(locMsg.Data) > 512 {
			t.Fatalf("locator value = %d bytes, want small bounded locator without prose", len(locMsg.Data))
		}
		loc, err := decodeLocator(locMsg.Data, task.TaskID)
		if err != nil {
			t.Fatalf("decodeLocator: %v", err)
		}
		metaMsg, err := recStream.GetLastMsgForSubject(ctx, recoveryMetaSubject(task.TaskID, loc.Version))
		if err != nil {
			t.Fatalf("recovery metadata missing for %s: %v", loc.Version, err)
		}
		meta, err := decodeBodyMeta(metaMsg.Data, task.TaskID, loc.Version)
		if err != nil || meta.Size < 2<<20 || meta.Chunks < 16 {
			t.Fatalf("recovery body meta = %+v (err=%v), want chunked >= 2 MiB body (>=16 chunks)", meta, err)
		}

		// Delivery 2 (fresh runner): recovers full 2+ MiB narrator prose with 0 extra HTTP calls.
		setSpendSubject(t, true)
		tool2 := &stubTerminalTool{name: NarrationToolName}
		r2 := newRunner(t, srv.URL, tool2)
		if err := r2.HandleTask(ctx, raw); err != nil {
			t.Fatalf("fresh runner recovery of 2 MiB narrator failed: %v", err)
		}
		if hits.Load() != 1 || tool2.count() != 1 || len(tool2.lastProse) != len(largeProse) {
			t.Fatalf("hits=%d tool=%d proseLen=%d, want 1, 1, %d", hits.Load(), tool2.count(), len(tool2.lastProse), len(largeProse))
		}
		if got := recoveryStreamCount(t); got != 0 {
			t.Fatalf("recovery stream messages after 2 MiB retirement = %d, want 0", got)
		}

		// Refused checkpoint write: propagates write error, retains pending work, recovers on retry.
		refusedTask, refusedRaw := makeTask(t, Narrator(), "refused-write", vocabulary.BandAuto)
		var hitsRefused atomic.Int32
		srvRefused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hitsRefused.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(respPayload)
		}))
		defer srvRefused.Close()

		setSpendSubject(t, false)
		toolRefused := &stubTerminalTool{name: NarrationToolName}
		rRefused := newRunner(t, srvRefused.URL, toolRefused)
		refuseWrites := true
		rRefused.recovery = &wrappingRecoveryStore{
			inner: rRefused.recovery,
			onSave: func(ctx context.Context, taskID string, expectedRev uint64, data []byte) (string, uint64, error) {
				if refuseWrites {
					return "", 0, errors.New("simulated objectstore write refusal")
				}
				return rRefused.recovery.(*wrappingRecoveryStore).inner.Save(ctx, taskID, expectedRev, data)
			},
		}
		err = rRefused.HandleTask(ctx, refusedRaw)
		if err == nil || !strings.Contains(err.Error(), "simulated objectstore write refusal") {
			t.Fatalf("expected refused checkpoint write error to propagate, got: %v", err)
		}
		if hitsRefused.Load() != 1 || toolRefused.count() != 0 {
			t.Fatalf("after refused write: hits=%d tool=%d, want 1 and 0", hitsRefused.Load(), toolRefused.count())
		}

		// Restore spend + storage: retained pending work finishes with 0 extra HTTP calls.
		refuseWrites = false
		setSpendSubject(t, true)
		if err := rRefused.HandleTask(ctx, refusedRaw); err != nil {
			t.Fatalf("recovery after refused write failed: %v", err)
		}
		if hitsRefused.Load() != 1 || toolRefused.count() != 1 {
			t.Fatalf("after refused-write recovery: hits=%d tool=%d, want 1 and 1", hitsRefused.Load(), toolRefused.count())
		}
		if events := readSpends(t, string(RoleNarrator), refusedTask.TaskID); len(events) != 1 {
			t.Fatalf("refused-write recovered spend events = %d, want 1", len(events))
		}
	})

	t.Run("temporary read failure and corrupt stored record fail closed with zero side effects and preserve object", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		// 1. Temporary read failure.
		_, readFailRaw := makeTask(t, Adjudicator(), "read-fail", "")
		tool := &stubTerminalTool{name: VerdictToolName}
		r := newRunner(t, srv.URL, tool)
		r.recovery = &wrappingRecoveryStore{
			inner: r.recovery,
			onLoad: func(context.Context, string, func([]byte) error) ([]byte, string, uint64, bool, bool, error) {
				return nil, "", 0, false, false, errors.New("simulated transient objectstore read failure")
			},
		}
		if err := r.HandleTask(ctx, readFailRaw); err == nil {
			t.Fatal("expected temporary read failure to return error")
		}
		if hits.Load() != 0 || tool.count() != 0 {
			t.Fatalf("read failure caused side effects: hits=%d tool=%d, want 0 and 0", hits.Load(), tool.count())
		}

		// 2. Corrupt / incomplete / duplicate-MsgID stored records via real locator + chunked stream.
		rawStore := newObjectRecoveryStore(seClient)
		corruptCases := []struct {
			name   string
			suffix string
			build  func(task payload.TaskMessage) []byte
		}{
			{
				name:   "empty choices",
				suffix: "corrupt-choices",
				build: func(task payload.TaskMessage) []byte {
					return []byte(`{"task_id":"` + task.TaskID + `","role":"adjudicator","iteration":1,"resp":{"choices":[]},"spends":[]}`)
				},
			},
			{
				name:   "duplicate msg_id across two attempts",
				suffix: "corrupt-dup-msgid",
				build: func(task payload.TaskMessage) []byte {
					ev1 := &payload.ModelCallEvent{
						LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
						TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
						Capability: task.Model, Model: "mock", Iteration: 1, Attempt: 1, Status: "error", Error: "503",
						RecordedAt: time.Now().UTC(),
					}
					ev2 := &payload.ModelCallEvent{
						LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
						TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
						Capability: task.Model, Model: "mock", Iteration: 1, Attempt: 2, Status: "ok",
						RecordedAt: time.Now().UTC(),
					}
					d1, _ := json.Marshal(message.NewBaseMessage(ev1.Schema(), ev1, RunnerSource))
					d2, _ := json.Marshal(message.NewBaseMessage(ev2.Schema(), ev2, RunnerSource))
					b, _ := json.Marshal(recoveryRecord{
						TaskID: task.TaskID, Role: task.Role, Iteration: 1, SpendOnly: true,
						Spends: []pendingSpend{{MsgID: "dup-id", Data: d1}, {MsgID: "dup-id", Data: d2}},
					})
					return b
				},
			},
		}
		for _, cc := range corruptCases {
			corruptTask, corruptRaw := makeTask(t, Adjudicator(), cc.suffix, "")
			ver, _, err := rawStore.Save(ctx, corruptTask.TaskID, 0, cc.build(corruptTask))
			if err != nil {
				t.Fatalf("Save %s: %v", cc.name, err)
			}
			rCorrupt := newRunner(t, srv.URL, tool)
			if err := rCorrupt.HandleTask(ctx, corruptRaw); err == nil {
				t.Fatalf("expected %s recovery record to fail closed", cc.name)
			}
			if hits.Load() != 0 || tool.count() != 0 {
				t.Fatalf("%s caused side effects: hits=%d tool=%d, want 0 and 0", cc.name, hits.Load(), tool.count())
			}
			if events := readSpends(t, string(RoleAdjudicator), corruptTask.TaskID); len(events) != 0 {
				t.Fatalf("%s published %d spend events, want 0", cc.name, len(events))
			}
			// Must preserve the corrupt record intact!
			if _, _, _, _, found, loadErr := rawStore.Load(ctx, corruptTask.TaskID, nil); loadErr != nil || !found {
				t.Fatalf("%s was deleted instead of preserved intact (found=%v err=%v)", cc.name, found, loadErr)
			}
			if err := rawStore.Retire(ctx, corruptTask.TaskID, ver); err != nil {
				t.Fatalf("cleanup %s: %v", cc.name, err)
			}
		}
	})

	t.Run("broker-enforced CAS retirement, reservation races, fenced chunk writes, and same-runner retry", func(t *testing.T) {
		rawStore := newObjectRecoveryStore(seClient)

		// 1. Stale Retire CAS mismatch MUST return ErrRecoveryConflict (never nil!) and leave replacement intact.
		task1 := "cas-boundary-before"
		v1, rev1, err := rawStore.Save(ctx, task1, 0, []byte(`{"v":1}`))
		if err != nil {
			t.Fatalf("Save v1: %v", err)
		}
		var v2 string
		rawStore.beforeLocatorCAS = func() error {
			var saveErr error
			v2, _, saveErr = rawStore.Save(ctx, task1, rev1, []byte(`{"v":2}`))
			return saveErr
		}
		if err := rawStore.Retire(ctx, task1, v1); !errors.Is(err, ErrRecoveryConflict) {
			t.Fatalf("expected stale Retire v1 to return ErrRecoveryConflict, got: %v", err)
		}
		rawStore.beforeLocatorCAS = nil
		data, gotVer, _, retiring, found, err := rawStore.Load(ctx, task1, nil)
		if err != nil || !found || retiring || gotVer != v2 || string(data) != `{"v":2}` {
			t.Fatalf("replacement v2 clobbered before CAS: found=%v retiring=%v ver=%q data=%q err=%v",
				found, retiring, gotVer, string(data), err)
		}
		if err := rawStore.Retire(ctx, task1, v2); err != nil {
			t.Fatalf("Retire v2: %v", err)
		}
		if got := recoveryStreamCount(t); got != 0 {
			t.Fatalf("recovery stream entries after stale Retire + v2 Retire = %d, want 0", got)
		}

		// 2. Handler-level stale Retire returns conflict (Nak), then redelivery publishes winner's spend before Ack.
		t.Run("stale Retire naks delivery so winner spend publishes before Ack", func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"id": "winner-after-conflict",
					"choices": [{
						"index": 0,
						"message": {
							"role": "assistant",
							"tool_calls": [{"id": "tc-win", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
						},
						"finish_reason": "tool_calls"
					}],
					"usage": {"prompt_tokens": 50, "completion_tokens": 10, "total_tokens": 60}
				}`))
			}))
			defer srv.Close()

			task, raw := makeTask(t, Adjudicator(), "stale-retire-nak", "")
			seedSpendOnly := func(attempt int, expectedRev uint64) (uint64, string) {
				msgID := newSpendMsgID(task.TaskID, 1, attempt)
				ev := &payload.ModelCallEvent{
					LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
					TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
					Capability: task.Model, Model: "mock", Iteration: 1, Attempt: attempt, Status: "error", Error: "503",
					RecordedAt: time.Now().UTC(),
				}
				d, _ := json.Marshal(message.NewBaseMessage(ev.Schema(), ev, RunnerSource))
				recBytes, _ := json.Marshal(recoveryRecord{
					TaskID: task.TaskID, Role: task.Role, Iteration: 1, SpendOnly: true,
					Messages: []modelwire.Message{modelwire.TextMessage("user", task.Prompt)},
					Spends:   []pendingSpend{{MsgID: msgID, Data: d}},
				})
				_, rev, saveErr := newObjectRecoveryStore(seClient).Save(ctx, task.TaskID, expectedRev, recBytes)
				if saveErr != nil {
					t.Fatalf("seed spend-only attempt %d: %v", attempt, saveErr)
				}
				return rev, msgID
			}
			rev1, _ := seedSpendOnly(1, 0)

			r1 := newRunner(t, srv.URL, &stubTerminalTool{name: VerdictToolName})
			r1.recovery.(*objectRecoveryStore).beforeLocatorCAS = func() error {
				_, _ = seedSpendOnly(2, rev1)
				return nil
			}
			// Delivery 1 MUST return ErrRecoveryConflict (Nak), NEVER nil (Ack)!
			if err := r1.HandleTask(ctx, raw); !errors.Is(err, ErrRecoveryConflict) {
				t.Fatalf("expected stale Retire HandleTask to return ErrRecoveryConflict, got: %v", err)
			}
			// Redelivery processes the winner's pending spend before returning nil (Ack).
			r2 := newRunner(t, srv.URL, &stubTerminalTool{name: VerdictToolName})
			if err := r2.HandleTask(ctx, raw); err != nil {
				t.Fatalf("redelivery of winning checkpoint failed: %v", err)
			}
			events := readSpends(t, string(RoleAdjudicator), task.TaskID)
			if len(events) < 3 {
				t.Fatalf("spend events = %d, want >= 3 (original + winner spend-only + model calls)", len(events))
			}
			if got := recoveryStreamCount(t); got != 0 {
				t.Fatalf("recovery stream entries = %d, want 0", got)
			}
		})

		// 3. Same-runner retry after committed replacement with predecessor-purge failure returns both streams to 0.
		t.Run("same-runner retry after committed replacement predecessor purge failure returns to 0", func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"id": "same-runner-ok",
					"choices": [{
						"index": 0,
						"message": {
							"role": "assistant",
							"tool_calls": [{"id": "tc-sr", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
						},
						"finish_reason": "tool_calls"
					}],
					"usage": {"prompt_tokens": 55, "completion_tokens": 11, "total_tokens": 66}
				}`))
			}))
			defer srv.Close()

			task, raw := makeTask(t, Adjudicator(), "same-runner-pred-fail", "")
			ev1 := &payload.ModelCallEvent{
				LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
				TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
				Capability: task.Model, Model: "mock", Iteration: 1, Attempt: 1, Status: "error", Error: "503",
				RecordedAt: time.Now().UTC(),
			}
			d1, _ := json.Marshal(message.NewBaseMessage(ev1.Schema(), ev1, RunnerSource))
			recBytes, _ := json.Marshal(recoveryRecord{
				TaskID: task.TaskID, Role: task.Role, Iteration: 1, SpendOnly: true,
				Messages: []modelwire.Message{modelwire.TextMessage("user", task.Prompt)},
				Spends:   []pendingSpend{{MsgID: newSpendMsgID(task.TaskID, 1, 1), Data: d1}},
			})
			if _, _, err := newObjectRecoveryStore(seClient).Save(ctx, task.TaskID, 0, recBytes); err != nil {
				t.Fatalf("seed spend-only: %v", err)
			}

			tool := &stubTerminalTool{name: VerdictToolName}
			r1 := newRunner(t, srv.URL, tool)
			failNextSpend := false
			r1.beforeSpend = func(_ int, _ string) error {
				if failNextSpend {
					return errors.New("simulated spend outage on new response")
				}
				failNextSpend = true
				return nil
			}
			failPurge := true
			r1.recovery.(*objectRecoveryStore).beforeMarkerCleanup = func() error {
				if failPurge {
					return errors.New("simulated predecessor purge failure")
				}
				return nil
			}

			if err := r1.HandleTask(ctx, raw); err == nil {
				t.Fatal("expected delivery 1 to fail on spend + predecessor purge")
			}

			// Restore spend and purge, then retry on the SAME runner r1!
			r1.beforeSpend = nil
			failPurge = false
			if err := r1.HandleTask(ctx, raw); err != nil {
				t.Fatalf("same-runner retry failed: %v", err)
			}
			if hits.Load() != 1 || tool.count() != 1 {
				t.Fatalf("same-runner retry: hits=%d tool=%d, want 1 and 1", hits.Load(), tool.count())
			}
			if events := readSpends(t, string(RoleAdjudicator), task.TaskID); len(events) != 2 {
				t.Fatalf("spend events = %d, want 2", len(events))
			}
			if got := recoveryStreamCount(t); got != 0 {
				t.Fatalf("recovery stream entries after same-runner retry = %d, want 0", got)
			}
		})

		// 3b. Same-runner refused replacement on unchanged predecessor: retries Save against predecessor, 0 extra HTTP calls.
		t.Run("same-runner refused replacement against unchanged predecessor avoids repeat call", func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"id": "same-runner-refused-ok",
					"choices": [{
						"index": 0,
						"message": {
							"role": "assistant",
							"tool_calls": [{"id": "tc-sr-ref", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
						},
						"finish_reason": "tool_calls"
					}],
					"usage": {"prompt_tokens": 55, "completion_tokens": 11, "total_tokens": 66}
				}`))
			}))
			defer srv.Close()

			task, raw := makeTask(t, Adjudicator(), "same-runner-refused-replace", "")
			ev1 := &payload.ModelCallEvent{
				LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
				TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
				Capability: task.Model, Model: "mock", Iteration: 1, Attempt: 1, Status: "error", Error: "503",
				RecordedAt: time.Now().UTC(),
			}
			d1, _ := json.Marshal(message.NewBaseMessage(ev1.Schema(), ev1, RunnerSource))
			recBytes, _ := json.Marshal(recoveryRecord{
				TaskID: task.TaskID, Role: task.Role, Iteration: 1, SpendOnly: true,
				Messages: []modelwire.Message{modelwire.TextMessage("user", task.Prompt)},
				Spends:   []pendingSpend{{MsgID: newSpendMsgID(task.TaskID, 1, 1), Data: d1}},
			})
			if _, _, err := newObjectRecoveryStore(seClient).Save(ctx, task.TaskID, 0, recBytes); err != nil {
				t.Fatalf("seed spend-only: %v", err)
			}

			tool := &stubTerminalTool{name: VerdictToolName}
			r1 := newRunner(t, srv.URL, tool)
			failNextSpend := false
			r1.beforeSpend = func(_ int, _ string) error {
				if failNextSpend {
					return errors.New("simulated spend outage on completed response")
				}
				failNextSpend = true
				return nil
			}
			refuseReserve := true
			r1.recovery.(*objectRecoveryStore).beforeReserveCAS = func() error {
				if refuseReserve {
					return errors.New("simulated reservation refusal")
				}
				return nil
			}

			if err := r1.HandleTask(ctx, raw); err == nil {
				t.Fatal("expected delivery 1 to fail on refused reservation")
			}
			if hits.Load() != 1 || tool.count() != 0 {
				t.Fatalf("after refused replacement: hits=%d tool=%d, want 1 and 0", hits.Load(), tool.count())
			}

			// Restore spend and reservation, then retry on the SAME runner r1!
			r1.beforeSpend = nil
			refuseReserve = false
			if err := r1.HandleTask(ctx, raw); err != nil {
				t.Fatalf("same-runner retry after refused replacement failed: %v", err)
			}
			if hits.Load() != 1 || tool.count() != 1 {
				t.Fatalf("same-runner refused replacement retry: hits=%d tool=%d, want 1 and 1", hits.Load(), tool.count())
			}
			if events := readSpends(t, string(RoleAdjudicator), task.TaskID); len(events) != 2 {
				t.Fatalf("spend events = %d, want 2", len(events))
			}
			if got := recoveryStreamCount(t); got != 0 {
				t.Fatalf("recovery stream entries after refused replacement retry = %d, want 0", got)
			}
		})

		// 3c. Same-runner genuine competing winner: reconciles distinct local spend by original MsgID and replays winner.
		t.Run("same-runner competing winner reconciles distinct spend and replays winner", func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"id": "local-loser-resp",
					"choices": [{
						"index": 0,
						"message": {
							"role": "assistant",
							"tool_calls": [{"id": "tc-loser", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
						},
						"finish_reason": "tool_calls"
					}],
					"usage": {"prompt_tokens": 30, "completion_tokens": 5, "total_tokens": 35}
				}`))
			}))
			defer srv.Close()

			task, raw := makeTask(t, Adjudicator(), "same-runner-competing-winner", "")
			makeSpendOnly := func(attempt int) []byte {
				ev := &payload.ModelCallEvent{
					LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
					TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
					Capability: task.Model, Model: "mock", Iteration: 1, Attempt: attempt, Status: "error", Error: "503",
					RecordedAt: time.Now().UTC(),
				}
				d, _ := json.Marshal(message.NewBaseMessage(ev.Schema(), ev, RunnerSource))
				b, _ := json.Marshal(recoveryRecord{
					TaskID: task.TaskID, Role: task.Role, Iteration: 1, SpendOnly: true,
					Messages: []modelwire.Message{modelwire.TextMessage("user", task.Prompt)},
					Spends:   []pendingSpend{{MsgID: newSpendMsgID(task.TaskID, 1, attempt), Data: d}},
				})
				return b
			}
			_, rev0, err := newObjectRecoveryStore(seClient).Save(ctx, task.TaskID, 0, makeSpendOnly(1))
			if err != nil {
				t.Fatalf("seed rev0: %v", err)
			}

			// Competing winner response with distinct spend ID.
			winEv := &payload.ModelCallEvent{
				LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
				TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
				Capability: task.Model, Model: "mock", Iteration: 1, Attempt: 2, Status: "ok",
				PromptTokens: 99, CompletionTokens: 12, TotalTokens: 111, RecordedAt: time.Now().UTC(),
			}
			winD, _ := json.Marshal(message.NewBaseMessage(winEv.Schema(), winEv, RunnerSource))
			winRecBytes, _ := json.Marshal(recoveryRecord{
				TaskID: task.TaskID, Role: task.Role, Iteration: 1,
				Messages: []modelwire.Message{modelwire.TextMessage("user", task.Prompt)},
				Resp: &modelwire.ChatCompletionResponse{
					ID: "competing-winner-resp",
					Choices: []modelwire.Choice{{
						Index: 0, FinishReason: "tool_calls",
						Message: &modelwire.Message{
							Role: "assistant",
							ToolCalls: []modelwire.ToolCall{{
								ID: "tc-win", Type: "function",
								Function: modelwire.Function{Name: VerdictToolName, Arguments: "{}"},
							}},
						},
					}},
				},
				Spends: []pendingSpend{{MsgID: newSpendMsgID(task.TaskID, 1, 2), Data: winD}},
			})

			tool := &stubTerminalTool{name: VerdictToolName}
			r1 := newRunner(t, srv.URL, tool)
			failNextSpend := false
			r1.beforeSpend = func(_ int, _ string) error {
				if failNextSpend {
					return errors.New("simulated spend outage on local response")
				}
				failNextSpend = true
				return nil
			}
			r1.recovery.(*objectRecoveryStore).beforeReserveCAS = func() error {
				_, _, winErr := newObjectRecoveryStore(seClient).Save(ctx, task.TaskID, rev0, winRecBytes)
				return winErr
			}

			if err := r1.HandleTask(ctx, raw); err == nil {
				t.Fatal("expected delivery 1 to lose CAS to competing winner")
			}

			// Retry on original runner r1: must flush distinct local spend + winner spend, replay winner without extra HTTP call!
			r1.beforeSpend = nil
			r1.recovery.(*objectRecoveryStore).beforeReserveCAS = nil
			if err := r1.HandleTask(ctx, raw); err != nil {
				t.Fatalf("same-runner retry against competing winner failed: %v", err)
			}
			if hits.Load() != 1 || tool.count() != 1 {
				t.Fatalf("competing winner retry: hits=%d tool=%d, want 1 and 1", hits.Load(), tool.count())
			}
			events := readSpends(t, string(RoleAdjudicator), task.TaskID)
			if len(events) != 3 {
				t.Fatalf("spend events = %d, want 3 (initial spend-only + local distinct spend + winner spend)", len(events))
			}
			if got := recoveryStreamCount(t); got != 0 {
				t.Fatalf("recovery stream entries after competing winner = %d, want 0", got)
			}
		})

		// 4. Two-save reservation CAS race: loser creates ZERO chunk/meta entries (even with failing cleanup hook!).
		taskRace := "cas-two-save-race"
		_, baseRev, err := rawStore.Save(ctx, taskRace, 0, []byte(`{"gen":0}`))
		if err != nil {
			t.Fatalf("Save base: %v", err)
		}
		racerA := newObjectRecoveryStore(seClient)
		racerB := newObjectRecoveryStore(seClient)
		var winVer string
		var winRev uint64
		racerA.beforeReserveCAS = func() error {
			var bErr error
			winVer, winRev, bErr = racerB.Save(ctx, taskRace, baseRev, []byte(`{"winner":"B"}`))
			return bErr
		}
		racerA.beforeMarkerCleanup = func() error {
			return errors.New("loser must never need object cleanup")
		}
		if _, _, err := racerA.Save(ctx, taskRace, baseRev, []byte(`{"loser":"A"}`)); !errors.Is(err, ErrRecoveryConflict) {
			t.Fatalf("expected Racer A to fail with ErrRecoveryConflict, got: %v", err)
		}
		gotRaceData, gotRaceVer, _, raceRetiring, raceFound, err := newObjectRecoveryStore(seClient).Load(ctx, taskRace, nil)
		if err != nil || !raceFound || raceRetiring || gotRaceVer != winVer || string(gotRaceData) != `{"winner":"B"}` {
			t.Fatalf("winner B damaged by concurrent racer A: found=%v retiring=%v ver=%q data=%q err=%v",
				raceFound, raceRetiring, gotRaceVer, string(gotRaceData), err)
		}

		// Replace winner B with C while failing predecessor purge -> fresh store drains predecessor and returns to 0!
		failingReplacer := newObjectRecoveryStore(seClient)
		failingReplacer.beforeMarkerCleanup = func() error {
			return errors.New("simulated predecessor purge outage")
		}
		if _, _, err := failingReplacer.Save(ctx, taskRace, winRev, []byte(`{"winner":"C"}`)); err == nil {
			t.Fatal("expected Save to surface predecessor purge failure")
		}
		freshStore := newObjectRecoveryStore(seClient)
		gotCData, gotCVer, _, cRetiring, cFound, err := freshStore.Load(ctx, taskRace, nil)
		if err != nil || !cFound || cRetiring || string(gotCData) != `{"winner":"C"}` {
			t.Fatalf("fresh load after predecessor purge failure: found=%v retiring=%v data=%q err=%v",
				cFound, cRetiring, string(gotCData), err)
		}
		if err := freshStore.Retire(ctx, taskRace, gotCVer); err != nil {
			t.Fatalf("Retire C: %v", err)
		}
		if got := recoveryStreamCount(t); got != 0 {
			t.Fatalf("recovery stream entries after race + interrupted predecessor purge = %d, want 0", got)
		}

		// 5. Clock-free broker-fenced paused/stopped writers across initial & replacement saves,
		// reopened on independent runners with opposite clock offsets (+2h vs -2h), plus per-task isolation.
		t.Run("broker-fenced paused and stopped writers without clocks across initial and replacement saves", func(t *testing.T) {
			multiChunkPayload := func(tag string) []byte {
				// > 256 KiB -> 3 chunks at 128 KiB chunk size.
				return []byte(`{"tag":"` + tag + `","pad":"` + strings.Repeat("x", 300*1024) + `"}`)
			}

			// 5a. Initial & replacement saves paused BEFORE chunk 0 and DURING chunk publication (before chunk 1).
			for _, isReplacement := range []bool{false, true} {
				for _, pauseStage := range []string{"before-chunk-0", "during-chunks-before-1"} {
					name := fmt.Sprintf("replacement=%v/%s", isReplacement, pauseStage)
					t.Run(name, func(t *testing.T) {
						taskID := "fenced-pause-" + name
						var baseRev uint64
						var baseBody []byte
						if isReplacement {
							baseBody = []byte(`{"committed":"V0"}`)
							var saveErr error
							_, baseRev, saveErr = newObjectRecoveryStore(seClient).Save(ctx, taskID, 0, baseBody)
							if saveErr != nil {
								t.Fatalf("Save V0: %v", saveErr)
							}
						}

						writer := newObjectRecoveryStore(seClient)
						takeover := func() error {
							// Independent reader takes over immediately without any clock dependency.
							d, _, _, _, found, loadErr := newObjectRecoveryStore(seClient).Load(ctx, taskID, nil)
							if loadErr != nil {
								return fmt.Errorf("takeover Load: %w", loadErr)
							}
							if isReplacement {
								if !found || string(d) != string(baseBody) {
									return fmt.Errorf("expected takeover to restore V0, got found=%v data=%q", found, string(d))
								}
							} else if found {
								return fmt.Errorf("expected initial incomplete takeover to report absent, got found=true data=%q", string(d))
							}
							return nil
						}
						if pauseStage == "before-chunk-0" {
							writer.beforeBodyWrite = takeover
						} else {
							writer.beforeChunkWrite = func(idx int) error {
								if idx == 1 {
									return takeover()
								}
								return nil
							}
						}

						if _, _, err := writer.Save(ctx, taskID, baseRev, multiChunkPayload("stale")); !errors.Is(err, ErrRecoveryConflict) {
							t.Fatalf("expected paused writer to be fenced at broker with ErrRecoveryConflict, got: %v", err)
						}

						if isReplacement {
							d, ver, _, _, found, err := newObjectRecoveryStore(seClient).Load(ctx, taskID, nil)
							if err != nil || !found || string(d) != string(baseBody) {
								t.Fatalf("V0 check after fenced writer: found=%v data=%q err=%v", found, string(d), err)
							}
							if err := newObjectRecoveryStore(seClient).Retire(ctx, taskID, ver); err != nil {
								t.Fatalf("Retire V0: %v", err)
							}
						}
						if got := recoveryStreamCount(t); got != 0 {
							t.Fatalf("recovery stream entries after %s = %d, want 0", name, got)
						}
					})
				}
			}

			// 5b. Stopped after complete body publication before promotion (initial & replacement) on independent runner
			// with opposite clock offsets (+2h writer vs -2h reader): promotes & replays complete candidate with original spend IDs!
			for _, isReplacement := range []bool{false, true} {
				name := fmt.Sprintf("complete-before-promote/replacement=%v", isReplacement)
				t.Run(name, func(t *testing.T) {
					var hits atomic.Int32
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						hits.Add(1)
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{
							"id": "complete-cand-resp",
							"choices": [{
								"index": 0,
								"message": {
									"role": "assistant",
									"tool_calls": [{"id": "tc-cand", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
								},
								"finish_reason": "tool_calls"
							}],
							"usage": {"prompt_tokens": 77, "completion_tokens": 13, "total_tokens": 90}
						}`))
					}))
					defer srv.Close()

					task, raw := makeTask(t, Adjudicator(), fmt.Sprintf("complete-cand-%v", isReplacement), "")
					if isReplacement {
						ev0 := &payload.ModelCallEvent{
							LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
							TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
							Capability: task.Model, Model: "mock", Iteration: 1, Attempt: 1, Status: "error", Error: "503",
							RecordedAt: time.Now().UTC(),
						}
						d0, _ := json.Marshal(message.NewBaseMessage(ev0.Schema(), ev0, RunnerSource))
						rec0, _ := json.Marshal(recoveryRecord{
							TaskID: task.TaskID, Role: task.Role, Iteration: 1, SpendOnly: true,
							Messages: []modelwire.Message{modelwire.TextMessage("user", task.Prompt)},
							Spends:   []pendingSpend{{MsgID: newSpendMsgID(task.TaskID, 1, 1), Data: d0}},
						})
						if _, _, err := newObjectRecoveryStore(seClient).Save(ctx, task.TaskID, 0, rec0); err != nil {
							t.Fatalf("seed V0: %v", err)
						}
					}

					// Runner 1 (clock +2h) completes model call, suffers spend outage, writes complete chunked body + meta,
					// and stops right before promotion CAS!
					tool1 := &stubTerminalTool{name: VerdictToolName}
					r1 := newRunner(t, srv.URL, tool1)
					r1.now = func() time.Time { return time.Now().UTC().Add(2 * time.Hour) }
					failSpend := !isReplacement
					r1.beforeSpend = func(_ int, _ string) error {
						if failSpend {
							return errors.New("simulated spend outage after model call")
						}
						failSpend = true
						return nil
					}
					r1.recovery.(*objectRecoveryStore).beforePromoteCAS = func() error {
						return errors.New("simulated writer crash after complete body before promotion")
					}
					if err := r1.HandleTask(ctx, raw); err == nil {
						t.Fatal("expected writer runner 1 to stop before promotion")
					}
					if hits.Load() != 1 || tool1.count() != 0 {
						t.Fatalf("after writer stop: hits=%d tool=%d, want 1 and 0", hits.Load(), tool1.count())
					}

					// Independent runner 2 (clock -2h, opposite offset!) reopens task:
					// must close candidate, validate complete body, promote, flush original spend ID, execute terminal tool
					// with ZERO extra model calls, and retire leaving 0 entries!
					tool2 := &stubTerminalTool{name: VerdictToolName}
					r2 := newRunner(t, srv.URL, tool2)
					r2.now = func() time.Time { return time.Now().UTC().Add(-2 * time.Hour) }
					if err := r2.HandleTask(ctx, raw); err != nil {
						t.Fatalf("independent runner 2 takeover of complete candidate failed: %v", err)
					}
					if hits.Load() != 1 || tool2.count() != 1 {
						t.Fatalf("after independent promotion: hits=%d tool=%d, want 1 and 1", hits.Load(), tool2.count())
					}
					wantSpends := 1
					if isReplacement {
						wantSpends = 2
					}
					if events := readSpends(t, string(RoleAdjudicator), task.TaskID); len(events) != wantSpends {
						t.Fatalf("spend events = %d, want %d", len(events), wantSpends)
					}
					if got := recoveryStreamCount(t); got != 0 {
						t.Fatalf("recovery stream entries after complete-candidate promotion = %d, want 0", got)
					}
				})
			}

			// 5c. Malformed complete candidate before promotion fails closed and stays preserved intact.
			t.Run("malformed complete candidate before promotion fails closed and is preserved", func(t *testing.T) {
				task, raw := makeTask(t, Adjudicator(), "malformed-complete-cand", "")
				writer := newObjectRecoveryStore(seClient)
				writer.beforePromoteCAS = func() error {
					return errors.New("stop before promotion")
				}
				malformed := []byte(`{"task_id":"` + task.TaskID + `","role":"adjudicator","iteration":1,"resp":{"choices":[]},"spends":[]}`)
				if _, _, err := writer.Save(ctx, task.TaskID, 0, malformed); err == nil {
					t.Fatal("expected stop before promotion")
				}
				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					hits.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				defer srv.Close()
				tool := &stubTerminalTool{name: VerdictToolName}
				r2 := newRunner(t, srv.URL, tool)
				if err := r2.HandleTask(ctx, raw); err == nil {
					t.Fatal("expected malformed complete candidate to fail closed")
				}
				if hits.Load() != 0 || tool.count() != 0 {
					t.Fatalf("malformed candidate caused side effects: hits=%d tool=%d", hits.Load(), tool.count())
				}
				// Verify malformed candidate is still preserved on broker, then clean it up for baseline.
				recStream, err := js.Stream(ctx, RunnerRecoveryStream)
				if err != nil {
					t.Fatalf("Stream: %v", err)
				}
				locMsg, err := recStream.GetLastMsgForSubject(ctx, recoveryLocatorSubject(task.TaskID))
				if err != nil {
					t.Fatalf("malformed candidate locator was deleted instead of preserved: %v", err)
				}
				loc, err := decodeLocator(locMsg.Data, task.TaskID)
				if err != nil || !loc.CandidateClosed || loc.CandidateVersion == "" {
					t.Fatalf("expected closed candidate preserved intact, got %+v err=%v", loc, err)
				}
				_ = newObjectRecoveryStore(seClient).deleteImmutableBody(ctx, recStream, task.TaskID, loc.CandidateVersion)
				_ = recStream.DeleteMsg(ctx, locMsg.Sequence)
				if got := recoveryStreamCount(t); got != 0 {
					t.Fatalf("recovery stream entries after malformed cleanup = %d, want 0", got)
				}
			})

			// 5d. Concurrent saves across distinct tasks never interfere with each other's per-subject fence!
			t.Run("concurrent saves across distinct tasks stay isolated", func(t *testing.T) {
				taskX, taskY := "isolated-task-X", "isolated-task-Y"
				storeX := newObjectRecoveryStore(seClient)
				var verY string
				storeX.beforeChunkWrite = func(idx int) error {
					if idx == 1 {
						var errY error
						verY, _, errY = newObjectRecoveryStore(seClient).Save(ctx, taskY, 0, multiChunkPayload("Y"))
						return errY
					}
					return nil
				}
				verX, _, err := storeX.Save(ctx, taskX, 0, multiChunkPayload("X"))
				if err != nil {
					t.Fatalf("task X save interfered with by concurrent task Y: %v", err)
				}
				if err := newObjectRecoveryStore(seClient).Retire(ctx, taskX, verX); err != nil {
					t.Fatalf("Retire X: %v", err)
				}
				if err := newObjectRecoveryStore(seClient).Retire(ctx, taskY, verY); err != nil {
					t.Fatalf("Retire Y: %v", err)
				}
				if got := recoveryStreamCount(t); got != 0 {
					t.Fatalf("recovery stream entries after concurrent distinct tasks = %d, want 0", got)
				}
			})
		})

		// 6. Cross-task locator substitution (task B's active & retiring locator placed under task A's subject)
		// must be rejected on active load, replacement, and retirement while preserving BOTH tasks' data.
		taskA, taskB := "cross-task-A", "cross-task-B"
		verB, revB, err := freshStore.Save(ctx, taskB, 0, []byte(`{"owner":"B"}`))
		if err != nil {
			t.Fatalf("Save task B: %v", err)
		}
		_, locB, err := parseVersionToken(verB)
		if err != nil {
			t.Fatalf("parseVersionToken B: %v", err)
		}
		bLocBytes, _ := json.Marshal(recoveryLocator{TaskID: taskB, Version: locB.Version})
		if _, err := js.Publish(ctx, recoveryLocatorSubject(taskA), bLocBytes); err != nil {
			t.Fatalf("plant active B locator on A: %v", err)
		}
		if _, _, _, _, _, err := freshStore.Load(ctx, taskA, nil); err == nil {
			t.Fatal("expected active Load of A with B's locator to fail closed")
		}
		if _, _, err := freshStore.Save(ctx, taskA, revB, []byte(`{"owner":"A"}`)); err == nil {
			t.Fatal("expected replacement Save on A with B's locator to fail closed")
		}
		bRetiringBytes, _ := json.Marshal(recoveryLocator{TaskID: taskB, Version: locB.Version, Retiring: true})
		if _, err := js.Publish(ctx, recoveryLocatorSubject(taskA), bRetiringBytes); err != nil {
			t.Fatalf("plant retiring B locator on A: %v", err)
		}
		if _, _, _, _, _, err := freshStore.Load(ctx, taskA, nil); err == nil {
			t.Fatal("expected retiring Load of A with B's locator to fail closed")
		}
		gotBData, gotBVer, _, bRetiring, bFound, err := freshStore.Load(ctx, taskB, nil)
		if err != nil || !bFound || bRetiring || gotBVer != verB || string(gotBData) != `{"owner":"B"}` {
			t.Fatalf("task B damaged by cross-task substitution on A: found=%v retiring=%v data=%q err=%v",
				bFound, bRetiring, string(gotBData), err)
		}
		if recS, recErr := js.Stream(ctx, RunnerRecoveryStream); recErr == nil {
			_ = recS.Purge(ctx, jetstream.WithPurgeSubject(recoveryLocatorSubject(taskA)))
		}
		if err := freshStore.Retire(ctx, taskB, verB); err != nil {
			t.Fatalf("Retire B: %v", err)
		}
		if got := recoveryStreamCount(t); got != 0 {
			t.Fatalf("recovery stream entries after cross-task test = %d, want 0", got)
		}
	})

	t.Run("interrupted cleanup and fresh-runner redelivery across spend-only, self-correction, exhaustion, and terminal success", func(t *testing.T) {
		readLoopFailed := func(t *testing.T, taskID string) *payload.LoopFailedEvent {
			t.Helper()
			stream, err := seClient.GetStream(ctx, TaskStream)
			if err != nil {
				t.Fatalf("GetStream: %v", err)
			}
			cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
				FilterSubject: LoopFailedSubjectPrefix + "*",
				AckPolicy:     jetstream.AckNonePolicy,
				DeliverPolicy: jetstream.DeliverAllPolicy,
			})
			if err != nil {
				t.Fatalf("CreateOrUpdateConsumer: %v", err)
			}
			var found *payload.LoopFailedEvent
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
						t.Fatalf("decode failed: %v", decErr)
					}
					if ev, ok := dec.Payload().(*payload.LoopFailedEvent); ok && ev.TaskID == taskID {
						found = ev
					}
				}
				if n == 0 {
					break
				}
			}
			return found
		}

		// 1. Spend-only checkpoint: must NEVER acknowledge before running the model and reaching terminal outcome!
		t.Run("spend-only", func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"id": "after-spend-only",
					"choices": [{
						"index": 0,
						"message": {
							"role": "assistant",
							"tool_calls": [{"id": "tc-so", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
						},
						"finish_reason": "tool_calls"
					}],
					"usage": {"prompt_tokens": 50, "completion_tokens": 10, "total_tokens": 60}
				}`))
			}))
			defer srv.Close()

			task, raw := makeTask(t, Adjudicator(), "cleanup-spend-only", "")
			ev1 := &payload.ModelCallEvent{
				LoopID: task.TaskID, TaskID: task.TaskID, TurnID: stringMeta(task.Metadata, MetadataKeyTurnID),
				TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID), Role: task.Role,
				Capability: task.Model, Model: "mock", Iteration: 1, Attempt: 1, Status: "error", Error: "503",
				RecordedAt: time.Now().UTC(),
			}
			d1, _ := json.Marshal(message.NewBaseMessage(ev1.Schema(), ev1, RunnerSource))
			recBytes, _ := json.Marshal(recoveryRecord{
				TaskID: task.TaskID, Role: task.Role, Iteration: 1, SpendOnly: true,
				Messages: []modelwire.Message{modelwire.TextMessage("user", task.Prompt)},
				Spends:   []pendingSpend{{MsgID: newSpendMsgID(task.TaskID, 1, 1), Data: d1}},
			})
			if _, _, err := newObjectRecoveryStore(seClient).Save(ctx, task.TaskID, 0, recBytes); err != nil {
				t.Fatalf("seed spend-only checkpoint: %v", err)
			}

			// Runner 1: flushes spend-only, calls model, executes terminal tool, then fails marker cleanup.
			tool1 := &stubTerminalTool{name: VerdictToolName}
			r1 := newRunner(t, srv.URL, tool1)
			r1.recovery.(*objectRecoveryStore).beforeMarkerCleanup = func() error {
				return errors.New("simulated cleanup interrupt")
			}
			if err := r1.HandleTask(ctx, raw); err == nil {
				t.Fatal("expected cleanup interrupt error")
			}
			if hits.Load() != 1 || tool1.count() != 1 {
				t.Fatalf("spend-only must execute model & terminal tool before retiring: hits=%d tool=%d", hits.Load(), tool1.count())
			}

			// Fresh runner 2: finishes terminal cleanup with 0 extra model/tool calls and acks.
			tool2 := &stubTerminalTool{name: VerdictToolName}
			r2 := newRunner(t, srv.URL, tool2)
			if err := r2.HandleTask(ctx, raw); err != nil {
				t.Fatalf("fresh runner cleanup retry failed: %v", err)
			}
			if hits.Load() != 1 || tool2.count() != 0 {
				t.Fatalf("after cleanup retry: hits=%d tool2=%d, want 1 and 0", hits.Load(), tool2.count())
			}
			if got := recoveryStreamCount(t); got != 0 {
				t.Fatalf("recovery stream entries = %d, want 0", got)
			}
		})

		// 2. Self-correction checkpoint: recovered non-terminal reply advances to iter 2 before retiring!
		t.Run("self-correction", func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					// Iteration 1: plain text (non-terminal -> requires self-correction on iteration 2).
					_, _ = w.Write([]byte(`{
						"id": "iter-1-text",
						"choices": [{"index": 0, "message": {"role": "assistant", "content": "thinking"}, "finish_reason": "stop"}],
						"usage": {"prompt_tokens": 40, "completion_tokens": 10, "total_tokens": 50}
					}`))
					return
				}
				_, _ = w.Write([]byte(`{
					"id": "iter-2-ok",
					"choices": [{
						"index": 0,
						"message": {
							"role": "assistant",
							"tool_calls": [{"id": "tc-corr", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
						},
						"finish_reason": "tool_calls"
					}],
					"usage": {"prompt_tokens": 60, "completion_tokens": 15, "total_tokens": 75}
				}`))
			}))
			defer srv.Close()

			_, raw := makeTask(t, Adjudicator(), "cleanup-self-corr", "")
			setSpendSubject(t, false)
			if err := newRunner(t, srv.URL, &stubTerminalTool{name: VerdictToolName}).HandleTask(ctx, raw); err == nil {
				t.Fatal("expected spend outage on iter 1")
			}
			setSpendSubject(t, true)

			// Runner 2 recovers iter 1 (non-terminal), runs iter 2, executes tool, then fails marker cleanup.
			tool2 := &stubTerminalTool{name: VerdictToolName}
			r2 := newRunner(t, srv.URL, tool2)
			r2.recovery.(*objectRecoveryStore).beforeMarkerCleanup = func() error {
				return errors.New("simulated cleanup interrupt")
			}
			if err := r2.HandleTask(ctx, raw); err == nil {
				t.Fatal("expected cleanup interrupt error")
			}
			if hits.Load() != 2 || tool2.count() != 1 {
				t.Fatalf("self-correction must complete iter 2 & tool before retiring: hits=%d tool=%d", hits.Load(), tool2.count())
			}

			// Fresh runner 3 finishes terminal cleanup with 0 extra model/tool calls.
			tool3 := &stubTerminalTool{name: VerdictToolName}
			if err := newRunner(t, srv.URL, tool3).HandleTask(ctx, raw); err != nil {
				t.Fatalf("fresh runner cleanup retry failed: %v", err)
			}
			if hits.Load() != 2 || tool3.count() != 0 {
				t.Fatalf("after cleanup retry: hits=%d tool3=%d, want 2 and 0", hits.Load(), tool3.count())
			}
			if got := recoveryStreamCount(t); got != 0 {
				t.Fatalf("recovery stream entries = %d, want 0", got)
			}
		})

		// 3. Final-iteration exhaustion: recovered non-terminal reply on final iteration publishes LoopFailedEvent BEFORE retiring!
		t.Run("final-exhaustion", func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"id": "exhaust-text",
					"choices": [{"index": 0, "message": {"role": "assistant", "content": "no tool"}, "finish_reason": "stop"}],
					"usage": {"prompt_tokens": 40, "completion_tokens": 10, "total_tokens": 50}
				}`))
			}))
			defer srv.Close()

			task, _ := makeTask(t, Adjudicator(), "cleanup-exhaust", "")
			one := 1
			task.MaxIterations = &one
			raw, _ := json.Marshal(message.NewBaseMessage(task.Schema(), &task, "test"))

			setSpendSubject(t, false)
			if err := newRunner(t, srv.URL, &stubTerminalTool{name: VerdictToolName}).HandleTask(ctx, raw); err == nil {
				t.Fatal("expected spend outage")
			}
			setSpendSubject(t, true)

			// Runner 2 recovers final iteration, publishes LoopFailedEvent(max_iterations), then fails cleanup.
			r2 := newRunner(t, srv.URL, &stubTerminalTool{name: VerdictToolName})
			r2.recovery.(*objectRecoveryStore).beforeMarkerCleanup = func() error {
				return errors.New("simulated cleanup interrupt")
			}
			if err := r2.HandleTask(ctx, raw); err == nil {
				t.Fatal("expected cleanup interrupt error")
			}
			ev := readLoopFailed(t, task.TaskID)
			if ev == nil || ev.Reason != FailureReasonMaxIterations {
				t.Fatalf("LoopFailedEvent = %+v, want max_iterations published before retirement", ev)
			}

			// Fresh runner 3 finishes terminal cleanup with 0 extra model calls.
			if err := newRunner(t, srv.URL, &stubTerminalTool{name: VerdictToolName}).HandleTask(ctx, raw); err != nil {
				t.Fatalf("fresh runner cleanup retry failed: %v", err)
			}
			if hits.Load() != 1 {
				t.Fatalf("hits = %d, want 1", hits.Load())
			}
			if got := recoveryStreamCount(t); got != 0 {
				t.Fatalf("recovery stream entries = %d, want 0", got)
			}
		})

		// 4. Terminal success: recovered valid verdict executes terminal tool, interrupts cleanup, fresh runner finishes.
		t.Run("terminal-success", func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"id": "term-ok",
					"choices": [{
						"index": 0,
						"message": {
							"role": "assistant",
							"tool_calls": [{"id": "tc-term", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
						},
						"finish_reason": "tool_calls"
					}],
					"usage": {"prompt_tokens": 50, "completion_tokens": 10, "total_tokens": 60}
				}`))
			}))
			defer srv.Close()

			task, raw := makeTask(t, Adjudicator(), "cleanup-terminal", "")
			setSpendSubject(t, false)
			if err := newRunner(t, srv.URL, &stubTerminalTool{name: VerdictToolName}).HandleTask(ctx, raw); err == nil {
				t.Fatal("expected spend outage")
			}
			setSpendSubject(t, true)

			tool2 := &stubTerminalTool{name: VerdictToolName}
			r2 := newRunner(t, srv.URL, tool2)
			r2.recovery.(*objectRecoveryStore).beforeMarkerCleanup = func() error {
				return errors.New("simulated cleanup interrupt")
			}
			if err := r2.HandleTask(ctx, raw); err == nil {
				t.Fatal("expected cleanup interrupt error")
			}
			tool3 := &stubTerminalTool{name: VerdictToolName}
			if err := newRunner(t, srv.URL, tool3).HandleTask(ctx, raw); err != nil {
				t.Fatalf("fresh runner cleanup retry failed: %v", err)
			}
			if hits.Load() != 1 || tool2.count() != 1 || tool3.count() != 0 {
				t.Fatalf("hits=%d tool2=%d tool3=%d, want 1, 1, 0", hits.Load(), tool2.count(), tool3.count())
			}
			if events := readSpends(t, string(RoleAdjudicator), task.TaskID); len(events) != 1 {
				t.Fatalf("spend events = %d, want 1", len(events))
			}
			if got := recoveryStreamCount(t); got != 0 {
				t.Fatalf("recovery stream entries = %d, want 0", got)
			}
		})
	})

	t.Run("saved completion flushes spend and executes tool even when provider client factory fails", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"503"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "factory-down",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{"id": "tc-fd", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 80, "completion_tokens": 16, "total_tokens": 96}
			}`))
		}))
		defer srv.Close()

		task, raw := makeTask(t, Adjudicator(), "failing-factory", "")
		setSpendSubject(t, false)
		r1 := newRunner(t, srv.URL, &stubTerminalTool{name: VerdictToolName})
		if err := r1.HandleTask(ctx, raw); err == nil {
			t.Fatal("expected spend outage failure")
		}
		setSpendSubject(t, true)

		// Replacement runner has a broken provider client factory AND broken model registry.
		tool2 := &stubTerminalTool{name: VerdictToolName}
		tools2 := NewToolRegistry()
		if err := tools2.RegisterExecutor(tool2); err != nil {
			t.Fatalf("RegisterExecutor: %v", err)
		}
		r2, err := NewRunner(RunnerConfig{
			Client: seClient, Models: &model.Registry{}, Decoder: decoder, Tools: tools2, Store: store,
			ModelClientFactory: func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error) {
				return nil, errors.New("provider client factory intentionally failing")
			},
		})
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		if err := r2.HandleTask(ctx, raw); err != nil {
			t.Fatalf("recovery with failing provider setup failed: %v", err)
		}
		if hits.Load() != 2 || tool2.count() != 1 {
			t.Fatalf("hits=%d tool2=%d, want 2 and 1", hits.Load(), tool2.count())
		}
		if events := readSpends(t, string(RoleAdjudicator), task.TaskID); len(events) != 2 {
			t.Fatalf("spend events = %d, want 2 (flushed despite broken provider setup)", len(events))
		}
		if got := recoveryStreamCount(t); got != 0 {
			t.Fatalf("recovery stream entries after retirement = %d, want 0", got)
		}
	})

	t.Run("ordinary successful tasks leave flat zero-entry recovery storage", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "ordinary-ok",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"tool_calls": [{"id": "tc-ord", "type": "function", "function": {"name": "submit_verdict", "arguments": "{}"}}]
					},
					"finish_reason": "tool_calls"
				}],
				"usage": {"prompt_tokens": 50, "completion_tokens": 10, "total_tokens": 60}
			}`))
		}))
		defer srv.Close()

		tool := &stubTerminalTool{name: VerdictToolName}
		r := newRunner(t, srv.URL, tool)
		before := recoveryStreamCount(t)
		for i := range 20 {
			_, raw := makeTask(t, Adjudicator(), fmt.Sprintf("ordinary-%d", i), "")
			if err := r.HandleTask(ctx, raw); err != nil {
				t.Fatalf("ordinary task %d failed: %v", i, err)
			}
		}
		after := recoveryStreamCount(t)
		if before != 0 || after != 0 {
			t.Fatalf("recovery stream entries across 20 ordinary tasks: before=%d after=%d, want 0 and 0", before, after)
		}
	})
}

var _ = (*natsclient.Client)(nil)
