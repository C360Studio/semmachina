package payload

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/c360studio/semengine/message"
)

// ToolDefinition describes one terminal tool exposed to a persona model call.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	Strict      bool           `json:"strict,omitempty"`
}

// Validate checks that the tool definition has a non-empty name and description.
func (d ToolDefinition) Validate() error {
	if strings.TrimSpace(d.Name) == "" {
		return errors.New("tool definition name is required")
	}
	if strings.TrimSpace(d.Description) == "" {
		return fmt.Errorf("tool definition %q description is required", d.Name)
	}
	return nil
}

// ToolChoice constrains how the model selects tools on a completion call.
type ToolChoice struct {
	Mode         string `json:"mode"`
	FunctionName string `json:"function_name,omitempty"`
}

// Validate checks that ToolChoice carries a recognized mode.
func (c ToolChoice) Validate() error {
	switch c.Mode {
	case "auto", "none", "required":
		return nil
	case "function":
		if strings.TrimSpace(c.FunctionName) == "" {
			return errors.New("tool choice mode \"function\" requires function_name")
		}
		return nil
	default:
		return fmt.Errorf("unsupported tool choice mode %q", c.Mode)
	}
}

// TaskMessage is a bounded persona execution request published onto AGENT.
type TaskMessage struct {
	TaskID        string           `json:"task_id"`
	Role          string           `json:"role"`
	Model         string           `json:"model"`
	Prompt        string           `json:"prompt"`
	Tools         []ToolDefinition `json:"tools,omitempty"`
	ToolChoice    *ToolChoice      `json:"tool_choice,omitempty"`
	MaxIterations *int             `json:"max_iterations,omitempty"`
	Timeout       string           `json:"timeout,omitempty"`
	Metadata      map[string]any   `json:"metadata,omitempty"`
}

// Schema returns the SemEngine payload type for TaskMessage.
func (*TaskMessage) Schema() message.Type {
	return message.Type{Domain: Domain, Category: CategoryPersonaTask, Version: SchemaVersion}
}

// Validate checks the structural invariants of a persona task request.
func (m *TaskMessage) Validate() error {
	if m == nil {
		return errors.New("task message is nil")
	}
	if err := requireNonEmpty("task_id", m.TaskID); err != nil {
		return err
	}
	if err := requireNonEmpty("role", m.Role); err != nil {
		return err
	}
	if err := requireNonEmpty("model", m.Model); err != nil {
		return err
	}
	if err := requireNonEmpty("prompt", m.Prompt); err != nil {
		return err
	}
	if len(m.Tools) != 1 {
		return fmt.Errorf("persona task requires exactly one terminal tool, got %d", len(m.Tools))
	}
	if err := m.Tools[0].Validate(); err != nil {
		return fmt.Errorf("tools[0]: %w", err)
	}
	if m.ToolChoice != nil {
		if err := m.ToolChoice.Validate(); err != nil {
			return err
		}
		if m.ToolChoice.Mode == "none" {
			return errors.New("tool_choice mode \"none\" is incompatible with a terminal-tool persona task")
		}
		if m.ToolChoice.Mode == "function" && m.ToolChoice.FunctionName != m.Tools[0].Name {
			return fmt.Errorf("tool_choice function_name %q does not match declared terminal tool %q",
				m.ToolChoice.FunctionName, m.Tools[0].Name)
		}
	}
	if m.MaxIterations != nil && *m.MaxIterations < 1 {
		return fmt.Errorf("max_iterations must be positive, got %d", *m.MaxIterations)
	}
	if m.Timeout != "" {
		d, err := time.ParseDuration(m.Timeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("timeout %q must be a positive duration", m.Timeout)
		}
	}
	return nil
}

// MarshalJSON encodes TaskMessage via an alias to avoid BaseMessage recursion.
func (m *TaskMessage) MarshalJSON() ([]byte, error) {
	type alias TaskMessage
	return json.Marshal((*alias)(m))
}

// UnmarshalJSON decodes TaskMessage via an alias.
func (m *TaskMessage) UnmarshalJSON(data []byte) error {
	type alias TaskMessage
	return json.Unmarshal(data, (*alias)(m))
}

