package graphio

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type fakeStopHandle struct {
	stopCount atomic.Int32
}

func (h *fakeStopHandle) Stop() {
	h.stopCount.Add(1)
}

type fakeJSMsg struct {
	data          []byte
	metadata      *jetstream.MsgMetadata
	metadataErr   error
	inProgressErr error
	onInProgress  func()

	ackCount        atomic.Int32
	nakCount        atomic.Int32
	nakDelayCount   atomic.Int32
	termCount       atomic.Int32
	inProgressCount atomic.Int32
}

func (m *fakeJSMsg) Metadata() (*jetstream.MsgMetadata, error) {
	if m.metadataErr != nil {
		return nil, m.metadataErr
	}
	return m.metadata, nil
}
func (m *fakeJSMsg) Data() []byte                     { return m.data }
func (m *fakeJSMsg) Headers() nats.Header             { return nil }
func (m *fakeJSMsg) Subject() string                  { return "test.subject" }
func (m *fakeJSMsg) Reply() string                    { return "" }
func (m *fakeJSMsg) Ack() error                       { m.ackCount.Add(1); return nil }
func (m *fakeJSMsg) DoubleAck(context.Context) error  { m.ackCount.Add(1); return nil }
func (m *fakeJSMsg) Nak() error                       { m.nakCount.Add(1); return nil }
func (m *fakeJSMsg) NakWithDelay(time.Duration) error { m.nakDelayCount.Add(1); return nil }
func (m *fakeJSMsg) InProgress() error {
	m.inProgressCount.Add(1)
	if m.onInProgress != nil {
		m.onInProgress()
	}
	return m.inProgressErr
}
func (m *fakeJSMsg) Term() error                 { m.termCount.Add(1); return nil }
func (m *fakeJSMsg) TermWithReason(string) error { m.termCount.Add(1); return nil }

func (m *fakeJSMsg) totalSettlements() int32 {
	return m.ackCount.Load() + m.nakCount.Load() + m.nakDelayCount.Load() + m.termCount.Load()
}

type capturedRecord struct {
	level   slog.Level
	message string
	attrs   map[string]string
}

type recordHandler struct {
	mu      sync.Mutex
	records []capturedRecord
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]string)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, capturedRecord{
		level:   r.Level,
		message: r.Message,
		attrs:   attrs,
	})
	h.mu.Unlock()
	return nil
}

func (h *recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordHandler) snapshot() []capturedRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedRecord, len(h.records))
	copy(out, h.records)
	return out
}

func newTestPolicy(t *testing.T, heartbeat time.Duration, work natsclient.DeliveryWork) natsclient.HeartbeatDeliveryPolicy {
	t.Helper()
	retry, err := natsclient.DelayedDeliveryRetry(50 * time.Millisecond)
	if err != nil {
		t.Fatalf("DelayedDeliveryRetry: %v", err)
	}
	cfg := natsclient.StreamConsumerConfig{
		StreamName:   "TEST_STREAM",
		ConsumerName: "test-consumer",
		AckWait:      10 * heartbeat,
	}
	policy, err := natsclient.ValidateHeartbeatDeliveryPolicy(t.Context(), cfg, heartbeat, retry, work)
	if err != nil {
		t.Fatalf("ValidateHeartbeatDeliveryPolicy: %v", err)
	}
	return policy
}

