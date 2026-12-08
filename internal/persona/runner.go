package persona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/model"
	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
)

const (
	// RunnerConsumerName is the durable consumer name the owned persona runner
	// binds on the AGENT stream.
	RunnerConsumerName = "semmachina-persona-runner"
	// RunnerSource is the message source stamped on runner-emitted events.
	RunnerSource = "semmachina-persona-runner"
	// SpendSubjectPrefix is the subject prefix for attributable model-call
	// spend events on the AGENT stream (M7).
	SpendSubjectPrefix = "agent.spend."
	// LoopFailedSubjectPrefix is the subject prefix for terminal loop-failure
	// events on the AGENT stream (M5).
	LoopFailedSubjectPrefix = "agent.failed."

	// FailureReasonMaxIterations matches stage.ReasonMaxIterations.
	FailureReasonMaxIterations = "max_iterations"
	// FailureReasonModelError reports a non-recoverable model call error.
	FailureReasonModelError = "model_error"
	// FailureReasonToolError reports a permanent tool execution error.
	FailureReasonToolError = "tool_error"
	// FailureReasonTimeout reports a task deadline expiration.
	FailureReasonTimeout = "timeout"

	defaultRunnerAckWait    = 150 * time.Second
	defaultRunnerHeartbeat  = 30 * time.Second
	defaultRunnerRetryDelay = 2 * time.Second
)

// ChatClient is the narrow OpenAI-compatible completion surface the runner
// invokes per iteration.
type ChatClient interface {
	ChatCompletion(ctx context.Context, req modelwire.ChatCompletionRequest) (*modelwire.ChatCompletionResponse, error)
}

// RunnerConfig wires SemMachina's owned in-process bounded persona runner.
type RunnerConfig struct {
	Client             *natsclient.Client
	Models             model.RegistryReader
	Decoder            *message.Decoder
	Tools              *ToolRegistry
	Store              PromptStore
	ConsumerName       string
	MaxIterations      int
	AckWait            time.Duration
	Heartbeat          time.Duration
	RetryDelay         time.Duration
	Logger             *slog.Logger
	Clock              func() time.Time
	ModelClientFactory func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error)
}

// Runner consumes persona tasks from AGENT (agent.task.*), executes bounded
// model+tool loops in process, emits attributable spend events (M7), and
// publishes LoopFailedEvent before acking any terminal failure (M5).
type Runner struct {
	client        *natsclient.Client
	models        model.RegistryReader
	decoder       *message.Decoder
	tools         *ToolRegistry
	store         PromptStore
	consumerName  string
	maxIterations int
	ackWait       time.Duration
	heartbeat     time.Duration
	retryDelay    time.Duration
	logger        *slog.Logger
	now           func() time.Time
	newClient     func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error)

	mu     sync.Mutex
	handle interface{ Stop() }
}

