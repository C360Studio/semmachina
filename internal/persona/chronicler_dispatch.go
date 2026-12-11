package persona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
)

// BackgroundConsumerConfig returns the durable JetStream consumer config bound
// on AGENT for serialized background persona tasks (agent.background.*).
func (r *Runner) BackgroundConsumerConfig() natsclient.StreamConsumerConfig {
	name := r.backgroundConsumerName
	if name == "" {
		name = BackgroundRunnerConsumerName
	}
	return natsclient.StreamConsumerConfig{
		StreamName:    TaskStream,
		ConsumerName:  name,
		FilterSubject: BackgroundTaskSubjectFilter,
		DeliverPolicy: "all",
		AckPolicy:     "explicit",
		MaxDeliver:    0,
		AckWait:       r.ackWait,
	}
}

func (r *Runner) acquireBackgroundSlot(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case r.bgSem <- struct{}{}:
		return nil
	}
}

func (r *Runner) releaseBackgroundSlot() {
	select {
	case <-r.bgSem:
	default:
	}
}

func (r *Runner) waitForInteractiveIdle(ctx context.Context) error {
	for {
		r.mu.Lock()
		inFlight := r.interactiveInFlight
		ch := r.interactiveIdleCh
		r.mu.Unlock()
		if inFlight == 0 || ch == nil {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

func (r *Runner) executeChroniclerTask(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, digestHex string,
	budget int,
	perCallTimeout time.Duration,
	spendSubject string,
	wireTools []modelwire.Tool,
	allowedTools map[string]bool,
	toolChoice any,
) error {
	if err := r.acquireBackgroundSlot(ctx); err != nil {
		return err
	}
	defer r.releaseBackgroundSlot()

	rec, rev, hasDurable, err := r.lookupDurableDispatch(ctx, task, digestHex)
	if err != nil {
		return err
	}
	startIter := 1
	currentRev := rev
	var (
		lastErr        string
		replayMessages []modelwire.Message
	)

	if hasDurable {
		switch rec.State {
		case DispatchStateCompleted:
			r.clearBufferedTurn(task.TaskID)
			return nil
		case DispatchStateReserved:
			if !rec.LeaseUntil.IsZero() && r.now().Before(rec.LeaseUntil) {
				return fmt.Errorf("chronicler task %q reservation owned by %s active until %s: %w",
					task.TaskID, rec.OwnerID, rec.LeaseUntil.Format(time.RFC3339), ErrDispatchActive)
			}
			return r.recoverAbandonedChroniclerReservation(ctx, task, loopID, spendSubject, rec, rev)
		case DispatchStateResponded:
			done, nextIter, errMsg, resumeErr := r.resumeChroniclerResponded(
				ctx, task, loopID, digestHex, spendSubject, rec, currentRev, allowedTools, &replayMessages,
			)
			if resumeErr != nil || done {
				return resumeErr
			}
			if errMsg != "" {
				lastErr = errMsg
			}
			startIter = nextIter
		default:
			return fmt.Errorf("unknown chronicler dispatch state %q for task %q", rec.State, task.TaskID)
		}
	}

	callTimeout := perCallTimeout
	if callTimeout <= 0 {
		callTimeout = ChroniclerTimeout
	}

	if startIter <= budget {
		resolved, chatClient, messages, ready, initErr := r.initProvider(ctx, task, loopID, budget, nil)
		if initErr != nil {
			return initErr
		}
		if !ready {
			if err := r.completeChroniclerDispatch(ctx, task, loopID, digestHex, startIter, currentRev, hasDurable); err != nil {
				return err
			}
			r.clearBufferedTurn(task.TaskID)
			return nil
		}
		if wireClient, ok := chatClient.(*modelwire.Client); ok {
			chatClient = wireClient.SingleAttemptNoRedirect()
		}
		if len(replayMessages) > 0 {
			messages = append(messages, replayMessages...)
		}

		for iteration := startIter; iteration <= budget; iteration++ {
			done, nextRev, errMsg, iterErr := r.runChroniclerIteration(
				ctx, chatClient, resolved.Model, task, loopID, digestHex, spendSubject,
				iteration, callTimeout, currentRev, &hasDurable, wireTools, allowedTools, toolChoice, &messages,
			)
			if iterErr != nil {
				return iterErr
			}
			currentRev = nextRev
			if done {
				return nil
			}
			if errMsg != "" {
				lastErr = errMsg
			}
		}
	}

	if lastErr == "" {
		lastErr = fmt.Sprintf("persona %s exhausted %d iteration(s) without a valid terminal tool exit",
			task.Role, budget)
	}
	if err := r.publishFailure(ctx, task, loopID, FailureReasonMaxIterations, budget, lastErr); err != nil {
		return err
	}
	if err := r.completeChroniclerDispatch(ctx, task, loopID, digestHex, budget, currentRev, hasDurable); err != nil {
		return err
	}
	r.clearBufferedTurn(task.TaskID)
	return nil
}

func (r *Runner) resumeChroniclerResponded(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, digestHex, spendSubject string,
	rec DispatchRecord,
	currentRev uint64,
	allowedTools map[string]bool,
	messages *[]modelwire.Message,
) (bool, int, string, error) {
	iter := max(rec.Iteration, 1)
	if len(rec.Spends) > 0 {
		if err := r.flushSpends(ctx, spendSubject, rec.Spends); err != nil {
			return false, 0, "", fmt.Errorf("publish chronicler spend events: %w", err)
		}
	}
	callErr := dispatchCallErr(rec)
	done, errMsg, fatalErr := r.handleIterationOutcome(
		ctx, task, loopID, iter, rec.Resp, callErr, allowedTools, messages,
	)
	if fatalErr != nil {
		return false, 0, "", fatalErr
	}
	if done {
		if err := r.completeChroniclerDispatch(ctx, task, loopID, digestHex, iter, currentRev, true); err != nil {
			return false, 0, "", err
		}
		r.clearBufferedTurn(task.TaskID)
		return true, iter, "", nil
	}
	return false, iter + 1, errMsg, nil
}

func (r *Runner) runChroniclerIteration(
	ctx context.Context,
	chatClient ChatClient,
	modelName string,
	task *payload.TaskMessage,
	loopID, digestHex, spendSubject string,
	iteration int,
	callTimeout time.Duration,
	currentRev uint64,
	hasDurable *bool,
	wireTools []modelwire.Tool,
	allowedTools map[string]bool,
	toolChoice any,
	messages *[]modelwire.Message,
) (bool, uint64, string, error) {
	if err := r.waitForInteractiveIdle(ctx); err != nil {
		return false, currentRev, "", err
	}
	if r.beforeChroniclerModelCall != nil {
		r.beforeChroniclerModelCall(iteration)
		if err := r.waitForInteractiveIdle(ctx); err != nil {
			return false, currentRev, "", err
		}
	}

	reserved, nextRev, alreadyDone, err := r.reserveChroniclerIteration(
		ctx, task, loopID, digestHex, iteration, callTimeout, currentRev, hasDurable,
	)
	if err != nil || alreadyDone {
		return alreadyDone, nextRev, "", err
	}
	currentRev = nextRev

	sendBudget := reserved.LeaseUntil.Add(-DispatchPersistMargin).Sub(r.now().UTC())
	if sendBudget <= 0 {
		return false, currentRev, "", fmt.Errorf("chronicler dispatch lease exhausted before send: %w", context.DeadlineExceeded)
	}

	inv, buildErr := r.invokeModel(ctx, chatClient, modelName, task, loopID, iteration,
		sendBudget, *messages, wireTools, toolChoice)
	if buildErr != nil {
		return false, currentRev, "", fmt.Errorf("build chronicler spend events: %w", buildErr)
	}
	if ctx.Err() != nil && inv.resp == nil {
		return false, currentRev, "", ctx.Err()
	}

	saveBudget := reserved.LeaseUntil.Sub(r.now().UTC())
	if saveBudget <= 0 {
		return false, currentRev, "", fmt.Errorf("chronicler dispatch lease expired before persisting outcome: %w", context.DeadlineExceeded)
	}
	responded := buildCompactRespondedRecord(reserved, inv)
	baseSaveCtx := ctx
	if ctx.Err() != nil {
		baseSaveCtx = context.WithoutCancel(ctx)
		saveBudget = min(saveBudget, spendCancelFlushTimeout)
	}
	saveCtx, saveCancel := context.WithTimeout(baseSaveCtx, saveBudget)
	nextRev, updateErr := r.dispatch.Update(saveCtx, task.TaskID, responded, currentRev)
	saveCancel()
	if updateErr != nil {
		return false, currentRev, "", fmt.Errorf("persist chronicler dispatch outcome: %w", updateErr)
	}
	currentRev = nextRev
	if ctx.Err() != nil {
		return false, currentRev, "", ctx.Err()
	}

	if len(responded.Spends) > 0 {
		if err := r.flushSpends(ctx, spendSubject, responded.Spends); err != nil {
			return false, currentRev, "", fmt.Errorf("publish chronicler spend events: %w", err)
		}
	}

	done, errMsg, fatalErr := r.handleIterationOutcome(
		ctx, task, loopID, iteration, responded.Resp, dispatchCallErr(responded), allowedTools, messages,
	)
	if fatalErr != nil {
		return false, currentRev, "", fatalErr
	}
	if done {
		if err := r.completeChroniclerDispatch(ctx, task, loopID, digestHex, iteration, currentRev, true); err != nil {
			return false, currentRev, "", err
		}
		r.clearBufferedTurn(task.TaskID)
		return true, currentRev, "", nil
	}
	return false, currentRev, errMsg, nil
}

func (r *Runner) reserveChroniclerIteration(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, digestHex string,
	iteration int,
	callTimeout time.Duration,
	currentRev uint64,
	hasDurable *bool,
) (DispatchRecord, uint64, bool, error) {
	reserved := DispatchRecord{
		TaskID:     task.TaskID,
		LoopID:     loopID,
		Role:       task.Role,
		TaskDigest: digestHex,
		OwnerID:    r.instanceID,
		State:      DispatchStateReserved,
		LeaseUntil: r.now().UTC().Add(callTimeout + DispatchPersistMargin),
		Iteration:  iteration,
	}
	if !*hasDurable {
		createdRev, createErr := r.dispatch.Create(ctx, task.TaskID, reserved)
		if createErr != nil {
			if errors.Is(createErr, ErrDispatchExists) {
				reloaded, reloadRev, found, reloadErr := r.lookupDurableDispatch(ctx, task, digestHex)
				if reloadErr != nil {
					return DispatchRecord{}, currentRev, false, reloadErr
				}
				if !found {
					return DispatchRecord{}, currentRev, false, ErrDispatchNotFound
				}
				if reloaded.State == DispatchStateCompleted {
					r.clearBufferedTurn(task.TaskID)
					return DispatchRecord{}, reloadRev, true, nil
				}
				return DispatchRecord{}, reloadRev, false, fmt.Errorf(
					"chronicler task %q concurrently reserved in state %q (rev %d): %w",
					task.TaskID, reloaded.State, reloadRev, ErrDispatchActive)
			}
			return DispatchRecord{}, currentRev, false, fmt.Errorf("reserve chronicler dispatch: %w", createErr)
		}
		*hasDurable = true
		return reserved, createdRev, false, nil
	}
	updatedRev, updateErr := r.dispatch.Update(ctx, task.TaskID, reserved, currentRev)
	if updateErr != nil {
		return DispatchRecord{}, currentRev, false, fmt.Errorf("advance chronicler dispatch reservation: %w", updateErr)
	}
	return reserved, updatedRev, false, nil
}

func dispatchCallErr(rec DispatchRecord) error {
	if rec.CallErrTimeout {
		return fmt.Errorf("%s: %w", rec.CallErr, context.DeadlineExceeded)
	}
	if rec.CallErr != "" {
		return errors.New(rec.CallErr)
	}
	return nil
}

func (r *Runner) recoverAbandonedChroniclerReservation(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, spendSubject string,
	rec DispatchRecord,
	rev uint64,
) error {
	iter := max(rec.Iteration, 1)
	indeterminateSpend, err := r.buildIndeterminateSpendAt(task, loopID, iter,
		"chronicler dispatch reservation abandoned without durable outcome")
	if err != nil {
		return err
	}
	abandoned := rec
	abandoned.State = DispatchStateResponded
	abandoned.Resp = nil
	abandoned.CallErr = "chronicler dispatch outcome unknown after crash; not resending"
	abandoned.CallErrTimeout = false
	abandoned.Spends = []pendingSpend{indeterminateSpend}
	nextRev, updateErr := r.dispatch.Update(ctx, task.TaskID, abandoned, rev)
	if updateErr != nil {
		return fmt.Errorf("record abandoned chronicler reservation: %w", updateErr)
	}
	if err := r.flushSpends(ctx, spendSubject, abandoned.Spends); err != nil {
		return fmt.Errorf("publish abandoned chronicler spend event: %w", err)
	}
	if err := r.publishFailure(ctx, task, loopID, FailureReasonModelError, iter, abandoned.CallErr); err != nil {
		return err
	}
	if err := r.completeChroniclerDispatch(ctx, task, loopID, rec.TaskDigest, iter, nextRev, true); err != nil {
		return err
	}
	r.clearBufferedTurn(task.TaskID)
	return nil
}

func (r *Runner) buildIndeterminateSpendAt(
	task *payload.TaskMessage, loopID string, iteration int, reason string,
) (pendingSpend, error) {
	event := &payload.ModelCallEvent{
		LoopID:       loopID,
		TaskID:       task.TaskID,
		TurnID:       stringMeta(task.Metadata, MetadataKeyTurnID),
		TurnEntityID: stringMeta(task.Metadata, MetadataKeyTurnEntityID),
		Role:         task.Role,
		Capability:   task.Model,
		Model:        task.Model,
		Iteration:    max(iteration, 1),
		Attempt:      1,
		LatencyMS:    0,
		Status:       "indeterminate",
		Error:        reason,
		RecordedAt:   r.now().UTC(),
	}
	data, err := json.Marshal(message.NewBaseMessage(event.Schema(), event, RunnerSource))
	if err != nil {
		return pendingSpend{}, fmt.Errorf("encode indeterminate spend event: %w", err)
	}
	return pendingSpend{
		MsgID: newSpendMsgID(loopID, max(iteration, 1), 1),
		Data:  data,
	}, nil
}

func (r *Runner) completeChroniclerDispatch(
	ctx context.Context,
	task *payload.TaskMessage,
	loopID, digestHex string,
	iteration int,
	rev uint64,
	hasDurable bool,
) error {
	completed := DispatchRecord{
		TaskID:     task.TaskID,
		LoopID:     loopID,
		Role:       task.Role,
		TaskDigest: digestHex,
		OwnerID:    r.instanceID,
		State:      DispatchStateCompleted,
		Iteration:  max(iteration, 1),
	}
	if !hasDurable {
		_, err := r.dispatch.Create(ctx, task.TaskID, completed)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrDispatchExists) {
			return fmt.Errorf("create completed chronicler dispatch: %w", err)
		}
		latest, latestRev, getErr := r.dispatch.Get(ctx, task.TaskID)
		if getErr != nil {
			return fmt.Errorf("reload chronicler dispatch after create conflict: %w", getErr)
		}
		if latest.State == DispatchStateCompleted {
			return nil
		}
		rev = latestRev
	}
	if _, err := r.dispatch.Update(ctx, task.TaskID, completed, rev); err != nil {
		if !errors.Is(err, ErrDispatchConflict) {
			return fmt.Errorf("mark chronicler dispatch completed: %w", err)
		}
		latest, _, reloadErr := r.dispatch.Get(ctx, task.TaskID)
		if reloadErr != nil || latest.State != DispatchStateCompleted {
			return fmt.Errorf("mark chronicler dispatch completed: %w", err)
		}
	}
	return nil
}
