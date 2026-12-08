package persona

import (
	"context"
	"crypto/rand"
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
	recoverySaveTimeout        = 3 * time.Second
)

type modelInvocation struct {
	resp    *modelwire.ChatCompletionResponse
	spends  []pendingSpend
	callErr error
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

type unpersistedRecovery struct {
	rec         *recoveryRecord
	expectedRev uint64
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
	recovery    recoveryStore
	unpersisted map[string]*unpersistedRecovery
	beforeSpend func(idx int, msgID string) error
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
		recovery:      newObjectRecoveryStore(cfg.Client),
		unpersisted:   make(map[string]*unpersistedRecovery),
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

	budget := r.effectiveBudget(task)
	perCallTimeout := parsePerCallTimeout(task.Timeout)
	spendSubject := SpendSubjectPrefix + sanitizeSubjectToken(task.Role)

	// Non-destructive, fail-closed recovery lookup BEFORE any provider setup,
	// provider call, tool execution, or publication. Always reconciles against
	// the broker so memory can never override a committed broker record.
	loaded, err := r.loadRecovery(ctx, task, budget, spendSubject)
	if err != nil {
		return err
	}
	if loaded != nil && loaded.retiring {
		// Retiring is set ONLY after a terminal outcome (terminal tool StopLoop
		// or confirmed LoopFailedEvent publication), so finishing cleanup here
		// safely acknowledges the delivery.
		return r.retireLoadedRecovery(ctx, task.TaskID, loaded)
	}

	wireTools, allowedTools, err := buildWireTools(task.Tools)
	if err != nil {
		return r.publishFailure(ctx, task, loopID, FailureReasonToolError, 0, err.Error())
	}
	toolChoice := buildWireToolChoice(task.ToolChoice)

	startIter := 1
	var (
		messages     []modelwire.Message
		replayLoaded *loadedRecovery
		liveRecovery *loadedRecovery
	)
	if loaded != nil {
		// Flush validated pending spend BEFORE any provider setup branch can
		// publishFailure or acknowledge the task.
		if err := r.flushLoadedSpends(ctx, task.TaskID, spendSubject, loaded); err != nil {
			return err
		}
		// Keep liveRecovery replayable (never retiring before a terminal outcome!).
		liveRecovery = loaded
		startIter = loaded.record.Iteration
		messages = cloneMessages(loaded.record.Messages)
		if !loaded.record.SpendOnly {
			replayLoaded = loaded
		}
	}

	var (
		resolved   *model.ResolvedEndpoint
		chatClient ChatClient
		lastErr    string
	)
	for iteration := startIter; iteration <= budget; iteration++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		var (
			resp    *modelwire.ChatCompletionResponse
			callErr error
		)
		if replayLoaded != nil {
			resp, callErr = replayLoaded.record.Resp, replayLoaded.record.reconstructErr()
			replayLoaded = nil
		} else {
			if chatClient == nil {
				var ready bool
				resolved, chatClient, messages, ready, err = r.initProvider(ctx, task, loopID, budget, messages)
				if err != nil {
					return err
				}
				if !ready {
					// initProvider confirmed LoopFailedEvent publication; now safe
					// to perform terminal retirement of any live recovery record.
					return r.retireLoadedRecovery(ctx, task.TaskID, liveRecovery)
				}
			}
			var expectedRev uint64
			if liveRecovery != nil {
				expectedRev = liveRecovery.rev
			}
			resp, callErr, err = r.runModelStep(ctx, chatClient, resolved.Model, task, loopID, iteration,
				perCallTimeout, spendSubject, expectedRev, messages, wireTools, toolChoice)
			if err != nil {
				return err
			}
		}

		done, errMsg, fatalErr := r.handleIterationOutcome(
			ctx, task, loopID, iteration, resp, callErr, allowedTools, &messages,
		)
		if fatalErr != nil {
			return fatalErr
		}
		if done {
			// Terminal outcome (terminal tool StopLoop or confirmed LoopFailedEvent)
			// is now durable; perform terminal retirement.
			return r.retireLoadedRecovery(ctx, task.TaskID, liveRecovery)
		}
		if errMsg != "" {
			lastErr = errMsg
		}
	}

	if lastErr == "" {
		lastErr = fmt.Sprintf("persona %s exhausted %d iteration(s) without a valid terminal tool exit",
			task.Role, budget)
	}
	if err := r.publishFailure(ctx, task, loopID, FailureReasonMaxIterations, budget, lastErr); err != nil {
		return err
	}
	return r.retireLoadedRecovery(ctx, task.TaskID, liveRecovery)
}

