package graphio

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go/jetstream"
)

const defaultDurableRetryDelay = 30 * time.Second

type durableStopper interface {
	Stop()
}

type heartbeatLane struct {
	stream   string
	consumer string
	logger   *slog.Logger

	mu      sync.Mutex
	fenced  bool
	stopped bool
	handle  durableStopper
}

func (l *heartbeatLane) handleMessage(
	ctx context.Context,
	msg jetstream.Msg,
	consume func(context.Context, jetstream.Msg) natsclient.DeliveryResult,
) {
	if l.isFenced() {
		return
	}
	result := consume(ctx, msg)
	if !result.OwnerStopRequired() {
		return
	}
	l.fenceAndStop(result)
}

func (l *heartbeatLane) isFenced() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fenced
}

func (l *heartbeatLane) fenceAndStop(result natsclient.DeliveryResult) {
	l.mu.Lock()
	first := !l.fenced
	l.fenced = true
	var toStop durableStopper
	if l.handle != nil && !l.stopped {
		l.stopped = true
		toStop = l.handle
	}
	l.mu.Unlock()

	if first {
		logger := l.logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Error(
			"stopping durable consumer lane after delivery ownership loss",
			slog.String("stream", l.stream),
			slog.String("consumer", l.consumer),
			slog.Any("error", result.Err()),
		)
	}
	if toStop != nil {
		toStop.Stop()
	}
}

func (l *heartbeatLane) bind(handle durableStopper) {
	l.mu.Lock()
	l.handle = handle
	var toStop durableStopper
	if l.fenced && handle != nil && !l.stopped {
		l.stopped = true
		toStop = handle
	}
	l.mu.Unlock()

	if toStop != nil {
		toStop.Stop()
	}
}

func bindHeartbeatLane[H durableStopper](
	ctx context.Context,
	streamName, consumerName string,
	logger *slog.Logger,
	acquire func(context.Context, func(context.Context, jetstream.Msg)) (H, error),
	consume func(context.Context, jetstream.Msg) natsclient.DeliveryResult,
) (H, error) {
	lane := &heartbeatLane{
		stream:   streamName,
		consumer: consumerName,
		logger:   logger,
	}
	handle, err := acquire(ctx, func(msgCtx context.Context, msg jetstream.Msg) {
		lane.handleMessage(msgCtx, msg, consume)
	})
	if err != nil {
		var zero H
		return zero, err
	}
	lane.bind(handle)
	return handle, nil
}

// BindHeartbeatConsumer binds one durable internal stream consumer with
// heartbeat delivery settlement. When ConsumeDeliveryWithHeartbeat reports
// OwnerStopRequired(), this subscription is fenced before its callback returns,
// its handle is stopped as soon as available, and stream, consumer, and
// result.Err() are logged once.
func BindHeartbeatConsumer(
	ctx context.Context,
	client *natsclient.Client,
	cfg natsclient.StreamConsumerConfig,
	policy natsclient.HeartbeatDeliveryPolicy,
	logger *slog.Logger,
) (jetstream.ConsumeContext, error) {
	if client == nil {
		return nil, errors.New("heartbeat consumer requires a NATS client")
	}
	return bindHeartbeatLane(
		ctx,
		cfg.StreamName,
		cfg.ConsumerName,
		logger,
		func(bindCtx context.Context, cb func(context.Context, jetstream.Msg)) (jetstream.ConsumeContext, error) {
			return client.ConsumeInternalStreamWithConfig(bindCtx, cfg, cb)
		},
		func(msgCtx context.Context, msg jetstream.Msg) natsclient.DeliveryResult {
			return natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
		},
	)
}

// DurableConsumer adapts *natsclient.Client to the ConsumeDurable contract used
// by SemMachina's durable stream consumers, backed by SemEngine's
// ConsumeInternalStreamWithConfig and ConsumeDeliveryWithHeartbeat.
// shortcut: remove in #7 when turn/ledger/egress/caseflow/stage consume directly via ConsumeStreamWithConfig
type DurableConsumer struct {
	client       *natsclient.Client
	bindLane     func(context.Context, natsclient.StreamConsumerConfig, natsclient.HeartbeatDeliveryPolicy) (durableStopper, error)
	mu           sync.Mutex
	nextGen      uint64
	stopAllGen   uint64
	publishedGen map[string]uint64
	handles      map[string]durableStopper
}