// spec: runtime-composition / Durable consumers stop on lost delivery ownership
func TestBindHeartbeatLane_StopsAndLogsOnceOnHeartbeatFailureWithNilCause(t *testing.T) {
	ctx := t.Context()
	logCapture := &recordHandler{}
	logger := slog.New(logCapture)

	heartbeatFired := make(chan struct{})
	var workCalls atomic.Int32
	policy := newTestPolicy(t, 10*time.Millisecond, func(workCtx context.Context, _ []byte) (natsclient.DeliveryDecision, error) {
		workCalls.Add(1)
		// Wait for heartbeat failure to cancel workCtx, then return Ack/nil so
		// semantic Cause() is nil and the heartbeat failure lives only in result.Err().
		<-workCtx.Done()
		return natsclient.DeliveryDecisionAck, nil
	})

	handle := &fakeStopHandle{}
	var capturedCB func(context.Context, jetstream.Msg)
	gotHandle, err := bindHeartbeatLane(
		ctx,
		"TEST_STREAM",
		"test-consumer",
		logger,
		func(_ context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
			capturedCB = cb
			return handle, nil
		},
		func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
			return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
		},
	)
	if err != nil {
		t.Fatalf("bindHeartbeatLane: %v", err)
	}
	if gotHandle != handle {
		t.Fatal("returned handle mismatch")
	}

	msg1 := &fakeJSMsg{
		data:          []byte("one"),
		metadata:      &jetstream.MsgMetadata{NumDelivered: 1},
		inProgressErr: errors.New("heartbeat transport lost"),
		onInProgress: func() {
			select {
			case <-heartbeatFired:
			default:
				close(heartbeatFired)
			}
		},
	}
	capturedCB(ctx, msg1)

	if handle.stopCount.Load() != 1 {
		t.Fatalf("handle.Stop() count = %d, want 1", handle.stopCount.Load())
	}
	if msg1.totalSettlements() != 0 {
		t.Fatalf("msg1 settlements = %d, want 0 (unsettled on heartbeat loss)", msg1.totalSettlements())
	}

	// A second delivery reaching the fenced subscription must stay unsettled and
	// must never enter ConsumeDeliveryWithHeartbeat or application work.
	msg2 := &fakeJSMsg{
		data:     []byte("two"),
		metadata: &jetstream.MsgMetadata{NumDelivered: 1},
	}
	capturedCB(ctx, msg2)

	if workCalls.Load() != 1 {
		t.Fatalf("workCalls = %d, want 1 (fenced subscription must not invoke work on msg2)", workCalls.Load())
	}
	if msg2.totalSettlements() != 0 || msg2.inProgressCount.Load() != 0 {
		t.Fatalf("msg2 settlements=%d inProgress=%d, want 0/0", msg2.totalSettlements(), msg2.inProgressCount.Load())
	}
	if handle.stopCount.Load() != 1 {
		t.Fatalf("handle.Stop() count after msg2 = %d, want 1", handle.stopCount.Load())
	}

	records := logCapture.snapshot()
	if len(records) != 1 {
		t.Fatalf("error log count = %d, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.level != slog.LevelError {
		t.Fatalf("log level = %v, want ERROR", rec.level)
	}
	if rec.attrs["stream"] != "TEST_STREAM" || rec.attrs["consumer"] != "test-consumer" {
		t.Fatalf("log attrs = %+v, want stream=TEST_STREAM consumer=test-consumer", rec.attrs)
	}
	if !strings.Contains(rec.attrs["error"], "heartbeat transport lost") {
		t.Fatalf("log error attr = %q, want heartbeat transport lost (from result.Err())", rec.attrs["error"])
	}
}