// NewRunner validates cfg and constructs an idle Runner.
func NewRunner(cfg RunnerConfig) (*Runner, error) {
	switch {
	case cfg.Client == nil:
		return nil, errors.New("persona runner requires a NATS client")
	case cfg.Models == nil:
		return nil, errors.New("persona runner requires a model registry")
	case cfg.Decoder == nil:
		return nil, errors.New("persona runner requires a payload decoder")
	case cfg.Tools == nil:
		return nil, errors.New("persona runner requires a tool registry")
	case cfg.Store == nil:
		return nil, errors.New("persona runner requires a world-scoped prompt store")
	}
	if cfg.ConsumerName == "" {
		cfg.ConsumerName = RunnerConsumerName
	}
	if cfg.MaxIterations <= 0 {
		cfg.MaxIterations = defaultRunnerCeiling()
	}
	if cfg.AckWait <= 0 {
		cfg.AckWait = defaultRunnerAckWait
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = defaultRunnerHeartbeat
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = defaultRunnerRetryDelay
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.ModelClientFactory == nil {
		cfg.ModelClientFactory = func(resolved *model.ResolvedEndpoint, ep *model.EndpointConfig) (ChatClient, error) {
			return modelwire.NewClient(resolved, ep)
		}
	}
	return &Runner{
		client:        cfg.Client,
		models:        cfg.Models,
		decoder:       cfg.Decoder,
		tools:         cfg.Tools,
		store:         cfg.Store,
		consumerName:  cfg.ConsumerName,
		maxIterations: cfg.MaxIterations,
		ackWait:       cfg.AckWait,
		heartbeat:     cfg.Heartbeat,
		retryDelay:    cfg.RetryDelay,
		logger:        cfg.Logger,
		now:           cfg.Clock,
		newClient:     cfg.ModelClientFactory,
	}, nil
}

func defaultRunnerCeiling() int {
	widest := 1
	for _, spec := range Specs() {
		if spec.MaxIterations > widest {
			widest = spec.MaxIterations
		}
	}
	return widest
}

// ConsumerConfig returns the durable JetStream consumer config bound on AGENT.
func (r *Runner) ConsumerConfig() natsclient.StreamConsumerConfig {
	return natsclient.StreamConsumerConfig{
		StreamName:    TaskStream,
		ConsumerName:  r.consumerName,
		FilterSubject: TaskSubjectFilter,
		DeliverPolicy: "all",
		AckPolicy:     "explicit",
		MaxDeliver:    0,
		AckWait:       r.ackWait,
	}
}

// Start binds the durable agent.task.* consumer on AGENT and begins serving
// persona tasks.
func (r *Runner) Start(ctx context.Context) error {
	if _, err := r.client.GetStream(ctx, TaskStream); err != nil {
		return fmt.Errorf("persona runner: open %s stream: %w", TaskStream, err)
	}
	cfg := r.ConsumerConfig()
	retry, err := natsclient.DelayedDeliveryRetry(r.retryDelay)
	if err != nil {
		return fmt.Errorf("persona runner: retry policy: %w", err)
	}
	work := func(workCtx context.Context, data []byte) (natsclient.DeliveryDecision, error) {
		if workErr := r.HandleTask(workCtx, data); workErr != nil {
			var permErr *natsclient.PermanentDeliveryError
			if errors.As(workErr, &permErr) {
				return natsclient.DeliveryDecisionTerminate, workErr
			}
			return natsclient.DeliveryDecisionRetry, workErr
		}
		return natsclient.DeliveryDecisionAck, nil
	}
	policy, err := natsclient.ValidateHeartbeatDeliveryPolicy(ctx, cfg, r.heartbeat, retry, work)
	if err != nil {
		return fmt.Errorf("persona runner: validate consumer policy: %w", err)
	}
	handle, err := r.client.ConsumeInternalStreamWithConfig(
		ctx, cfg, func(msgCtx context.Context, msg jetstream.Msg) {
			_ = natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
		},
	)
	if err != nil {
		return fmt.Errorf("persona runner: bind consumer %s: %w", r.consumerName, err)
	}
	r.mu.Lock()
	if r.handle != nil {
		r.handle.Stop()
	}
	r.handle = handle
	r.mu.Unlock()
	return nil
}

// Stop releases the runner's durable consumer subscription.
func (r *Runner) Stop() {
	r.mu.Lock()
	handle := r.handle
	r.handle = nil
	r.mu.Unlock()
	if handle != nil {
		handle.Stop()
	}
}

// HandleTask executes one encoded TaskMessage delivery. Returning nil acks the
// task; returning a PermanentDeliveryError terminates it; any other error naks
// for redelivery.
func (r *Runner) HandleTask(ctx context.Context, data []byte) error {
	msg, err := r.decoder.Decode(data)
	if err != nil {
		return natsclient.TerminateDelivery(fmt.Errorf("decode persona task: %w", err))
	}
	task, ok := msg.Payload().(*payload.TaskMessage)
	if !ok {
		return natsclient.TerminateDelivery(fmt.Errorf("unexpected persona task payload %T", msg.Payload()))
	}
	if err := task.Validate(); err != nil {
		return natsclient.TerminateDelivery(fmt.Errorf("invalid persona task: %w", err))
	}
	return r.ExecuteTask(ctx, task)
}

// ExecuteTask runs the bounded model+tool loop for a validated TaskMessage.
func (r *Runner) ExecuteTask(ctx context.Context, task *payload.TaskMessage) error {
	loopID := task.TaskID

	systemPrompt, err := r.store.AssembleSystemPrompt(ctx, Role(task.Role))
	if err != nil {
		return fmt.Errorf("load persona prompt for %s: %w", task.Role, err)
	}

	resolved, epCfg, err := model.ResolveEndpointWithConfig(r.models, task.Model)
	if err != nil {
		return r.publishFailure(ctx, task, loopID, FailureReasonModelError, 0, err.Error())
	}
	chatClient, err := r.newClient(resolved, epCfg)
	if err != nil {
		return r.publishFailure(ctx, task, loopID, FailureReasonModelError, 0, err.Error())
	}

	budget := r.maxIterations
	if task.MaxIterations != nil && *task.MaxIterations < budget {
		budget = *task.MaxIterations
	}
	if budget < 1 {
		budget = 1
	}

	taskCtx := ctx
	var cancel context.CancelFunc
	if task.Timeout != "" {
		if d, parseErr := time.ParseDuration(task.Timeout); parseErr == nil && d > 0 {
			taskCtx, cancel = context.WithTimeout(ctx, d)
			defer cancel()
		}
	}

	wireTools, allowedTools, err := buildWireTools(task.Tools)
	if err != nil {
		return r.publishFailure(ctx, task, loopID, FailureReasonToolError, 0, err.Error())
	}
	toolChoice := buildWireToolChoice(task.ToolChoice)

	messages := make([]modelwire.Message, 0, 2+budget*2)
	if systemPrompt != "" {
		messages = append(messages, modelwire.TextMessage("system", systemPrompt))
	}
	messages = append(messages, modelwire.TextMessage("user", task.Prompt))

	var lastErr string
	for iteration := 1; iteration <= budget; iteration++ {
		if taskCtx.Err() != nil {
			reason := FailureReasonTimeout
			if ctx.Err() != nil {
				// Parent shutdown/cancellation: nak so the next boot resumes.
				return ctx.Err()
			}
			return r.publishFailure(ctx, task, loopID, reason, iteration-1, taskCtx.Err().Error())
		}

		req := modelwire.ChatCompletionRequest{
			Model:      resolved.Model,
			Messages:   messages,
			Tools:      wireTools,
			ToolChoice: toolChoice,
		}

		start := r.now()
		resp, callErr := chatClient.ChatCompletion(taskCtx, req)
		latencyMS := r.now().Sub(start).Milliseconds()
		if latencyMS < 0 {
			latencyMS = 0
		}

		r.emitSpend(ctx, task, loopID, resolved.Model, iteration, resp, latencyMS, callErr)

		if callErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			reason := FailureReasonModelError
			if errors.Is(callErr, context.DeadlineExceeded) {
				reason = FailureReasonTimeout
			}
			return r.publishFailure(ctx, task, loopID, reason, iteration, callErr.Error())
		}

		choice := resp.Choices[0]
		if choice.FinishReason == "length" {
			lastErr = "model response was truncated (finish_reason=length) before completing its terminal tool call"
			messages = append(messages, *choice.Message)
			messages = append(messages, modelwire.TextMessage("user",
				"Your previous reply was truncated before completing the terminal tool call. "+
					"Emit the complete terminal tool call cleanly."))
			continue
		}

		if len(choice.Message.ToolCalls) == 0 {
			lastErr = "model replied with text instead of calling its declared terminal tool"
			messages = append(messages, *choice.Message)
			messages = append(messages, modelwire.TextMessage("user",
				"Do not reply with plain text. Exit by calling your declared terminal tool."))
			continue
		}

		messages = append(messages, *choice.Message)

		stop, errMsg, fatalErr := r.dispatchToolCalls(
			taskCtx, ctx, task, loopID, iteration, choice.Message.ToolCalls, allowedTools, &messages,
		)
		if fatalErr != nil {
			return fatalErr
		}
		if stop {
			return nil
		}
		if errMsg != "" {
			lastErr = errMsg
		}
	}

	if lastErr == "" {
		lastErr = fmt.Sprintf("persona %s exhausted %d iteration(s) without a valid terminal tool exit",
			task.Role, budget)
	}
	return r.publishFailure(ctx, task, loopID, FailureReasonMaxIterations, budget, lastErr)
}

