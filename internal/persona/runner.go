package persona

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	// RunnerCheckpointBucket is the NATS KV bucket persisting pending spend
	// events and completed responses across runner restarts so publication
	// retries never require repeating a paid model call.
	RunnerCheckpointBucket = "PERSONA_RUNNER_CHECKPOINTS"

	// FailureReasonMaxIterations matches stage.ReasonMaxIterations.
	FailureReasonMaxIterations = "max_iterations"
	// FailureReasonModelError reports a non-recoverable model call error.
	FailureReasonModelError = "model_error"
	// FailureReasonToolError reports a permanent tool execution error.
	FailureReasonToolError = "tool_error"
	// FailureReasonTimeout reports a task deadline expiration.
	FailureReasonTimeout = "timeout"

	defaultRunnerAckWait       = 150 * time.Second
	defaultRunnerHeartbeat     = 30 * time.Second
	defaultRunnerRetryDelay    = 2 * time.Second
	defaultSpendPublishRetries = 2
	defaultSpendRetryDelay     = 50 * time.Millisecond
	checkpointSaveTimeout      = 3 * time.Second
)

type pendingSpend struct {
	Subject string `json:"subject"`
	MsgID   string `json:"msg_id"`
	Data    []byte `json:"data"`
}

type modelInvocation struct {
	resp    *modelwire.ChatCompletionResponse
	spends  []pendingSpend
	callErr error
}

type taskCheckpoint struct {
	Iteration int                               `json:"iteration"`
	Messages  []modelwire.Message               `json:"messages,omitempty"`
	Resp      *modelwire.ChatCompletionResponse `json:"resp,omitempty"`
	CallErr   string                            `json:"call_err,omitempty"`
	TimedOut  bool                              `json:"timed_out,omitempty"`
	SpendOnly bool                              `json:"spend_only,omitempty"`
	Spends    []pendingSpend                    `json:"spends,omitempty"`
}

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

	mu          sync.Mutex
	handle      interface{ Stop() }
	checkpoints map[string]*taskCheckpoint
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
		checkpoints:   make(map[string]*taskCheckpoint),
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
	if err := r.validateTaskBoundary(task); err != nil {
		return natsclient.TerminateDelivery(fmt.Errorf("invalid persona task: %w", err))
	}
	return r.ExecuteTask(ctx, task)
}

func (r *Runner) validateTaskBoundary(task *payload.TaskMessage) error {
	if err := task.Validate(); err != nil {
		return err
	}
	spec, err := SpecFor(Role(task.Role))
	if err != nil {
		return err
	}
	if len(task.Tools) != 1 {
		return fmt.Errorf("persona %q requires exactly one terminal tool, got %d", task.Role, len(task.Tools))
	}
	if task.Tools[0].Name != spec.Tool.Name {
		return fmt.Errorf("persona %q declared tool %q, expected role terminal tool %q",
			task.Role, task.Tools[0].Name, spec.Tool.Name)
	}
	if !r.tools.HasTool(spec.Tool.Name) {
		return fmt.Errorf("persona %q terminal tool %q is not registered", task.Role, spec.Tool.Name)
	}
	if task.ToolChoice != nil {
		if task.ToolChoice.Mode == "none" {
			return fmt.Errorf("persona %q cannot use tool_choice mode %q", task.Role, task.ToolChoice.Mode)
		}
		if task.ToolChoice.Mode == "function" && task.ToolChoice.FunctionName != spec.Tool.Name {
			return fmt.Errorf("persona %q tool_choice %q does not match terminal tool %q",
				task.Role, task.ToolChoice.FunctionName, spec.Tool.Name)
		}
	}
	return nil
}

