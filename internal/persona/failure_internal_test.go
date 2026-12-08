package persona

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
)

// clip is the only reason the cap-exhaustion explanation fits a budget the
// content store enforces before it writes, so its bound has to hold for every
// limit rather than for the two the package happens to pass it. A helper whose
// guarantee is conditional on the caller's number being comfortably larger than
// a constant it cannot see is a bound that stops holding the day somebody
// tightens it.
//
// Valid UTF-8 out is part of the same guarantee: a fragment cut mid-sequence
// round-trips through JSON as a replacement character, which reads as corrupted
// storage rather than as a trimmed diagnostic.
func TestClip_NeverExceedsItsLimitAndNeverSplitsARune(t *testing.T) {
	inputs := []string{
		"",
		"short",
		strings.Repeat("a", 4096),
		// Multibyte throughout, so a naive byte cut lands mid-sequence.
		strings.Repeat("risk: \"catastrophique\" — não aceito. 世界", 64),
		// A single rune wider than several of the limits below.
		"世" + strings.Repeat("界", 200),
	}

	for _, text := range inputs {
		for _, limit := range []int{0, 1, 2, 3, len(elision) - 1, len(elision), len(elision) + 1, 17, 128, 4096} {
			got := clip(text, limit)
			if len(got) > limit {
				t.Fatalf("clip(%d bytes, limit %d) returned %d bytes; the caller's budget is spent before the "+
					"content store ever sees the message", len(text), limit, len(got))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("clip(%d bytes, limit %d) cut a rune in half", len(text), limit)
			}
			if len(text) <= limit && got != text {
				t.Fatalf("clip trimmed a fragment that already fit: %d bytes under a limit of %d", len(text), limit)
			}
			if !strings.HasPrefix(text, strings.TrimSuffix(got, elision)) {
				t.Fatalf("clip(%d bytes, limit %d) did not keep the front of the fragment; the front is where a "+
					"refusal names the field it could not accept", len(text), limit)
			}
		}
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestSpendEventSanitizationAndUniqueMsgID(t *testing.T) {
	idA := newSpendMsgID("loop-1", 1, 1)
	idB := newSpendMsgID("loop-1", 1, 1)
	if idA == idB {
		t.Fatalf("newSpendMsgID collided across distinct physical invocations: %q", idA)
	}

	ev := &payload.ModelCallEvent{
		LoopID: "loop-1", TaskID: "task-1", Role: "adjudicator",
		Capability: "fiction_adjudication", Model: "m", Iteration: 1, Attempt: 1,
		Status: "ok", RecordedAt: time.Now().UTC(),
	}
	applySanitizedUsage(ev, &modelwire.ChatCompletionResponse{
		Usage: &modelwire.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: -1},
	})
	if err := ev.Validate(); err != nil {
		t.Fatalf("sanitized event failed validation: %v", err)
	}
	if ev.Status != "usage_invalid" || ev.Error == "" || ev.TotalTokens != 0 {
		t.Fatalf("sanitized event = %+v, want status=usage_invalid with zeroed tokens and non-empty error", ev)
	}

	// Overflow on injected ChatClient path (prompt=MaxInt, completion=1, total=1) must flag usage_invalid.
	evOverflow := &payload.ModelCallEvent{
		LoopID: "loop-1", TaskID: "task-1", Role: "adjudicator",
		Capability: "fiction_adjudication", Model: "m", Iteration: 1, Attempt: 1,
		Status: "ok", RecordedAt: time.Now().UTC(),
	}
	applySanitizedUsage(evOverflow, &modelwire.ChatCompletionResponse{
		Usage: &modelwire.Usage{PromptTokens: math.MaxInt, CompletionTokens: 1, TotalTokens: 1},
	})
	if evOverflow.Status != "usage_invalid" || evOverflow.PromptTokens != 0 || evOverflow.TotalTokens != 0 {
		t.Fatalf("overflow event = %+v, want status=usage_invalid with zeroed tokens", evOverflow)
	}

	// Valid partial usage (omitted total -> 0) stays ok on injected ChatClient path.
	evPartial := &payload.ModelCallEvent{
		LoopID: "loop-1", TaskID: "task-1", Role: "adjudicator",
		Capability: "fiction_adjudication", Model: "m", Iteration: 1, Attempt: 1,
		Status: "ok", RecordedAt: time.Now().UTC(),
	}
	applySanitizedUsage(evPartial, &modelwire.ChatCompletionResponse{
		Usage: &modelwire.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 0},
	})
	if evPartial.Status != "ok" || evPartial.PromptTokens != 100 || evPartial.CompletionTokens != 20 {
		t.Fatalf("partial usage event = %+v, want status=ok with 100/20/0", evPartial)
	}

	// Oversized UsageError from an injected client is bounded by maxUsageDiagnosticBytes.
	evHugeErr := &payload.ModelCallEvent{
		LoopID: "loop-1", TaskID: "task-1", Role: "adjudicator",
		Capability: "fiction_adjudication", Model: "m", Iteration: 1, Attempt: 1,
		Status: "ok", RecordedAt: time.Now().UTC(),
	}
	applySanitizedUsage(evHugeErr, &modelwire.ChatCompletionResponse{
		UsageError: strings.Repeat("z", 4096),
	})
	if evHugeErr.Status != "usage_invalid" || len(evHugeErr.Error) > maxUsageDiagnosticBytes {
		t.Fatalf("huge UsageError event = status=%s errLen=%d, want usage_invalid and len <= %d",
			evHugeErr.Status, len(evHugeErr.Error), maxUsageDiagnosticBytes)
	}

	// buildSpendEvents clips final combined attempt + usage diagnostics before marshaling.
	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatalf("RegisterAllPayloads: %v", err)
	}
	dec := message.NewDecoder(reg)
	r := &Runner{now: time.Now}
	task := &payload.TaskMessage{TaskID: "task-clip", Role: "adjudicator", Model: CapabilityAdjudication}
	spends, err := r.buildSpendEvents(task, task.TaskID, "m", 1, []modelwire.AttemptRecord{{
		Attempt: 1,
		Err:     errors.New(strings.Repeat("E", 4096)),
		Response: &modelwire.ChatCompletionResponse{
			UsageError: strings.Repeat("U", 4096),
		},
	}})
	if err != nil || len(spends) != 1 {
		t.Fatalf("buildSpendEvents = (%d, %v), want (1, nil)", len(spends), err)
	}
	decoded, err := dec.Decode(spends[0].Data)
	if err != nil {
		t.Fatalf("Decode spend: %v", err)
	}
	gotEv, ok := decoded.Payload().(*payload.ModelCallEvent)
	if !ok {
		t.Fatalf("decoded payload = %T, want *payload.ModelCallEvent", decoded.Payload())
	}
	if gotEv.Status != "error" || len(gotEv.Error) > maxUsageDiagnosticBytes || !utf8.ValidString(gotEv.Error) {
		t.Fatalf("clipped spend event = status=%s errLen=%d, want error with valid UTF-8 len <= %d",
			gotEv.Status, len(gotEv.Error), maxUsageDiagnosticBytes)
	}
	var rawCheck map[string]any
	if err := json.Unmarshal(spends[0].Data, &rawCheck); err != nil {
		t.Fatalf("spend JSON invalid: %v", err)
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestBufferedTurnLifecycle_AdmissionCapDigestBindingAndCleanup(t *testing.T) {
	r := &Runner{maxPending: 1, pending: make(map[string]*pendingSlot)}
	taskID := "task-buffer-lifecycle"
	digestA := sha256.Sum256([]byte("envelope-A"))
	digestB := sha256.Sum256([]byte("envelope-B"))

	// Unused reservation unwinds cleanly on releaseSlot.
	slot0, buf, err := r.reserveOrLoadSlot(taskID, digestA)
	if err != nil || buf != nil || slot0 == nil {
		t.Fatalf("initial reserve = (%v, %+v, %v), want (slot, nil, nil)", slot0, buf, err)
	}
	r.releaseSlot(taskID, slot0)
	if len(r.pending) != 0 {
		t.Fatalf("pending map len after unused reservation release = %d, want 0", len(r.pending))
	}

	// Retain a turn at capacity: new distinct task is refused; conflicting digest is Term'd;
	// matching task still drains at capacity, stays busy & holds capacity between
	// clearBufferedTurn and releaseSlot, then frees both after releaseSlot.
	slot1, _, err := r.reserveOrLoadSlot(taskID, digestA)
	if err != nil {
		t.Fatalf("re-reserve: %v", err)
	}
	r.setBufferedTurn(taskID, &bufferedTurn{
		iteration: 1,
		spends:    []pendingSpend{{MsgID: "spend/1", Data: []byte(`{}`)}},
	})
	r.releaseSlot(taskID, slot1)

	if _, _, err := r.reserveOrLoadSlot("other-task", digestB); !errors.Is(err, ErrPendingCapacityFull) {
		t.Fatalf("admission at capacity err = %v, want ErrPendingCapacityFull", err)
	}
	_, _, conflictErr := r.reserveOrLoadSlot(taskID, digestB)
	var permErr *natsclient.PermanentDeliveryError
	if !errors.As(conflictErr, &permErr) {
		t.Fatalf("conflicting digest err = %v, want PermanentDeliveryError", conflictErr)
	}

	slot2, buf, err := r.reserveOrLoadSlot(taskID, digestA)
	if err != nil || buf == nil || len(buf.spends) != 1 {
		t.Fatalf("matching redelivery at capacity = (%+v, %v), want 1 pending spend", buf, err)
	}
	r.clearBufferedSpends(taskID)
	if len(r.pending[taskID].turn.spends) != 0 {
		t.Fatalf("spends after clearBufferedSpends = %d, want 0", len(r.pending[taskID].turn.spends))
	}
	r.clearBufferedTurn(taskID)
	// Between clearBufferedTurn and releaseSlot, same TaskID must stay busy AND capacity must stay reserved!
	if _, _, busyErr := r.reserveOrLoadSlot(taskID, digestA); busyErr == nil {
		t.Fatal("same TaskID was admitted between clearBufferedTurn and releaseSlot")
	}
	if _, _, capErr := r.reserveOrLoadSlot("other-task", digestB); !errors.Is(capErr, ErrPendingCapacityFull) {
		t.Fatalf("capacity released prematurely before releaseSlot: err = %v, want ErrPendingCapacityFull", capErr)
	}
	r.releaseSlot(taskID, slot2)
	if len(r.pending) != 0 {
		t.Fatalf("pending map len after releaseSlot = %d, want 0", len(r.pending))
	}
	slot3, _, err := r.reserveOrLoadSlot("other-task", digestB)
	if err != nil {
		t.Fatalf("admission after releaseSlot failed: %v", err)
	}
	r.releaseSlot("other-task", slot3)
}
