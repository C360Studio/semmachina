package boot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/composition"
	ssconfig "github.com/c360studio/semengine/config"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/pkg/lifecycle"
	"github.com/c360studio/semengine/pkg/projection"
	graphindex "github.com/c360studio/semengine/processor/graph-index"
	graphingest "github.com/c360studio/semengine/processor/graph-ingest"
	"github.com/c360studio/semengine/processor/rule"
	"github.com/c360studio/semengine/service"
	"github.com/c360studio/semengine/storage/objectstore"
	"github.com/c360studio/semengine/types"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/caseflow"
	"github.com/c360studio/semmachina/internal/chronicler"
	"github.com/c360studio/semmachina/internal/companion"
	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/epistemic"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/scene"
)

const componentConfigVersion = "1.1.0"

func componentConfig(name string, kind types.ComponentType, raw json.RawMessage) types.ComponentConfig {
	return types.ComponentConfig{Type: kind, Name: name, Enabled: true, Config: raw}
}

func marshalComponentConfig(value any) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// prepareComponentBarriers admits every SemEngine framework component before
// the first activation. The Sequence owns ordering between these immutable
// managers; ComponentManager owns lifecycle inside each barrier.
func (e *Engine) prepareComponentBarriers(ctx context.Context) error {
	e.lifecycle = lifecycle.NewManager(e.client, e.log())
	if err := e.lifecycle.Register(caseflow.Workflow()); err != nil {
		return fmt.Errorf("register case lifecycle: %w", err)
	}

	graphConfigs, err := graphComponentConfigs()
	if err != nil {
		return err
	}
	agenticConfigs, err := e.agenticComponentConfigs()
	if err != nil {
		return err
	}
	ruleRaw, err := e.ruleProcessorConfig()
	if err != nil {
		return fmt.Errorf("build the rule processor configuration: %w", err)
	}
	ruleConfigs := ssconfig.ComponentConfigs{
		"rule-processor": componentConfig("rule-processor", types.ComponentTypeProcessor, ruleRaw),
	}

	// Validate the combined manifest offline once via SemEngine's
	// composition.Validate before constructing or starting any barrier.
	if err := e.validateOfflineComposition(graphConfigs, agenticConfigs, ruleConfigs); err != nil {
		return err
	}

	graphRegistry := component.NewRegistry()
	if err := graphingest.Register(graphRegistry); err != nil {
		return fmt.Errorf("register graph-ingest: %w", err)
	}
	if err := graphindex.Register(graphRegistry); err != nil {
		return fmt.Errorf("register graph-index: %w", err)
	}
	graphBarrier, err := e.newComponentManager(ctx, "graph", graphRegistry, graphConfigs)
	if err != nil {
		return err
	}
	e.graphManager = graphBarrier.manager

	e.verdictContract = persona.DefaultVerdictContract()
	e.tools = persona.NewToolRegistry()
	agenticRegistry := component.NewRegistry()
	if err := objectstore.Register(agenticRegistry); err != nil {
		return fmt.Errorf("register objectstore: %w", err)
	}
	agenticBarrier, err := e.newComponentManager(ctx, "agentic", agenticRegistry, agenticConfigs)
	if err != nil {
		return err
	}
	e.agenticManager = agenticBarrier.manager

	managedBackend, err := content.NewManagedBackend(e.client, storeProviderLookup{barrier: agenticBarrier}, e.cfg.ContentBucket)
	if err != nil {
		return err
	}
	artifacts, err := content.NewStore(managedBackend)
	if err != nil {
		return err
	}
	e.contentBackend = managedBackend
	e.content = artifacts
	if err := e.registerAgenticTools(); err != nil {
		return err
	}

	ruleRegistry := component.NewRegistry()
	if err := rule.RegisterWith(ruleRegistry, rule.Extensions{LifecycleManager: e.lifecycle}); err != nil {
		return fmt.Errorf("register rule-processor: %w", err)
	}
	ruleBarrier, err := e.newRuleBarrier(ruleRegistry, ruleConfigs[ruleProcessorComponent])
	if err != nil {
		return err
	}
	e.ruleBarrier = ruleBarrier
	if err := bindRulePackProjection(e.client, ruleBarrier.discoverable); err != nil {
		return err
	}

	return validateUnionManifest(graphBarrier, agenticBarrier, ruleBarrier.asManifestBarrier())
}

