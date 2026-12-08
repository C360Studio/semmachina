package persona

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/c360studio/semengine/natsclient"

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
}

// spec: runtime-composition / Owned bounded persona runner
func TestBufferedTurnLifecycle_AdmissionCapDigestBindingAndCleanup(t *testing.T) {
	r := &Runner{maxPending: 1, pending: make(map[string]*pendingSlot)}
	taskID := "task-buffer-lifecycle"
	digestA := sha256.Sum256([]byte("envelope-A"))
	digestB := sha256.Sum256([]byte("envelope-B"))

	// Unused reservation unwinds cleanly on releaseSlot.
	if buf, err := r.reserveOrLoadSlot(taskID, digestA); err != nil || buf != nil {
		t.Fatalf("initial reserve = (%+v, %v), want (nil, nil)", buf, err)
	}
	r.releaseSlot(taskID)
	if len(r.pending) != 0 {
		t.Fatalf("pending map len after unused reservation release = %d, want 0", len(r.pending))
	}

	// Retain a turn at capacity: new distinct task is refused; conflicting digest is Term'd;
	// matching task still drains at capacity and clears the slot on terminal completion.
	if _, err := r.reserveOrLoadSlot(taskID, digestA); err != nil {
		t.Fatalf("re-reserve: %v", err)
	}
	r.setBufferedTurn(taskID, &bufferedTurn{
		iteration: 1,
		spends:    []pendingSpend{{MsgID: "spend/1", Data: []byte(`{}`)}},
	})
	r.releaseSlot(taskID)

	if _, err := r.reserveOrLoadSlot("other-task", digestB); !errors.Is(err, ErrPendingCapacityFull) {
		t.Fatalf("admission at capacity err = %v, want ErrPendingCapacityFull", err)
	}
	_, conflictErr := r.reserveOrLoadSlot(taskID, digestB)
	var permErr *natsclient.PermanentDeliveryError
	if !errors.As(conflictErr, &permErr) {
		t.Fatalf("conflicting digest err = %v, want PermanentDeliveryError", conflictErr)
	}

	buf, err := r.reserveOrLoadSlot(taskID, digestA)
	if err != nil || buf == nil || len(buf.spends) != 1 {
		t.Fatalf("matching redelivery at capacity = (%+v, %v), want 1 pending spend", buf, err)
	}
	r.clearBufferedSpends(taskID)
	if len(r.pending[taskID].turn.spends) != 0 {
		t.Fatalf("spends after clearBufferedSpends = %d, want 0", len(r.pending[taskID].turn.spends))
	}
	r.clearBufferedTurn(taskID)
	r.releaseSlot(taskID)
	if len(r.pending) != 0 {
		t.Fatalf("pending map len after terminal clear = %d, want 0", len(r.pending))
	}
}
