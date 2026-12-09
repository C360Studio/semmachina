package boot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/projection"
	graphindex "github.com/c360studio/semengine/processor/graph-index"
	graphingest "github.com/c360studio/semengine/processor/graph-ingest"
	"github.com/c360studio/semengine/storage"
)

func TestGraphComponentConfigsCarryValidCanonicalDefaultsAcrossJSON(t *testing.T) {
	configs, err := graphComponentConfigs()
	if err != nil {
		t.Fatalf("graphComponentConfigs: %v", err)
	}
	if len(configs) != 2 {
		t.Fatalf("graph component configs = %d, want graph-ingest and graph-index", len(configs))
	}

	ingestWire := configs["graph-ingest"].Config
	if len(ingestWire) == 0 || string(ingestWire) == "null" {
		t.Fatalf("graph-ingest config = %q; null loses its required port declarations", ingestWire)
	}
	var ingest graphingest.Config
	if err := json.Unmarshal(ingestWire, &ingest); err != nil {
		t.Fatalf("decode graph-ingest defaults: %v", err)
	}
	if err := ingest.Validate(); err != nil {
		t.Fatalf("graph-ingest defaults are not admissible: %v", err)
	}
	if ingest.Ports == nil || len(ingest.Ports.Inputs) != 2 || len(ingest.Ports.Outputs) != 0 {
		t.Fatalf("graph-ingest ports = %#v, want entity stream + canonical mutation input and no ports.outputs (owned buckets via DeclarePorts)",
			ingest.Ports)
	}

	indexWire := configs["graph-index"].Config
	if len(indexWire) == 0 || string(indexWire) == "null" {
		t.Fatalf("graph-index config = %q; defaults must be explicit at the composition boundary", indexWire)
	}
	var index graphindex.Config
	if err := json.Unmarshal(indexWire, &index); err != nil {
		t.Fatalf("decode graph-index defaults: %v", err)
	}
	if err := index.Validate(); err != nil {
		t.Fatalf("graph-index defaults are not admissible: %v", err)
	}
	if index.Ports == nil || len(index.Ports.Inputs) != 1 || len(index.Ports.Outputs) != 0 {
		t.Fatalf("graph-index ports = %#v, want entity-state input and no ports.outputs (owned buckets via DeclarePorts)", index.Ports)
	}
}

type manifestComponent struct {
	inputs  []component.Port
	outputs []component.Port
}

func (c *manifestComponent) InputPorts() []component.Port  { return c.inputs }
func (c *manifestComponent) OutputPorts() []component.Port { return c.outputs }
func (*manifestComponent) Health() component.HealthStatus  { return component.HealthStatus{} }
func (*manifestComponent) DataFlow() component.FlowMetrics { return component.FlowMetrics{} }

type manifestStorage struct{ manifestComponent }

func (*manifestStorage) ProvidedStores() map[string]storage.StreamableStore { return nil }

type journalManager struct {
	name     string
	journal  *[]string
	startErr error
	stopErr  error
}

type journalShutdownClient struct {
	journal *[]string
}

func (c *journalShutdownClient) StopAllConsumers() {
	*c.journal = append(*c.journal, "stop-all-consumers")
}

func (c *journalShutdownClient) Close(context.Context) error {
	*c.journal = append(*c.journal, "close-client")
	return nil
}

func (m *journalManager) Start(context.Context) error {
	*m.journal = append(*m.journal, "start:"+m.name)
	return m.startErr
}

func (m *journalManager) Stop(context.Context) error {
	*m.journal = append(*m.journal, "stop:"+m.name)
	return m.stopErr
}