func (e *Engine) validateOfflineComposition(
	groups ...ssconfig.ComponentConfigs,
) error {
	catalog := component.NewRegistry()
	if err := graphingest.Register(catalog); err != nil {
		return fmt.Errorf("offline catalog graph-ingest: %w", err)
	}
	if err := graphindex.Register(catalog); err != nil {
		return fmt.Errorf("offline catalog graph-index: %w", err)
	}
	if err := objectstore.Register(catalog); err != nil {
		return fmt.Errorf("offline catalog objectstore: %w", err)
	}
	var ruleErr error
	if e.lifecycle != nil {
		ruleErr = rule.RegisterWith(catalog, rule.Extensions{LifecycleManager: e.lifecycle})
	} else {
		ruleErr = rule.Register(catalog)
	}
	if ruleErr != nil {
		return fmt.Errorf("offline catalog rule-processor: %w", ruleErr)
	}

	combined := make(ssconfig.ComponentConfigs)
	for _, group := range groups {
		for name, entry := range group {
			if _, exists := combined[name]; exists {
				return fmt.Errorf("offline composition: duplicate component instance %q", name)
			}
			combined[name] = entry
		}
	}
	streams := streamDeclarations(e.cfg.Org)
	cfg := &ssconfig.Config{
		Version: componentConfigVersion,
		Platform: ssconfig.PlatformConfig{
			Org: e.cfg.Org, ID: "semmachina-" + e.cfg.WorldNS, Type: "application", Environment: "runtime",
		},
		Streams:         streams.Streams,
		ArchivalStreams: streams.ArchivalStreams,
		Components:      combined,
	}
	result, err := composition.Validate(catalog, cfg)
	if err != nil {
		return fmt.Errorf("offline composition validate: %w", err)
	}
	if len(result.Errors) > 0 {
		msgs := make([]string, 0, len(result.Errors))
		for _, finding := range result.Errors {
			msgs = append(msgs, fmt.Sprintf("%s (%s): %s", finding.Component, finding.Type, finding.Message))
		}
		return fmt.Errorf("offline composition validation failed: %s", strings.Join(msgs, "; "))
	}
	return nil
}

// graphComponentConfigs serializes explicit SemEngine defaults (which omit
// ports.outputs because graph-ingest and graph-index declare owned buckets via
// DeclarePorts).
func graphComponentConfigs() (ssconfig.ComponentConfigs, error) {
	ingestRaw, err := marshalComponentConfig(graphingest.DefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("encode graph-ingest configuration: %w", err)
	}
	indexRaw, err := marshalComponentConfig(graphindex.DefaultConfig())
	if err != nil {
		return nil, fmt.Errorf("encode graph-index configuration: %w", err)
	}
	return ssconfig.ComponentConfigs{
		"graph-ingest": componentConfig("graph-ingest", types.ComponentTypeProcessor, ingestRaw),
		"graph-index":  componentConfig("graph-index", types.ComponentTypeProcessor, indexRaw),
	}, nil
}

type componentBarrier struct {
	manager  *service.ComponentManager
	services *service.Manager
	// Standalone component fallback for the rule barrier, which cannot share a
	// single ComponentManager with graph-ingest without losing boot step ordering
	// between StepGraph, StepWorld, and StepRules (SemEngine's ComponentManager
	// validates graph_mutations providers within its own component set).
	standaloneName string
	standalone     component.Discoverable
}

type ruleComponentBarrier struct {
	discoverable component.Discoverable
	lifecycle    component.LifecycleComponent
	started      atomic.Bool
}

func (b *ruleComponentBarrier) Start(ctx context.Context) error {
	if err := b.lifecycle.Start(ctx); err != nil {
		return err
	}
	b.started.Store(true)
	return nil
}