// spec: runtime-composition / Durable consumers stop on lost delivery ownership
func TestBindHeartbeatLane_StopsOnMissingDeliveryMetadata(t *testing.T) {
	cases := []struct {
		name string
		msg  *fakeJSMsg
	}{
		{
			name: "metadata error",
			msg:  &fakeJSMsg{data: []byte("bad"), metadataErr: errors.New("no js metadata")},
		},
		{
			name: "zero delivery attempt",
			msg:  &fakeJSMsg{data: []byte("zero"), metadata: &jetstream.MsgMetadata{NumDelivered: 0}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			logCapture := &recordHandler{}
			var workCalls atomic.Int32
			policy := newTestPolicy(t, 20*time.Millisecond, func(context.Context, []byte) (natsclient.DeliveryDecision, error) {
				workCalls.Add(1)
				return natsclient.DeliveryDecisionAck, nil
			})

			handle := &fakeStopHandle{}
			var capturedCB func(context.Context, jetstream.Msg)
			if _, err := bindHeartbeatLane(
				ctx,
				"TEST_STREAM",
				"meta-consumer",
				slog.New(logCapture),
				func(_ context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
					capturedCB = cb
					return handle, nil
				},
				func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
					return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
				},
			); err != nil {
				t.Fatalf("bindHeartbeatLane: %v", err)
			}

			capturedCB(ctx, tc.msg)

			if workCalls.Load() != 0 {
				t.Fatalf("workCalls = %d, want 0", workCalls.Load())
			}
			if handle.stopCount.Load() != 1 {
				t.Fatalf("handle.Stop() count = %d, want 1", handle.stopCount.Load())
			}
			if tc.msg.totalSettlements() != 0 {
				t.Fatalf("msg settlements = %d, want 0", tc.msg.totalSettlements())
			}
			records := logCapture.snapshot()
			if len(records) != 1 {
				t.Fatalf("log count = %d, want 1", len(records))
			}
			if !strings.Contains(records[0].attrs["error"], "delivery_metadata_unavailable") {
				t.Fatalf("log error = %q, want delivery_metadata_unavailable", records[0].attrs["error"])
			}
		})
	}
}

// spec: runtime-composition / Durable consumers stop on lost delivery ownership
func TestBindHeartbeatLane_StartupFenceBlocksSecondCallbackBeforeHandlePublished(t *testing.T) {
	ctx := t.Context()
	logCapture := &recordHandler{}
	var consumeCalls atomic.Int32
	var workCalls atomic.Int32
	policy := newTestPolicy(t, 20*time.Millisecond, func(context.Context, []byte) (natsclient.DeliveryDecision, error) {
		workCalls.Add(1)
		return natsclient.DeliveryDecisionAck, nil
	})

	handle := &fakeStopHandle{}
	msg1 := &fakeJSMsg{data: []byte("first"), metadataErr: errors.New("metadata missing at startup")}
	msg2 := &fakeJSMsg{data: []byte("second"), metadata: &jetstream.MsgMetadata{NumDelivered: 1}}

	_, err := bindHeartbeatLane(
		ctx,
		"TEST_STREAM",
		"startup-race-consumer",
		slog.New(logCapture),
		func(bindCtx context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
			// Callback #1 triggers OwnerStopRequired() and returns BEFORE acquire returns handle.
			cb(bindCtx, msg1)
			// Callback #2 arrives on the same subscription BEFORE acquire returns handle.
			cb(bindCtx, msg2)
			// Handle has not been published yet so Stop() cannot have been called yet.
			if handle.stopCount.Load() != 0 {
				t.Fatal("handle.Stop() called before handle was returned")
			}
			return handle, nil
		},
		func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
			consumeCalls.Add(1)
			return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
		},
	)
	if err != nil {
		t.Fatalf("bindHeartbeatLane: %v", err)
	}

	if consumeCalls.Load() != 1 {
		t.Fatalf("ConsumeDeliveryWithHeartbeat calls = %d, want 1 (msg2 must be fenced before entering consume)", consumeCalls.Load())
	}
	if workCalls.Load() != 0 {
		t.Fatalf("workCalls = %d, want 0", workCalls.Load())
	}
	if msg2.totalSettlements() != 0 || msg2.inProgressCount.Load() != 0 {
		t.Fatalf("msg2 settlements=%d inProgress=%d, want 0/0 (must stay unsettled)", msg2.totalSettlements(), msg2.inProgressCount.Load())
	}
	if handle.stopCount.Load() != 1 {
		t.Fatalf("handle.Stop() count = %d, want 1 immediately after handle publication", handle.stopCount.Load())
	}
	records := logCapture.snapshot()
	if len(records) != 1 {
		t.Fatalf("log count = %d, want 1", len(records))
	}
}