func manifestMutationPort(t *testing.T, direction component.Direction, required bool) component.Port {
	t.Helper()
	port, err := (component.PortDefinition{
		Name: "graph_mutations", Required: required,
		Config: component.NATSRequestPort{Subject: "graph.mutation.>", Interface: &component.InterfaceContract{
			Type: "semengine.graph.mutation", Version: "v1",
		}},
	}).Resolve(direction)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestValidateUnionComponentsAcceptsOneCanonicalMutationAndStorageProvider(t *testing.T) {
	err := validateUnionComponents(
		map[string]component.Discoverable{
			"graph-ingest": &manifestComponent{inputs: []component.Port{
				manifestMutationPort(t, component.DirectionInput, true),
			}},
		},
		map[string]component.Discoverable{
			"rule": &manifestComponent{outputs: []component.Port{
				manifestMutationPort(t, component.DirectionOutput, true),
			}},
			"objectstore": &manifestStorage{},
		},
	)
	if err != nil {
		t.Fatalf("validateUnionComponents: %v", err)
	}
}

func TestValidateUnionComponentsFailsBeforeActivationOnInvalidTopology(t *testing.T) {
	for _, tc := range []struct {
		name   string
		groups []map[string]component.Discoverable
	}{
		{name: "no mutation provider", groups: []map[string]component.Discoverable{{
			"rule":        &manifestComponent{outputs: []component.Port{manifestMutationPort(t, component.DirectionOutput, true)}},
			"objectstore": &manifestStorage{},
		}}},
		{name: "two mutation providers", groups: []map[string]component.Discoverable{{
			"graph-a":     &manifestComponent{inputs: []component.Port{manifestMutationPort(t, component.DirectionInput, true)}},
			"objectstore": &manifestStorage{},
		}, {
			"graph-b": &manifestComponent{inputs: []component.Port{manifestMutationPort(t, component.DirectionInput, true)}},
		}}},
		{name: "no storage provider", groups: []map[string]component.Discoverable{{
			"graph": &manifestComponent{inputs: []component.Port{manifestMutationPort(t, component.DirectionInput, true)}},
		}}},
		{name: "duplicate instance", groups: []map[string]component.Discoverable{{
			"graph":       &manifestComponent{inputs: []component.Port{manifestMutationPort(t, component.DirectionInput, true)}},
			"objectstore": &manifestStorage{},
		}, {"graph": &manifestComponent{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateUnionComponents(tc.groups...); err == nil {
				t.Fatal("invalid union manifest was accepted")
			}
		})
	}
}

func TestComponentManagersStopInStrictReverseActivationOrder(t *testing.T) {
	journal := []string{}
	engine := &Engine{cfg: Config{StopTimeout: time.Second}}
	for _, name := range []string{"graph", "agentic", "rule"} {
		manager := &journalManager{name: name, journal: &journal}
		if err := engine.activateManager(t.Context(), name, manager, nil); err != nil {
			t.Fatalf("activate %s manager: %v", name, err)
		}
	}
	engine.stopComponents()
	want := []string{
		"start:graph", "start:agentic", "start:rule",
		"stop:rule", "stop:agentic", "stop:graph",
	}
	if !slices.Equal(journal, want) {
		t.Fatalf("lifecycle journal = %v, want %v", journal, want)
	}
	engine.stopComponents()
	if !slices.Equal(journal, want) {
		t.Fatalf("idempotent stop changed journal: %v", journal)
	}
}

func TestEngineStopLetsManagersReleaseOwnedConsumersBeforeGlobalClientShutdown(t *testing.T) {
	journal := []string{}
	engine := &Engine{
		cfg:            Config{StopTimeout: time.Second},
		shutdownClient: &journalShutdownClient{journal: &journal},
	}
	for _, name := range []string{"graph", "agentic", "rule"} {
		manager := &journalManager{name: name, journal: &journal}
		if err := engine.activateManager(t.Context(), name, manager, nil); err != nil {
			t.Fatalf("activate %s manager: %v", name, err)
		}
	}

	engine.Stop()

	want := []string{
		"start:graph", "start:agentic", "start:rule",
		"stop:rule", "stop:agentic", "stop:graph",
		"stop-all-consumers", "close-client",
	}
	if !slices.Equal(journal, want) {
		t.Fatalf("shutdown journal = %v, want %v", journal, want)
	}
	engine.Stop()
	if !slices.Equal(journal, want) {
		t.Fatalf("idempotent stop changed journal: %v", journal)
	}
}

func TestComponentManagerStartFailureUnwindsPartiallyStartedBarrierFirst(t *testing.T) {
	journal := []string{}
	engine := &Engine{cfg: Config{StopTimeout: time.Second}}
	graphManager := &journalManager{name: "graph", journal: &journal}
	agenticManager := &journalManager{name: "agentic", journal: &journal}
	ruleManager := &journalManager{name: "rule", journal: &journal, startErr: errors.New("injected start failure")}
	for _, entry := range []struct {
		name    string
		manager *journalManager
	}{{"graph", graphManager}, {"agentic", agenticManager}} {
		if err := engine.activateManager(t.Context(), entry.name, entry.manager, nil); err != nil {
			t.Fatalf("activate %s manager: %v", entry.name, err)
		}
	}
	if err := engine.activateManager(t.Context(), "rule", ruleManager, nil); err == nil {
		t.Fatal("rule manager start failure was accepted")
	}
	engine.stopComponents()
	want := []string{"start:graph", "start:agentic", "start:rule", "stop:rule", "stop:agentic", "stop:graph"}
	if !slices.Equal(journal, want) {
		t.Fatalf("partial-start lifecycle journal = %v, want %v", journal, want)
	}
}

func TestPostStartVerificationFailureStillTransfersCleanupOwnership(t *testing.T) {
	journal := []string{}
	engine := &Engine{cfg: Config{StopTimeout: time.Second}}
	manager := &journalManager{name: "graph", journal: &journal}
	err := engine.activateManager(t.Context(), "graph", manager, func() error {
		return fmt.Errorf("injected verification failure")
	})
	if err == nil {
		t.Fatal("post-start verification failure was accepted")
	}
	engine.stopComponents()
	want := []string{"start:graph", "stop:graph"}
	if !slices.Equal(journal, want) {
		t.Fatalf("verification-failure lifecycle journal = %v, want %v", journal, want)
	}
}

type fakeRuleMutationClient struct {
	entity      *graph.EntityState
	rev         uint64
	readErr     error
	reconciles  []projection.ReconcileMutation
	onReconcile func(req projection.ReconcileMutation) (projection.MutationReceipt, error)
}

func (f *fakeRuleMutationClient) ReadAuthoritative(_ context.Context, _ string) (*graph.ExactEntity, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return &graph.ExactEntity{Entity: f.entity.Clone(), KVRevision: f.rev}, nil
}

func (f *fakeRuleMutationClient) Reconcile(_ context.Context, req projection.ReconcileMutation) (projection.MutationReceipt, error) {
	f.reconciles = append(f.reconciles, req)
	if f.onReconcile != nil {
		return f.onReconcile(req)
	}
	if req.ExpectedRevision != f.rev {
		return projection.MutationReceipt{}, &projection.MutationError{
			Operation: projection.MutationOperationReconcile,
			Kind:      projection.MutationRevisionConflict,
			Commit:    projection.CommitNotCommitted,
			Err:       fmt.Errorf("revision mismatch: expected %d, current %d", req.ExpectedRevision, f.rev),
		}
	}
	// Apply source-scoped reconcile semantics matching SemEngine graph-ingest.
	var kept []message.Triple
	for _, triple := range f.entity.Triples {
		if triple.Predicate == "world.relation.hostile_to" && triple.Source == req.Metadata.Source {
			continue
		}
		kept = append(kept, triple)
	}
	for _, desired := range req.Desired {
		if desired.Source == "" {
			desired.Source = req.Metadata.Source
		}
		if desired.Context == "" {
			desired.Context = req.Metadata.RequestID
		}
		if desired.Timestamp.IsZero() {
			desired.Timestamp = req.Metadata.Timestamp
		}
		kept = append(kept, desired)
	}
	f.entity.Triples = kept
	f.rev++
	return projection.MutationReceipt{Entity: f.entity.Clone(), KVRevision: f.rev}, nil
}

// spec: world-loading / World rules may not author the turn loop, dispatch personas, or write engine state
func TestCrossSourceRuleReconciler_MixedClearReadFailureAndInterleavedForeignWrite(t *testing.T) {
	const (
		entityID  = "c360.local.w1.world.character.rook"
		predicate = "world.relation.hostile_to"
		contract  = "mechanics-default"
		group     = "predicate_world_relation_hostile_to"
	)
	contracts := []projection.Contract{{
		Name: contract,
		Groups: []projection.PredicateGroup{{
			Name: group, Mode: projection.ModeReconcile, Predicates: []string{predicate},
		}},
	}}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	t.Run("mixed-source clear removes both rule-sourced and world-import-sourced values", func(t *testing.T) {
		client := &fakeRuleMutationClient{
			rev: 5,
			entity: &graph.EntityState{
				ID: entityID,
				Triples: []message.Triple{
					{Subject: entityID, Predicate: predicate, Object: "c360.local.w1.world.character.hollis", Source: "world-import", Timestamp: now},
					{Subject: entityID, Predicate: predicate, Object: "c360.local.w1.world.character.warden", Source: "rule-pack", Timestamp: now},
				},
			},
		}
		rec := &crossSourceRuleReconciler{client: client, contracts: indexContractPredicates(contracts)}
		receipt, err := rec.Reconcile(t.Context(), projection.ReconcileMutation{
			Contract: contract, Group: group, EntityID: entityID, Desired: nil,
			Metadata: projection.MutationMetadata{Source: "rule-pack", Timestamp: now},
		})
		if err != nil {
			t.Fatalf("mixed-source clear failed: %v", err)
		}
		if len(client.reconciles) != 2 {
			t.Fatalf("reconciles = %d, want 2 (one per resident source including rule-pack)", len(client.reconciles))
		}
		for _, triple := range receipt.Entity.Triples {
			if triple.Predicate == predicate {
				t.Fatalf("cleared predicate still resident: %+v", triple)
			}
		}
	})

	t.Run("failed preliminary read propagates error without writing", func(t *testing.T) {
		readErr := errors.New("authority unavailable")
		client := &fakeRuleMutationClient{readErr: readErr}
		rec := &crossSourceRuleReconciler{client: client, contracts: indexContractPredicates(contracts)}
		_, err := rec.Reconcile(t.Context(), projection.ReconcileMutation{
			Contract: contract, Group: group, EntityID: entityID, Desired: nil,
			Metadata: projection.MutationMetadata{Source: "rule-pack", Timestamp: now},
		})
		if !errors.Is(err, readErr) {
			t.Fatalf("err = %v, want %v", err, readErr)
		}
		if len(client.reconciles) != 0 {
			t.Fatalf("sent %d reconciles after failed preliminary read, want 0", len(client.reconciles))
		}
	})

	t.Run("interleaved foreign write on no-foreign fast path fails closed via CAS fence", func(t *testing.T) {
		client := &fakeRuleMutationClient{
			rev: 10,
			entity: &graph.EntityState{
				ID: entityID,
				Triples: []message.Triple{
					{Subject: entityID, Predicate: predicate, Object: "c360.local.w1.world.character.warden", Source: "rule-pack", Timestamp: now},
				},
			},
		}
		client.onReconcile = func(req projection.ReconcileMutation) (projection.MutationReceipt, error) {
			if req.ExpectedRevision != 10 {
				t.Fatalf("ExpectedRevision = %d, want 10 (fenced from planning read)", req.ExpectedRevision)
			}
			// Simulate concurrent foreign write bumping rev from 10 to 11.
			client.rev = 11
			return projection.MutationReceipt{}, &projection.MutationError{
				Operation: projection.MutationOperationReconcile,
				Kind:      projection.MutationRevisionConflict,
				Commit:    projection.CommitNotCommitted,
				Err:       errors.New("revision mismatch: expected 10, current 11"),
			}
		}
		rec := &crossSourceRuleReconciler{client: client, contracts: indexContractPredicates(contracts)}
		_, err := rec.Reconcile(t.Context(), projection.ReconcileMutation{
			Contract: contract, Group: group, EntityID: entityID,
			Desired: []message.Triple{{
				Subject: entityID, Predicate: predicate, Object: "c360.local.w1.world.character.hollis", Source: "rule-pack", Timestamp: now,
			}},
			Metadata: projection.MutationMetadata{Source: "rule-pack", Timestamp: now},
		})
		var mutationErr *projection.MutationError
		if !errors.As(err, &mutationErr) || mutationErr.Kind != projection.MutationRevisionConflict {
			t.Fatalf("err = %v, want MutationRevisionConflict", err)
		}
	})

	t.Run("unconverged final receipt is refused", func(t *testing.T) {
		client := &fakeRuleMutationClient{
			rev: 7,
			entity: &graph.EntityState{
				ID: entityID,
				Triples: []message.Triple{
					{Subject: entityID, Predicate: predicate, Object: "c360.local.w1.world.character.hollis", Source: "world-import", Timestamp: now},
				},
			},
		}
		client.onReconcile = func(_ projection.ReconcileMutation) (projection.MutationReceipt, error) {
			// Server unexpectedly retains the triple despite empty desired.
			return projection.MutationReceipt{Entity: client.entity.Clone(), KVRevision: 8}, nil
		}
		rec := &crossSourceRuleReconciler{client: client, contracts: indexContractPredicates(contracts)}
		if _, err := rec.Reconcile(t.Context(), projection.ReconcileMutation{
			Contract: contract, Group: group, EntityID: entityID, Desired: nil,
			Metadata: projection.MutationMetadata{Source: "rule-pack", Timestamp: now},
		}); err == nil {
			t.Fatal("accepted unconverged final receipt")
		}
	})

	t.Run("matching nonempty receipt with defaulted metadata succeeds", func(t *testing.T) {
		client := &fakeRuleMutationClient{
			rev:    5,
			entity: &graph.EntityState{ID: entityID},
		}
		rec := &crossSourceRuleReconciler{client: client, contracts: indexContractPredicates(contracts)}
		receipt, err := rec.Reconcile(t.Context(), projection.ReconcileMutation{
			Contract: contract, Group: group, EntityID: entityID,
			Desired: []message.Triple{{
				Subject: entityID, Predicate: predicate, Object: "true", Datatype: "xsd:string",
			}},
			Metadata: projection.MutationMetadata{Source: "rule-pack", RequestID: "req-1", Timestamp: now},
		})
		if err != nil {
			t.Fatalf("matching receipt failed: %v", err)
		}
		if receipt.KVRevision != 6 {
			t.Fatalf("KVRevision = %d, want 6", receipt.KVRevision)
		}
	})

	t.Run("changed-type receipt is refused", func(t *testing.T) {
		client := &fakeRuleMutationClient{
			rev:    5,
			entity: &graph.EntityState{ID: entityID},
		}
		client.onReconcile = func(_ projection.ReconcileMutation) (projection.MutationReceipt, error) {
			return projection.MutationReceipt{
				Entity: &graph.EntityState{
					ID: entityID,
					Triples: []message.Triple{{
						Subject: entityID, Predicate: predicate, Object: true,
						Source: "rule-pack", Context: "req-1", Timestamp: now,
					}},
				},
				KVRevision: 6,
			}, nil
		}
		rec := &crossSourceRuleReconciler{client: client, contracts: indexContractPredicates(contracts)}
		if _, err := rec.Reconcile(t.Context(), projection.ReconcileMutation{
			Contract: contract, Group: group, EntityID: entityID,
			Desired: []message.Triple{{
				Subject: entityID, Predicate: predicate, Object: "true",
			}},
			Metadata: projection.MutationMetadata{Source: "rule-pack", RequestID: "req-1", Timestamp: now},
		}); err == nil {
			t.Fatal("reported success for boolean true when the requested value was the string \"true\"")
		}
	})

	t.Run("changed-metadata receipt is refused", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			datatype string
			context  string
		}{
			{name: "datatype mismatch", datatype: "xsd:boolean", context: "req-1"},
			{name: "context mismatch", datatype: "xsd:string", context: "req-other"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := &fakeRuleMutationClient{
					rev:    5,
					entity: &graph.EntityState{ID: entityID},
				}
				client.onReconcile = func(_ projection.ReconcileMutation) (projection.MutationReceipt, error) {
					return projection.MutationReceipt{
						Entity: &graph.EntityState{
							ID: entityID,
							Triples: []message.Triple{{
								Subject: entityID, Predicate: predicate, Object: "true",
								Datatype: tc.datatype, Source: "rule-pack", Context: tc.context, Timestamp: now,
							}},
						},
						KVRevision: 6,
					}, nil
				}
				rec := &crossSourceRuleReconciler{client: client, contracts: indexContractPredicates(contracts)}
				if _, err := rec.Reconcile(t.Context(), projection.ReconcileMutation{
					Contract: contract, Group: group, EntityID: entityID,
					Desired: []message.Triple{{
						Subject: entityID, Predicate: predicate, Object: "true", Datatype: "xsd:string",
					}},
					Metadata: projection.MutationMetadata{Source: "rule-pack", RequestID: "req-1", Timestamp: now},
				}); err == nil {
					t.Fatalf("accepted receipt with %s", tc.name)
				}
			})
		}
	})
}

