//go:build integration

package companion_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/lifecycle"
	"github.com/c360studio/semengine/pkg/projection"

	"github.com/c360studio/semmachina/fixtures"
	"github.com/c360studio/semmachina/internal/campaign"
	"github.com/c360studio/semmachina/internal/caseflow"
	"github.com/c360studio/semmachina/internal/companion"
	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/epistemic"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/knowledge"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/scene"
	"github.com/c360studio/semmachina/internal/testinfra"
	"github.com/c360studio/semmachina/internal/turn"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

func TestMain(m *testing.M) { os.Exit(testinfra.RunTests(m)) }

func TestIntegration_ArbitraryNonMysteryCompanionUsesImporterAudienceAndRejectsUntriggeredModelExit(t *testing.T) {
	live := prepareLiveCompanion(t)
	projection := awaitCompanionProjection(t, live)
	if projection.ContextRef != live.ids.scene || projection.CompanionID != live.ids.companion || projection.HasSolution {
		t.Fatalf("projection leaked mystery assumptions or lost identity: %+v", projection)
	}
	task := buildCompanionTask(t, live.artifacts, projection)
	executor, err := companion.NewExecutor(live.artifacts, live.graph, live.authority, live.projector)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.Execute(t.Context(), persona.ToolCall{
		ID: "call-companion", Name: persona.CompanionDecisionToolName, Metadata: task.Metadata,
		Arguments: map[string]any{"kind": "silent", "hint_level": "", "evidence_refs": []any{}, "target_ref": ""},
	})
	if err == nil || result.StopLoop || result.ErrorKind != persona.ToolErrorInternal {
		t.Fatalf("untriggered companion execution result=%+v err=%v", result, err)
	}
	assertNoCompanionDecisionReference(t, live)
}

type companionPlanIDs struct{ player, companion, bond, scene string }

type liveCompanion struct {
	ids       companionPlanIDs
	graph     *graphio.Store
	artifacts *content.Store
	authority *companion.Authority
	projector *epistemic.Projector
	accepted  turn.Acceptance
}