// spec: runtime-composition / Durable consumers stop on lost delivery ownership
func TestBindHeartbeatLane_KeepsRunningOnOrdinaryRetryAndIsolatesSiblings(t *testing.T) {
	ctx := t.Context()
	logCapture := &recordHandler{}
	logger := slog.New(logCapture)

	var attempt atomic.Int32
	policyA := newTestPolicy(t, 20*time.Millisecond, func(context.Context, []byte) (natsclient.DeliveryDecision, error) {
		if attempt.Add(1) == 1 {
			return natsclient.DeliveryDecisionRetry, errors.New("transient downstream fault")
		}
		return natsclient.DeliveryDecisionAck, nil
	})
	var siblingCalls atomic.Int32
	policyB := newTestPolicy(t, 20*time.Millisecond, func(context.Context, []byte) (natsclient.DeliveryDecision, error) {
		siblingCalls.Add(1)
		return natsclient.DeliveryDecisionAck, nil
	})

	handleA := &fakeStopHandle{}
	var cbA func(context.Context, jetstream.Msg)
	if _, err := bindHeartbeatLane(
		ctx, "TEST_STREAM", "lane-a", logger,
		func(_ context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
			cbA = cb
			return handleA, nil
		},
		func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
			return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policyA)
		},
	); err != nil {
		t.Fatalf("bind lane A: %v", err)
	}

	handleB := &fakeStopHandle{}
	var cbB func(context.Context, jetstream.Msg)
	if _, err := bindHeartbeatLane(
		ctx, "TEST_STREAM", "lane-b", logger,
		func(_ context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
			cbB = cb
			return handleB, nil
		},
		func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
			return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policyB)
		},
	); err != nil {
		t.Fatalf("bind lane B: %v", err)
	}

	// Ordinary retry keeps lane A running with zero error logs.
	retryMsg := &fakeJSMsg{data: []byte("retry"), metadata: &jetstream.MsgMetadata{NumDelivered: 1}}
	cbA(ctx, retryMsg)
	if retryMsg.nakDelayCount.Load() != 1 {
		t.Fatalf("retryMsg NakWithDelay count = %d, want 1", retryMsg.nakDelayCount.Load())
	}
	if handleA.stopCount.Load() != 0 {
		t.Fatal("handleA stopped on ordinary retry")
	}
	if len(logCapture.snapshot()) != 0 {
		t.Fatalf("unexpected error log on ordinary retry: %+v", logCapture.snapshot())
	}

	// Subsequent delivery on lane A succeeds.
	okMsg := &fakeJSMsg{data: []byte("ok"), metadata: &jetstream.MsgMetadata{NumDelivered: 2}}
	cbA(ctx, okMsg)
	if okMsg.ackCount.Load() != 1 {
		t.Fatalf("okMsg Ack count = %d, want 1", okMsg.ackCount.Load())
	}

	// Ownership loss stops lane A, but sibling lane B and a later binding of lane-a keep running.
	badMsg := &fakeJSMsg{data: []byte("bad"), metadataErr: errors.New("lost metadata")}
	cbA(ctx, badMsg)
	if handleA.stopCount.Load() != 1 {
		t.Fatalf("handleA stop count = %d, want 1", handleA.stopCount.Load())
	}

	sibMsg := &fakeJSMsg{data: []byte("sib"), metadata: &jetstream.MsgMetadata{NumDelivered: 1}}
	cbB(ctx, sibMsg)
	if sibMsg.ackCount.Load() != 1 || handleB.stopCount.Load() != 0 {
		t.Fatalf("sibling lane B affected by lane A stop: ack=%d stop=%d", sibMsg.ackCount.Load(), handleB.stopCount.Load())
	}

	var reboundCalls atomic.Int32
	policyRebound := newTestPolicy(t, 20*time.Millisecond, func(context.Context, []byte) (natsclient.DeliveryDecision, error) {
		reboundCalls.Add(1)
		return natsclient.DeliveryDecisionAck, nil
	})
	handleA2 := &fakeStopHandle{}
	var cbA2 func(context.Context, jetstream.Msg)
	if _, err := bindHeartbeatLane(
		ctx, "TEST_STREAM", "lane-a", logger,
		func(_ context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
			cbA2 = cb
			return handleA2, nil
		},
		func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
			return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policyRebound)
		},
	); err != nil {
		t.Fatalf("rebind lane A: %v", err)
	}
	reboundMsg := &fakeJSMsg{data: []byte("rebound"), metadata: &jetstream.MsgMetadata{NumDelivered: 1}}
	cbA2(ctx, reboundMsg)
	if reboundCalls.Load() != 1 || reboundMsg.ackCount.Load() != 1 || handleA2.stopCount.Load() != 0 {
		t.Fatalf("rebound lane-a did not run independently: calls=%d ack=%d stop=%d",
			reboundCalls.Load(), reboundMsg.ackCount.Load(), handleA2.stopCount.Load())
	}
}

