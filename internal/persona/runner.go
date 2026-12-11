package persona

import (
	"bytes"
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

	"github.com/c360studio/semmachina/internal/graphio"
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
	spendCancelFlushTimeout    = 3 * time.Second
	defaultMaxPendingTurns     = 64
	maxUsageDiagnosticBytes    = 256
)

// ErrPendingCapacityFull reports that the runner's in-process pending-turn
// admission limit is full and the delivery should be retried (Nak) once an
// existing buffered task drains.
var ErrPendingCapacityFull = errors.New("persona runner pending capacity full")

type pendingSpend struct {
	MsgID string `json:"msg_id"`
	Data  []byte `json:"data"`
}

type streamPublisher interface {
	PublishToStreamWithMsgID(ctx context.Context, subject string, data []byte, msgID string) error
}

type pendingSlot struct {
	taskDigest   [sha256.Size]byte
	inFlight     bool
	isBackground bool
	turn         *bufferedTurn
}

type bufferedTurn struct {
	iteration int
	messages  []modelwire.Message
	resp      *modelwire.ChatCompletionResponse
	callErr   error
	spendOnly bool
	spends    []pendingSpend
}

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
	Client                 *natsclient.Client
	Models                 model.RegistryReader
	Decoder                *message.Decoder
	Tools                  *ToolRegistry
	Store                  PromptStore
	Dispatch               DispatchStore
	ConsumerName           string
	BackgroundConsumerName string
	MaxIterations          int
	MaxPendingTurns        int
	AckWait                time.Duration
	Heartbeat              time.Duration
	RetryDelay             time.Duration
	Logger                 *slog.Logger
	Clock                  func() time.Time
	ModelClientFactory     func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error)
}