// ExecuteTask runs the bounded model+tool loop for a validated TaskMessage.
func (r *Runner) ExecuteTask(ctx context.Context, task *payload.TaskMessage) error {
	if err := r.validateTaskBoundary(task); err != nil {
		return err
	}
	loopID := task.TaskID

	systemPrompt, err := r.store.AssembleSystemPrompt(ctx, Role(task.Role))
	if err != nil {
		return fmt.Errorf("load persona prompt for %s: %w", task.Role, err)
	}

	resolved, epCfg, err := model.ResolveEndpointWithConfig(r.models, task.Model)
	if err != nil {
		return r.finishWithFailure(ctx, task, loopID, FailureReasonModelError, 0, err.Error())
	}
	chatClient, err := r.newClient(resolved, epCfg)
	if err != nil {
		return r.finishWithFailure(ctx, task, loopID, FailureReasonModelError, 0, err.Error())
	}

	budget := r.effectiveBudget(task)
	perCallTimeout := parsePerCallTimeout(task.Timeout)

	wireTools, allowedTools, err := buildWireTools(task.Tools)
	if err != nil {
		return r.finishWithFailure(ctx, task, loopID, FailureReasonToolError, 0, err.Error())
	}
	toolChoice := buildWireToolChoice(task.ToolChoice)

	messages := make([]modelwire.Message, 0, 2+budget*2)
	if systemPrompt != "" {
		messages = append(messages, modelwire.TextMessage("system", systemPrompt))
	}
	messages = append(messages, modelwire.TextMessage("user", task.Prompt))

	startIter := 1
	var resumed *taskCheckpoint
	if cp := r.takeCheckpoint(ctx, task.TaskID); cp != nil {
		if err := r.flushSpends(ctx, &cp.Spends); err != nil {
			r.saveCheckpoint(ctx, task.TaskID, cp)
			return fmt.Errorf("publish pending model spend events: %w", err)
		}
		if !cp.SpendOnly {
			startIter = max(cp.Iteration, 1)
			messages = cp.Messages
			resumed = cp
		}
	}

	var lastErr string
	for iteration := startIter; iteration <= budget; iteration++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		var (
			resp    *modelwire.ChatCompletionResponse
			callErr error
		)
		if resumed != nil {
			resp, callErr = resumed.Resp, resumed.reconstructErr()
			resumed = nil
		} else {
			inv, buildErr := r.invokeModel(ctx, chatClient, resolved.Model, task, loopID, iteration,
				perCallTimeout, messages, wireTools, toolChoice)
			if buildErr != nil {
				return fmt.Errorf("build model spend events: %w", buildErr)
			}
			resp, callErr = inv.resp, inv.callErr
			spends := inv.spends
			if ctx.Err() != nil {
				// Parent shutdown/cancellation: persist any observed HTTP attempts
				// (and completed response if one arrived) before naking so a fresh
				// runner publishes the spend without repeating a paid request.
				if len(spends) > 0 {
					cp := &taskCheckpoint{
						Iteration: iteration,
						Messages:  cloneMessages(messages),
						Resp:      resp,
						SpendOnly: resp == nil,
						Spends:    spends,
					}
					r.saveCheckpoint(ctx, task.TaskID, cp)
				}
				return ctx.Err()
			}
			if err := r.flushSpends(ctx, &spends); err != nil {
				r.saveCheckpoint(ctx, task.TaskID, newCheckpoint(iteration, messages, resp, callErr, spends))
				return fmt.Errorf("publish model spend events: %w", err)
			}
		}

		done, errMsg, fatalErr := r.handleIterationOutcome(
			ctx, task, loopID, iteration, resp, callErr, allowedTools, &messages,
		)
		if fatalErr != nil {
			return fatalErr
		}
		if done {
			r.clearCheckpoint(ctx, task.TaskID)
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
	return r.finishWithFailure(ctx, task, loopID, FailureReasonMaxIterations, budget, lastErr)
}

func (r *Runner) effectiveBudget(task *payload.TaskMessage) int {
	budget := r.maxIterations
	if task.MaxIterations != nil && *task.MaxIterations < budget {
		budget = *task.MaxIterations
	}
	if budget < 1 {
		return 1
	}
	return budget
}

func parsePerCallTimeout(raw string) time.Duration {
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

func (r *Runner) invokeModel(
	ctx context.Context,
	chatClient ChatClient,
	modelName string,
	task *payload.TaskMessage,
	loopID string,
	iteration int,
	perCallTimeout time.Duration,
	messages []modelwire.Message,
	wireTools []modelwire.Tool,
	toolChoice any,
) (modelInvocation, error) {
	callCtx := ctx
	var callCancel context.CancelFunc
	if perCallTimeout > 0 {
		callCtx, callCancel = context.WithTimeout(ctx, perCallTimeout)
		defer callCancel()
	}

	var attempts []modelwire.AttemptRecord
	req := modelwire.ChatCompletionRequest{
		Model:      modelName,
		Messages:   messages,
		Tools:      wireTools,
		ToolChoice: toolChoice,
		OnAttempt: func(rec modelwire.AttemptRecord) {
			attempts = append(attempts, rec)
		},
	}

	start := r.now()
	resp, callErr := chatClient.ChatCompletion(callCtx, req)
	latencyMS := max(r.now().Sub(start).Milliseconds(), 0)
	if len(attempts) == 0 && (ctx.Err() == nil || resp != nil) {
		attempts = []modelwire.AttemptRecord{{
			Attempt:   1,
			LatencyMS: latencyMS,
			Response:  resp,
			Err:       callErr,
		}}
	}
	spends, buildErr := r.buildSpendEvents(task, loopID, modelName, iteration, attempts)
	return modelInvocation{resp: resp, spends: spends, callErr: callErr}, buildErr
}

func (r *Runner) handleIterationOutcome(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID string,
	iteration int,
	resp *modelwire.ChatCompletionResponse,
	callErr error,
	allowedTools map[string]bool,
	messages *[]modelwire.Message,
) (done bool, lastErr string, fatalErr error) {
	if callErr != nil {
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		reason := FailureReasonModelError
		if errors.Is(callErr, context.DeadlineExceeded) {
			reason = FailureReasonTimeout
		}
		if err := r.finishWithFailure(ctx, task, loopID, reason, iteration, callErr.Error()); err != nil {
			return false, "", err
		}
		return true, "", nil
	}

	choice := resp.Choices[0]
	if choice.FinishReason == "length" {
		// Discard the truncated assistant turn so partial tool_calls never enter
		// history without matching tool results.
		appendUserCorrection(messages,
			"Your previous reply was truncated before completing the terminal tool call. "+
				"Emit the complete terminal tool call cleanly.")
		return false, "model response was truncated (finish_reason=length) before completing its terminal tool call", nil
	}

	if len(choice.Message.ToolCalls) == 0 {
		*messages = append(*messages, *choice.Message)
		*messages = append(*messages, modelwire.TextMessage("user",
			"Do not reply with plain text. Exit by calling your declared terminal tool."))
		return false, "model replied with text instead of calling its declared terminal tool", nil
	}

	*messages = append(*messages, *choice.Message)
	return r.dispatchToolCalls(ctx, task, loopID, iteration, choice.Message.ToolCalls, allowedTools, messages)
}

func appendUserCorrection(messages *[]modelwire.Message, prompt string) {
	if n := len(*messages); n > 0 && (*messages)[n-1].Role == "user" {
		if prev, ok := (*messages)[n-1].ContentString(); ok && prev != "" {
			_ = (*messages)[n-1].SetContentString(prev + "\n\n" + prompt)
			return
		}
	}
	*messages = append(*messages, modelwire.TextMessage("user", prompt))
}

func (r *Runner) dispatchToolCalls(
	ctx context.Context,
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

		result, execErr := r.tools.Execute(ctx, call)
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
		if err := r.finishWithFailure(ctx, task, loopID, FailureReasonToolError, iteration, errText); err != nil {
			return false, "", err
		}
		return true, "", nil
	}
	return false, lastErr, nil
}

func (r *Runner) buildSpendEvents(
	task *payload.TaskMessage,
	loopID, modelName string,
	iteration int,
	attempts []modelwire.AttemptRecord,
) ([]pendingSpend, error) {
	subject := SpendSubjectPrefix + sanitizeSubjectToken(task.Role)
	out := make([]pendingSpend, 0, len(attempts))
	for i, att := range attempts {
		attemptNum := att.Attempt
		if attemptNum <= 0 {
			attemptNum = i + 1
		}
		event := &payload.ModelCallEvent{
			LoopID:       loopID,
			TaskID:       task.TaskID,
			TurnID:       stringMeta(task.Metadata, MetadataKeyTurnID),
			TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID),
			Role:         task.Role,
			Capability:   task.Model,
			Model:        modelName,
			Iteration:    max(iteration, 1),
			Attempt:      attemptNum,
			LatencyMS:    max(att.LatencyMS, 0),
			Status:       "ok",
			RecordedAt:   r.now().UTC(),
		}
		if att.Err != nil {
			event.Status = "error"
			event.Error = att.Err.Error()
		}
		applySanitizedUsage(event, att.Response)
		data, err := json.Marshal(message.NewBaseMessage(event.Schema(), event, RunnerSource))
		if err != nil {
			return nil, fmt.Errorf("encode model spend event for task %s iter %d attempt %d: %w",
				task.TaskID, iteration, attemptNum, err)
		}
		out = append(out, pendingSpend{
			Subject: subject,
			MsgID:   newSpendMsgID(loopID, iteration, attemptNum),
			Data:    data,
		})
	}
	return out, nil
}