// spec: runtime-composition / Durable consumers stop on lost delivery ownership
func TestDurableConsumer_StaleStartDoesNotStopOrOverwriteReplacementHandle(t *testing.T) {
	ctx := t.Context()
	cfg := natsclient.StreamConsumerConfig{
		StreamName:   "TEST_STREAM",
		ConsumerName: "overlap-consumer",
		AckWait:      2 * time.Second,
	}

	handleA := &fakeStopHandle{}
	handleB := &fakeStopHandle{}
	aBound := make(chan struct{})
	releaseA := make(chan struct{})
	var cbB func(context.Context, jetstream.Msg)
	var bindCalls atomic.Int32

	d := NewDurableConsumer(nil)
	d.bindLane = func(_ context.Context, _ natsclient.StreamConsumerConfig, policy natsclient.HeartbeatDeliveryPolicy) (durableStopper, error) {
		switch bindCalls.Add(1) {
		case 1:
			// Simulate Start A losing ownership during startup, stopping its handle,
			// releasing its durable claim, and pausing right before publishing its handle.
			h, err := bindHeartbeatLane(
				ctx,
				cfg.StreamName,
				cfg.ConsumerName,
				slog.New(&recordHandler{}),
				func(bindCtx context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
					cb(bindCtx, &fakeJSMsg{data: []byte("a-lost"), metadataErr: errors.New("lost metadata")})
					return handleA, nil
				},
				func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
					return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
				},
			)
			if err != nil {
				return nil, err
			}
			close(aBound)
			<-releaseA
			return h, nil
		case 2:
			return bindHeartbeatLane(
				ctx,
				cfg.StreamName,
				cfg.ConsumerName,
				slog.New(&recordHandler{}),
				func(_ context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
					cbB = cb
					return handleB, nil
				},
				func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
					return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
				},
			)
		default:
			return nil, errors.New("unexpected bind call")
		}
	}

	var bProcessed atomic.Int32
	aDone := make(chan error, 1)
	go func() {
		aDone <- d.ConsumeDurable(ctx, cfg, 200*time.Millisecond, func(context.Context, []byte) error {
			return nil
		})
	}()
	<-aBound

	// Start B acquires the released durable and publishes its live handle while A is paused.
	if err := d.ConsumeDurable(ctx, cfg, 200*time.Millisecond, func(context.Context, []byte) error {
		bProcessed.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("Start B ConsumeDurable: %v", err)
	}

	// Resume stale Start A; it must neither stop B nor overwrite B in d.handles.
	close(releaseA)
	if err := <-aDone; err != nil {
		t.Fatalf("Start A ConsumeDurable: %v", err)
	}

	if handleB.stopCount.Load() != 0 {
		t.Fatalf("stale Start A stopped replacement handle B (%d times), want 0", handleB.stopCount.Load())
	}
	if handleA.stopCount.Load() == 0 {
		t.Fatal("stale Start A handle was never stopped")
	}

	msg := &fakeJSMsg{data: []byte("after-a-resumed"), metadata: &jetstream.MsgMetadata{NumDelivered: 1}}
	cbB(ctx, msg)
	if bProcessed.Load() != 1 || msg.ackCount.Load() != 1 {
		t.Fatalf("replacement B did not process delivery after stale A resumed: processed=%d ack=%d",
			bProcessed.Load(), msg.ackCount.Load())
	}

	// Stopping the consumer must stop handle B, proving B (not A) remained installed.
	d.StopConsumer(cfg.StreamName, cfg.ConsumerName)
	if handleB.stopCount.Load() != 1 {
		t.Fatalf("StopConsumer stop count on handle B = %d, want 1", handleB.stopCount.Load())
	}
}