type fakeRuleLifecycle struct {
	manifestComponent
	started bool
	stopped bool
}

func (*fakeRuleLifecycle) Initialize() error             { return nil }
func (f *fakeRuleLifecycle) Start(context.Context) error { f.started = true; return nil }
func (f *fakeRuleLifecycle) Stop(context.Context) error  { f.stopped = true; return nil }

// spec: runtime-composition / Activation barriers use registered upstream component managers
func TestRuleComponentBarrier_LifecycleAndReadinessRefusalBeforeStart(t *testing.T) {
	lc := &fakeRuleLifecycle{}
	barrier := &ruleComponentBarrier{discoverable: &manifestComponent{}, lifecycle: lc}
	engine := &Engine{ruleBarrier: barrier}

	if err := engine.checkRuleProcessorStarted(t.Context()); err == nil {
		t.Fatal("checkRuleProcessorStarted succeeded before rule barrier started")
	}
	if err := barrier.Start(t.Context()); err != nil {
		t.Fatalf("rule barrier Start: %v", err)
	}
	if !lc.started || !barrier.isStarted() {
		t.Fatalf("after Start: lc.started=%v barrier.isStarted=%v", lc.started, barrier.isStarted())
	}
	if err := barrier.Stop(t.Context()); err != nil {
		t.Fatalf("rule barrier Stop: %v", err)
	}
	if !lc.stopped || barrier.isStarted() {
		t.Fatalf("after Stop: lc.stopped=%v barrier.isStarted=%v", lc.stopped, barrier.isStarted())
	}
	if err := engine.checkRuleProcessorStarted(t.Context()); err == nil {
		t.Fatal("checkRuleProcessorStarted succeeded after rule barrier stopped")
	}
}