func applySanitizedUsage(event *payload.ModelCallEvent, resp *modelwire.ChatCompletionResponse) {
	if resp == nil || resp.Usage == nil {
		return
	}
	u := resp.Usage
	if u.PromptTokens < 0 || u.CompletionTokens < 0 || u.TotalTokens < 0 {
		msg := fmt.Sprintf("provider returned invalid token usage (prompt=%d completion=%d total=%d)",
			u.PromptTokens, u.CompletionTokens, u.TotalTokens)
		if event.Status == "ok" {
			event.Status = "usage_invalid"
		}
		if event.Error == "" {
			event.Error = msg
		} else {
			event.Error = event.Error + "; " + msg
		}
		return
	}
	event.PromptTokens = u.PromptTokens
	event.CompletionTokens = u.CompletionTokens
	event.TotalTokens = u.TotalTokens
}

func newSpendMsgID(loopID string, iteration, attempt int) string {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	return fmt.Sprintf("spend/%s/iter-%d/attempt-%d/%s", loopID, iteration, attempt, hex.EncodeToString(nonce[:]))
}

func (r *Runner) flushSpends(ctx context.Context, spends *[]pendingSpend) error {
	for len(*spends) > 0 {
		sp := (*spends)[0]
		if err := r.publishSpendWithRetry(ctx, sp); err != nil {
			return err
		}
		*spends = (*spends)[1:]
	}
	return nil
}