// LoopFailedEvent reports that a bounded persona loop ended without a valid
// terminal tool exit (cap exhaustion, model failure, timeout, or internal error).
type LoopFailedEvent struct {
	LoopID     string         `json:"loop_id"`
	TaskID     string         `json:"task_id"`
	Role       string         `json:"role"`
	Reason     string         `json:"reason"`
	Error      string         `json:"error,omitempty"`
	Iterations int            `json:"iterations"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

// Schema returns the SemEngine payload type for LoopFailedEvent.
func (*LoopFailedEvent) Schema() message.Type {
	return message.Type{Domain: Domain, Category: CategoryLoopFailed, Version: SchemaVersion}
}

// Validate checks required LoopFailedEvent fields.
func (e *LoopFailedEvent) Validate() error {
	if e == nil {
		return errors.New("loop failed event is nil")
	}
	if err := requireNonEmpty("loop_id", e.LoopID); err != nil {
		return err
	}
	if err := requireNonEmpty("task_id", e.TaskID); err != nil {
		return err
	}
	if err := requireNonEmpty("role", e.Role); err != nil {
		return err
	}
	if err := requireNonEmpty("reason", e.Reason); err != nil {
		return err
	}
	if e.Iterations < 0 {
		return fmt.Errorf("iterations must be non-negative, got %d", e.Iterations)
	}
	return nil
}

// MarshalJSON encodes LoopFailedEvent via an alias.
func (e *LoopFailedEvent) MarshalJSON() ([]byte, error) {
	type alias LoopFailedEvent
	return json.Marshal((*alias)(e))
}

// UnmarshalJSON decodes LoopFailedEvent via an alias.
func (e *LoopFailedEvent) UnmarshalJSON(data []byte) error {
	type alias LoopFailedEvent
	return json.Unmarshal(data, (*alias)(e))
}

// ModelCallEvent is an attributable per-HTTP-call spend record emitted by the
// bounded persona runner on agent.spend.<role> (M7).
type ModelCallEvent struct {
	LoopID           string    `json:"loop_id"`
	TaskID           string    `json:"task_id"`
	TurnID           string    `json:"turn_id,omitempty"`
	TurnEntityID     string    `json:"turn_entity_id,omitempty"`
	Role             string    `json:"role"`
	Capability       string    `json:"capability"`
	Model            string    `json:"model"`
	Iteration        int       `json:"iteration"`
	Attempt          int       `json:"attempt,omitempty"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	LatencyMS        int64     `json:"latency_ms"`
	Status           string    `json:"status"`
	Error            string    `json:"error,omitempty"`
	RecordedAt       time.Time `json:"recorded_at"`
}

// Schema returns the SemEngine payload type for ModelCallEvent.
func (*ModelCallEvent) Schema() message.Type {
	return message.Type{Domain: Domain, Category: CategoryModelCall, Version: SchemaVersion}
}

// Validate checks required ModelCallEvent fields.
func (e *ModelCallEvent) Validate() error {
	if e == nil {
		return errors.New("model call event is nil")
	}
	if err := requireNonEmpty("loop_id", e.LoopID); err != nil {
		return err
	}
	if err := requireNonEmpty("task_id", e.TaskID); err != nil {
		return err
	}
	if err := requireNonEmpty("role", e.Role); err != nil {
		return err
	}
	if err := requireNonEmpty("capability", e.Capability); err != nil {
		return err
	}
	if err := requireNonEmpty("model", e.Model); err != nil {
		return err
	}
	if e.Iteration < 1 {
		return fmt.Errorf("iteration must be positive, got %d", e.Iteration)
	}
	if e.Attempt < 0 {
		return fmt.Errorf("attempt must be non-negative, got %d", e.Attempt)
	}
	if e.PromptTokens < 0 || e.CompletionTokens < 0 || e.TotalTokens < 0 {
		return errors.New("token counts must be non-negative")
	}
	if e.LatencyMS < 0 {
		return errors.New("latency_ms must be non-negative")
	}
	if err := requireNonEmpty("status", e.Status); err != nil {
		return err
	}
	if e.RecordedAt.IsZero() {
		return errors.New("recorded_at is required")
	}
	return nil
}

// MarshalJSON encodes ModelCallEvent via an alias.
func (e *ModelCallEvent) MarshalJSON() ([]byte, error) {
	type alias ModelCallEvent
	return json.Marshal((*alias)(e))
}

// UnmarshalJSON decodes ModelCallEvent via an alias.
func (e *ModelCallEvent) UnmarshalJSON(data []byte) error {
	type alias ModelCallEvent
	return json.Unmarshal(data, (*alias)(e))
}

var (
	_ message.Payload = (*TaskMessage)(nil)
	_ message.Payload = (*LoopFailedEvent)(nil)
	_ message.Payload = (*ModelCallEvent)(nil)
)