// NewDurableConsumer wraps a SemEngine NATS client for durable heartbeat-fenced
// stream consumption.
func NewDurableConsumer(client *natsclient.Client) *DurableConsumer {
	return &DurableConsumer{
		client:       client,
		publishedGen: make(map[string]uint64),
		handles:      make(map[string]durableStopper),
	}
}

// ConsumeDurable starts a durable JetStream consumer using SemEngine's
// heartbeat delivery policy and returns once the consumer is bound.
func (d *DurableConsumer) ConsumeDurable(
	ctx context.Context,
	cfg natsclient.StreamConsumerConfig,
	heartbeat time.Duration,
	handler func(context.Context, []byte) error,
) error {
	if d == nil || (d.client == nil && d.bindLane == nil) {
		return errors.New("durable consumer requires a NATS client")
	}
	if handler == nil {
		return errors.New("durable consumer requires a handler")
	}
	retry, err := natsclient.DelayedDeliveryRetry(defaultDurableRetryDelay)
	if err != nil {
		return err
	}
	work := func(workCtx context.Context, data []byte) (natsclient.DeliveryDecision, error) {
		if workErr := handler(workCtx, data); workErr != nil {
			var permErr *natsclient.PermanentDeliveryError
			if errors.As(workErr, &permErr) {
				return natsclient.DeliveryDecisionTerminate, workErr
			}
			return natsclient.DeliveryDecisionRetry, workErr
		}
		return natsclient.DeliveryDecisionAck, nil
	}
	policy, err := natsclient.ValidateHeartbeatDeliveryPolicy(ctx, cfg, heartbeat, retry, work)
	if err != nil {
		return fmt.Errorf("validate durable consumer policy %q: %w", cfg.ConsumerName, err)
	}
	key := cfg.StreamName + "/" + cfg.ConsumerName
	d.mu.Lock()
	d.nextGen++
	gen := d.nextGen
	d.mu.Unlock()

	var handle durableStopper
	if d.bindLane != nil {
		handle, err = d.bindLane(ctx, cfg, policy)
	} else {
		handle, err = BindHeartbeatConsumer(ctx, d.client, cfg, policy, slog.Default())
	}
	if err != nil {
		return err
	}
	d.mu.Lock()
	if gen <= d.stopAllGen || gen <= d.publishedGen[key] {
		d.mu.Unlock()
		if handle != nil {
			handle.Stop()
		}
		return nil
	}
	if d.publishedGen == nil {
		d.publishedGen = make(map[string]uint64)
	}
	d.publishedGen[key] = gen
	prev := d.handles[key]
	if d.handles == nil {
		d.handles = make(map[string]durableStopper)
	}
	d.handles[key] = handle
	d.mu.Unlock()
	if prev != nil {
		prev.Stop()
	}
	return nil
}

// StopConsumer stops one active durable consumer by stream and consumer name.
func (d *DurableConsumer) StopConsumer(streamName, consumerName string) {
	if d == nil {
		return
	}
	key := streamName + "/" + consumerName
	d.mu.Lock()
	d.nextGen++
	if d.publishedGen == nil {
		d.publishedGen = make(map[string]uint64)
	}
	d.publishedGen[key] = d.nextGen
	handle := d.handles[key]
	delete(d.handles, key)
	d.mu.Unlock()
	if handle != nil {
		handle.Stop()
	}
}

// StopAllConsumers stops every active durable consumer started through this wrapper.
func (d *DurableConsumer) StopAllConsumers() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.nextGen++
	d.stopAllGen = d.nextGen
	handles := d.handles
	d.handles = make(map[string]durableStopper)
	d.mu.Unlock()
	for _, handle := range handles {
		if handle != nil {
			handle.Stop()
		}
	}
}