func (r *Runner) flushLoadedSpends(ctx context.Context, taskID, spendSubject string, loaded *loadedRecovery) error {
	if err := r.flushSpends(ctx, spendSubject, loaded.record.Spends); err != nil {
		if loaded.unpersisted {
			if ver, rev, saveErr := r.persistRecovery(ctx, loaded.rev, loaded.record); saveErr == nil {
				r.clearUnpersisted(taskID)
				loaded.version = ver
				loaded.rev = rev
				loaded.unpersisted = false
			} else {
				return fmt.Errorf("publish pending model spend events: %w; persist recovery record: %w", err, saveErr)
			}
		}
		return fmt.Errorf("publish pending model spend events: %w", err)
	}
	return nil
}

func (r *Runner) initProvider(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID string,
	budget int,
	messages []modelwire.Message,
) (*model.ResolvedEndpoint, ChatClient, []modelwire.Message, bool, error) {
	if len(messages) == 0 {
		systemPrompt, err := r.store.AssembleSystemPrompt(ctx, Role(task.Role))
		if err != nil {
			return nil, nil, nil, false, fmt.Errorf("load persona prompt for %s: %w", task.Role, err)
		}
		messages = make([]modelwire.Message, 0, 2+budget*2)
		if systemPrompt != "" {
			messages = append(messages, modelwire.TextMessage("system", systemPrompt))
		}
		messages = append(messages, modelwire.TextMessage("user", task.Prompt))
	}
	resolved, epCfg, err := model.ResolveEndpointWithConfig(r.models, task.Model)
	if err != nil {
		return nil, nil, messages, false, r.publishFailure(ctx, task, loopID, FailureReasonModelError, 0, err.Error())
	}
	chatClient, err := r.newClient(resolved, epCfg)
	if err != nil {
		return nil, nil, messages, false, r.publishFailure(ctx, task, loopID, FailureReasonModelError, 0, err.Error())
	}
	return resolved, chatClient, messages, true, nil
}