func (r *Runner) dispatchToolCalls(
	taskCtx, parentCtx context.Context,
	task *payload.TaskMessage,
	loopID string,
	iteration int,
	toolCalls []modelwire.ToolCall,
	allowedTools map[string]bool,
	messages *[]modelwire.Message,
) (stop bool, lastErr string, fatalErr error) {
	for _, tc := range toolCalls {
		if !allowedTools[tc.Function.Name] {
			msg := fmt.Sprintf("tool %q is not allowed for this persona task", tc.Function.Name)
			lastErr = msg
			*messages = append(*messages, toolResultMessage(tc.ID, tc.Function.Name, msg))
			continue
		}

		call := ToolCall{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: modelwire.ParseToolArguments(tc.Function.Arguments),
			Metadata:  cloneMetadata(task.Metadata),
			LoopID:    loopID,
		}

		result, execErr := r.tools.Execute(taskCtx, call)
		if execErr == nil && result.StopLoop {
			return true, "", nil
		}
		if execErr == nil && result.ErrorKind == ToolErrorInvalidArgs {
			lastErr = result.Error
			*messages = append(*messages, toolResultMessage(tc.ID, tc.Function.Name, result.Error))
			continue
		}
		if result.ErrorKind == ToolErrorNetwork {
			// Transient infrastructure failure (ObjectStore/graph): nak for redelivery.
			return false, "", execErr
		}
		errText := result.Error
		if errText == "" && execErr != nil {
			errText = execErr.Error()
		}
		if err := r.publishFailure(parentCtx, task, loopID, FailureReasonToolError, iteration, errText); err != nil {
			return false, "", err
		}
		return true, "", nil
	}
	return false, lastErr, nil
}

