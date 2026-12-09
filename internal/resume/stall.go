package resume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/c360studio/semengine/natsclient"

	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/rulepack"
)

const (
	// DefaultStallAckWait bounds one live stalled-turn check delivery in flight.
	DefaultStallAckWait = 30 * time.Second
	// DefaultStallHeartbeat resets the ack clock while checking live queues.
	DefaultStallHeartbeat = 10 * time.Second
	// DefaultStallRevisitDelay matches DurableConsumer's delayed retry interval
	// so at most one attempt or artifact sighting occurs per scheduled revisit.
	DefaultStallRevisitDelay = 30 * time.Second
)

// errStallRevisit signals DurableConsumer to NakWithDelay so the durable stall
// delivery revisits the turn while the same non-terminal phase persists.
var errStallRevisit = errors.New("turn remains in expected phase; revisiting after delay")

// StallConsumer is the durable at-least-once consumption surface StallWatcher needs.
type StallConsumer interface {
	ConsumeDurable(
		ctx context.Context,
		cfg natsclient.StreamConsumerConfig,
		heartbeat time.Duration,
		handler func(context.Context, []byte) error,
	) error
}

var _ StallConsumer = (*graphio.DurableConsumer)(nil)

// StallWatcher consumes per-phase operational deadline triggers on TURN_STAGES
// and drives live single-turn stalled-turn reconciliation via Reconciler.
type StallWatcher struct {
	consumer     StallConsumer
	reconciler   *Reconciler
	revisitDelay time.Duration
}

// NewStallWatcher constructs the durable live stalled-turn watcher.
func NewStallWatcher(consumer StallConsumer, reconciler *Reconciler) (*StallWatcher, error) {
	if consumer == nil {
		return nil, errors.New("stall watcher requires a durable consumer")
	}
	if reconciler == nil {
		return nil, errors.New("stall watcher requires a reconciler")
	}
	return &StallWatcher{
		consumer:     consumer,
		reconciler:   reconciler,
		revisitDelay: DefaultStallRevisitDelay,
	}, nil
}

// ConsumerConfig returns the durable consumer configuration bound on TURN_STAGES.
// MaxDeliver is unlimited (0) so delayed revisits continue until the turn leaves
// the phase or exhausts its bounded resume attempt budget.
func (*StallWatcher) ConsumerConfig() natsclient.StreamConsumerConfig {
	return natsclient.StreamConsumerConfig{
		StreamName:    rulepack.StageStream,
		ConsumerName:  rulepack.StallConsumerName,
		FilterSubject: rulepack.SubjectStalledFilter,
		DeliverPolicy: "all",
		AckPolicy:     "explicit",
		MaxDeliver:    0,
		AckWait:       DefaultStallAckWait,
	}
}

// Start binds the durable stalled-turn consumer on TURN_STAGES.
func (w *StallWatcher) Start(ctx context.Context) error {
	return w.consumer.ConsumeDurable(ctx, w.ConsumerConfig(), DefaultStallHeartbeat, w.Handle)
}

type stallTrigger struct {
	EntityID string `json:"entity_id"`
	Subject  string `json:"subject"`
}

// Handle processes one phase-scoped stalled-turn deadline delivery.
func (w *StallWatcher) Handle(ctx context.Context, data []byte) error {
	var trigger stallTrigger
	if err := json.Unmarshal(data, &trigger); err != nil {
		return natsclient.TerminateDelivery(fmt.Errorf("decode stall trigger: %w", err))
	}
	if trigger.EntityID == "" || trigger.Subject == "" {
		return natsclient.TerminateDelivery(errors.New("stall trigger requires entity_id and subject"))
	}
	expectedPhase, ok := rulepack.PhaseForStallSubject(trigger.Subject)
	if !ok {
		return natsclient.TerminateDelivery(fmt.Errorf("stall trigger carries unknown subject %q", trigger.Subject))
	}
	outcome, err := w.reconciler.ReconcileTurn(ctx, trigger.EntityID, expectedPhase, w.revisitDelay)
	if err != nil {
		return err
	}
	if outcome == StallOutcomeRevisit {
		return errStallRevisit
	}
	return nil
}