// spec: runtime-composition / Durable consumers stop on lost delivery ownership
func TestDurableConsumer_FailedCompetingStartLeavesHealthyConsumerRunning(t *testing.T) {
	ctx := t.Context()
	cfg := natsclient.StreamConsumerConfig{
		StreamName:   "TEST_STREAM",
		ConsumerName: "failed-competing-consumer",
		AckWait:      2 * time.Second,
	}

	handleA := &fakeStopHandle{}
	aBound := make(chan struct{})
	releaseA := make(chan struct{})
	var cbA func(context.Context, jetstream.Msg)
	var bindCalls atomic.Int32
	dupErr := errors.New("consumer already active")

	d := NewDurableConsumer(nil)
	d.bindLane = func(_ context.Context, _ natsclient.StreamConsumerConfig, policy natsclient.HeartbeatDeliveryPolicy) (durableStopper, error) {
		switch bindCalls.Add(1) {
		case 1:
			h, err := bindHeartbeatLane(
				ctx,
				cfg.StreamName,
				cfg.ConsumerName,
				slog.New(&recordHandler{}),
				func(_ context.Context, cb func(context.Context, jetstream.Msg)) (*fakeStopHandle, error) {
					cbA = cb
					return handleA, nil
				},
				func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
					return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
				},
			)
			if err != nil {
				return nil, err
			}
			close(aBound)
			<-releaseA
			return h, nil
		case 2:
			return nil, dupErr
		default:
			return nil, errors.New("unexpected bind call")
		}
	}

	var aProcessed atomic.Int32
	aDone := make(chan error, 1)
	go func() {
		aDone <- d.ConsumeDurable(ctx, cfg, 200*time.Millisecond, func(context.Context, []byte) error {
			aProcessed.Add(1)
			return nil
		})
	}()
	<-aBound

	// Start B fails while Start A holds the durable claim and pauses before publication.
	if err := d.ConsumeDurable(ctx, cfg, 200*time.Millisecond, func(context.Context, []byte) error {
		return nil
	}); !errors.Is(err, dupErr) {
		t.Fatalf("Start B ConsumeDurable err = %v, want %v", err, dupErr)
	}

	// Start A resumes and must install its healthy handle without stopping it.
	close(releaseA)
	if err := <-aDone; err != nil {
		t.Fatalf("Start A ConsumeDurable: %v", err)
	}
	if handleA.stopCount.Load() != 0 {
		t.Fatalf("failed competing bind stopped sole healthy handle %d times, want 0", handleA.stopCount.Load())
	}

	msg := &fakeJSMsg{data: []byte("still-healthy"), metadata: &jetstream.MsgMetadata{NumDelivered: 1}}
	cbA(ctx, msg)
	if aProcessed.Load() != 1 || msg.ackCount.Load() != 1 {
		t.Fatalf("healthy Start A did not process delivery after failed B: processed=%d ack=%d",
			aProcessed.Load(), msg.ackCount.Load())
	}

	d.StopConsumer(cfg.StreamName, cfg.ConsumerName)
	if handleA.stopCount.Load() != 1 {
		t.Fatalf("StopConsumer stop count on handle A = %d, want 1", handleA.stopCount.Load())
	}
}
