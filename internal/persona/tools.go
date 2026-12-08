package persona

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/c360studio/semmachina/internal/payload"
)

// ToolErrorKind classifies a terminal-tool refusal so the bounded runner can
// distinguish model-correctable schema errors from transient infrastructure
// failures and permanent engine errors.
type ToolErrorKind string

const (
	// ToolErrorNotFound indicates the model invoked a tool not registered or
	// not in the task's allowlist.
	ToolErrorNotFound ToolErrorKind = "not_found"
	// ToolErrorInvalidArgs indicates the model supplied arguments outside the
	// closed vocabulary or schema; fed back into the loop for self-correction.
	ToolErrorInvalidArgs ToolErrorKind = "invalid_args"
	// ToolErrorNetwork indicates a transient storage or graph failure that the
	// model cannot fix by retrying its call.
	ToolErrorNetwork ToolErrorKind = "network"
	// ToolErrorInternal indicates a permanent engine-side failure (e.g. missing
	// injected turn identity).
	ToolErrorInternal ToolErrorKind = "internal"
)

// ToolCall is one validated tool invocation dispatched to a ToolExecutor.
type ToolCall struct {
	ID        string
	Name      string
	Arguments map[string]any
	Metadata  map[string]any
	LoopID    string
}

// ToolResult is the outcome returned by a ToolExecutor.
type ToolResult struct {
	CallID    string
	Name      string
	Content   string
	Error     string
	ErrorKind ToolErrorKind
	StopLoop  bool
	Metadata  map[string]any
}

// ToolExecutor implements one or more schema-validated terminal tools.
type ToolExecutor interface {
	ListTools() []payload.ToolDefinition
	Execute(ctx context.Context, call ToolCall) (ToolResult, error)
}

// ToolRegistry maps each registered terminal tool name to its single executor.
type ToolRegistry struct {
	mu        sync.RWMutex
	executors map[string]ToolExecutor
	defs      map[string]payload.ToolDefinition
}

// NewToolRegistry builds an empty terminal-tool registry.
func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{
		executors: make(map[string]ToolExecutor),
		defs:      make(map[string]payload.ToolDefinition),
	}
}

// RegisterExecutor registers every tool advertised by exec. Duplicate tool
// names are rejected rather than silently overwritten.
func (r *ToolRegistry) RegisterExecutor(exec ToolExecutor) error {
	if r == nil {
		return errors.New("tool registry is nil")
	}
	if exec == nil {
		return errors.New("tool executor is nil")
	}
	tools := exec.ListTools()
	if len(tools) == 0 {
		return errors.New("tool executor advertises no tools")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, def := range tools {
		if err := def.Validate(); err != nil {
			return fmt.Errorf("invalid tool definition: %w", err)
		}
		if _, exists := r.executors[def.Name]; exists {
			return fmt.Errorf("tool %q is already registered", def.Name)
		}
	}
	for _, def := range tools {
		r.executors[def.Name] = exec
		r.defs[def.Name] = def
	}
	return nil
}

// Execute dispatches call to its registered executor.
func (r *ToolRegistry) Execute(ctx context.Context, call ToolCall) (ToolResult, error) {
	if r == nil {
		return ToolResult{
			CallID:    call.ID,
			Name:      call.Name,
			Error:     "tool registry is nil",
			ErrorKind: ToolErrorInternal,
		}, errors.New("tool registry is nil")
	}
	r.mu.RLock()
	exec, ok := r.executors[call.Name]
	r.mu.RUnlock()
	if !ok {
		err := fmt.Errorf("tool %q is not registered", call.Name)
		return ToolResult{
			CallID:    call.ID,
			Name:      call.Name,
			Error:     err.Error(),
			ErrorKind: ToolErrorNotFound,
		}, err
	}
	return exec.Execute(ctx, call)
}

// HasTool reports whether a tool with name is registered.
func (r *ToolRegistry) HasTool(name string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	_, ok := r.executors[name]
	r.mu.RUnlock()
	return ok
}

// ToolNames returns all registered tool names in sorted order.
func (r *ToolRegistry) ToolNames() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	names := make([]string, 0, len(r.executors))
	for name := range r.executors {
		names = append(names, name)
	}
	r.mu.RUnlock()
	slices.Sort(names)
	return names
}

// ListTools returns all registered tool definitions sorted by name.
func (r *ToolRegistry) ListTools() []payload.ToolDefinition {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	names := make([]string, 0, len(r.defs))
	for name := range r.defs {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]payload.ToolDefinition, 0, len(names))
	for _, name := range names {
		out = append(out, r.defs[name])
	}
	r.mu.RUnlock()
	return out
}
