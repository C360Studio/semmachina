//go:build integration

package ledger_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/ledger"
	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/testinfra"
)

// spec: campaign-ledger / Campaign ledger consumer bounds broker redeliveries
func TestIntegrationLedgerConsumer_MaxDeliverCapsFreshAndReboundDurables(t *testing.T) {
	harness := testinfra.Require(t)
	ctx := t.Context()

	stream := harness.EnsureArchivalStream(t, rulepack.StageStream, []string{rulepack.StageSubjectFilter}, "")

	for _, tc := range []struct {
		name      string
		precreate bool
	}{
		{name: "fresh durable", precreate: false},
		{name: "rebound unlimited durable", precreate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			suffix := fmt.Sprintf("maxdel-%d", time.Now().UnixNano())
			subject := rulepack.SubjectResolved + "." + suffix
			consumerName := ledger.ConsumerName + "-" + suffix

			cfg := ledger.ConsumerConfig()
			if cfg.MaxDeliver != 10 {
				t.Fatalf("ConsumerConfig().MaxDeliver = %d, want 10", cfg.MaxDeliver)
			}
			// Isolate this test's durable and subject on the shared TURN_STAGES stream
			// while keeping MaxDeliver, DeliverPolicy, AckPolicy, and AckWait from production ConsumerConfig().
			cfg.ConsumerName = consumerName
			cfg.FilterSubject = subject

			if tc.precreate {
				if _, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
					Durable:       consumerName,
					FilterSubject: subject,
					DeliverPolicy: jetstream.DeliverAllPolicy,
					AckPolicy:     jetstream.AckExplicitPolicy,
					AckWait:       ledger.DefaultAckWait,
				}); err != nil {
					t.Fatalf("pre-create unlimited durable: %v", err)
				}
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

			if err := harness.Client.PublishToStream(ctx, subject, []byte(`{"entity_id":"test"}`)); err != nil {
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