func (r *Runner) publishSpendWithRetry(ctx context.Context, sp pendingSpend) error {
	var lastErr error
	for attempt := 0; attempt <= defaultSpendPublishRetries; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(defaultSpendRetryDelay * time.Duration(attempt))
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		err := r.client.PublishToStreamWithMsgID(ctx, sp.Subject, sp.Data, sp.MsgID)
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func newCheckpoint(
	iteration int,
	messages []modelwire.Message,
	resp *modelwire.ChatCompletionResponse,
	callErr error,
	spends []pendingSpend,
) *taskCheckpoint {
	cp := &taskCheckpoint{
		Iteration: iteration,
		Messages:  cloneMessages(messages),
		Resp:      resp,
		Spends:    spends,
	}
	if callErr != nil {
		cp.CallErr = callErr.Error()
		cp.TimedOut = errors.Is(callErr, context.DeadlineExceeded)
	}
	return cp
}

func (cp *taskCheckpoint) reconstructErr() error {
	if cp.CallErr == "" {
		return nil
	}
	if cp.TimedOut {
		return fmt.Errorf("%s: %w", cp.CallErr, context.DeadlineExceeded)
	}
	return errors.New(cp.CallErr)
}

func checkpointKey(taskID string) string {
	sum := sha256.Sum256([]byte(taskID))
	return hex.EncodeToString(sum[:])
}

func (r *Runner) openCheckpointBucket(ctx context.Context) (jetstream.KeyValue, error) {
	return r.client.CreateKeyValueBucket(ctx, jetstream.KeyValueConfig{
		Bucket:      RunnerCheckpointBucket,
		Description: "Pending persona runner spend and response checkpoints",
		History:     1,
	})
}

func (r *Runner) saveCheckpoint(ctx context.Context, taskID string, cp *taskCheckpoint) {
	r.mu.Lock()
	r.checkpoints[taskID] = cp
	r.mu.Unlock()

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkpointSaveTimeout)
	defer cancel()
	bucket, err := r.openCheckpointBucket(saveCtx)
	if err != nil {
		r.logger.Warn("open persona checkpoint bucket failed", "task_id", taskID, "error", err)
		return
	}
	data, err := json.Marshal(cp)
	if err != nil {
		r.logger.Warn("marshal persona checkpoint failed", "task_id", taskID, "error", err)
		return
	}
	if _, err := bucket.Put(saveCtx, checkpointKey(taskID), data); err != nil {
		r.logger.Warn("persist persona checkpoint failed", "task_id", taskID, "error", err)
	}
}

func (r *Runner) takeCheckpoint(ctx context.Context, taskID string) *taskCheckpoint {
	r.mu.Lock()
	cp := r.checkpoints[taskID]
	delete(r.checkpoints, taskID)
	r.mu.Unlock()

	bucket, err := r.client.GetKeyValueBucket(ctx, RunnerCheckpointBucket)
	if err != nil {
		return cp
	}
	key := checkpointKey(taskID)
	entry, err := bucket.Get(ctx, key)
	if err != nil {
		return cp
	}
	_ = bucket.Delete(ctx, key)
	if cp != nil {
		return cp
	}
	var loaded taskCheckpoint
	if err := json.Unmarshal(entry.Value(), &loaded); err != nil {
		r.logger.Warn("decode persona checkpoint failed", "task_id", taskID, "error", err)
		return nil
	}
	return &loaded
}

func (r *Runner) clearCheckpoint(ctx context.Context, taskID string) {
	r.mu.Lock()
	delete(r.checkpoints, taskID)
	r.mu.Unlock()

	clearCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkpointSaveTimeout)
	defer cancel()
	if bucket, err := r.client.GetKeyValueBucket(clearCtx, RunnerCheckpointBucket); err == nil {
		_ = bucket.Delete(clearCtx, checkpointKey(taskID))
	}
}

func cloneMessages(in []modelwire.Message) []modelwire.Message {
	out := make([]modelwire.Message, len(in))
	copy(out, in)
	return out
}

func (r *Runner) finishWithFailure(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, reason string,
	iterations int,
	errText string,
) error {
	if err := r.publishFailure(ctx, task, loopID, reason, iterations, errText); err != nil {
		return err
	}
	r.clearCheckpoint(ctx, task.TaskID)
	return nil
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