func prepareLiveCompanion(t *testing.T) *liveCompanion {
	t.Helper()
	harness := testinfra.Require(t)
	harness.RequireIndex(t)
	namespace := fmt.Sprintf("companion%d", time.Now().UnixNano())
	pkg, plan := importCompanionPlan(t, harness, namespace)
	ids := companionIDs(plan)
	graphStore, err := graphio.NewStore(harness.Client)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := campaign.NewGate(graphStore, campaign.Identity{
		Org: "c360", Platform: "dep1", WorldNS: namespace, Template: pkg.Manifest.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Claim(t.Context(), campaign.Experience{PersonaPack: "voices", MechanicsPack: "core-rules"}); err != nil {
		t.Fatalf("Claim campaign: %v", err)
	}
	artifacts := liveArtifacts(t, harness, namespace)
	accepted := acceptCompanionAction(t, graphStore, artifacts, namespace, pkg.Manifest.ID, ids)
	authority, err := companion.NewAuthority(graphStore)
	if err != nil {
		t.Fatal(err)
	}
	awaitBondAuthority(t, authority, ids)
	projector := liveCompanionProjector(t, graphStore, authority)
	return &liveCompanion{
		ids: ids, graph: graphStore, artifacts: artifacts,
		authority: authority, projector: projector, accepted: accepted,
	}
}

func importCompanionPlan(t *testing.T, harness *testinfra.Harness, namespace string) (*world.Package, *world.Plan) {
	t.Helper()
	fsys, err := fixtures.StarterWorld()
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := world.LoadPackage(fsys, world.LoadOptions{})
	if err != nil {
		t.Fatalf("LoadPackage: %v", err)
	}
	instance := world.InstanceConfig{
		Org: "c360", Platform: "dep1", WorldNS: namespace,
		Player:    world.PlayerBinding{LocalID: "guest", Name: "Guest", Character: "local:rook"},
		Companion: &world.CompanionBinding{Character: "local:wren", Policy: vocabulary.CompanionPolicyReactive},
	}
	plan, err := pkg.Resolve(instance)
	if err != nil {
		t.Fatalf("Resolve non-mystery companion: %v", err)
	}
	importer, err := world.NewImporter(harness.Client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importer.Import(t.Context(), plan); err != nil {
		t.Fatalf("Import: %v", err)
	}
	for _, entity := range plan.Entities {
		harness.AwaitEntity(t, entity.ID)
	}
	return pkg, plan
}

func companionIDs(plan *world.Plan) companionPlanIDs {
	var ids companionPlanIDs
	for _, entity := range plan.Entities {
		switch entity.Kind {
		case vocabulary.EntityKindPlayer:
			ids.player = entity.ID
		case vocabulary.EntityKindCompanionBond:
			ids.bond = entity.ID
		case vocabulary.EntityKindCharacter:
			if entity.Template.LocalID == "wren" {
				ids.companion = entity.ID
			}
		case vocabulary.EntityKindScene:
			ids.scene = entity.ID
		}
	}
	return ids
}

func liveArtifacts(t *testing.T, harness *testinfra.Harness, namespace string) *content.Store {
	t.Helper()
	backend, err := content.NewObjectStore(t.Context(), harness.Client,
		content.WithBucket("COMPANION_"+namespace[len(namespace)-8:]))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	artifacts, err := content.NewStore(backend)
	if err != nil {
		t.Fatal(err)
	}
	return artifacts
}

func acceptCompanionAction(
	t *testing.T, graphStore *graphio.Store, artifacts *content.Store,
	namespace, template string, ids companionPlanIDs,
) turn.Acceptance {
	t.Helper()
	recorder, err := turn.NewRecorder(graphStore, artifacts,
		turn.Identity{Org: "c360", Platform: "dep1", WorldNS: namespace, Template: template})
	if err != nil {
		t.Fatal(err)
	}
	action := &payload.PlayerAction{
		ActionID: "companion-act", PlayerID: ids.player,
		CampaignID: "c360.semmachina." + namespace + ".starter.campaign.main", SceneID: ids.scene,
		Text: "Wren, what do you make of the gate?", ArrivedAt: time.Now().UTC(),
		Channel: payload.ChannelBinding{Adapter: vocabulary.AdapterWebSocket, ReplyTo: "test"},
	}
	accepted, err := recorder.Accept(t.Context(), action)
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	return accepted
}

func awaitBondAuthority(t *testing.T, authority *companion.Authority, ids companionPlanIDs) {
	t.Helper()
	// ENTITY_STATES is authoritative immediately, while reverse predicate indexes
	// follow asynchronously. Wait until the production authority can prove bond
	// uniqueness before exercising the terminal boundary.
	var err error
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_, err = authority.ValidateBond(t.Context(), ids.bond, ids.player, ids.companion)
		if err == nil {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil {
		t.Fatalf("companion bond index never became authoritative: %v", err)
	}
}

func liveCompanionProjector(
	t *testing.T, graphStore *graphio.Store, authority *companion.Authority,
) *epistemic.Projector {
	t.Helper()
	assembler, err := scene.NewAssembler(graphStore)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := epistemic.NewScope("", nil)
	if err != nil {
		t.Fatal(err)
	}
	projector, err := epistemic.NewProjector(
		assembler, graphStore, scope, epistemic.WithCompanionBondValidator(authority))
	if err != nil {
		t.Fatal(err)
	}
	return projector
}

func awaitCompanionProjection(t *testing.T, live *liveCompanion) *epistemic.Projection {
	t.Helper()
	audience := epistemic.CompanionAudience(
		live.accepted.TurnID, live.accepted.TurnEntityID,
		live.ids.scene, live.ids.companion, live.ids.bond)
	var projection *epistemic.Projection
	var err error
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		projection, err = live.projector.Project(t.Context(), audience)
		if err == nil {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil {
		t.Fatalf("generic non-mystery companion projection: %v", err)
	}
	return projection
}

func buildCompanionTask(
	t *testing.T, artifacts *content.Store, projection *epistemic.Projection,
) payload.TaskMessage {
	t.Helper()
	builder, err := persona.NewBuilder(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	request, err := builder.Companion(t.Context(), projection)
	if err != nil {
		t.Fatalf("Companion prompt: %v", err)
	}
	task, err := persona.Companion().Task(request)
	if err != nil {
		t.Fatalf("Companion task: %v", err)
	}
	return task
}

func assertNoCompanionDecisionReference(t *testing.T, live *liveCompanion) {
	t.Helper()
	turnState, err := live.graph.GetEntity(t.Context(), live.accepted.TurnEntityID)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(testinfra.ObjectsFor(turnState, vocabulary.TurnCompanionDecisionRef.String())); got != 0 {
		t.Fatalf("untriggered turn received %d companion decision references: %+v", got, turnState.Triples)
	}
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestIntegration_RevisionFencedCompanionHintResetAndWatermarkPersistence(t *testing.T) {
	live := prepareLiveCompanion(t)
	ctx := t.Context()

	// Climb nudge -> connect -> next-step through real SemEngine graph-ingest ReconcileAt.
	for _, want := range []vocabulary.HintLevel{vocabulary.HintLevelNudge, vocabulary.HintLevelConnect} {
		err := live.authority.WithBondTransaction(ctx, live.ids.bond, live.ids.player, live.ids.companion,
			func(tx *companion.LadderTransaction) error {
				if tx.Bond().HintLevel != want {
					t.Fatalf("bond level = %s, want %s", tx.Bond().HintLevel, want)
				}
				_, advErr := tx.AdvanceHint(ctx, want)
				return advErr
			})
		if err != nil {
			t.Fatalf("AdvanceHint(%s): %v", want, err)
		}
	}
	bond, err := live.authority.ValidateBond(ctx, live.ids.bond, live.ids.player, live.ids.companion)
	if err != nil || bond.HintLevel != vocabulary.HintLevelNextStep {
		t.Fatalf("bond after climb = %+v err=%v, want next-step", bond, err)
	}

	// Reset on a new runtime grant revision (rev=101) -> nudge + watermark 101.
	reset, err := live.authority.ResetHintForKnowledge(ctx, live.ids.companion, 101)
	if err != nil || !reset {
		t.Fatalf("ResetHintForKnowledge(101) = (%t, %v), want (true, nil)", reset, err)
	}
	bond, err = live.authority.ValidateBond(ctx, live.ids.bond, live.ids.player, live.ids.companion)
	if err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision != 101 {
		t.Fatalf("bond after reset(101) = %+v err=%v", bond, err)
	}

	// Advance nudge -> connect and confirm real graph-ingest preserved watermark 101.
	err = live.authority.WithBondTransaction(ctx, live.ids.bond, live.ids.player, live.ids.companion,
		func(tx *companion.LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		})
	if err != nil {
		t.Fatalf("AdvanceHint after reset: %v", err)
	}
	bond, err = live.authority.ValidateBond(ctx, live.ids.bond, live.ids.player, live.ids.companion)
	if err != nil || bond.HintLevel != vocabulary.HintLevelConnect || bond.HintResetRevision != 101 {
		t.Fatalf("bond after advance = %+v err=%v, want connect + watermark 101", bond, err)
	}

	// Duplicate (101) and stale (55) must not reset.
	for _, rev := range []uint64{101, 55} {
		reset, err = live.authority.ResetHintForKnowledge(ctx, live.ids.companion, rev)
		if err != nil || reset {
			t.Fatalf("ResetHintForKnowledge(%d) = (%t, %v), want (false, nil)", rev, reset, err)
		}
	}
	bond, err = live.authority.ValidateBond(ctx, live.ids.bond, live.ids.player, live.ids.companion)
	if err != nil || bond.HintLevel != vocabulary.HintLevelConnect || bond.HintResetRevision != 101 {
		t.Fatalf("bond after duplicate/stale = %+v err=%v", bond, err)
	}

	// Newer runtime grant (202) resets back to nudge and advances watermark to 202.
	reset, err = live.authority.ResetHintForKnowledge(ctx, live.ids.companion, 202)
	if err != nil || !reset {
		t.Fatalf("ResetHintForKnowledge(202) = (%t, %v), want (true, nil)", reset, err)
	}
	bond, err = live.authority.ValidateBond(ctx, live.ids.bond, live.ids.player, live.ids.companion)
	if err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision != 202 {
		t.Fatalf("bond after reset(202) = %+v err=%v", bond, err)
	}
}

type countingMutationClient struct {
	inner             graphio.MutationClient
	hintReconciles    atomic.Int32
	dropNextHintReply atomic.Bool
}

func (c *countingMutationClient) Create(ctx context.Context, mut projection.CreateMutation) (projection.MutationReceipt, error) {
	return c.inner.Create(ctx, mut)
}

func (c *countingMutationClient) Reconcile(ctx context.Context, mut projection.ReconcileMutation) (projection.MutationReceipt, error) {
	if mut.Contract == projectioncontract.CompanionBondHint.Contract &&
		mut.Group == projectioncontract.CompanionBondHint.Group {
		c.hintReconciles.Add(1)
		receipt, err := c.inner.Reconcile(ctx, mut)
		if err == nil && c.dropNextHintReply.CompareAndSwap(true, false) {
			return projection.MutationReceipt{}, &projection.MutationError{
				Operation: projection.MutationOperationReconcile,
				Kind:      projection.MutationCommitUnknown,
				Commit:    projection.CommitUnknown,
				Err:       errors.New("simulated lost reply after real SemEngine hint reconcile"),
			}
		}
		return receipt, err
	}
	return c.inner.Reconcile(ctx, mut)
}

func (c *countingMutationClient) ReadAuthoritative(ctx context.Context, entityID string) (*graph.ExactEntity, error) {
	return c.inner.ReadAuthoritative(ctx, entityID)
}

func countPredicateTriples(state *graph.EntityState, pred vocabulary.Predicate) (total int, bySource map[string]int) {
	bySource = map[string]int{}
	for _, tr := range state.Triples {
		if tr.Predicate == pred.String() {
			total++
			bySource[tr.Source]++
		}
	}
	return total, bySource
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestIntegration_SingleSourceHintReconciliationAndBaseWorldCompatibility(t *testing.T) {
	ctx := t.Context()
	harness := testinfra.Require(t)
	harness.RequireIndex(t)

	newCountingStore := func(t *testing.T) (*graphio.Store, *countingMutationClient, graphio.MutationClient) {
		t.Helper()
		if err := vocabulary.RegisterPredicates(); err != nil {
			t.Fatalf("RegisterPredicates: %v", err)
		}
		baseMut, err := projection.NewMutationClient(projection.MutationClientConfig{
			NATS: harness.Client, Contracts: projectioncontract.Contracts(), Timeout: graphio.DefaultTimeout,
		})
		if err != nil {
			t.Fatalf("NewMutationClient: %v", err)
		}
		wrapper := &countingMutationClient{inner: baseMut}
		store, err := graphio.NewStoreWithMutationClient(harness.Client, wrapper)
		if err != nil {
			t.Fatalf("NewStoreWithMutationClient: %v", err)
		}
		return store, wrapper, baseMut
	}

	t.Run("fresh Bellweather import projects companion-hint-ladder at birth and executes every transition in one RPC", func(t *testing.T) {
		namespace := fmt.Sprintf("hintsingle%d", time.Now().UnixNano())
		fsys, err := fixtures.BellweatherMaze()
		if err != nil {
			t.Fatal(err)
		}
		pkg, err := world.LoadPackage(fsys, world.LoadOptions{})
		if err != nil {
			t.Fatalf("LoadPackage: %v", err)
		}
		plan, err := pkg.Resolve(world.InstanceConfig{
			Org: "c360", Platform: "dep1", WorldNS: namespace,
			Player:    world.PlayerBinding{LocalID: "player", Name: "Rowan", Character: "local:rowan-vale"},
			Companion: &world.CompanionBinding{Character: "local:kit-finch", Policy: vocabulary.CompanionPolicyBoundedInitiative},
		})
		if err != nil {
			t.Fatalf("Resolve Bellweather: %v", err)
		}
		importer, err := world.NewImporter(harness.Client)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := importer.Import(ctx, plan); err != nil {
			t.Fatalf("Import: %v", err)
		}
		for _, e := range plan.Entities {
			harness.AwaitEntity(t, e.ID)
		}

		var playerID, actorID, companionID, bondID, sceneID, locationID, evidenceID, caseID string
		for _, e := range plan.Entities {
			switch {
			case e.Kind == vocabulary.EntityKindPlayer:
				playerID = e.ID
			case e.Kind == vocabulary.EntityKindCompanionBond:
				bondID = e.ID
			case e.Kind == vocabulary.EntityKindCharacter && e.Template.LocalID == "rowan-vale":
				actorID = e.ID
			case e.Kind == vocabulary.EntityKindCharacter && e.Template.LocalID == "kit-finch":
				companionID = e.ID
			case e.Kind == vocabulary.EntityKindScene && e.Template.LocalID == "fete-green":
				sceneID = e.ID
			case e.Kind == vocabulary.EntityKindLocation && e.Template.LocalID == "fete-green-place":
				locationID = e.ID
			case e.Kind == vocabulary.EntityKindEvidence && e.Template.LocalID == "evidence-mud":
				evidenceID = e.ID
			case e.Kind == vocabulary.EntityKindCase:
				caseID = e.ID
			}
		}

		countingGraph, counter, _ := newCountingStore(t)
		gate, err := campaign.NewGate(countingGraph, campaign.Identity{
			Org: "c360", Platform: "dep1", WorldNS: namespace, Template: pkg.Manifest.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gate.Claim(ctx, campaign.Experience{PersonaPack: "voices", MechanicsPack: "core-rules"}); err != nil {
			t.Fatalf("Claim: %v", err)
		}
		authority, err := companion.NewAuthority(countingGraph)
		if err != nil {
			t.Fatal(err)
		}
		awaitBondAuthority(t, authority, companionPlanIDs{
			player: playerID, companion: companionID, bond: bondID, scene: sceneID,
		})

		// Direct graph read verifies birth hint-level uses companion-hint-ladder while other facts keep world-import.
		birthState, birthRev, err := countingGraph.GetEntityExact(ctx, bondID)
		if err != nil {
			t.Fatalf("GetEntityExact birth bond: %v", err)
		}
		totalLevels, bySource := countPredicateTriples(birthState, vocabulary.CompanionBondHintLevel)
		if totalLevels != 1 || bySource[payload.CompanionHintLadderSource] != 1 {
			t.Fatalf("birth hint-level = total:%d bySource:%v, want 1 companion-hint-ladder", totalLevels, bySource)
		}
		if _, playerBySrc := countPredicateTriples(birthState, vocabulary.CompanionBondPlayer); playerBySrc[payload.WorldImportSource] != 1 {
			t.Fatalf("birth bond player source = %v, want world-import", playerBySrc)
		}

		// ValidateBond (valid and wrong caller) is strictly read-only (0 RPCs).
		if _, err := authority.ValidateBond(ctx, bondID, "c360.dep1."+namespace+".world.player.wrong", companionID); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ValidateBond(wrong player) = %v, want ErrBondIntegrity", err)
		}
		if _, revAfterRead, err := countingGraph.GetEntityExact(ctx, bondID); err != nil || revAfterRead != birthRev || counter.hintReconciles.Load() != 0 {
			t.Fatalf("ValidateBond mutated graph: rev=%d/%d rpcs=%d err=%v", revAfterRead, birthRev, counter.hintReconciles.Load(), err)
		}

		// Climb nudge -> connect -> next-step -> next-step (ceiling), injecting a lost reply
		// (MutationCommitUnknown) on the second advance to verify recovery with exactly 1 RPC per step.
		for i, want := range []vocabulary.HintLevel{vocabulary.HintLevelNudge, vocabulary.HintLevelConnect} {
			before := counter.hintReconciles.Load()
			if i == 1 {
				counter.dropNextHintReply.Store(true)
			}
			if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *companion.LadderTransaction) error {
				if tx.Bond().HintLevel != want {
					t.Fatalf("level = %s, want %s", tx.Bond().HintLevel, want)
				}
				_, advErr := tx.AdvanceHint(ctx, want)
				return advErr
			}); err != nil {
				t.Fatalf("AdvanceHint(%s): %v", want, err)
			}
			if got := counter.hintReconciles.Load() - before; got != 1 {
				t.Fatalf("AdvanceHint(%s) issued %d hint RPCs, want 1", want, got)
			}
		}
		beforeCeiling := counter.hintReconciles.Load()
		if err := authority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *companion.LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNextStep)
			return advErr
		}); err != nil {
			t.Fatalf("AdvanceHint(next-step ceiling): %v", err)
		}
		if counter.hintReconciles.Load() != beforeCeiling {
			t.Fatalf("ceiling AdvanceHint issued %d RPCs, want 0", counter.hintReconciles.Load()-beforeCeiling)
		}

		// Run real knowledge.Granter to reset from next-step -> nudge + grant watermark in 1 RPC and publish turn.knowledge.ref.
		artifacts := liveArtifacts(t, harness, namespace)
		accepted := acceptCompanionAction(t, countingGraph, artifacts, namespace, pkg.Manifest.ID, companionPlanIDs{
			player: playerID, companion: companionID, bond: bondID, scene: sceneID,
		})
		lcManager := lifecycle.NewManager(harness.Client, nil)
		if err := lcManager.Register(caseflow.Workflow()); err != nil {
			t.Fatalf("register caseflow workflow: %v", err)
		}
		if err := lcManager.Create(ctx, &caseflow.CaseState{ID: caseID, CurrentPhase: vocabulary.CasePhaseColdOpen}); err != nil {
			t.Fatalf("create case lifecycle: %v", err)
		}
		if err := lcManager.Transition(ctx, caseflow.WorkflowName, caseID,
			string(vocabulary.CasePhaseDiscovery), lifecycle.TransitionSourceComponent, "test setup"); err != nil {
			t.Fatalf("transition case to discovery: %v", err)
		}
		decision := &payload.CaseDecision{
			TurnID: accepted.TurnID, ActionID: "companion-act", CaseID: caseID, ActorID: actorID,
			Kind: payload.CaseDecisionObserve, TargetRefs: []string{sceneID, locationID}, RevealRefs: []string{evidenceID},
		}
		decision.DecisionID = payload.CaseDecisionID(decision.TurnID, decision.ActionID, decision.CaseID, decision.ActorID)
		decRef, err := artifacts.PutCaseDecisionRecord(ctx, accepted.TurnEntityID, &payload.CaseDecisionRecord{
			TurnID: accepted.TurnID, ActionID: "companion-act",
			Status: payload.CaseDecisionStatusDecision, Decision: decision,
		})
		if err != nil {
			t.Fatalf("PutCaseDecisionRecord: %v", err)
		}
		if _, err := countingGraph.Reconcile(ctx, projectioncontract.TurnCaseDecision, accepted.TurnEntityID, []message.Triple{{
			Subject: accepted.TurnEntityID, Predicate: vocabulary.TurnCaseDecisionRef.String(),
			Object: decRef.String(), Source: "test-casekeeper", Timestamp: time.Now().UTC(), Confidence: 1,
		}}); err != nil {
			t.Fatalf("Reconcile TurnCaseDecision: %v", err)
		}
		loader, err := knowledge.NewLoader(countingGraph, artifacts, caseID)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := loader.Load(ctx, accepted.TurnEntityID)
		if err != nil || !loaded.Applicable {
			t.Fatalf("Loader.Load = (%+v, %v), want applicable preflight", loaded, err)
		}
		granter, err := knowledge.NewGranter(countingGraph, artifacts, knowledge.WithCompanionHintResetter(authority))
		if err != nil {
			t.Fatal(err)
		}
		beforeGrant := counter.hintReconciles.Load()
		if _, err := granter.GrantWithWitnesses(ctx, accepted.TurnEntityID, loaded.Preflight, authority, authority); err != nil {
			t.Fatalf("GrantWithWitnesses: %v", err)
		}
		if got := counter.hintReconciles.Load() - beforeGrant; got != 1 {
			t.Fatalf("knowledge grant reset issued %d hint RPCs, want 1", got)
		}
		turnFinal, err := countingGraph.GetEntity(ctx, accepted.TurnEntityID)
		if err != nil {
			t.Fatal(err)
		}
		if refs := testinfra.ObjectsFor(turnFinal, vocabulary.TurnKnowledgeRef.String()); len(refs) != 1 {
			t.Fatalf("turn.knowledge.ref count = %d, want 1", len(refs))
		}
		afterGrant, _, err := countingGraph.GetEntityExact(ctx, bondID)
		if err != nil {
			t.Fatal(err)
		}
		if total, src := countPredicateTriples(afterGrant, vocabulary.CompanionBondHintLevel); total != 1 || src[payload.CompanionHintLadderSource] != 1 {
			t.Fatalf("post-grant hint-level = total:%d bySource:%v, want 1 companion-hint-ladder", total, src)
		}
		if total, src := countPredicateTriples(afterGrant, vocabulary.CompanionBondHintResetRevision); total != 1 || src[payload.CompanionHintLadderSource] != 1 {
			t.Fatalf("post-grant watermark = total:%d bySource:%v, want 1 companion-hint-ladder", total, src)
		}
	})

	t.Run("already-materialized world-import singletons retain world-import in 1 RPC and reject mixed sources", func(t *testing.T) {
		live := prepareLiveCompanion(t)
		countingGraph, counter, baseMut := newCountingStore(t)
		authority, err := companion.NewAuthority(countingGraph)
		if err != nil {
			t.Fatal(err)
		}

		// Simulate an already-materialized base world whose bond's hint-level was imported under world-import.
		// Retire companion-hint-ladder and write the legacy world-import template-context singleton.
		_, rev, err := countingGraph.GetEntityExact(ctx, live.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := baseMut.Reconcile(ctx, projection.ReconcileMutation{
			Contract: projectioncontract.CompanionBondHint.Contract, Group: projectioncontract.CompanionBondHint.Group,
			EntityID: live.ids.bond, ExpectedRevision: rev, Desired: nil,
			Metadata: projection.MutationMetadata{Source: payload.CompanionHintLadderSource},
		}); err != nil {
			t.Fatalf("clear companion-hint-ladder for legacy fixture: %v", err)
		}
		_, rev, err = countingGraph.GetEntityExact(ctx, live.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := baseMut.Reconcile(ctx, projection.ReconcileMutation{
			Contract: projectioncontract.CompanionBondHint.Contract, Group: projectioncontract.CompanionBondHint.Group,
			EntityID: live.ids.bond, ExpectedRevision: rev,
			Desired: []message.Triple{{
				Subject: live.ids.bond, Predicate: vocabulary.CompanionBondHintLevel.String(),
				Object: string(vocabulary.HintLevelNudge), Source: payload.WorldImportSource,
				Timestamp: time.Now().UTC(), Confidence: 1, Context: "starter@0.1.0",
			}},
			Metadata: projection.MutationMetadata{Source: payload.WorldImportSource},
		}); err != nil {
			t.Fatalf("seed legacy world-import singleton: %v", err)
		}

		// 1. Untouched world-import template-context singleton advances in 1 RPC and retains world-import.
		counter.hintReconciles.Store(0)
		if err := authority.WithBondTransaction(ctx, live.ids.bond, live.ids.player, live.ids.companion, func(tx *companion.LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		}); err != nil {
			t.Fatalf("legacy AdvanceHint(nudge): %v", err)
		}
		if counter.hintReconciles.Load() != 1 {
			t.Fatalf("legacy AdvanceHint issued %d RPCs, want 1", counter.hintReconciles.Load())
		}
		afterLegacyAdv, _, err := countingGraph.GetEntityExact(ctx, live.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		if total, src := countPredicateTriples(afterLegacyAdv, vocabulary.CompanionBondHintLevel); total != 1 || src[payload.WorldImportSource] != 1 {
			t.Fatalf("legacy bond after advance = total:%d bySource:%v, want 1 world-import", total, src)
		}

		// 2. Runtime world-import bond-context singleton resets via ResetHintForKnowledge in 1 RPC,
		// retains world-import on both level and watermark, and preserves watermark across AdvanceHint + ResetHint.
		counter.hintReconciles.Store(0)
		if reset, err := authority.ResetHintForKnowledge(ctx, live.ids.companion, 77); err != nil || !reset {
			t.Fatalf("legacy ResetHintForKnowledge(77) = (%t, %v), want (true, nil)", reset, err)
		}
		if counter.hintReconciles.Load() != 1 {
			t.Fatalf("legacy ResetHintForKnowledge issued %d RPCs, want 1", counter.hintReconciles.Load())
		}
		counter.hintReconciles.Store(0)
		if err := authority.WithBondTransaction(ctx, live.ids.bond, live.ids.player, live.ids.companion, func(tx *companion.LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		}); err != nil {
			t.Fatalf("legacy second AdvanceHint: %v", err)
		}
		if counter.hintReconciles.Load() != 1 {
			t.Fatalf("legacy second AdvanceHint issued %d RPCs, want 1", counter.hintReconciles.Load())
		}
		counter.hintReconciles.Store(0)
		if bond, err := authority.ResetHint(ctx, live.ids.bond); err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision != 77 {
			t.Fatalf("legacy ResetHint = %+v err=%v, want nudge + watermark 77", bond, err)
		}
		if counter.hintReconciles.Load() != 1 {
			t.Fatalf("legacy ResetHint issued %d RPCs, want 1", counter.hintReconciles.Load())
		}
		afterLegacyReset, curRev, err := countingGraph.GetEntityExact(ctx, live.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		if total, src := countPredicateTriples(afterLegacyReset, vocabulary.CompanionBondHintLevel); total != 1 || src[payload.WorldImportSource] != 1 {
			t.Fatalf("legacy bond level = total:%d bySource:%v, want 1 world-import", total, src)
		}
		if total, src := countPredicateTriples(afterLegacyReset, vocabulary.CompanionBondHintResetRevision); total != 1 || src[payload.WorldImportSource] != 1 {
			t.Fatalf("legacy bond watermark = total:%d bySource:%v, want 1 world-import", total, src)
		}

		// 3. Injecting a second hint-level under companion-hint-ladder (mixed sources) must fail
		// ValidateBond and all mutating operations with ErrBondIntegrity and zero writes.
		if _, err := baseMut.Reconcile(ctx, projection.ReconcileMutation{
			Contract: projectioncontract.CompanionBondHint.Contract, Group: projectioncontract.CompanionBondHint.Group,
			EntityID: live.ids.bond, ExpectedRevision: curRev,
			Desired: []message.Triple{{
				Subject: live.ids.bond, Predicate: vocabulary.CompanionBondHintLevel.String(),
				Object: string(vocabulary.HintLevelConnect), Source: payload.CompanionHintLadderSource,
				Timestamp: time.Now().UTC(), Confidence: 1, Context: live.ids.bond,
			}},
			Metadata: projection.MutationMetadata{Source: payload.CompanionHintLadderSource},
		}); err != nil {
			t.Fatalf("inject mixed-source duplicate: %v", err)
		}
		_, mixedRev, err := countingGraph.GetEntityExact(ctx, live.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		counter.hintReconciles.Store(0)
		if _, err := authority.ValidateBond(ctx, live.ids.bond, live.ids.player, live.ids.companion); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ValidateBond(mixed sources) = %v, want ErrBondIntegrity", err)
		}
		if _, err := authority.ResetHintForKnowledge(ctx, live.ids.companion, 200); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ResetHintForKnowledge(mixed sources) = %v, want ErrBondIntegrity", err)
		}
		if _, err := authority.ResetHint(ctx, live.ids.bond); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ResetHint(mixed sources) = %v, want ErrBondIntegrity", err)
		}
		_, afterMixedRev, err := countingGraph.GetEntityExact(ctx, live.ids.bond)
		if err != nil || afterMixedRev != mixedRev || counter.hintReconciles.Load() != 0 {
			t.Fatalf("mixed-source rejection mutated graph: rev=%d/%d rpcs=%d err=%v", afterMixedRev, mixedRev, counter.hintReconciles.Load(), err)
		}
	})
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestIntegration_HintMutationsReturnAuthoritativeBucketWideRevision(t *testing.T) {
	live := prepareLiveCompanion(t)
	ctx := t.Context()

	writeSiblingTurn := func(attempt int) uint64 {
		t.Helper()
		_, turnRev, err := live.graph.GetEntityExact(ctx, live.accepted.TurnEntityID)
		if err != nil {
			t.Fatalf("GetEntityExact(turn): %v", err)
		}
		rec := &payload.TurnResume{TurnID: live.accepted.TurnID, Attempts: attempt, Cap: 5}
		triples, err := rec.Triples(live.accepted.TurnEntityID, "integration-bucket-bump", time.Now().UTC())
		if err != nil {
			t.Fatalf("TurnResume.Triples: %v", err)
		}
		_, newTurnRev, err := live.graph.ReconcileAt(ctx, projectioncontract.TurnResume, live.accepted.TurnEntityID, turnRev, triples)
		if err != nil {
			t.Fatalf("ReconcileAt(turn): %v", err)
		}
		return newTurnRev
	}

	// 1. Read bond revision, write to a sibling entity in ENTITY_STATES so bucket revision
	// jumps past priorBondRev+1, then AdvanceHint and confirm returned Bond.Revision matches
	// the exact authoritative KV revision.
	beforeAdv, err := live.authority.ValidateBond(ctx, live.ids.bond, live.ids.player, live.ids.companion)
	if err != nil {
		t.Fatalf("ValidateBond before advance: %v", err)
	}
	siblingRev := writeSiblingTurn(1)
	if siblingRev <= beforeAdv.Revision {
		t.Fatalf("sibling write rev=%d did not exceed bond rev=%d", siblingRev, beforeAdv.Revision)
	}

	var afterAdv *companion.Bond
	err = live.authority.WithBondTransaction(ctx, live.ids.bond, live.ids.player, live.ids.companion,
		func(tx *companion.LadderTransaction) error {
			var advErr error
			afterAdv, advErr = tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		})
	if err != nil {
		t.Fatalf("AdvanceHint(nudge): %v", err)
	}
	_, exactAfterAdv, err := live.graph.GetEntityExact(ctx, live.ids.bond)
	if err != nil {
		t.Fatalf("GetEntityExact after advance: %v", err)
	}
	if afterAdv.HintLevel != vocabulary.HintLevelConnect || afterAdv.Revision != exactAfterAdv || afterAdv.Revision <= beforeAdv.Revision+1 {
		t.Fatalf("AdvanceHint returned %+v, exactRev=%d priorRev=%d (want level=connect, rev==exactRev > priorRev+1)",
			afterAdv, exactAfterAdv, beforeAdv.Revision)
	}

	// 2. Write to the sibling entity again so bucket revision jumps past exactAfterAdv+1,
	// then ResetHint and confirm returned Bond.Revision matches the exact bucket revision.
	siblingRev = writeSiblingTurn(2)
	if siblingRev <= exactAfterAdv {
		t.Fatalf("second sibling write rev=%d did not exceed bond rev=%d", siblingRev, exactAfterAdv)
	}
	afterReset, err := live.authority.ResetHint(ctx, live.ids.bond)
	if err != nil {
		t.Fatalf("ResetHint: %v", err)
	}
	_, exactAfterReset, err := live.graph.GetEntityExact(ctx, live.ids.bond)
	if err != nil {
		t.Fatalf("GetEntityExact after reset: %v", err)
	}
	if afterReset.HintLevel != vocabulary.HintLevelNudge || afterReset.Revision != exactAfterReset || afterReset.Revision <= exactAfterAdv+1 {
		t.Fatalf("ResetHint returned %+v, exactRev=%d priorRev=%d (want level=nudge, rev==exactRev > priorRev+1)",
			afterReset, exactAfterReset, exactAfterAdv)
	}

	// 3. No-op ResetHint while already at nudge returns exactAfterReset without incrementing.
	noopReset, err := live.authority.ResetHint(ctx, live.ids.bond)
	if err != nil {
		t.Fatalf("no-op ResetHint: %v", err)
	}
	if noopReset.HintLevel != vocabulary.HintLevelNudge || noopReset.Revision != exactAfterReset {
		t.Fatalf("no-op ResetHint returned %+v, want nudge at unchanged rev %d", noopReset, exactAfterReset)
	}
}
