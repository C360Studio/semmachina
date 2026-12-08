package persona

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/c360studio/semengine/message"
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
}

// spec: runtime-composition / Owned bounded persona runner
func TestDecodeAndValidateRecovery_RejectsCorruptIncompleteAndMismatchedRecords(t *testing.T) {
	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatalf("RegisterAllPayloads: %v", err)
	}
	decoder := message.NewDecoder(reg)

	budget := 3
	task := &payload.TaskMessage{
		TaskID:        "adjudicator-turn-1",
		Role:          string(RoleAdjudicator),
		Model:         CapabilityAdjudication,
		Prompt:        "Rook acts.",
		Tools:         []payload.ToolDefinition{Adjudicator().Tool},
		MaxIterations: &budget,
	}

	validSpend1 := &payload.ModelCallEvent{
		LoopID: task.TaskID, TaskID: task.TaskID, Role: task.Role,
		Capability: task.Model, Model: "m", Iteration: 1, Attempt: 1,
		Status: "error", Error: "503", RecordedAt: time.Now().UTC(),
	}
	baseSpend1, err := message.NewBaseMessage(validSpend1.Schema(), validSpend1, RunnerSource).MarshalJSON()
	if err != nil {
		t.Fatalf("marshal base spend 1: %v", err)
	}
	validSpend2 := &payload.ModelCallEvent{
		LoopID: task.TaskID, TaskID: task.TaskID, Role: task.Role,
		Capability: task.Model, Model: "m", Iteration: 1, Attempt: 2,
		Status: "ok", RecordedAt: time.Now().UTC(),
	}
	baseSpend2, err := message.NewBaseMessage(validSpend2.Schema(), validSpend2, RunnerSource).MarshalJSON()
	if err != nil {
		t.Fatalf("marshal base spend 2: %v", err)
	}
	wrongIterSpend := &payload.ModelCallEvent{
		LoopID: task.TaskID, TaskID: task.TaskID, Role: task.Role,
		Capability: task.Model, Model: "m", Iteration: 2, Attempt: 1,
		Status: "ok", RecordedAt: time.Now().UTC(),
	}
	baseWrongIter, err := message.NewBaseMessage(wrongIterSpend.Schema(), wrongIterSpend, RunnerSource).MarshalJSON()
	if err != nil {
		t.Fatalf("marshal wrong-iter spend: %v", err)
	}

	b1 := encodeBase64ForTest(baseSpend1)
	b2 := encodeBase64ForTest(baseSpend2)
	bWrongIter := encodeBase64ForTest(baseWrongIter)

	cases := []struct {
		name string
		raw  string
	}{
		{"malformed json", `{not-json`},
		{"unknown field", `{"task_id":"adjudicator-turn-1","role":"adjudicator","iteration":1,"spends":[],"extra":true}`},
		{"empty choices on completion", `{"task_id":"adjudicator-turn-1","role":"adjudicator","iteration":1,"resp":{"choices":[]},"spends":[{"msg_id":"m1","data":"` + b1 + `"}]}`},
		{"mismatched role", `{"task_id":"adjudicator-turn-1","role":"narrator","iteration":1,"spend_only":true,"spends":[{"msg_id":"m1","data":"` + b1 + `"}]}`},
		{"zero spends", `{"task_id":"adjudicator-turn-1","role":"adjudicator","iteration":1,"spend_only":true,"spends":[]}`},
		{"duplicate msg_id", `{"task_id":"adjudicator-turn-1","role":"adjudicator","iteration":1,"spend_only":true,"spends":[{"msg_id":"same-id","data":"` + b1 + `"},{"msg_id":"same-id","data":"` + b2 + `"}]}`},
		{"duplicate attempt", `{"task_id":"adjudicator-turn-1","role":"adjudicator","iteration":1,"spend_only":true,"spends":[{"msg_id":"m1","data":"` + b1 + `"},{"msg_id":"m2","data":"` + b1 + `"}]}`},
		{"mismatched iteration attribution", `{"task_id":"adjudicator-turn-1","role":"adjudicator","iteration":1,"spend_only":true,"spends":[{"msg_id":"m1","data":"` + bWrongIter + `"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeAndValidateRecovery([]byte(tc.raw), task, budget, decoder); err == nil {
				t.Fatalf("expected decodeAndValidateRecovery to reject %s", tc.name)
			}
		})
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestDecodeLocator_RejectsCrossTaskUnknownBodyAndInvalidNonce(t *testing.T) {
	validNonceA := "0123456789abcdef"
	validNonceB := "fedcba9876543210"
	if _, err := decodeLocator([]byte(`{"task_id":"task-a","version":"`+validNonceA+`","predecessor_version":"`+validNonceB+`"}`), "task-a"); err != nil {
		t.Fatalf("valid locator rejected: %v", err)
	}
	badCases := []struct {
		name string
		raw  string
	}{
		{"cross-task substitution", `{"task_id":"task-b","version":"` + validNonceA + `"}`},
		{"untrusted body path field", `{"task_id":"task-a","version":"` + validNonceA + `","body":"recovery/other/0123456789abcdef"}`},
		{"non-hex version nonce", `{"task_id":"task-a","version":"not-a-hex-nonce!"}`},
		{"predecessor equals version", `{"task_id":"task-a","version":"` + validNonceA + `","predecessor_version":"` + validNonceA + `"}`},
		{"invalid predecessor nonce", `{"task_id":"task-a","version":"` + validNonceA + `","predecessor_version":"short"}`},
		{"candidate_closed without candidate", `{"task_id":"task-a","version":"` + validNonceA + `","candidate_closed":true}`},
		{"retiring with candidate", `{"task_id":"task-a","version":"` + validNonceA + `","candidate_version":"` + validNonceB + `","retiring":true}`},
		{"unknown lease field rejected", `{"task_id":"task-a","candidate_version":"` + validNonceA + `","candidate_lease_until":100}`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeLocator([]byte(tc.raw), "task-a"); err == nil {
				t.Fatalf("expected decodeLocator to reject %s", tc.name)
			}
		})
	}
	// Valid closed candidate locator must decode cleanly.
	closedRaw := `{"task_id":"task-a","version":"` + validNonceA + `","candidate_version":"` + validNonceB + `","candidate_closed":true}`
	if got, err := decodeLocator([]byte(closedRaw), "task-a"); err != nil || !got.CandidateClosed || got.CandidateVersion != validNonceB {
		t.Fatalf("decodeLocator(valid closed candidate) = %+v, err=%v", got, err)
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestDecodeBodyMeta_StrictValidation(t *testing.T) {
	validNonce := "0123456789abcdef"
	validHash := strings.Repeat("a", 64)
	valid := `{"task_id":"task-a","version":"` + validNonce + `","size":200000,"chunks":2,"chunk_size":131072,"sha256":"` + validHash + `"}`
	if _, err := decodeBodyMeta([]byte(valid), "task-a", validNonce); err != nil {
		t.Fatalf("valid metadata rejected: %v", err)
	}

	bad := []struct {
		name string
		raw  string
	}{
		{"wrong task", `{"task_id":"task-b","version":"` + validNonce + `","size":10,"chunks":1,"chunk_size":131072,"sha256":"` + validHash + `"}`},
		{"wrong version", `{"task_id":"task-a","version":"fedcba9876543210","size":10,"chunks":1,"chunk_size":131072,"sha256":"` + validHash + `"}`},
		{"chunk count mismatch", `{"task_id":"task-a","version":"` + validNonce + `","size":200000,"chunks":1,"chunk_size":131072,"sha256":"` + validHash + `"}`},
		{"bad sha256", `{"task_id":"task-a","version":"` + validNonce + `","size":10,"chunks":1,"chunk_size":131072,"sha256":"not-hex"}`},
		{"zero chunk size", `{"task_id":"task-a","version":"` + validNonce + `","size":10,"chunks":1,"chunk_size":0,"sha256":"` + validHash + `"}`},
		{"trailing json", valid + `{}`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeBodyMeta([]byte(tc.raw), "task-a", validNonce); err == nil {
				t.Fatalf("expected decodeBodyMeta to reject %s", tc.name)
			}
		})
	}
}

func encodeBase64ForTest(b []byte) string {
	const enc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var out strings.Builder
	for i := 0; i < len(b); i += 3 {
		var n uint32
		rem := len(b) - i
		n |= uint32(b[i]) << 16
		if rem > 1 {
			n |= uint32(b[i+1]) << 8
		}
		if rem > 2 {
			n |= uint32(b[i+2])
		}
		out.WriteByte(enc[(n>>18)&63])
		out.WriteByte(enc[(n>>12)&63])
		if rem > 1 {
			out.WriteByte(enc[(n>>6)&63])
		} else {
			out.WriteByte('=')
		}
		if rem > 2 {
			out.WriteByte(enc[n&63])
		} else {
			out.WriteByte('=')
		}
	}
	return out.String()
}
