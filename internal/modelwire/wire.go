// Package modelwire defines OpenAI-compatible chat-completions wire types and
// a minimal HTTP client shared by SemMachina's bounded persona runner and the
// deterministic mockmodel stub.
package modelwire

import (
	"encoding/json"
	"strings"
)

// ChatCompletionRequest is an OpenAI-compatible /v1/chat/completions request.
type ChatCompletionRequest struct {
	Model              string              `json:"model"`
	Messages           []Message           `json:"messages"`
	Tools              []Tool              `json:"tools,omitempty"`
	ToolChoice         any                 `json:"tool_choice,omitempty"`
	Stream             bool                `json:"stream,omitempty"`
	MaxTokens          *int                `json:"max_tokens,omitempty"`
	Temperature        *float64            `json:"temperature,omitempty"`
	ReasoningEffort    string              `json:"reasoning_effort,omitempty"`
	ChatTemplateKwargs map[string]any      `json:"chat_template_kwargs,omitempty"`
	OnAttempt          func(AttemptRecord) `json:"-"`
}

// Message is a single chat message on the OpenAI wire format.
type Message struct {
	Role             string          `json:"role"`
	Content          json.RawMessage `json:"content,omitempty"`
	Name             string          `json:"name,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	Refusal          string          `json:"refusal,omitempty"`
}

// ContentString returns the message content as a plain string when it is a
// JSON string.
func (m Message) ContentString() (string, bool) {
	if len(m.Content) == 0 {
		return "", false
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err != nil {
		return "", false
	}
	return s, true
}

// SetContentString encodes s as a JSON string into Content.
func (m *Message) SetContentString(s string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	m.Content = b
	return nil
}

// TextMessage constructs a Message with a plain string content body.
func TextMessage(role, content string) Message {
	msg := Message{Role: role}
	if content != "" {
		_ = msg.SetContentString(content)
	}
	return msg
}

// Tool is a function tool declaration sent to the model.
type Tool struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function"`
}

// FunctionDefinition is the JSON schema for a tool function.
type FunctionDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      bool            `json:"strict,omitempty"`
}

// ToolCall is a single tool invocation returned by the model.
type ToolCall struct {
	Index        *int            `json:"index,omitempty"`
	ID           string          `json:"id,omitempty"`
	Type         string          `json:"type,omitempty"`
	Function     Function        `json:"function"`
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

// Function holds a tool call's name and JSON-encoded arguments string.
type Function struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// ChatCompletionResponse is an OpenAI-compatible /v1/chat/completions response.
type ChatCompletionResponse struct {
	ID         string   `json:"id,omitempty"`
	Object     string   `json:"object,omitempty"`
	Created    int64    `json:"created,omitempty"`
	Model      string   `json:"model,omitempty"`
	Choices    []Choice `json:"choices"`
	Usage      *Usage   `json:"usage,omitempty"`
	UsageError string   `json:"-"`
	// RawJSON carries the original accepted wire JSON body (<= MaxResponseBytes)
	// populated by DecodeChatCompletionResponse so durable recovery can persist
	// already-bounded wire bytes without re-encoding expansion.
	RawJSON []byte `json:"-"`
}

// Choice is one completion candidate in a ChatCompletionResponse.
type Choice struct {
	Index        int      `json:"index"`
	Message      *Message `json:"message,omitempty"`
	FinishReason string   `json:"finish_reason,omitempty"`
}

// Usage holds token accounting reported by the model endpoint.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ParseToolArguments decodes a JSON-object arguments string into a map.
// Unparseable, non-object, or empty arguments return an empty map so the
// downstream tool executor rejects the call with ToolErrorInvalidArgs for
// in-loop model self-correction rather than crashing the loop.
func ParseToolArguments(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

// NormalizeMessages returns a copy of in normalized for cross-provider
// compatibility (OpenAI, Gemini 3.x, Anthropic/OpenRouter bridges):
//   - clears outgoing reasoning_content
//   - ensures tool messages carry a non-empty name (required by Gemini)
//   - ensures assistant messages with tool_calls carry non-empty content (" ")
//   - collapses consecutive non-tool, non-tool-call messages of the same role
func NormalizeMessages(in []Message) []Message {
	if len(in) == 0 {
		return nil
	}
	out := make([]Message, 0, len(in))
	for _, msg := range in {
		msg.ReasoningContent = ""
		if msg.Role == "tool" && msg.Name == "" {
			msg.Name = "unknown_tool"
		}
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			if s, ok := msg.ContentString(); !ok || s == "" {
				_ = msg.SetContentString(" ")
			}
		}
		last := len(out) - 1
		canMerge := last >= 0 &&
			out[last].Role == msg.Role &&
			msg.Role != "tool" &&
			len(msg.ToolCalls) == 0 && len(out[last].ToolCalls) == 0
		if !canMerge {
			out = append(out, msg)
			continue
		}
		prevContent, prevIsString := mergeableContent(out[last])
		curContent, curIsString := mergeableContent(msg)
		if !prevIsString || !curIsString {
			out = append(out, msg)
			continue
		}
		switch {
		case prevContent == "":
			_ = out[last].SetContentString(curContent)
		case curContent != "":
			_ = out[last].SetContentString(prevContent + "\n\n" + curContent)
		}
	}
	return out
}

func mergeableContent(m Message) (string, bool) {
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return "", true
	}
	return m.ContentString()
}