func (b *ruleComponentBarrier) Stop(ctx context.Context) error {
	b.started.Store(false)
	return b.lifecycle.Stop(ctx)
}

func (b *ruleComponentBarrier) isStarted() bool {
	return b != nil && b.started.Load()
}

func (b *ruleComponentBarrier) asManifestBarrier() componentBarrier {
	return componentBarrier{standaloneName: ruleProcessorComponent, standalone: b.discoverable}
}

func (e *Engine) newRuleBarrier(
	registry *component.Registry,
	cfg types.ComponentConfig,
) (*ruleComponentBarrier, error) {
	created, err := registry.CreateComponent(ruleProcessorComponent, cfg, component.Dependencies{
		NATSClient:      e.client,
		Logger:          e.log(),
		Platform:        types.PlatformMeta{Org: e.cfg.Org, Platform: e.cfg.Platform},
		PayloadRegistry: e.cfg.Registry,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("build rule component: %w", err)
	}
	lc, ok := created.(component.LifecycleComponent)
	if !ok {
		return nil, fmt.Errorf("build rule component: %q is a %T, not a LifecycleComponent", ruleProcessorComponent, created)
	}
	if err := lc.Initialize(); err != nil {
		return nil, fmt.Errorf("initialize rule component: %w", err)
	}
	return &ruleComponentBarrier{discoverable: created, lifecycle: lc}, nil
}

type storeProviderLookup struct {
	barrier componentBarrier
}

func (l storeProviderLookup) Component(name string) component.Discoverable {
	if l.barrier.manager == nil || l.barrier.services == nil {
		return nil
	}
	if _, ok := l.barrier.manager.GetComponentStatus()[name]; !ok {
		return nil
	}
	providers := service.ComponentsImplementing[component.StoreProvider](l.barrier.services)
	if len(providers) != 1 {
		return nil
	}
	discoverable, _ := providers[0].(component.Discoverable)
	return discoverable
}

func bindRulePackProjection(client *natsclient.Client, discoverable component.Discoverable) error {
	if client == nil || discoverable == nil {
		return errors.New("bind rule-pack projection: NATS client and rule processor are required")
	}
	binder, ok := discoverable.(service.ProjectionBinder)
	if !ok {
		return fmt.Errorf("bind rule-pack projection: component %q is a %T, not a projection binder",
			ruleProcessorComponent, discoverable)
	}
	if err := binder.PreflightProjectionMutations(); err != nil {
		return fmt.Errorf("preflight selected mechanics projection: %w", err)
	}
	packID, contracts := binder.ProjectionBindings()
	if len(contracts) == 0 {
		return nil
	}
	reconciler, err := projection.NewMutationClient(projection.MutationClientConfig{
		NATS: client, Contracts: contracts,
	})
	if err != nil {
		return fmt.Errorf("build predicate reconciler for rule pack %q: %w", packID, err)
	}
	wrapped := &crossSourceRuleReconciler{client: reconciler, contracts: indexContractPredicates(contracts)}
	if err := binder.SetPredicateReconciler(wrapped); err != nil {
		return fmt.Errorf("inject predicate reconciler for rule pack %q: %w", packID, err)
	}
	return nil
}

// ruleMutationClient is the narrow authority + reconcile surface needed by
// crossSourceRuleReconciler, making mixed-source clears, read failures, and
// interleaved foreign writes directly testable without a live broker.
type ruleMutationClient interface {
	ReadAuthoritative(ctx context.Context, entityID string) (*graph.ExactEntity, error)
	Reconcile(ctx context.Context, req projection.ReconcileMutation) (projection.MutationReceipt, error)
}

// crossSourceRuleReconciler adapts SemEngine's source-scoped ReconcilePredicates
// for world-mechanics rules whose actions clear or overwrite predicates
// originally seeded by world-import or updated by effect-applier.
type crossSourceRuleReconciler struct {
	client    ruleMutationClient
	contracts map[string]map[string]map[string]struct{}
}

func indexContractPredicates(contracts []projection.Contract) map[string]map[string]map[string]struct{} {
	out := make(map[string]map[string]map[string]struct{}, len(contracts))
	for _, contract := range contracts {
		groups := make(map[string]map[string]struct{}, len(contract.Groups))
		for _, group := range contract.Groups {
			preds := make(map[string]struct{}, len(group.Predicates))
			for _, p := range group.Predicates {
				preds[p] = struct{}{}
			}
			groups[group.Name] = preds
		}
		out[contract.Name] = groups
	}
	return out
}

func (r *crossSourceRuleReconciler) Reconcile(ctx context.Context, req projection.ReconcileMutation) (projection.MutationReceipt, error) {
	preds := r.contracts[req.Contract][req.Group]
	if len(preds) == 0 {
		return r.client.Reconcile(ctx, req)
	}
	exact, err := r.client.ReadAuthoritative(ctx, req.EntityID)
	if err != nil {
		return projection.MutationReceipt{}, err
	}
	if exact == nil || exact.Entity == nil || exact.KVRevision == 0 {
		return projection.MutationReceipt{}, fmt.Errorf("rule reconcile %s/%s on %s: invalid authoritative read",
			req.Contract, req.Group, req.EntityID)
	}

	rev := req.ExpectedRevision
	if rev == 0 {
		rev = exact.KVRevision
	}

	seen := make(map[string]struct{})
	for _, triple := range exact.Entity.Triples {
		if _, ok := preds[triple.Predicate]; !ok || triple.Source == "" {
			continue
		}
		if len(req.Desired) == 0 || triple.Source != req.Metadata.Source {
			seen[triple.Source] = struct{}{}
		}
	}
	sourcesToClear := make([]string, 0, len(seen))
	for src := range seen {
		sourcesToClear = append(sourcesToClear, src)
	}
	slices.Sort(sourcesToClear)

	var receipt projection.MutationReceipt
	if len(req.Desired) > 0 {
		writeReq := req
		writeReq.ExpectedRevision = rev
		receipt, err = r.client.Reconcile(ctx, writeReq)
		if err != nil {
			return projection.MutationReceipt{}, err
		}
		rev = receipt.KVRevision
	} else if len(sourcesToClear) == 0 {
		// Group is already empty across all sources; still issue one fenced
		// reconcile so an interleaved foreign write cannot survive silently.
		clearReq := req
		clearReq.ExpectedRevision = rev
		clearReq.Desired = nil
		receipt, err = r.client.Reconcile(ctx, clearReq)
		if err != nil {
			return projection.MutationReceipt{}, err
		}
		rev = receipt.KVRevision
	}

	for _, src := range sourcesToClear {
		clearReq := req
		clearReq.ExpectedRevision = rev
		clearReq.Desired = nil
		clearReq.Metadata.Source = src
		receipt, err = r.client.Reconcile(ctx, clearReq)
		if err != nil {
			return projection.MutationReceipt{}, err
		}
		rev = receipt.KVRevision
	}

	if receipt.Entity == nil {
		return projection.MutationReceipt{}, fmt.Errorf("rule reconcile %s/%s on %s returned no entity",
			req.Contract, req.Group, req.EntityID)
	}
	if !ruleGroupMatches(receipt.Entity, preds, req.Desired, req.Metadata) {
		return projection.MutationReceipt{}, fmt.Errorf("rule reconcile %s/%s on %s did not converge to desired group",
			req.Contract, req.Group, req.EntityID)
	}
	return receipt, nil
}

func ruleGroupMatches(
	entity *graph.EntityState,
	preds map[string]struct{},
	desired []message.Triple,
	metadata projection.MutationMetadata,
) bool {
	if entity == nil {
		return false
	}
	actual := make([]message.Triple, 0, len(desired))
	for _, triple := range entity.Triples {
		if _, ok := preds[triple.Predicate]; !ok {
			continue
		}
		actual = append(actual, triple)
	}
	want := make([]message.Triple, len(desired))
	for i, triple := range desired {
		if triple.Source == "" {
			triple.Source = metadata.Source
		}
		if triple.Context == "" {
			triple.Context = metadata.RequestID
		}
		if triple.Timestamp.IsZero() {
			triple.Timestamp = metadata.Timestamp
		}
		want[i] = triple
	}
	return canonicalTriplesEqual(actual, want)
}

func canonicalTriplesEqual(resident, desired []message.Triple) bool {
	if len(resident) == 0 && len(desired) == 0 {
		return true
	}
	if len(resident) != len(desired) {
		return false
	}
	encode := func(triples []message.Triple) ([]string, bool) {
		out := make([]string, len(triples))
		for i, tr := range triples {
			normalized := tr
			normalized.Timestamp = tr.Timestamp.UTC()
			if tr.ExpiresAt != nil {
				exp := tr.ExpiresAt.UTC()
				normalized.ExpiresAt = &exp
			}
			raw, err := json.Marshal(normalized)
			if err != nil {
				return nil, false
			}
			out[i] = string(raw)
		}
		slices.Sort(out)
		return out, true
	}
	left, okL := encode(resident)
	right, okR := encode(desired)
	return okL && okR && slices.Equal(left, right)
}

func ensureOperatorPlatformIdentity(ctx context.Context, client *natsclient.Client, org, platformID string) error {
	bucketName, err := ssconfig.BucketName(org, platformID)
	if err != nil {
		return fmt.Errorf("name config bucket: %w", err)
	}
	kv, err := client.CreateKeyValueBucket(ctx, jetstream.KeyValueConfig{
		Bucket:      bucketName,
		Description: "SemMachina platform configuration and authority identity",
		History:     10,
	})
	if err != nil {
		return fmt.Errorf("open config bucket %s: %w", bucketName, err)
	}
	raw, err := json.Marshal(struct {
		Org  string `json:"org"`
		Stem string `json:"stem"`
		ID   string `json:"id"`
	}{Org: org, Stem: platformID, ID: platformID})
	if err != nil {
		return err
	}
	if _, err := kv.Create(ctx, "platform_identity", raw); err != nil && !errors.Is(err, jetstream.ErrKeyExists) {
		return fmt.Errorf("seed platform_identity in %s: %w", bucketName, err)
	}
	return nil
}

func (e *Engine) newComponentManager(
	ctx context.Context,
	barrier string,
	registry *component.Registry,
	components ssconfig.ComponentConfigs,
) (componentBarrier, error) {
	streams := streamDeclarations(e.cfg.Org)
	platformID := "semmachina-" + e.cfg.WorldNS + "-" + barrier
	if barrier == "graph" {
		// Pin the graph barrier's authority identity to the resolved Config.Platform
		// via SemEngine's documented operator platform-identity record so
		// graph-ingest accepts this deployment's <org>.<platform>.<world_ns>.*
		// entities without minting a random suffix.
		platformID = e.cfg.Platform
		if err := ensureOperatorPlatformIdentity(ctx, e.client, e.cfg.Org, platformID); err != nil {
			return componentBarrier{}, fmt.Errorf("pin %s platform identity: %w", barrier, err)
		}
	}
	cfg := &ssconfig.Config{
		Version: componentConfigVersion,
		Platform: ssconfig.PlatformConfig{
			Org: e.cfg.Org, ID: platformID, Type: "application", Environment: "runtime",
		},
		Streams:         streams.Streams,
		ArchivalStreams: streams.ArchivalStreams,
		Components:      components,
	}
	managerConfig, err := ssconfig.NewConfigManager(cfg, e.client, e.log())
	if err != nil {
		return componentBarrier{}, fmt.Errorf("build %s component config manager: %w", barrier, err)
	}
	if err := managerConfig.Start(ctx); err != nil {
		return componentBarrier{}, fmt.Errorf("start %s component config manager: %w", barrier, err)
	}
	e.configManagers = append(e.configManagers, managerConfig)
	platformCfg := managerConfig.GetConfig().Get().Platform
	constructed, err := service.NewComponentManager(nil, &service.Dependencies{
		NATSClient: e.client, Logger: e.log(),
		Platform: types.PlatformMeta{Org: platformCfg.Org, Platform: platformCfg.ID},
		Manager:  managerConfig, ComponentRegistry: registry,
		PayloadRegistry: e.cfg.Registry,
	})
	if err != nil {
		return componentBarrier{}, fmt.Errorf("build %s component manager: %w", barrier, err)
	}
	manager, ok := constructed.(*service.ComponentManager)
	if !ok {
		return componentBarrier{}, fmt.Errorf("build %s component manager: constructor returned %T", barrier, constructed)
	}
	statuses := manager.GetComponentStatus()
	if len(statuses) != len(components) {
		return componentBarrier{}, fmt.Errorf("build %s component manager: admitted %d of %d configured components",
			barrier, len(statuses), len(components))
	}
	for name := range components {
		entry, exists := statuses[name]
		if !exists || entry.State != component.StateInitialized {
			return componentBarrier{}, fmt.Errorf("build %s component manager: component %q was not initialized", barrier, name)
		}
	}
	services := service.NewServiceManager(service.NewServiceRegistry())
	if err := services.RegisterInstance("component-manager", manager); err != nil {
		return componentBarrier{}, fmt.Errorf("register %s component manager on service manager: %w", barrier, err)
	}
	return componentBarrier{manager: manager, services: services}, nil
}

func (e *Engine) startManager(ctx context.Context, name string, manager *service.ComponentManager) error {
	if manager == nil {
		return fmt.Errorf("%s component manager was not prepared", name)
	}
	return e.activateManager(ctx, name, manager, func() error {
		for componentName, status := range manager.GetComponentStatus() {
			if status.State != component.StateStarted {
				return fmt.Errorf("component %q is %s", componentName, status.State)
			}
		}
		return nil
	})
}

func (e *Engine) activateManager(
	ctx context.Context,
	name string,
	manager componentManagerLifecycle,
	verify func() error,
) error {
	if manager == nil {
		return fmt.Errorf("%s component manager was not prepared", name)
	}
	e.managers = append(e.managers, namedManager{name: name, manager: manager})
	if err := manager.Start(ctx); err != nil {
		return fmt.Errorf("start %s component manager: %w", name, err)
	}
	if verify != nil {
		if err := verify(); err != nil {
			return fmt.Errorf("start %s component manager: %w", name, err)
		}
	}
	return nil
}

func (e *Engine) agenticComponentConfigs() (ssconfig.ComponentConfigs, error) {
	storageRaw, err := marshalComponentConfig(struct {
		BucketName string `json:"bucket_name"`
	}{
		BucketName: e.cfg.ContentBucket,
	})
	if err != nil {
		return nil, fmt.Errorf("encode content objectstore configuration: %w", err)
	}

	return ssconfig.ComponentConfigs{
		content.ManagedStorageInstance: componentConfig("objectstore", types.ComponentTypeStorage, storageRaw),
	}, nil
}

func (e *Engine) registerAgenticTools() error {
	if err := persona.RegisterTools(e.tools, e.verdictContract, e.content, e.graph); err != nil {
		return err
	}
	authority, err := companion.NewAuthority(e.graph)
	if err != nil {
		return err
	}
	scope, err := e.epistemicScope()
	if err != nil {
		return err
	}
	assembler, err := scene.NewAssembler(e.graph)
	if err != nil {
		return err
	}
	projector, err := epistemic.NewProjector(assembler, e.graph, scope,
		epistemic.WithCompanionBondValidator(authority))
	if err != nil {
		return err
	}
	executor, err := companion.NewExecutor(e.content, e.graph, authority, projector)
	if err != nil {
		return err
	}
	if err := e.tools.RegisterExecutor(executor); err != nil {
		return fmt.Errorf("register the %s tool: %w", persona.CompanionDecisionToolName, err)
	}
	e.companionExhaust = executor

	chronExporter, err := chronicler.NewExporter(
		e.cfg.ChronicleDir, e.cfg.Org, e.cfg.Platform, e.cfg.WorldNS, e.graph, e.content,
	)
	if err != nil {
		return err
	}
	e.chroniclerExporter = chronExporter
	chronExecutor, err := chronicler.NewExecutor(e.content, e.graph, chronExporter)
	if err != nil {
		return err
	}
	if err := e.tools.RegisterExecutor(chronExecutor); err != nil {
		return fmt.Errorf("register the %s tool: %w", persona.ChroniclerToolName, err)
	}
	return nil
}

// validateUnionManifest validates cross-barrier invariants before the first
// manager starts, retaining exact provider checks that composition.Validate
// does not establish across separate barrier managers.
func validateUnionManifest(barriers ...componentBarrier) error {
	seenNames := make(map[string]string)
	var all []component.Discoverable
	for index, barrier := range barriers {
		if barrier.standalone != nil {
			if previous, duplicate := seenNames[barrier.standaloneName]; duplicate {
				return fmt.Errorf("component %q appears in both %s and manager-%d", barrier.standaloneName, previous, index)
			}
			seenNames[barrier.standaloneName] = fmt.Sprintf("manager-%d", index)
			all = append(all, barrier.standalone)
			continue
		}
		if barrier.manager == nil || barrier.services == nil {
			return fmt.Errorf("component manifest manager %d is nil", index)
		}
		for name := range barrier.manager.GetComponentStatus() {
			if previous, duplicate := seenNames[name]; duplicate {
				return fmt.Errorf("component %q appears in both %s and manager-%d", name, previous, index)
			}
			seenNames[name] = fmt.Sprintf("manager-%d", index)
		}
		all = append(all, service.ComponentsImplementing[component.Discoverable](barrier.services)...)
	}
	return validateUnionDiscoverables(all)
}

func validateUnionComponents(groups ...map[string]component.Discoverable) error {
	seenNames := make(map[string]string)
	var all []component.Discoverable
	for index, group := range groups {
		for name, discoverable := range group {
			if previous, duplicate := seenNames[name]; duplicate {
				return fmt.Errorf("component %q appears in both %s and manager-%d", name, previous, index)
			}
			seenNames[name] = fmt.Sprintf("manager-%d", index)
			all = append(all, discoverable)
		}
	}
	return validateUnionDiscoverables(all)
}

func validateUnionDiscoverables(discoverables []component.Discoverable) error {
	const (
		mutationSubject = "graph.mutation.>"
		mutationType    = "semengine.graph.mutation"
		mutationVersion = "v1"
	)
	providers := 0
	storageProviders := 0
	for index, discoverable := range discoverables {
		if _, ok := discoverable.(component.StoreProvider); ok {
			storageProviders++
		}
		for _, port := range append(append([]component.Port(nil), discoverable.InputPorts()...), discoverable.OutputPorts()...) {
			facts, err := port.Facts()
			if err != nil {
				return fmt.Errorf("component %d port %s: %w", index, port.Name, err)
			}
			contract, hasContract := facts.Interface()
			connections := facts.ConnectionIDs()
			isMutation := hasContract && contract.Type == mutationType
			for _, connection := range connections {
				isMutation = isMutation || strings.HasPrefix(connection, "graph.mutation.")
			}
			if !isMutation {
				continue
			}
			if facts.Kind() != component.PortKindNATSRequest || len(connections) != 1 ||
				connections[0] != mutationSubject || !hasContract || contract.Type != mutationType ||
				contract.Version != mutationVersion || !port.Required {
				return fmt.Errorf("component %d port %s is not the canonical required graph mutation port", index, port.Name)
			}
			if port.Direction == component.DirectionInput {
				providers++
			}
		}
	}
	if providers != 1 {
		return fmt.Errorf("component manifest requires exactly one graph mutation provider, found %d", providers)
	}
	if storageProviders != 1 {
		return fmt.Errorf("component manifest requires exactly one storage provider, found %d", storageProviders)
	}
	return nil
}
