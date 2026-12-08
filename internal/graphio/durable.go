package graphio

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go/jetstream"
)

const defaultDurableRetryDelay = 30 * time.Second

type durableStopper interface {
	Stop()
}

// DurableConsumer adapts *natsclient.Client to the ConsumeDurable contract used
// by SemMachina's durable stream consumers, backed by SemEngine's
// ConsumeInternalStreamWithConfig and ConsumeDeliveryWithHeartbeat.
// shortcut: remove in #7 when turn/ledger/egress/caseflow/stage consume directly via ConsumeStreamWithConfig
type DurableConsumer struct {
	client  *natsclient.Client
	mu      sync.Mutex
	handles map[string]durableStopper
}

// NewDurableConsumer wraps a SemEngine NATS client for durable heartbeat-fenced
// stream consumption.
func NewDurableConsumer(client *natsclient.Client) *DurableConsumer {
	return &DurableConsumer{
		client:  client,
		handles: make(map[string]durableStopper),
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
	if d == nil || d.client == nil {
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
	handle, err := d.client.ConsumeInternalStreamWithConfig(
		ctx, cfg, func(msgCtx context.Context, msg jetstream.Msg) {
			_ = natsclient.ConsumeDeliveryWithHeartbeat(msgCtx, msg, policy)
		},
	)
	if err != nil {
		return err
	}
	key := cfg.StreamName + "/" + cfg.ConsumerName
	d.mu.Lock()
	if prev := d.handles[key]; prev != nil {
		prev.Stop()
	}
	d.handles[key] = handle
	d.mu.Unlock()
	return nil
}

// StopConsumer stops one active durable consumer by stream and consumer name.
func (d *DurableConsumer) StopConsumer(streamName, consumerName string) {
	if d == nil {
		return
	}
	key := streamName + "/" + consumerName
	d.mu.Lock()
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
	handles := d.handles
	d.handles = make(map[string]durableStopper)
	d.mu.Unlock()
	for _, handle := range handles {
		if handle != nil {
			handle.Stop()
		}
	}
}
