package payload_test

import (
	"testing"
	"time"

	"github.com/c360studio/semmachina/internal/payload"
)

func validTaskMessage() *payload.TaskMessage {
	budget := 3
	return &payload.TaskMessage{
		TaskID: "adjudicator-turn-1",
		Role:   "adjudicator",
		Model:  "fiction_adjudication",
		Prompt: "Rook levers the iron gate.",
		Tools: []payload.ToolDefinition{{
			Name:        "submit_verdict",
			Description: "Exit with a structured verdict.",
			Parameters:  map[string]any{"type": "object"},
			Strict:      true,
		}},
		ToolChoice:    &payload.ToolChoice{Mode: "function", FunctionName: "submit_verdict"},
		MaxIterations: &budget,
		Timeout:       "90s",
		Metadata:      map[string]any{"turn_id": "turn-1"},
	}
}

func validLoopFailedEvent() *payload.LoopFailedEvent {
	return &payload.LoopFailedEvent{
		LoopID:     "loop-1",
		TaskID:     "adjudicator-turn-1",
		Role:       "adjudicator",
		Reason:     "max_iterations",
		Error:      "exhausted 3 iterations",
		Iterations: 3,
		Metadata:   map[string]any{"turn_id": "turn-1"},
	}
}

func validModelCallEvent() *payload.ModelCallEvent {
	return &payload.ModelCallEvent{
		LoopID:           "loop-1",
		TaskID:           "adjudicator-turn-1",
		TurnID:           "turn-1",
		TurnEntityID:     "c360.local.starter.engine.turn.turn-1",
		Role:             "adjudicator",
		Capability:       "fiction_adjudication",
		Model:            "mock-adjudicator",
		Iteration:        1,
		Attempt:          1,
		PromptTokens:     1200,
		CompletionTokens: 180,
		TotalTokens:      1380,
		LatencyMS:        42,
		Status:           "ok",
		Error:            "none",
		RecordedAt:       time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
	}
}

// spec: runtime-composition / Owned bounded persona runner
func TestAgenticPayloads_RejectInvalidFields(t *testing.T) {
	oneTool := []payload.ToolDefinition{{Name: "submit_verdict", Description: "Exit."}}
	badBudget := 0
	if err := (&payload.TaskMessage{
		TaskID: "t1", Role: "adjudicator", Model: "m", Prompt: "p", Tools: oneTool, MaxIterations: &badBudget,
	}).Validate(); err == nil {
		t.Fatal("expected zero max_iterations to fail validation")
	}
	if err := (&payload.TaskMessage{
		TaskID: "t1", Role: "adjudicator", Model: "m", Prompt: "p", Tools: oneTool, Timeout: "not-a-duration",
	}).Validate(); err == nil {
		t.Fatal("expected invalid timeout to fail validation")
	}
	if err := (&payload.TaskMessage{
		TaskID: "t1", Role: "adjudicator", Model: "m", Prompt: "p", Tools: nil,
	}).Validate(); err == nil {
		t.Fatal("expected zero tools to fail validation")
	}
	if err := (&payload.TaskMessage{
		TaskID: "t1", Role: "adjudicator", Model: "m", Prompt: "p",
		Tools: []payload.ToolDefinition{
			{Name: "submit_verdict", Description: "One."},
			{Name: "submit_narration", Description: "Two."},
		},
	}).Validate(); err == nil {
		t.Fatal("expected multiple tools to fail validation")
	}
	if err := (&payload.TaskMessage{
		TaskID: "t1", Role: "adjudicator", Model: "m", Prompt: "p", Tools: oneTool,
		ToolChoice: &payload.ToolChoice{Mode: "none"},
	}).Validate(); err == nil {
		t.Fatal("expected tool_choice mode=none to fail validation")
	}
	if err := (&payload.TaskMessage{
		TaskID: "t1", Role: "adjudicator", Model: "m", Prompt: "p", Tools: oneTool,
		ToolChoice: &payload.ToolChoice{Mode: "function", FunctionName: "submit_narration"},
	}).Validate(); err == nil {
		t.Fatal("expected mismatched tool_choice function_name to fail validation")
	}
	if err := (&payload.LoopFailedEvent{
		LoopID: "l1", TaskID: "t1", Role: "adjudicator", Reason: "max_iterations", Iterations: -1,
	}).Validate(); err == nil {
		t.Fatal("expected negative iterations to fail validation")
	}
	if err := (&payload.ModelCallEvent{
		LoopID: "l1", TaskID: "t1", Role: "adjudicator", Capability: "c", Model: "m",
		Iteration: 0, Status: "ok", RecordedAt: time.Now().UTC(),
	}).Validate(); err == nil {
		t.Fatal("expected zero iteration to fail validation")
	}
}
