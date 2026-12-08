//go:build integration

package graphio_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/pkg/projection"
	graphingest "github.com/c360studio/semengine/processor/graph-ingest"
	"github.com/c360studio/semengine/types"
	ssvocab "github.com/c360studio/semengine/vocabulary"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/testinfra"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

type campaignEnvelopeStub struct{}

func (*campaignEnvelopeStub) Schema() message.Type {
	return message.Type{Domain: payload.Domain, Category: payload.CategoryCampaignEntity, Version: payload.SchemaVersion}
}
func (*campaignEnvelopeStub) Validate() error              { return nil }
func (*campaignEnvelopeStub) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }
func (*campaignEnvelopeStub) UnmarshalJSON([]byte) error   { return nil }

type turnStateEnvelopeStub struct{}

func (*turnStateEnvelopeStub) Schema() message.Type {
	return message.Type{Domain: payload.Domain, Category: payload.CategoryTurnState, Version: payload.SchemaVersion}
}
func (*turnStateEnvelopeStub) Validate() error              { return nil }
func (*turnStateEnvelopeStub) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }
func (*turnStateEnvelopeStub) UnmarshalJSON([]byte) error   { return nil }

func startRealSemEngineIngest(t *testing.T) (*graphio.Store, *natsclient.Client) {
	t.Helper()
	if os.Getenv(testinfra.SkipEnv) != "" {
		t.Skipf("%s set; skipping Docker real-ingest integration test", testinfra.SkipEnv)
	}
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "nats:2.15.3-alpine",
			ExposedPorts: []string{"4222/tcp"},
			Cmd:          []string{"-js"},
			WaitingFor:   wait.ForListeningPort("4222/tcp").WithStartupTimeout(30 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start nats:2.15.3-alpine container: %v", err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })

	host, err := ctr.Host(ctx)
	if err != nil {
		t.Fatalf("nats host: %v", err)
	}
	port, err := ctr.MappedPort(ctx, "4222/tcp")
	if err != nil {
		t.Fatalf("nats port: %v", err)
	}
	natsURL := fmt.Sprintf("nats://%s:%s", host, port.Port())

	client, err := natsclient.NewClient(natsURL)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })

	if _, err := client.EnsureStream(ctx, jetstream.StreamConfig{
		Name:     "ENTITY",
		Subjects: []string{"entity.>"},
		Storage:  jetstream.FileStorage,
		MaxAge:   time.Hour,
		MaxBytes: 64 << 20,
		Discard:  jetstream.DiscardNew,
	}); err != nil {
		t.Fatalf("EnsureStream ENTITY: %v", err)
	}

	reg := payloadregistry.New()
	if err := payload.RegisterAllPayloads(reg); err != nil {
		t.Fatalf("RegisterAllPayloads: %v", err)
	}
	// SemEngine graph-ingest requires every atomic-create MessageType to be
	// registered in PayloadRegistry (recorded for #7 boot cutover).
	if err := reg.Register(&payloadregistry.Registration{
		Domain: payload.Domain, Category: payload.CategoryCampaignEntity, Version: payload.SchemaVersion,
		Description: "Campaign entity provenance envelope for atomic create",
		Factory:     func() any { return &campaignEnvelopeStub{} },
	}); err != nil {
		t.Fatalf("register campaign_entity: %v", err)
	}
	if err := reg.Register(&payloadregistry.Registration{
		Domain: payload.Domain, Category: payload.CategoryTurnState, Version: payload.SchemaVersion,
		Description: "Turn entity provenance envelope for atomic create",
		Factory:     func() any { return &turnStateEnvelopeStub{} },
	}); err != nil {
		t.Fatalf("register turn_state: %v", err)
	}

	cfg := graphingest.DefaultConfig()
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal graph-ingest config: %v", err)
	}
	comp, err := graphingest.CreateGraphIngest(rawCfg, component.Dependencies{
		NATSClient:      client,
		PayloadRegistry: reg,
		Logger:          slog.Default(),
		Platform:        types.PlatformMeta{Org: "c360", Platform: "dep1"},
	})
	if err != nil {
		t.Fatalf("CreateGraphIngest: %v", err)
	}
	lc, ok := comp.(component.LifecycleComponent)
	if !ok {
		t.Fatal("graph-ingest does not implement LifecycleComponent")
	}
	if err := lc.Initialize(); err != nil {
		t.Fatalf("graph-ingest Initialize: %v", err)
	}
	if err := lc.Start(ctx); err != nil {
		t.Fatalf("graph-ingest Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = lc.Stop(stopCtx)
	})

	store, err := graphio.NewStore(client)
	if err != nil {
		t.Fatalf("graphio.NewStore: %v", err)
	}
	return store, client
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestIntegrationStore_ReconcileAtRejectsStaleRevisionAndPreservesNewerFact(t *testing.T) {
	store, _ := startRealSemEngineIngest(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	campaignID, err := vocabulary.ComposeEntityID("c360", "dep1", "w1", vocabulary.DomainEngine, "campaign", "main")
	if err != nil {
		t.Fatalf("ComposeEntityID: %v", err)
	}

	created, err := store.CreateEntity(ctx, projectioncontract.CampaignBirthContract, &graph.EntityState{
		ID:          campaignID,
		MessageType: message.Type{Domain: payload.Domain, Category: payload.CategoryCampaignEntity, Version: payload.SchemaVersion},
		UpdatedAt:   at,
		Triples: []message.Triple{
			{Subject: campaignID, Predicate: vocabulary.CampaignSeedValue.String(), Object: "0102030405060708", Source: "test", Timestamp: at, Confidence: 1},
			{Subject: campaignID, Predicate: vocabulary.CampaignTemplateID.String(), Object: "starter", Source: "test", Timestamp: at, Confidence: 1},
			{Subject: campaignID, Predicate: vocabulary.CampaignExperiencePersonaPack.String(), Object: "default", Source: "test", Timestamp: at, Confidence: 1},
			{Subject: campaignID, Predicate: vocabulary.CampaignExperienceMechanicsPack.String(), Object: "default", Source: "test", Timestamp: at, Confidence: 1},
		},
	})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	// Verify real SemEngine graph-ingest injected EntityIndexingProfile at birth.
	hasProfile := false
	for _, tr := range created.Entity.Triples {
		if tr.Predicate == ssvocab.EntityIndexingProfile {
			hasProfile = true
		}
	}
	if !hasProfile {
		t.Fatalf("real SemEngine graph-ingest did not inject %s on create: %+v", ssvocab.EntityIndexingProfile, created.Entity.Triples)
	}

	_, rev1, err := store.GetEntityExact(ctx, campaignID)
	if err != nil {
		t.Fatalf("GetEntityExact: %v", err)
	}
	firstInstant := "2026-12-07T12:00:01Z"
	if _, err := store.ReconcileAt(ctx, projectioncontract.CampaignImport, campaignID, rev1, []message.Triple{
		{Subject: campaignID, Predicate: vocabulary.CampaignImportCompleted.String(), Object: firstInstant, Source: "writer-a", Timestamp: at, Confidence: 1, Context: campaignID},
	}); err != nil {
		t.Fatalf("writer-a ReconcileAt(%d): %v", rev1, err)
	}

	// Writer B uses stale rev1 and must be refused with MutationRevisionConflict.
	_, staleErr := store.ReconcileAt(ctx, projectioncontract.CampaignImport, campaignID, rev1, []message.Triple{
		{Subject: campaignID, Predicate: vocabulary.CampaignImportCompleted.String(), Object: "2026-12-07T12:00:99Z", Source: "writer-b", Timestamp: at, Confidence: 1, Context: campaignID},
	})
	if staleErr == nil {
		t.Fatal("stale ReconcileAt succeeded; expected MutationRevisionConflict")
	}
	var mutationErr *projection.MutationError
	if !errors.As(staleErr, &mutationErr) || mutationErr.Kind != projection.MutationRevisionConflict {
		t.Fatalf("stale error = %v, want wrapped MutationError(MutationRevisionConflict)", staleErr)
	}

	// Confirm Writer A's newer fact survived untouched.
	after, rev2, err := store.GetEntityExact(ctx, campaignID)
	if err != nil {
		t.Fatalf("GetEntityExact after conflict: %v", err)
	}
	if rev2 <= rev1 {
		t.Fatalf("revision did not advance: rev1=%d rev2=%d", rev1, rev2)
	}
	got, ok := after.GetPropertyValue(vocabulary.CampaignImportCompleted.String())
	if !ok || got != firstInstant {
		t.Fatalf("CampaignImportCompleted = (%v, %v), want %q", got, ok, firstInstant)
	}
}

// spec: graph-projection-writes / Every production graph writer declares projection ownership
// spec: mystery-case / Authored mystery case is complete and protected
// spec: world-loading / Protected truth cannot be authored by package rules
func TestIntegrationStore_ProtectedPredicateUnauthorizedWriteRefusedAndFactSurvives(t *testing.T) {
	store, client := startRealSemEngineIngest(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	caseID, err := vocabulary.ComposeEntityID("c360", "dep1", "w2", vocabulary.DomainMystery, string(vocabulary.EntityKindCase), "bellweather-case")
	if err != nil {
		t.Fatalf("compose caseID: %v", err)
	}
	culpritID, err := vocabulary.ComposeEntityID("c360", "dep1", "w2", vocabulary.DomainWorld, string(vocabulary.EntityKindCharacter), "true-culprit")
	if err != nil {
		t.Fatalf("compose culpritID: %v", err)
	}
	forgedID, err := vocabulary.ComposeEntityID("c360", "dep1", "w2", vocabulary.DomainWorld, string(vocabulary.EntityKindCharacter), "forged-culprit")
	if err != nil {
		t.Fatalf("compose forgedID: %v", err)
	}

	seedEntity := &payload.WorldEntity{
		ID:         caseID,
		Kind:       vocabulary.EntityKindCase,
		Template:   payload.TemplateRef{ID: "bellweather-maze", Version: "0.1.0", LocalID: "bellweather-case"},
		RecordedAt: at,
		Facts: []payload.WorldFact{
			{Predicate: vocabulary.WorldEntityName, Object: "Bellweather Maze"},
			{Predicate: vocabulary.CaseSolutionCulprit, Object: culpritID, Reference: true},
		},
	}
	wire, err := json.Marshal(message.NewBaseMessage(seedEntity.Schema(), seedEntity, payload.WorldImportSource))
	if err != nil {
		t.Fatalf("marshal seed WorldEntity: %v", err)
	}
	if err := client.PublishToStream(ctx, "entity.world.import", wire); err != nil {
		t.Fatalf("publish seed WorldEntity: %v", err)
	}

	var seededRev uint64
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		entity, rev, getErr := store.GetEntityExact(ctx, caseID)
		if getErr == nil && entity != nil {
			seededRev = rev
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if seededRev == 0 {
		t.Fatalf("seeded case entity %s did not materialize in real graph-ingest", caseID)
	}

	// Attempt an unauthorized write to protected CaseSolutionCulprit through a
	// contract that does not own it; real graph-ingest/projection must refuse it.
	_, err = store.ReconcileAt(ctx, projectioncontract.CaseLifecycleReceipt, caseID, seededRev, []message.Triple{
		{Subject: caseID, Predicate: vocabulary.CaseSolutionCulprit.String(), Object: forgedID, Source: "unauthorized", Timestamp: at, Confidence: 1, Context: caseID},
	})
	if err == nil {
		t.Fatal("unauthorized write to protected predicate case.solution.culprit succeeded")
	}

	// Verify the protected fact survived intact in real ENTITY_STATES.
	after, _, err := store.GetEntityExact(ctx, caseID)
	if err != nil {
		t.Fatalf("GetEntityExact after refused write: %v", err)
	}
	got, ok := after.GetPropertyValue(vocabulary.CaseSolutionCulprit.String())
	if !ok || got != culpritID {
		t.Fatalf("protected predicate %s = (%v, %v), want %q to survive intact",
			vocabulary.CaseSolutionCulprit, got, ok, culpritID)
	}
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestIntegrationStore_EmptyClearSourceChangeAndSiblingPreservationAgainstRealSemEngineIngest(t *testing.T) {
	store, _ := startRealSemEngineIngest(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	campaignID, err := vocabulary.ComposeEntityID("c360", "dep1", "w3", vocabulary.DomainEngine, "campaign", "main")
	if err != nil {
		t.Fatalf("compose campaignID: %v", err)
	}
	birth := &graph.EntityState{
		ID:          campaignID,
		MessageType: message.Type{Domain: payload.Domain, Category: payload.CategoryCampaignEntity, Version: payload.SchemaVersion},
		UpdatedAt:   at,
		Triples: []message.Triple{
			{Subject: campaignID, Predicate: vocabulary.CampaignSeedValue.String(), Object: "0011223344556677", Source: "campaign-instantiation", Timestamp: at, Confidence: 1, Context: campaignID},
			{Subject: campaignID, Predicate: vocabulary.CampaignTemplateID.String(), Object: "starter", Source: "campaign-instantiation", Timestamp: at, Confidence: 1, Context: campaignID},
			{Subject: campaignID, Predicate: vocabulary.CampaignExperiencePersonaPack.String(), Object: "voices", Source: "campaign-instantiation", Timestamp: at, Confidence: 1, Context: campaignID},
			{Subject: campaignID, Predicate: vocabulary.CampaignExperienceMechanicsPack.String(), Object: "core-rules", Source: "campaign-instantiation", Timestamp: at, Confidence: 1, Context: campaignID},
		},
	}
	if _, err := store.CreateEntity(ctx, projectioncontract.CampaignBirthContract, birth); err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	// Write CampaignImport from writer-a.
	firstInstant := "2026-12-07T12:00:01Z"
	if _, err := store.Reconcile(ctx, projectioncontract.CampaignImport, campaignID, []message.Triple{
		{Subject: campaignID, Predicate: vocabulary.CampaignImportCompleted.String(), Object: firstInstant, Source: "writer-a", Timestamp: at, Confidence: 1, Context: campaignID},
	}); err != nil {
		t.Fatalf("Reconcile writer-a: %v", err)
	}

	// Cross-source replacement from writer-b while writer-a owns the group must fail closed
	// on both Reconcile and ReconcileAt without leaving mixed sources behind.
	_, currentRev, err := store.GetEntityExact(ctx, campaignID)
	if err != nil {
		t.Fatalf("GetEntityExact: %v", err)
	}
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{
			name: "Reconcile cross-source",
			call: func() error {
				_, err := store.Reconcile(ctx, projectioncontract.CampaignImport, campaignID, []message.Triple{
					{Subject: campaignID, Predicate: vocabulary.CampaignImportCompleted.String(), Object: "2026-12-07T12:00:02Z", Source: "writer-b", Timestamp: at, Confidence: 1, Context: campaignID},
				})
				return err
			},
		},
		{
			name: "ReconcileAt cross-source",
			call: func() error {
				_, err := store.ReconcileAt(ctx, projectioncontract.CampaignImport, campaignID, currentRev, []message.Triple{
					{Subject: campaignID, Predicate: vocabulary.CampaignImportCompleted.String(), Object: "2026-12-07T12:00:02Z", Source: "writer-b", Timestamp: at, Confidence: 1, Context: campaignID},
				})
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			var mutationErr *projection.MutationError
			if !errors.As(err, &mutationErr) || mutationErr.Kind != projection.MutationInvalid || mutationErr.Commit != projection.CommitNotCommitted {
				t.Fatalf("cross-source err = %v, want MutationInvalid/CommitNotCommitted", err)
			}
		})
	}

	// Empty clear via Reconcile must actually remove writer-a's fact while preserving siblings.
	if _, err := store.Reconcile(ctx, projectioncontract.CampaignImport, campaignID, nil); err != nil {
		t.Fatalf("Reconcile empty clear: %v", err)
	}
	afterClear, _, err := store.GetEntityExact(ctx, campaignID)
	if err != nil {
		t.Fatalf("GetEntityExact after clear: %v", err)
	}
	if val, ok := afterClear.GetPropertyValue(vocabulary.CampaignImportCompleted.String()); ok {
		t.Fatalf("empty clear returned success but authority retained %v", val)
	}
	if seed, ok := afterClear.GetPropertyValue(vocabulary.CampaignSeedValue.String()); !ok || seed != "0011223344556677" {
		t.Fatalf("sibling campaign.seed.value = (%v, %v), want untouched 0011223344556677", seed, ok)
	}

	// Once cleared, writer-b may own the group, and ReconcileAt(nil) clears it cleanly too.
	secondInstant := "2026-12-07T12:00:03Z"
	if _, err := store.Reconcile(ctx, projectioncontract.CampaignImport, campaignID, []message.Triple{
		{Subject: campaignID, Predicate: vocabulary.CampaignImportCompleted.String(), Object: secondInstant, Source: "writer-b", Timestamp: at, Confidence: 1, Context: campaignID},
	}); err != nil {
		t.Fatalf("Reconcile writer-b after clear: %v", err)
	}
	_, revB, err := store.GetEntityExact(ctx, campaignID)
	if err != nil {
		t.Fatalf("GetEntityExact writer-b: %v", err)
	}
	if _, err := store.ReconcileAt(ctx, projectioncontract.CampaignImport, campaignID, revB, nil); err != nil {
		t.Fatalf("ReconcileAt empty clear: %v", err)
	}
	afterClearB, _, err := store.GetEntityExact(ctx, campaignID)
	if err != nil {
		t.Fatalf("GetEntityExact after ReconcileAt clear: %v", err)
	}
	if val, ok := afterClearB.GetPropertyValue(vocabulary.CampaignImportCompleted.String()); ok {
		t.Fatalf("ReconcileAt empty clear returned success but authority retained %v", val)
	}
	if tmpl, ok := afterClearB.GetPropertyValue(vocabulary.CampaignTemplateID.String()); !ok || tmpl != "starter" {
		t.Fatalf("sibling campaign.template.id = (%v, %v), want untouched starter", tmpl, ok)
	}
}

type oneShotFailReadClient struct {
	inner           graphio.MutationClient
	failNextReadErr error
	reconcileCalls  int
}

func (c *oneShotFailReadClient) Create(ctx context.Context, m projection.CreateMutation) (projection.MutationReceipt, error) {
	return c.inner.Create(ctx, m)
}

func (c *oneShotFailReadClient) Reconcile(ctx context.Context, m projection.ReconcileMutation) (projection.MutationReceipt, error) {
	c.reconcileCalls++
	return c.inner.Reconcile(ctx, m)
}

func (c *oneShotFailReadClient) ReadAuthoritative(ctx context.Context, id string) (*graph.ExactEntity, error) {
	if c.failNextReadErr != nil {
		err := c.failNextReadErr
		c.failNextReadErr = nil
		return nil, err
	}
	return c.inner.ReadAuthoritative(ctx, id)
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestIntegrationStore_PreliminaryReadFailureAndIntegerRollAgainstRealSemEngineIngest(t *testing.T) {
	store, client := startRealSemEngineIngest(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	turnID, err := vocabulary.ComposeEntityID("c360", "dep1", "w4", vocabulary.DomainEngine, "turn", "t1")
	if err != nil {
		t.Fatalf("compose turnID: %v", err)
	}
	playerID, err := vocabulary.ComposeEntityID("c360", "dep1", "w4", vocabulary.DomainWorld, "player", "p1")
	if err != nil {
		t.Fatalf("compose playerID: %v", err)
	}
	sceneID, err := vocabulary.ComposeEntityID("c360", "dep1", "w4", vocabulary.DomainWorld, "scene", "s1")
	if err != nil {
		t.Fatalf("compose sceneID: %v", err)
	}
	birth := &graph.EntityState{
		ID:          turnID,
		MessageType: message.Type{Domain: payload.Domain, Category: payload.CategoryTurnState, Version: payload.SchemaVersion},
		UpdatedAt:   at,
		Triples: []message.Triple{
			{Subject: turnID, Predicate: vocabulary.TurnPhaseCurrent.String(), Object: string(vocabulary.PhaseResolving), Source: "turn-stage", Timestamp: at, Confidence: 1, Context: turnID},
			{Subject: turnID, Predicate: vocabulary.TurnActionPlayer.String(), Object: playerID, Source: "turn-stage", Timestamp: at, Confidence: 1, Context: turnID},
			{Subject: turnID, Predicate: vocabulary.TurnActionScene.String(), Object: sceneID, Source: "turn-stage", Timestamp: at, Confidence: 1, Context: turnID},
			{Subject: turnID, Predicate: vocabulary.TurnActionRef.String(), Object: "obj://TEST/action-t1", Source: "turn-stage", Timestamp: at, Confidence: 1, Context: turnID},
		},
	}
	if _, err := store.CreateEntity(ctx, projectioncontract.TurnBirthContract, birth); err != nil {
		t.Fatalf("CreateEntity turn: %v", err)
	}

	// Reconciling Go int(7) on turn.roll.total must pass receipt verification against
	// real SemEngine JSON readback (float64(7)).
	rollTriples := func(total int, source string) []message.Triple {
		return []message.Triple{
			{Subject: turnID, Predicate: vocabulary.TurnRollBand.String(), Object: "partial", Source: source, Timestamp: at, Confidence: 1, Context: turnID},
			{Subject: turnID, Predicate: vocabulary.TurnRollTotal.String(), Object: total, Source: source, Timestamp: at, Confidence: 1, Context: turnID},
			{Subject: turnID, Predicate: vocabulary.TurnRollRef.String(), Object: "obj://TEST/roll-t1", Source: source, Timestamp: at, Confidence: 1, Context: turnID},
		}
	}
	if _, err := store.Reconcile(ctx, projectioncontract.TurnRoll, turnID, rollTriples(7, "writer-a")); err != nil {
		t.Fatalf("Reconcile integer roll 7: %v", err)
	}
	afterRoll, revAfterRoll, err := store.GetEntityExact(ctx, turnID)
	if err != nil {
		t.Fatalf("GetEntityExact after roll 7: %v", err)
	}
	if got, ok := afterRoll.GetPropertyValue(vocabulary.TurnRollTotal.String()); !ok || got != float64(7) {
		t.Fatalf("turn.roll.total = (%#v, %v), want float64(7)", got, ok)
	}

	// Inject a one-shot preliminary read failure (context.DeadlineExceeded) on both
	// Reconcile and ReconcileAt with a forbidden cross-source write from writer-b.
	// Neither call may send a mutation or modify authority state.
	realMutations, err := projection.NewMutationClient(projection.MutationClientConfig{
		NATS: client, Contracts: projectioncontract.Contracts(), Timeout: graphio.DefaultTimeout,
	})
	if err != nil {
		t.Fatalf("NewMutationClient: %v", err)
	}
	for _, tc := range []struct {
		name string
		rev  uint64
	}{
		{name: "Reconcile", rev: 0},
		{name: "ReconcileAt", rev: revAfterRoll},
	} {
		t.Run("one-shot read failure/"+tc.name, func(t *testing.T) {
			wrapped := &oneShotFailReadClient{inner: realMutations, failNextReadErr: context.DeadlineExceeded}
			failingStore, err := graphio.NewStoreWithMutationClient(client, wrapped)
			if err != nil {
				t.Fatalf("NewStoreWithMutationClient: %v", err)
			}
			_, err = failingStore.ReconcileAt(ctx, projectioncontract.TurnRoll, turnID, tc.rev, rollTriples(9, "writer-b"))
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want context.DeadlineExceeded", err)
			}
			if wrapped.reconcileCalls != 0 {
				t.Fatalf("sent %d mutations after failed preliminary read, want 0", wrapped.reconcileCalls)
			}
			still, revStill, err := store.GetEntityExact(ctx, turnID)
			if err != nil {
				t.Fatalf("GetEntityExact after failed read: %v", err)
			}
			if revStill != revAfterRoll {
				t.Fatalf("revision changed from %d to %d after failed preliminary read", revAfterRoll, revStill)
			}
			if got, ok := still.GetPropertyValue(vocabulary.TurnRollTotal.String()); !ok || got != float64(7) {
				t.Fatalf("turn.roll.total = (%#v, %v), want unchanged float64(7)", got, ok)
			}
		})
	}
}