func (r *Runner) runModelStep(
	ctx context.Context,
	chatClient ChatClient,
	modelName string,
	task *payload.TaskMessage,
	loopID string,
	iteration int,
	perCallTimeout time.Duration,
	spendSubject string,
	expectedRev uint64,
	messages []modelwire.Message,
	wireTools []modelwire.Tool,
	toolChoice any,
) (*modelwire.ChatCompletionResponse, error, error) {
	inv, buildErr := r.invokeModel(ctx, chatClient, modelName, task, loopID, iteration,
		perCallTimeout, messages, wireTools, toolChoice)
	if buildErr != nil {
		return nil, nil, fmt.Errorf("build model spend events: %w", buildErr)
	}
	if ctx.Err() != nil {
		if len(inv.spends) > 0 {
			rec := newRecoveryRecord(task, iteration, messages, inv.resp, inv.callErr, inv.resp == nil, inv.spends)
			if err := r.retainRecovery(ctx, expectedRev, rec); err != nil {
				return nil, nil, fmt.Errorf("%w (persist recovery record: %w)", ctx.Err(), err)
			}
		}
		return nil, nil, ctx.Err()
	}
	if err := r.flushSpends(ctx, spendSubject, inv.spends); err != nil {
		rec := newRecoveryRecord(task, iteration, messages, inv.resp, inv.callErr, false, inv.spends)
		if saveErr := r.retainRecovery(ctx, expectedRev, rec); saveErr != nil {
			return nil, nil, fmt.Errorf("publish model spend events: %w; persist recovery record: %w", err, saveErr)
		}
		return nil, nil, fmt.Errorf("publish model spend events: %w", err)
	}
	return inv.resp, inv.callErr, nil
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
		if err := r.publishFailure(ctx, task, loopID, reason, iteration, callErr.Error()); err != nil {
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
		if err := r.publishFailure(ctx, task, loopID, FailureReasonToolError, iteration, errText); err != nil {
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
			MsgID: newSpendMsgID(loopID, iteration, attemptNum),
			Data:  data,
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

func (r *Runner) flushSpends(ctx context.Context, subject string, spends []pendingSpend) error {
	for i, sp := range spends {
		if r.beforeSpend != nil {
			if err := r.beforeSpend(i, sp.MsgID); err != nil {
				return err
			}
		}
		if err := r.publishSpendWithRetry(ctx, subject, sp); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) publishSpendWithRetry(ctx context.Context, subject string, sp pendingSpend) error {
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
		err := r.client.PublishToStreamWithMsgID(ctx, subject, sp.Data, sp.MsgID)
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func (r *Runner) loadRecovery(ctx context.Context, task *payload.TaskMessage, budget int, spendSubject string) (*loadedRecovery, error) {
	validate := func(raw []byte) error {
		_, err := decodeAndValidateRecovery(raw, task, budget, r.decoder)
		return err
	}
	// Always read the broker first so memory is never a second source of
	// committed recovery and a losing local candidate cannot override a winner.
	data, version, rev, retiring, found, err := r.recovery.Load(ctx, task.TaskID, validate)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	mem := r.unpersisted[task.TaskID]
	r.mu.Unlock()

	if !found {
		return r.reconcileMissingBrokerRecovery(ctx, task, budget, spendSubject, mem, validate)
	}

	var brokerRec *recoveryRecord
	if !retiring {
		brokerRec, err = decodeAndValidateRecovery(data, task, budget, r.decoder)
		if err != nil {
			return nil, fmt.Errorf("invalid recovery record for %s (preserved intact): %w", task.TaskID, err)
		}
	}

	// If a same-runner replacement was refused before modifying the broker,
	// the predecessor still sits at mem.expectedRev. Validate and retry its
	// conditional Save against that exact active predecessor before replay so
	// we do not discard the completed response and repeat a billable model call.
	if mem != nil && !retiring && mem.expectedRev == rev {
		return r.retryUnpersistedAgainstPredecessor(ctx, task, budget, spendSubject, mem, validate)
	}

	// Reconcile any genuinely uncommitted local attempt data against a different
	// broker winner or retiring locator: flush distinct local spend events with
	// their original MsgIDs, then discard the losing local candidate.
	if mem != nil {
		if err := r.flushDistinctUnpersisted(ctx, task.TaskID, spendSubject, mem.rec, brokerRec); err != nil {
			return nil, err
		}
	}

	if retiring {
		return &loadedRecovery{version: version, rev: rev, retiring: true}, nil
	}
	return &loadedRecovery{record: brokerRec, version: version, rev: rev}, nil
}

func (r *Runner) reconcileMissingBrokerRecovery(
	ctx context.Context,
	task *payload.TaskMessage,
	budget int,
	spendSubject string,
	mem *unpersistedRecovery,
	validate func([]byte) error,
) (*loadedRecovery, error) {
	if mem == nil {
		return nil, nil
	}
	if err := validateRecoveryRecord(mem.rec, task, budget, r.decoder); err != nil {
		return nil, fmt.Errorf("validate retained recovery record for %s: %w", task.TaskID, err)
	}
	// If mem expected a predecessor (expectedRev > 0) that has since been
	// retired by a competing winner, flush distinct local spends and clear memory.
	if mem.expectedRev > 0 {
		if err := r.flushDistinctUnpersisted(ctx, task.TaskID, spendSubject, mem.rec, nil); err != nil {
			return nil, err
		}
		return nil, nil
	}
	ver, savedRev, saveErr := r.persistRecovery(ctx, 0, mem.rec)
	if saveErr == nil {
		r.clearUnpersisted(task.TaskID)
		return &loadedRecovery{record: mem.rec, version: ver, rev: savedRev}, nil
	}
	if ver != "" || savedRev > 0 {
		r.clearUnpersisted(task.TaskID)
		return nil, saveErr
	}
	if errors.Is(saveErr, ErrRecoveryConflict) {
		return r.reloadWinnerAndReconcile(ctx, task, budget, spendSubject, mem, validate)
	}
	// Broker recovery stream is still unavailable and no predecessor exists on
	// the broker: replay from memory and retry persistence if spend flush fails.
	return &loadedRecovery{record: mem.rec, rev: 0, unpersisted: true}, nil
}

func (r *Runner) retryUnpersistedAgainstPredecessor(
	ctx context.Context,
	task *payload.TaskMessage,
	budget int,
	spendSubject string,
	mem *unpersistedRecovery,
	validate func([]byte) error,
) (*loadedRecovery, error) {
	if err := validateRecoveryRecord(mem.rec, task, budget, r.decoder); err != nil {
		return nil, fmt.Errorf("validate retained recovery record for %s: %w", task.TaskID, err)
	}
	ver, savedRev, saveErr := r.persistRecovery(ctx, mem.expectedRev, mem.rec)
	if saveErr == nil {
		r.clearUnpersisted(task.TaskID)
		return &loadedRecovery{record: mem.rec, version: ver, rev: savedRev}, nil
	}
	if ver != "" || savedRev > 0 {
		// Committed on the broker; only predecessor cleanup failed. Clear
		// memory so the next retry reloads the committed winner from broker.
		r.clearUnpersisted(task.TaskID)
		return nil, saveErr
	}
	if errors.Is(saveErr, ErrRecoveryConflict) {
		return r.reloadWinnerAndReconcile(ctx, task, budget, spendSubject, mem, validate)
	}
	return nil, saveErr
}

func (r *Runner) reloadWinnerAndReconcile(
	ctx context.Context,
	task *payload.TaskMessage,
	budget int,
	spendSubject string,
	mem *unpersistedRecovery,
	validate func([]byte) error,
) (*loadedRecovery, error) {
	data, version, rev, retiring, found, err := r.recovery.Load(ctx, task.TaskID, validate)
	if err != nil {
		return nil, err
	}
	if !found {
		if err := r.flushDistinctUnpersisted(ctx, task.TaskID, spendSubject, mem.rec, nil); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var brokerRec *recoveryRecord
	if !retiring {
		brokerRec, err = decodeAndValidateRecovery(data, task, budget, r.decoder)
		if err != nil {
			return nil, fmt.Errorf("invalid recovery record for %s (preserved intact): %w", task.TaskID, err)
		}
	}
	if err := r.flushDistinctUnpersisted(ctx, task.TaskID, spendSubject, mem.rec, brokerRec); err != nil {
		return nil, err
	}
	if retiring {
		return &loadedRecovery{version: version, rev: rev, retiring: true}, nil
	}
	return &loadedRecovery{record: brokerRec, version: version, rev: rev}, nil
}

func (r *Runner) flushDistinctUnpersisted(
	ctx context.Context,
	taskID, spendSubject string,
	local, broker *recoveryRecord,
) error {
	distinct := distinctLocalSpends(local, broker)
	if len(distinct) > 0 {
		if err := r.flushSpends(ctx, spendSubject, distinct); err != nil {
			return fmt.Errorf("flush retained uncommitted spend before broker replay: %w", err)
		}
	}
	r.clearUnpersisted(taskID)
	return nil
}

func distinctLocalSpends(local, broker *recoveryRecord) []pendingSpend {
	if local == nil || len(local.Spends) == 0 {
		return nil
	}
	brokerIDs := make(map[string]bool)
	if broker != nil {
		for _, sp := range broker.Spends {
			brokerIDs[sp.MsgID] = true
		}
	}
	var out []pendingSpend
	for _, sp := range local.Spends {
		if !brokerIDs[sp.MsgID] {
			out = append(out, sp)
		}
	}
	return out
}

func (r *Runner) persistRecovery(ctx context.Context, expectedRev uint64, rec *recoveryRecord) (string, uint64, error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return "", 0, fmt.Errorf("marshal recovery record for %s: %w", rec.TaskID, err)
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recoverySaveTimeout)
	defer cancel()
	return r.recovery.Save(saveCtx, rec.TaskID, expectedRev, data)
}

func (r *Runner) retainRecovery(ctx context.Context, expectedRev uint64, rec *recoveryRecord) error {
	ver, rev, err := r.persistRecovery(ctx, expectedRev, rec)
	if err == nil {
		r.clearUnpersisted(rec.TaskID)
		return nil
	}
	// If Save returned a committed identity/revision alongside a cleanup error
	// (e.g. predecessor purge failed), the record IS already committed on the
	// broker: do NOT cache it in memory — clear unpersisted and let retry reload
	// through the broker.
	if ver != "" || rev > 0 {
		r.clearUnpersisted(rec.TaskID)
		return err
	}
	// Genuinely uncommitted write (refusal or CAS conflict): retain in memory
	// so distinct observed spend is reconciled on retry.
	r.mu.Lock()
	r.unpersisted[rec.TaskID] = &unpersistedRecovery{rec: rec, expectedRev: expectedRev}
	r.mu.Unlock()
	return err
}

func (r *Runner) clearUnpersisted(taskID string) {
	r.mu.Lock()
	delete(r.unpersisted, taskID)
	r.mu.Unlock()
}

func (r *Runner) retireLoadedRecovery(ctx context.Context, taskID string, loaded *loadedRecovery) error {
	if loaded == nil {
		return nil
	}
	if loaded.unpersisted {
		r.clearUnpersisted(taskID)
		return nil
	}
	retireCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recoverySaveTimeout)
	defer cancel()
	return r.recovery.Retire(retireCtx, taskID, loaded.version)
}

func cloneMessages(in []modelwire.Message) []modelwire.Message {
	out := make([]modelwire.Message, len(in))
	copy(out, in)
	return out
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