// Runner consumes persona tasks from AGENT (agent.task.*), executes bounded
// model+tool loops in process, emits attributable spend events (M7), and
// publishes LoopFailedEvent before acking any terminal failure (M5).
type Runner struct {
	client                    *natsclient.Client
	publisher                 streamPublisher
	models                    model.RegistryReader
	decoder                   *message.Decoder
	tools                     *ToolRegistry
	store                     PromptStore
	dispatch                  DispatchStore
	instanceID                string
	consumerName              string
	backgroundConsumerName    string
	maxIterations             int
	maxPending                int
	ackWait                   time.Duration
	heartbeat                 time.Duration
	retryDelay                time.Duration
	logger                    *slog.Logger
	now                       func() time.Time
	newClient                 func(*model.ResolvedEndpoint, *model.EndpointConfig) (ChatClient, error)
	bindConsumer              func(context.Context, natsclient.StreamConsumerConfig, natsclient.HeartbeatDeliveryPolicy) (interface{ Stop() }, error)
	beforeChroniclerModelCall func(int)
	bgSem                     chan struct{}

	mu                  sync.Mutex
	nextStartGen        uint64
	publishedGen        uint64
	handle              interface{ Stop() }
	bgHandle            interface{ Stop() }
	pending             map[string]*pendingSlot
	interactiveInFlight int
	interactiveIdleCh   chan struct{}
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
	case cfg.Dispatch == nil:
		return nil, errors.New("persona runner requires a durable dispatch store")
	}
	if cfg.ConsumerName == "" {
		cfg.ConsumerName = RunnerConsumerName
	}
	if cfg.BackgroundConsumerName == "" {
		cfg.BackgroundConsumerName = BackgroundRunnerConsumerName
	}
	if cfg.MaxIterations <= 0 {
		cfg.MaxIterations = defaultRunnerCeiling()
	}
	if cfg.MaxPendingTurns <= 0 {
		cfg.MaxPendingTurns = defaultMaxPendingTurns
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
	var inst [16]byte
	_, _ = rand.Read(inst[:])
	return &Runner{
		client:                 cfg.Client,
		publisher:              cfg.Client,
		models:                 cfg.Models,
		decoder:                cfg.Decoder,
		tools:                  cfg.Tools,
		store:                  cfg.Store,
		dispatch:               cfg.Dispatch,
		instanceID:             hex.EncodeToString(inst[:]),
		consumerName:           cfg.ConsumerName,
		backgroundConsumerName: cfg.BackgroundConsumerName,
		maxIterations:          cfg.MaxIterations,
		maxPending:             cfg.MaxPendingTurns,
		ackWait:                cfg.AckWait,
		heartbeat:              cfg.Heartbeat,
		retryDelay:             cfg.RetryDelay,
		logger:                 cfg.Logger,
		now:                    cfg.Clock,
		newClient:              cfg.ModelClientFactory,
		bgSem:                  make(chan struct{}, 1),
		pending:                make(map[string]*pendingSlot),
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
	if r.bindConsumer == nil {
		if _, err := r.client.GetStream(ctx, TaskStream); err != nil {
			return fmt.Errorf("persona runner: open %s stream: %w", TaskStream, err)
		}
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
	r.mu.Lock()
	r.nextStartGen++
	gen := r.nextStartGen
	r.mu.Unlock()

	var handle, bgHandle interface{ Stop() }
	if r.bindConsumer != nil {
		handle, err = r.bindConsumer(ctx, cfg, policy)
	} else {
		handle, err = graphio.BindHeartbeatConsumer(ctx, r.client, cfg, policy, r.logger)
	}
	if err != nil {
		return fmt.Errorf("persona runner: bind consumer %s: %w", r.consumerName, err)
	}
	if r.bindConsumer == nil {
		bgCfg := r.BackgroundConsumerConfig()
		bgPolicy, bgPolicyErr := natsclient.ValidateHeartbeatDeliveryPolicy(ctx, bgCfg, r.heartbeat, retry, work)
		if bgPolicyErr != nil {
			if handle != nil {
				handle.Stop()
			}
			return fmt.Errorf("persona runner: validate background consumer policy: %w", bgPolicyErr)
		}
		bgHandle, err = graphio.BindHeartbeatConsumer(ctx, r.client, bgCfg, bgPolicy, r.logger)
		if err != nil {
			if handle != nil {
				handle.Stop()
			}
			return fmt.Errorf("persona runner: bind background consumer %s: %w", bgCfg.ConsumerName, err)
		}
	}
	r.mu.Lock()
	if gen <= r.publishedGen {
		r.mu.Unlock()
		if handle != nil {
			handle.Stop()
		}
		if bgHandle != nil {
			bgHandle.Stop()
		}
		return nil
	}
	r.publishedGen = gen
	prev := r.handle
	prevBg := r.bgHandle
	r.handle = handle
	r.bgHandle = bgHandle
	r.mu.Unlock()
	if prev != nil {
		prev.Stop()
	}
	if prevBg != nil {
		prevBg.Stop()
	}
	return nil
}

// Stop releases the runner's durable consumer subscriptions.
func (r *Runner) Stop() {
	r.mu.Lock()
	r.nextStartGen++
	r.publishedGen = r.nextStartGen
	handle := r.handle
	bgHandle := r.bgHandle
	r.handle = nil
	r.bgHandle = nil
	r.mu.Unlock()
	if bgHandle != nil {
		bgHandle.Stop()
	}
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
	return validateTaskIdentity(spec, task.TaskID, task.Metadata)
}

func validateTaskIdentity(spec Spec, taskID string, metadata map[string]any) error {
	switch {
	case spec.Role == RoleChronicler:
		meta, err := ChroniclerMetadataFrom(metadata)
		if err != nil {
			return err
		}
		if wantTaskID := ChroniclerTaskID(meta.Identity.TurnID); taskID != wantTaskID {
			return fmt.Errorf("chronicler task_id %q does not match stable turn identity %q", taskID, wantTaskID)
		}
	case spec.NeedsCase:
		if _, err := CaseIdentityFrom(metadata); err != nil {
			return err
		}
	case spec.NeedsCompanion:
		if _, err := CompanionIdentityFrom(metadata); err != nil {
			return err
		}
	default:
		if _, err := IdentityFrom(metadata); err != nil {
			return err
		}
	}
	if spec.NeedsBand {
		if _, err := BandFrom(metadata); err != nil {
			return err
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

	digest, err := taskMessageDigest(task)
	if err != nil {
		return natsclient.TerminateDelivery(err)
	}
	isBackground := Role(task.Role) == RoleChronicler
	// Atomically check TaskMessage digest binding and reserve bounded pending
	// capacity BEFORE any buffered spend flush, provider call, tool dispatch,
	// or LoopFailedEvent publication.
	slot, buf, err := r.reserveOrLoadSlotWithMode(task.TaskID, digest, isBackground)
	if err != nil {
		return err
	}
	defer r.releaseSlot(task.TaskID, slot)

	digestHex := encodeDigest(digest)
	existingRec, existingRev, hasDurable, err := r.lookupDurableDispatch(ctx, task, digestHex)
	if err != nil {
		return err
	}

	if buf != nil && len(buf.spends) > 0 {
		if err := r.flushSpends(ctx, spendSubject, buf.spends); err != nil {
			return fmt.Errorf("publish pending model spend events: %w", err)
		}
		r.clearBufferedSpends(task.TaskID)
	}

	wireTools, allowedTools, err := buildWireTools(task.Tools)
	if err != nil {
		if pubErr := r.publishFailure(ctx, task, loopID, FailureReasonToolError, 0, err.Error()); pubErr != nil {
			return pubErr
		}
		r.clearBufferedTurn(task.TaskID)
		return nil
	}
	toolChoice := buildWireToolChoice(task.ToolChoice)

	if Role(task.Role) == RoleCompanion {
		return r.executeCompanionTask(
			ctx, task, loopID, digestHex, budget, perCallTimeout,
			spendSubject, wireTools, allowedTools, toolChoice,
			existingRec, existingRev, hasDurable,
		)
	}
	if isBackground {
		return r.executeChroniclerTask(
			ctx, task, loopID, digestHex, budget, perCallTimeout,
			spendSubject, wireTools, allowedTools, toolChoice,
		)
	}

	startIter := 1
	var (
		messages  []modelwire.Message
		replayBuf *bufferedTurn
	)
	if buf != nil {
		startIter = buf.iteration
		messages = cloneMessages(buf.messages)
		if !buf.spendOnly {
			replayBuf = buf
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
		if replayBuf != nil {
			resp, callErr = replayBuf.resp, replayBuf.callErr
			replayBuf = nil
		} else {
			if chatClient == nil {
				var ready bool
				resolved, chatClient, messages, ready, err = r.initProvider(ctx, task, loopID, budget, messages)
				if err != nil {
					return err
				}
				if !ready {
					// initProvider confirmed LoopFailedEvent publication.
					r.clearBufferedTurn(task.TaskID)
					return nil
				}
			}
			resp, callErr, err = r.runModelStep(ctx, chatClient, resolved.Model, task, loopID, iteration,
				perCallTimeout, spendSubject, messages, wireTools, toolChoice)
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
			r.clearBufferedTurn(task.TaskID)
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
	if err := r.publishFailure(ctx, task, loopID, FailureReasonMaxIterations, budget, lastErr); err != nil {
		return err
	}
	r.clearBufferedTurn(task.TaskID)
	return nil
}

func (r *Runner) lookupDurableDispatch(
	ctx context.Context, task *payload.TaskMessage, digestHex string,
) (DispatchRecord, uint64, bool, error) {
	rec, rev, err := r.dispatch.Get(ctx, task.TaskID)
	if err != nil {
		if errors.Is(err, ErrDispatchNotFound) {
			return DispatchRecord{}, 0, false, nil
		}
		if errors.Is(err, ErrDispatchCorrupt) {
			return DispatchRecord{}, 0, false, natsclient.TerminateDelivery(err)
		}
		return DispatchRecord{}, 0, false, fmt.Errorf("read persona dispatch record: %w", err)
	}
	if rec.Role != task.Role || rec.TaskDigest != digestHex {
		return DispatchRecord{}, 0, false, natsclient.TerminateDelivery(fmt.Errorf(
			"conflicting task delivery for dispatched task %q (role %q vs durable role %q): envelope identity does not match originating task",
			task.TaskID, task.Role, rec.Role,
		))
	}
	return rec, rev, true, nil
}

func (r *Runner) executeCompanionTask(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, digestHex string,
	budget int,
	perCallTimeout time.Duration,
	spendSubject string,
	wireTools []modelwire.Tool,
	allowedTools map[string]bool,
	toolChoice any,
	existing DispatchRecord,
	existingRev uint64,
	hasDurable bool,
) error {
	if hasDurable {
		return r.handleExistingCompanionRecord(ctx, task, loopID, digestHex, spendSubject, allowedTools, existing, existingRev)
	}

	resolved, chatClient, messages, ready, err := r.initProvider(ctx, task, loopID, budget, nil)
	if err != nil {
		return err
	}
	if !ready {
		r.clearBufferedTurn(task.TaskID)
		return nil
	}
	if wireClient, ok := chatClient.(*modelwire.Client); ok {
		chatClient = wireClient.SingleAttemptNoRedirect()
	}

	callTimeout := perCallTimeout
	if callTimeout <= 0 {
		callTimeout = CompanionTimeout
	}
	reserved := DispatchRecord{
		TaskID:     task.TaskID,
		LoopID:     loopID,
		Role:       task.Role,
		TaskDigest: digestHex,
		OwnerID:    r.instanceID,
		State:      DispatchStateReserved,
		LeaseUntil: r.now().UTC().Add(callTimeout + DispatchPersistMargin),
		Iteration:  1,
	}
	rev, createErr := r.dispatch.Create(ctx, task.TaskID, reserved)
	if createErr != nil {
		if errors.Is(createErr, ErrDispatchExists) {
			rec, reloadRev, found, reloadErr := r.lookupDurableDispatch(ctx, task, digestHex)
			if reloadErr != nil {
				return reloadErr
			}
			if !found {
				return ErrDispatchNotFound
			}
			return r.handleExistingCompanionRecord(ctx, task, loopID, digestHex, spendSubject, allowedTools, rec, reloadRev)
		}
		return fmt.Errorf("reserve companion dispatch: %w", createErr)
	}

	// Bound the HTTP send strictly inside (LeaseUntil - DispatchPersistMargin)
	// using the post-Create clock so a slow Create never leaves a live POST
	// running past its reservation lease.
	sendBudget := reserved.LeaseUntil.Add(-DispatchPersistMargin).Sub(r.now().UTC())
	if sendBudget <= 0 {
		return fmt.Errorf("companion dispatch lease exhausted before send: %w", context.DeadlineExceeded)
	}

	inv, buildErr := r.invokeModel(ctx, chatClient, resolved.Model, task, loopID, 1,
		sendBudget, messages, wireTools, toolChoice)
	if buildErr != nil {
		return fmt.Errorf("build companion spend events: %w", buildErr)
	}
	if ctx.Err() != nil && inv.resp == nil {
		// Interrupted before any durable provider response arrived; leave the
		// reservation in KV so recovery records an indeterminate attempt and
		// exits through the bounded failure path without resending.
		return ctx.Err()
	}

	saveBudget := reserved.LeaseUntil.Sub(r.now().UTC())
	if saveBudget <= 0 {
		return fmt.Errorf("companion dispatch lease expired before persisting outcome: %w", context.DeadlineExceeded)
	}
	responded := buildCompactRespondedRecord(reserved, inv)
	baseSaveCtx := ctx
	if ctx.Err() != nil {
		baseSaveCtx = context.WithoutCancel(ctx)
		saveBudget = min(saveBudget, spendCancelFlushTimeout)
	}
	saveCtx, saveCancel := context.WithTimeout(baseSaveCtx, saveBudget)
	defer saveCancel()
	nextRev, updateErr := r.dispatch.Update(saveCtx, task.TaskID, responded, rev)
	if updateErr != nil {
		return fmt.Errorf("persist companion dispatch outcome: %w", updateErr)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.finishCompanionResponded(ctx, task, loopID, spendSubject, allowedTools, responded, nextRev)
}

func buildCompactRespondedRecord(reserved DispatchRecord, inv modelInvocation) DispatchRecord {
	responded := reserved
	responded.State = DispatchStateResponded
	responded.Spends = inv.spends
	if inv.callErr != nil {
		responded.CallErr = clip(inv.callErr.Error(), maxDispatchCallErrBytes)
		responded.CallErrTimeout = errors.Is(inv.callErr, context.DeadlineExceeded)
		return responded
	}
	compact := compactCompanionResponse(inv.resp)
	if compact == nil {
		responded.CallErr = "model returned an empty response with no usable choice"
		return responded
	}
	responded.Resp = compact
	responded.RawRespJSON = inv.resp.RawJSON
	return responded
}

func compactCompanionResponse(resp *modelwire.ChatCompletionResponse) *modelwire.ChatCompletionResponse {
	if resp == nil || len(resp.Choices) == 0 || resp.Choices[0].Message == nil {
		return nil
	}
	choice := resp.Choices[0]
	var calls []modelwire.ToolCall
	for _, tc := range choice.Message.ToolCalls {
		// Keep only executor-consumed fields (strip ExtraContent and Index)
		// and remove insignificant JSON whitespace from valid arguments while
		// preserving the complete ordered tool-call sequence for replay.
		calls = append(calls, modelwire.ToolCall{
			ID:   tc.ID,
			Type: clip(tc.Type, 64),
			Function: modelwire.Function{
				Name:      tc.Function.Name,
				Arguments: compactJSONArguments(tc.Function.Arguments),
			},
		})
	}
	var usageCopy *modelwire.Usage
	if resp.Usage != nil {
		u := *resp.Usage
		usageCopy = &u
	}
	return &modelwire.ChatCompletionResponse{
		ID:         clip(resp.ID, maxUsageDiagnosticBytes),
		Model:      clip(resp.Model, maxUsageDiagnosticBytes),
		Usage:      usageCopy,
		UsageError: clip(resp.UsageError, maxUsageDiagnosticBytes),
		Choices: []modelwire.Choice{{
			Index:        choice.Index,
			FinishReason: clip(choice.FinishReason, 64),
			Message: &modelwire.Message{
				Role:      clip(choice.Message.Role, 64),
				ToolCalls: calls,
			},
		}},
	}
}

func compactJSONArguments(raw string) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(raw)); err == nil {
		return buf.String()
	}
	return raw
}

func (r *Runner) handleExistingCompanionRecord(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, digestHex, spendSubject string,
	allowedTools map[string]bool,
	rec DispatchRecord,
	rev uint64,
) error {
	if rec.Role != task.Role || rec.TaskDigest != digestHex {
		return natsclient.TerminateDelivery(fmt.Errorf(
			"conflicting task delivery for dispatched task %q (role %q vs durable role %q): envelope identity does not match originating task",
			task.TaskID, task.Role, rec.Role,
		))
	}
	switch rec.State {
	case DispatchStateCompleted:
		r.clearBufferedTurn(task.TaskID)
		return nil
	case DispatchStateResponded:
		return r.finishCompanionResponded(ctx, task, loopID, spendSubject, allowedTools, rec, rev)
	case DispatchStateReserved:
		if !rec.LeaseUntil.IsZero() && r.now().Before(rec.LeaseUntil) {
			return fmt.Errorf("companion task %q reservation owned by %s active until %s: %w",
				task.TaskID, rec.OwnerID, rec.LeaseUntil.Format(time.RFC3339), ErrDispatchActive)
		}
		return r.recoverAbandonedCompanionReservation(ctx, task, loopID, spendSubject, allowedTools, rec, rev)
	default:
		return fmt.Errorf("unknown companion dispatch state %q for task %q", rec.State, task.TaskID)
	}
}

func (r *Runner) recoverAbandonedCompanionReservation(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, spendSubject string,
	allowedTools map[string]bool,
	rec DispatchRecord,
	rev uint64,
) error {
	indeterminateSpend, err := r.buildIndeterminateSpend(task, loopID)
	if err != nil {
		return err
	}
	abandoned := rec
	abandoned.State = DispatchStateResponded
	abandoned.Resp = nil
	abandoned.CallErr = "companion dispatch outcome unknown after crash; not resending"
	abandoned.CallErrTimeout = false
	abandoned.Spends = []pendingSpend{indeterminateSpend}
	nextRev, updateErr := r.dispatch.Update(ctx, task.TaskID, abandoned, rev)
	if updateErr != nil {
		return fmt.Errorf("record abandoned companion reservation: %w", updateErr)
	}
	return r.finishCompanionResponded(ctx, task, loopID, spendSubject, allowedTools, abandoned, nextRev)
}

func (r *Runner) finishCompanionResponded(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, spendSubject string,
	allowedTools map[string]bool,
	rec DispatchRecord,
	rev uint64,
) error {
	if len(rec.Spends) > 0 {
		if err := r.flushSpends(ctx, spendSubject, rec.Spends); err != nil {
			return fmt.Errorf("publish companion spend events: %w", err)
		}
	}
	var callErr error
	if rec.CallErrTimeout {
		callErr = fmt.Errorf("%s: %w", rec.CallErr, context.DeadlineExceeded)
	} else if rec.CallErr != "" {
		callErr = errors.New(rec.CallErr)
	}
	var messages []modelwire.Message
	done, lastErr, fatalErr := r.handleIterationOutcome(
		ctx, task, loopID, max(rec.Iteration, 1), rec.Resp, callErr, allowedTools, &messages,
	)
	if fatalErr != nil {
		return fatalErr
	}
	if !done {
		if lastErr == "" {
			lastErr = fmt.Sprintf("persona %s exhausted %d iteration(s) without a valid terminal tool exit",
				task.Role, max(rec.Iteration, 1))
		}
		if err := r.publishFailure(ctx, task, loopID, FailureReasonMaxIterations, max(rec.Iteration, 1), lastErr); err != nil {
			return err
		}
	}
	completed := DispatchRecord{
		TaskID:     rec.TaskID,
		LoopID:     rec.LoopID,
		Role:       rec.Role,
		TaskDigest: rec.TaskDigest,
		OwnerID:    r.instanceID,
		State:      DispatchStateCompleted,
		Iteration:  max(rec.Iteration, 1),
	}
	if _, err := r.dispatch.Update(ctx, task.TaskID, completed, rev); err != nil {
		if !errors.Is(err, ErrDispatchConflict) {
			return fmt.Errorf("mark companion dispatch completed: %w", err)
		}
		latest, _, reloadErr := r.dispatch.Get(ctx, task.TaskID)
		if reloadErr != nil || latest.State != DispatchStateCompleted {
			return fmt.Errorf("mark companion dispatch completed: %w", err)
		}
	}
	r.clearBufferedTurn(task.TaskID)
	return nil
}

func (r *Runner) buildIndeterminateSpend(task *payload.TaskMessage, loopID string) (pendingSpend, error) {
	event := &payload.ModelCallEvent{
		LoopID:       loopID,
		TaskID:       task.TaskID,
		TurnID:       stringMeta(task.Metadata, MetadataKeyTurnID),
		TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID),
		Role:         task.Role,
		Capability:   task.Model,
		Model:        task.Model,
		Iteration:    1,
		Attempt:      1,
		LatencyMS:    0,
		Status:       "indeterminate",
		Error:        "companion dispatch reservation abandoned without durable outcome",
		RecordedAt:   r.now().UTC(),
	}
	data, err := json.Marshal(message.NewBaseMessage(event.Schema(), event, RunnerSource))
	if err != nil {
		return pendingSpend{}, fmt.Errorf("encode indeterminate companion spend event: %w", err)
	}
	return pendingSpend{
		MsgID: newSpendMsgID(loopID, 1, 1),
		Data:  data,
	}, nil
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
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), spendCancelFlushTimeout)
			flushErr := r.flushSpends(flushCtx, spendSubject, inv.spends)
			cancel()
			switch {
			case flushErr != nil:
				r.setBufferedTurn(task.TaskID, &bufferedTurn{
					iteration: iteration,
					messages:  cloneMessages(messages),
					resp:      inv.resp,
					callErr:   inv.callErr,
					spendOnly: inv.resp == nil,
					spends:    inv.spends,
				})
			case inv.resp != nil:
				r.setBufferedTurn(task.TaskID, &bufferedTurn{
					iteration: iteration,
					messages:  cloneMessages(messages),
					resp:      inv.resp,
					callErr:   inv.callErr,
				})
			}
		}
		return nil, nil, ctx.Err()
	}
	if err := r.flushSpends(ctx, spendSubject, inv.spends); err != nil {
		r.setBufferedTurn(task.TaskID, &bufferedTurn{
			iteration: iteration,
			messages:  cloneMessages(messages),
			resp:      inv.resp,
			callErr:   inv.callErr,
			spends:    inv.spends,
		})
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

	if resp == nil || len(resp.Choices) == 0 || resp.Choices[0].Message == nil {
		if err := r.publishFailure(ctx, task, loopID, FailureReasonModelError, iteration,
			"model returned an empty response with no usable choice"); err != nil {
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
		event.Error = clip(event.Error, maxUsageDiagnosticBytes)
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
	if resp == nil {
		return
	}
	if resp.UsageError != "" {
		markUsageInvalid(event, resp.UsageError)
		return
	}
	if resp.Usage == nil {
		return
	}
	u := resp.Usage
	if u.PromptTokens < 0 || u.CompletionTokens < 0 || u.TotalTokens < 0 ||
		(u.TotalTokens > 0 && (u.PromptTokens > u.TotalTokens || u.CompletionTokens > u.TotalTokens-u.PromptTokens)) {
		msg := fmt.Sprintf("provider returned invalid token usage (prompt=%d completion=%d total=%d)",
			u.PromptTokens, u.CompletionTokens, u.TotalTokens)
		markUsageInvalid(event, msg)
		return
	}
	event.PromptTokens = u.PromptTokens
	event.CompletionTokens = u.CompletionTokens
	event.TotalTokens = u.TotalTokens
}

func markUsageInvalid(event *payload.ModelCallEvent, msg string) {
	bounded := clip(msg, maxUsageDiagnosticBytes)
	if event.Status == "ok" {
		event.Status = "usage_invalid"
	}
	if event.Error == "" {
		event.Error = bounded
	} else {
		event.Error = event.Error + "; " + bounded
	}
}

func newSpendMsgID(loopID string, iteration, attempt int) string {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	return fmt.Sprintf("spend/%s/iter-%d/attempt-%d/%s",
		boundedMsgIDToken(loopID), iteration, attempt, hex.EncodeToString(nonce[:]))
}

func boundedMsgIDToken(raw string) string {
	if len(raw) <= maxSubjectTokenBytes && !strings.ContainsAny(raw, "\r\n") {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	return "sha-" + hex.EncodeToString(sum[:])
}

func (r *Runner) flushSpends(ctx context.Context, subject string, spends []pendingSpend) error {
	for _, sp := range spends {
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
		err := r.publisher.PublishToStreamWithMsgID(ctx, subject, sp.Data, sp.MsgID)
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func taskMessageDigest(task *payload.TaskMessage) ([sha256.Size]byte, error) {
	raw, err := json.Marshal(task)
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("canonicalize task message %q: %w", task.TaskID, err)
	}
	return sha256.Sum256(raw), nil
}

func (r *Runner) reserveOrLoadSlot(
	taskID string, digest [sha256.Size]byte,
) (*pendingSlot, *bufferedTurn, error) {
	return r.reserveOrLoadSlotWithMode(taskID, digest, false)
}

func (r *Runner) reserveOrLoadSlotWithMode(
	taskID string, digest [sha256.Size]byte, isBackground bool,
) (*pendingSlot, *bufferedTurn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slot, exists := r.pending[taskID]; exists {
		if slot.taskDigest != digest {
			return nil, nil, natsclient.TerminateDelivery(fmt.Errorf(
				"conflicting task delivery for buffered task %q: envelope digest does not match originating task",
				taskID,
			))
		}
		if slot.inFlight {
			return nil, nil, fmt.Errorf("task %q is already in flight on this runner", taskID)
		}
		slot.inFlight = true
		slot.isBackground = isBackground
		if !isBackground {
			r.markInteractiveBusyLocked()
		}
		return slot, slot.turn, nil
	}
	limit := r.maxPending
	if limit <= 0 {
		limit = defaultMaxPendingTurns
	}
	if len(r.pending) >= limit {
		return nil, nil, fmt.Errorf("%w (%d/%d)", ErrPendingCapacityFull, len(r.pending), limit)
	}
	slot := &pendingSlot{taskDigest: digest, inFlight: true, isBackground: isBackground}
	r.pending[taskID] = slot
	if !isBackground {
		r.markInteractiveBusyLocked()
	}
	return slot, nil, nil
}

func (r *Runner) markInteractiveBusyLocked() {
	r.interactiveInFlight++
	if r.interactiveIdleCh == nil {
		r.interactiveIdleCh = make(chan struct{})
	}
}

func (r *Runner) releaseSlot(taskID string, owned *pendingSlot) {
	r.mu.Lock()
	if slot, ok := r.pending[taskID]; ok && slot == owned {
		wasInFlight := slot.inFlight
		wasBackground := slot.isBackground
		slot.inFlight = false
		if slot.turn == nil {
			delete(r.pending, taskID)
		}
		if wasInFlight && !wasBackground && r.interactiveInFlight > 0 {
			r.interactiveInFlight--
			if r.interactiveInFlight == 0 && r.interactiveIdleCh != nil {
				close(r.interactiveIdleCh)
				r.interactiveIdleCh = nil
			}
		}
	}
	r.mu.Unlock()
}

func (r *Runner) setBufferedTurn(taskID string, turn *bufferedTurn) {
	r.mu.Lock()
	if slot, ok := r.pending[taskID]; ok {
		slot.turn = turn
	}
	r.mu.Unlock()
}

func (r *Runner) clearBufferedSpends(taskID string) {
	r.mu.Lock()
	if slot := r.pending[taskID]; slot != nil && slot.turn != nil {
		slot.turn.spends = nil
	}
	r.mu.Unlock()
}

func (r *Runner) clearBufferedTurn(taskID string) {
	r.mu.Lock()
	if slot := r.pending[taskID]; slot != nil {
		slot.turn = nil
	}
	r.mu.Unlock()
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
		Error:      clip(errText, maxUsageDiagnosticBytes),
		Iterations: iterations,
		Metadata:   cloneMetadata(task.Metadata),
	}
	data, err := json.Marshal(message.NewBaseMessage(event.Schema(), event, RunnerSource))
	if err != nil {
		return fmt.Errorf("encode loop failed event: %w", err)
	}
	subject := LoopFailedSubjectPrefix + sanitizeSubjectToken(loopID)
	msgID := fmt.Sprintf("failed/%s/%s", boundedMsgIDToken(loopID), reason)
	if err := r.publisher.PublishToStreamWithMsgID(ctx, subject, data, msgID); err != nil {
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

const maxSubjectTokenBytes = 128

func sanitizeSubjectToken(raw string) string {
	replacer := strings.NewReplacer(".", "-", " ", "-", "\t", "-", "\n", "-", "*", "-", ">", "-")
	token := replacer.Replace(strings.TrimSpace(raw))
	if token == "" {
		return "unknown"
	}
	if len(token) > maxSubjectTokenBytes {
		sum := sha256.Sum256([]byte(raw))
		return "sha-" + hex.EncodeToString(sum[:])
	}
	return token
}
