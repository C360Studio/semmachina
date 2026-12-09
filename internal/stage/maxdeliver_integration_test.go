//go:build integration

package stage_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/stage"
	"github.com/c360studio/semmachina/internal/testinfra"
)

// spec: turn-sequencing / Loop-failure consumer bounds broker redeliveries
func TestIntegrationLoopFailureWatcher_MaxDeliverCapsFreshAndReboundDurables(t *testing.T) {
	harness := testinfra.Require(t)
	ctx := t.Context()

	stream, err := harness.Client.EnsureStream(ctx, stage.AgentStreamConfig())
	if err != nil {
		t.Fatalf("EnsureStream(%s): %v", stage.TaskStream, err)
	}

	for _, tc := range []struct {
		name      string
		precreate bool
	}{
		{name: "fresh durable", precreate: false},
		{name: "rebound unlimited durable", precreate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			suffix := fmt.Sprintf("maxdel-%d", time.Now().UnixNano())
			subject := "agent.failed." + suffix
			consumerName := "semmachina-loop-failures-" + suffix

			if tc.precreate {
				// Pre-create an existing durable with unlimited MaxDeliver (-1 / unset).
				if _, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
					Durable:       consumerName,
					FilterSubject: subject,
					DeliverPolicy: jetstream.DeliverAllPolicy,
					AckPolicy:     jetstream.AckExplicitPolicy,
					AckWait:       stage.DefaultFailureAckWait,
				}); err != nil {
					t.Fatalf("pre-create unlimited durable: %v", err)
				}
			}

			watcher, err := stage.NewLoopFailureWatcher(
				stubConsumer{}, stubStreams{}, capDecoder(t), &fakeFailer{}, &fakeDetails{},
				stage.WithLoopFailureSubject(subject),
				stage.WithLoopFailureConsumerName(consumerName),
			)
			if err != nil {
				t.Fatalf("NewLoopFailureWatcher: %v", err)
			}
			cfg := watcher.ConsumerConfig()
			if cfg.MaxDeliver != stage.DefaultFailureMaxDeliver {
				t.Fatalf("ConsumerConfig().MaxDeliver = %d, want %d", cfg.MaxDeliver, stage.DefaultFailureMaxDeliver)
			}

			var deliveries atomic.Int32
			handle, err := harness.Client.ConsumeInternalStreamWithConfig(ctx, cfg, func(_ context.Context, msg jetstream.Msg) {
				deliveries.Add(1)
				_ = msg.Nak()
			})
			if err != nil {
				t.Fatalf("ConsumeInternalStreamWithConfig: %v", err)
			}
			defer handle.Stop()

			consumer, err := stream.Consumer(ctx, consumerName)
			if err != nil {
				t.Fatalf("stream.Consumer: %v", err)
			}
			info, err := consumer.Info(ctx)
			if err != nil {
				t.Fatalf("consumer.Info: %v", err)
			}
			if info.Config.MaxDeliver != 10 {
				t.Fatalf("live consumer MaxDeliver = %d, want 10", info.Config.MaxDeliver)
			}

			if err := harness.Client.PublishToStream(ctx, subject, []byte(`{"loop":"fail"}`)); err != nil {
				t.Fatalf("PublishToStream: %v", err)
			}

			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if deliveries.Load() >= 10 {
					info, infoErr := consumer.Info(ctx)
					if infoErr == nil && info.NumAckPending == 0 && info.NumPending == 0 {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
			}
			time.Sleep(150 * time.Millisecond)

			if got := deliveries.Load(); got != 10 {
				t.Fatalf("total deliveries = %d, want exactly 10", got)
			}
		})
	}
}