func (r *Runner) emitSpend(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, modelName string,
	iteration int,
	resp *modelwire.ChatCompletionResponse,
	latencyMS int64,
	callErr error,
) {
	event := &payload.ModelCallEvent{
		LoopID:       loopID,
		TaskID:       task.TaskID,
		TurnID:       stringMeta(task.Metadata, MetadataKeyTurnID),
		TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID),
		Role:         task.Role,
		Capability:   task.Model,
		Model:        modelName,
		Iteration:    iteration,
		LatencyMS:    latencyMS,
		Status:       "ok",
		RecordedAt:   r.now().UTC(),
	}
	if resp != nil && resp.Usage != nil {
		event.PromptTokens = resp.Usage.PromptTokens
		event.CompletionTokens = resp.Usage.CompletionTokens
		event.TotalTokens = resp.Usage.TotalTokens
	}
	if callErr != nil {
		event.Status = "error"
		event.Error = callErr.Error()
	}
	data, err := json.Marshal(message.NewBaseMessage(event.Schema(), event, RunnerSource))
	if err != nil {
		r.logger.Warn("encode model spend event failed", "task_id", task.TaskID, "error", err)
		return
	}
	subject := SpendSubjectPrefix + sanitizeSubjectToken(task.Role)
	if err := r.client.PublishToStream(ctx, subject, data); err != nil {
		r.logger.Warn("publish model spend event failed", "subject", subject, "task_id", task.TaskID, "error", err)
	}
}

func (r *Runner) publishFailure(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, reason string,
	iterations int,
	errText string,
) error {
	event := &payload.LoopFailedEvent{
		LoopID:     loopID,
		TaskID:     task.TaskID,
		Role:       task.Role,
		Reason:     reason,
		Error:      errText,
		Iterations: iterations,
		Metadata:   cloneMetadata(task.Metadata),
	}
	data, err := json.Marshal(message.NewBaseMessage(event.Schema(), event, RunnerSource))
	if err != nil {
		return fmt.Errorf("encode loop failed event: %w", err)
	}
	subject := LoopFailedSubjectPrefix + sanitizeSubjectToken(loopID)
	msgID := fmt.Sprintf("failed/%s/%s", loopID, reason)
	if err := r.client.PublishToStreamWithMsgID(ctx, subject, data, msgID); err != nil {
		// Return error so JetStream redelivers instead of dropping the failure!
		return fmt.Errorf("publish loop failed event to %s: %w", subject, err)
	}
	return nil
}

func buildWireTools(defs []payload.ToolDefinition) ([]modelwire.Tool, map[string]bool, error) {
	if len(defs) == 0 {
		return nil, map[string]bool{}, nil
	}
	out := make([]modelwire.Tool, 0, len(defs))
	allowed := make(map[string]bool, len(defs))
	for _, def := range defs {
		var params json.RawMessage
		if def.Parameters != nil {
			raw, err := json.Marshal(def.Parameters)
			if err != nil {
				return nil, nil, fmt.Errorf("marshal tool %q parameters: %w", def.Name, err)
			}
			params = raw
		}
		out = append(out, modelwire.Tool{
			Type: "function",
			Function: modelwire.FunctionDefinition{
				Name:        def.Name,
				Description: def.Description,
				Parameters:  params,
				Strict:      def.Strict,
			},
		})
		allowed[def.Name] = true
	}
	return out, allowed, nil
}

func buildWireToolChoice(choice *payload.ToolChoice) any {
	if choice == nil {
		return nil
	}
	if choice.Mode == "function" {
		return map[string]any{
			"type":     "function",
			"function": map[string]any{"name": choice.FunctionName},
		}
	}
	return choice.Mode
}

func toolResultMessage(callID, name, content string) modelwire.Message {
	msg := modelwire.TextMessage("tool", content)
	msg.ToolCallID = callID
	msg.Name = name
	return msg
}

func cloneMetadata(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	maps.Copy(out, in)
	return out
}

func stringMeta(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func sanitizeSubjectToken(raw string) string {
	replacer := strings.NewReplacer(".", "-", " ", "-", "\t", "-", "\n", "-", "*", "-", ">", "-")
	token := replacer.Replace(strings.TrimSpace(raw))
	if token == "" {
		return "unknown"
	}
	return token
}
