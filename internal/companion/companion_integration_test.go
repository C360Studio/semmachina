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

type interruptingMutationClient struct {
	inner           graphio.MutationClient
	interruptSource string
	interrupted     atomic.Bool
}

func (c *interruptingMutationClient) Create(ctx context.Context, mut projection.CreateMutation) (projection.MutationReceipt, error) {
	return c.inner.Create(ctx, mut)
}

func (c *interruptingMutationClient) Reconcile(ctx context.Context, mut projection.ReconcileMutation) (projection.MutationReceipt, error) {
	if mut.Contract == projectioncontract.CompanionBondHint.Contract &&
		mut.Group == projectioncontract.CompanionBondHint.Group &&
		mut.Metadata.Source == c.interruptSource &&
		c.interrupted.CompareAndSwap(false, true) {
		return projection.MutationReceipt{}, errors.New("simulated crash between source-partitioned reconcile RPCs")
	}
	return c.inner.Reconcile(ctx, mut)
}

func (c *interruptingMutationClient) ReadAuthoritative(ctx context.Context, entityID string) (*graph.ExactEntity, error) {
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
func TestIntegration_InterruptedWorldImportHintTransitionRecoversAcrossGranterAndSiblingOps(t *testing.T) {
	ctx := t.Context()
	harness := testinfra.Require(t)
	harness.RequireIndex(t)

	newInterruptingStore := func(t *testing.T) (*graphio.Store, *interruptingMutationClient) {
		t.Helper()
		baseMut, err := projection.NewMutationClient(projection.MutationClientConfig{
			NATS: harness.Client, Contracts: projectioncontract.Contracts(), Timeout: graphio.DefaultTimeout,
		})
		if err != nil {
			t.Fatalf("NewMutationClient: %v", err)
		}
		wrapper := &interruptingMutationClient{inner: baseMut, interruptSource: payload.WorldImportSource}
		store, err := graphio.NewStoreWithMutationClient(harness.Client, wrapper)
		if err != nil {
			t.Fatalf("NewStoreWithMutationClient: %v", err)
		}
		return store, wrapper
	}

	t.Run("first knowledge reset interrupted between source writes recovers on replay through granter receipt", func(t *testing.T) {
		namespace := fmt.Sprintf("hintcrash%d", time.Now().UnixNano())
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
		normalGraph, err := graphio.NewStore(harness.Client)
		if err != nil {
			t.Fatal(err)
		}
		gate, err := campaign.NewGate(normalGraph, campaign.Identity{
			Org: "c360", Platform: "dep1", WorldNS: namespace, Template: pkg.Manifest.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gate.Claim(ctx, campaign.Experience{PersonaPack: "voices", MechanicsPack: "core-rules"}); err != nil {
			t.Fatalf("Claim: %v", err)
		}
		normalAuthority, err := companion.NewAuthority(normalGraph)
		if err != nil {
			t.Fatal(err)
		}
		awaitBondAuthority(t, normalAuthority, companionPlanIDs{
			player: playerID, companion: companionID, bond: bondID, scene: sceneID,
		})
		artifacts := liveArtifacts(t, harness, namespace)
		accepted := acceptCompanionAction(t, normalGraph, artifacts, namespace, pkg.Manifest.ID, companionPlanIDs{
			player: playerID, companion: companionID, bond: bondID, scene: sceneID,
		})

		// Attach Bellweather case lifecycle at discovery phase so evidence-mud is eligible.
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

		// Store a real case decision artifact + turn ref so knowledge.Loader produces
		// a complete authoritative Preflight from real graph state.
		decision := &payload.CaseDecision{
			TurnID:     accepted.TurnID,
			ActionID:   "companion-act",
			CaseID:     caseID,
			ActorID:    actorID,
			Kind:       payload.CaseDecisionObserve,
			TargetRefs: []string{sceneID, locationID},
			RevealRefs: []string{evidenceID},
		}
		decision.DecisionID = payload.CaseDecisionID(decision.TurnID, decision.ActionID, decision.CaseID, decision.ActorID)
		decRef, err := artifacts.PutCaseDecisionRecord(ctx, accepted.TurnEntityID, &payload.CaseDecisionRecord{
			TurnID: accepted.TurnID, ActionID: "companion-act",
			Status: payload.CaseDecisionStatusDecision, Decision: decision,
		})
		if err != nil {
			t.Fatalf("PutCaseDecisionRecord: %v", err)
		}
		if _, err := normalGraph.Reconcile(ctx, projectioncontract.TurnCaseDecision, accepted.TurnEntityID, []message.Triple{{
			Subject: accepted.TurnEntityID, Predicate: vocabulary.TurnCaseDecisionRef.String(),
			Object: decRef.String(), Source: "test-casekeeper", Timestamp: time.Now().UTC(), Confidence: 1,
		}}); err != nil {
			t.Fatalf("Reconcile TurnCaseDecision: %v", err)
		}
		loader, err := knowledge.NewLoader(normalGraph, artifacts, caseID)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := loader.Load(ctx, accepted.TurnEntityID)
		if err != nil || !loaded.Applicable {
			t.Fatalf("Loader.Load = (%+v, %v), want applicable preflight", loaded, err)
		}
		preflight := loaded.Preflight

		// Interrupt right after companion-hint-ladder commits, before world-import retires.
		crashingGraph, wrapper := newInterruptingStore(t)
		crashingAuthority, err := companion.NewAuthority(crashingGraph)
		if err != nil {
			t.Fatal(err)
		}
		crashingGranter, err := knowledge.NewGranter(crashingGraph, artifacts, knowledge.WithCompanionHintResetter(crashingAuthority))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := crashingGranter.GrantWithWitnesses(ctx, accepted.TurnEntityID, preflight, normalAuthority, normalAuthority); err == nil {
			t.Fatal("expected simulated crash between source-partitioned writes on first reset")
		}
		if !wrapper.interrupted.Load() {
			t.Fatal("interrupt hook did not fire on world-import retirement")
		}

		// Confirm real ENTITY_STATES carries BOTH world-import and companion-hint-ladder hint-levels
		// plus the committed grant watermark, and turn.knowledge.ref was NOT published yet.
		midState, midRev, err := normalGraph.GetEntityExact(ctx, bondID)
		if err != nil {
			t.Fatalf("GetEntityExact mid-crash: %v", err)
		}
		totalLevels, bySource := countPredicateTriples(midState, vocabulary.CompanionBondHintLevel)
		if totalLevels != 2 || bySource[payload.WorldImportSource] != 1 || bySource["companion-hint-ladder"] != 1 {
			t.Fatalf("mid-crash hint-level triples = total:%d bySource:%v, want 2 (world-import:1 + companion-hint-ladder:1)", totalLevels, bySource)
		}
		wmCount, _ := countPredicateTriples(midState, vocabulary.CompanionBondHintResetRevision)
		if wmCount != 1 {
			t.Fatalf("mid-crash watermark count = %d, want 1", wmCount)
		}
		// Ordinary ValidateBond on the interrupted reset must be strictly read-only
		// (returns the post-retirement logical view, leaves KV revision unchanged) and
		// wrong-caller checks must fail without mutating the graph.
		readOnlyBond, err := normalAuthority.ValidateBond(ctx, bondID, playerID, companionID)
		if err != nil || readOnlyBond.HintLevel != vocabulary.HintLevelNudge || readOnlyBond.HintResetRevision == 0 || readOnlyBond.Revision != midRev {
			t.Fatalf("read-only ValidateBond mid-crash = %+v err=%v, want nudge + watermark at rev %d", readOnlyBond, err, midRev)
		}
		if _, err := normalAuthority.ValidateBond(ctx, bondID, "c360.dep1."+namespace+".world.player.wrong", companionID); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ValidateBond(wrong player) mid-crash = %v, want ErrBondIntegrity", err)
		}
		afterReadState, afterReadRev, err := normalGraph.GetEntityExact(ctx, bondID)
		if err != nil || afterReadRev != midRev {
			t.Fatalf("ValidateBond mutated authoritative revision: got %d want %d (err=%v)", afterReadRev, midRev, err)
		}
		if totalAfterRead, _ := countPredicateTriples(afterReadState, vocabulary.CompanionBondHintLevel); totalAfterRead != 2 {
			t.Fatalf("ValidateBond mutated hint-level triples: got %d want 2", totalAfterRead)
		}
		turnMid, err := normalGraph.GetEntity(ctx, accepted.TurnEntityID)
		if err != nil {
			t.Fatal(err)
		}
		if refs := testinfra.ObjectsFor(turnMid, vocabulary.TurnKnowledgeRef.String()); len(refs) != 0 {
			t.Fatalf("turn.knowledge.ref published before reset finished: %v", refs)
		}

		// Replay the turn through the ordinary granter + authority: must retire world-import,
		// preserve the original grant watermark without a second reset, and write turn.knowledge.ref.
		normalGranter, err := knowledge.NewGranter(normalGraph, artifacts, knowledge.WithCompanionHintResetter(normalAuthority))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := normalGranter.GrantWithWitnesses(ctx, accepted.TurnEntityID, preflight, normalAuthority, normalAuthority); err != nil {
			t.Fatalf("replay GrantWithWitnesses after interrupted first reset: %v", err)
		}
		turnFinal, err := normalGraph.GetEntity(ctx, accepted.TurnEntityID)
		if err != nil {
			t.Fatal(err)
		}
		if refs := testinfra.ObjectsFor(turnFinal, vocabulary.TurnKnowledgeRef.String()); len(refs) != 1 {
			t.Fatalf("turn.knowledge.ref count = %d, want 1", len(refs))
		}
		finalState, _, err := normalGraph.GetEntityExact(ctx, bondID)
		if err != nil {
			t.Fatal(err)
		}
		totalLevels, bySource = countPredicateTriples(finalState, vocabulary.CompanionBondHintLevel)
		if totalLevels != 1 || bySource["companion-hint-ladder"] != 1 || bySource[payload.WorldImportSource] != 0 {
			t.Fatalf("final hint-level triples = total:%d bySource:%v, want 1 companion-hint-ladder only", totalLevels, bySource)
		}
		bond, err := normalAuthority.ValidateBond(ctx, bondID, playerID, companionID)
		if err != nil || bond.HintLevel != vocabulary.HintLevelNudge || bond.HintResetRevision == 0 {
			t.Fatalf("final bond = %+v err=%v, want nudge + nonzero original grant watermark", bond, err)
		}
		origWatermark := bond.HintResetRevision
		// Climb nudge -> connect and replay the same grant revision: must be a no-op (no second reset).
		if err := normalAuthority.WithBondTransaction(ctx, bondID, playerID, companionID, func(tx *companion.LadderTransaction) error {
			_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
			return advErr
		}); err != nil {
			t.Fatalf("AdvanceHint after recovery: %v", err)
		}
		resetAgain, err := normalAuthority.ResetHintForKnowledge(ctx, companionID, origWatermark)
		if err != nil || resetAgain {
			t.Fatalf("ResetHintForKnowledge(%d) = (%t, %v), want (false, nil)", origWatermark, resetAgain, err)
		}
	})

	t.Run("interrupted first AdvanceHint and explicit ResetHint recover while unrelated duplicate fails", func(t *testing.T) {
		live := prepareLiveCompanion(t)
		crashingGraph, wrapper := newInterruptingStore(t)
		crashingAuthority, err := companion.NewAuthority(crashingGraph)
		if err != nil {
			t.Fatal(err)
		}
		// Interrupt first AdvanceHint (nudge -> connect) on untouched imported bond.
		err = crashingAuthority.WithBondTransaction(ctx, live.ids.bond, live.ids.player, live.ids.companion,
			func(tx *companion.LadderTransaction) error {
				_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
				return advErr
			})
		if err == nil || !wrapper.interrupted.Load() {
			t.Fatalf("expected interrupted first AdvanceHint, err=%v interrupted=%t", err, wrapper.interrupted.Load())
		}
		midState, _, err := live.graph.GetEntityExact(ctx, live.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		totalLevels, bySource := countPredicateTriples(midState, vocabulary.CompanionBondHintLevel)
		if totalLevels != 2 || bySource[payload.WorldImportSource] != 1 || bySource["companion-hint-ladder"] != 1 {
			t.Fatalf("mid-advance triples = total:%d bySource:%v, want 2", totalLevels, bySource)
		}
		// Ordinary authority recovers connect (different from nudge seed) and advances cleanly to next-step.
		err = live.authority.WithBondTransaction(ctx, live.ids.bond, live.ids.player, live.ids.companion,
			func(tx *companion.LadderTransaction) error {
				if tx.Bond().HintLevel != vocabulary.HintLevelConnect {
					t.Fatalf("recovered level = %s, want connect", tx.Bond().HintLevel)
				}
				_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelConnect)
				return advErr
			})
		if err != nil {
			t.Fatalf("AdvanceHint after interrupted first advance: %v", err)
		}
		bond, err := live.authority.ValidateBond(ctx, live.ids.bond, live.ids.player, live.ids.companion)
		if err != nil || bond.HintLevel != vocabulary.HintLevelNextStep {
			t.Fatalf("bond after sibling advance recovery = %+v err=%v, want next-step", bond, err)
		}

		// Sibling explicit ResetHint recovery on a second untouched imported bond.
		liveReset := prepareLiveCompanion(t)
		crashingGraph2, wrapper2 := newInterruptingStore(t)
		crashingAuthority2, err := companion.NewAuthority(crashingGraph2)
		if err != nil {
			t.Fatal(err)
		}
		_ = crashingAuthority2.WithBondTransaction(ctx, liveReset.ids.bond, liveReset.ids.player, liveReset.ids.companion,
			func(tx *companion.LadderTransaction) error {
				_, advErr := tx.AdvanceHint(ctx, vocabulary.HintLevelNudge)
				return advErr
			})
		if !wrapper2.interrupted.Load() {
			t.Fatal("expected second bond first advance to interrupt")
		}
		resetBond, err := liveReset.authority.ResetHint(ctx, liveReset.ids.bond)
		if err != nil || resetBond.HintLevel != vocabulary.HintLevelNudge {
			t.Fatalf("explicit ResetHint recovery = %+v err=%v, want nudge", resetBond, err)
		}
		afterReset, _, err := liveReset.graph.GetEntityExact(ctx, liveReset.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		totalLevels, bySource = countPredicateTriples(afterReset, vocabulary.CompanionBondHintLevel)
		if totalLevels != 1 || bySource["companion-hint-ladder"] != 1 {
			t.Fatalf("after explicit ResetHint triples = total:%d bySource:%v, want 1 companion-hint-ladder", totalLevels, bySource)
		}

		// Unrelated duplicate triple from an unexpected third source must still fail validation.
		baseMut, err := projection.NewMutationClient(projection.MutationClientConfig{
			NATS: harness.Client, Contracts: projectioncontract.Contracts(), Timeout: graphio.DefaultTimeout,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, curRev, err := liveReset.graph.GetEntityExact(ctx, liveReset.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := baseMut.Reconcile(ctx, projection.ReconcileMutation{
			Contract: projectioncontract.CompanionBondHint.Contract,
			Group:    projectioncontract.CompanionBondHint.Group,
			EntityID: liveReset.ids.bond, ExpectedRevision: curRev,
			Desired: []message.Triple{{
				Subject: liveReset.ids.bond, Predicate: vocabulary.CompanionBondHintLevel.String(),
				Object: string(vocabulary.HintLevelConnect), Source: "rogue-source",
				Timestamp: time.Now().UTC(), Confidence: 1, Context: liveReset.ids.bond,
			}},
			Metadata: projection.MutationMetadata{Source: "rogue-source"},
		}); err != nil {
			t.Fatalf("inject rogue-source duplicate: %v", err)
		}
		if _, err := liveReset.authority.ValidateBond(ctx, liveReset.ids.bond, liveReset.ids.player, liveReset.ids.companion); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ValidateBond with rogue-source duplicate = %v, want ErrBondIntegrity", err)
		}

		// Impossible combination on an untouched imported bond (next-step + watermark 101
		// alongside world-import nudge) must fail ValidateBond and mutating operations with
		// ErrBondIntegrity and leave authoritative revision and world-import seed unchanged.
		liveImpossible := prepareLiveCompanion(t)
		_, impStartRev, err := liveImpossible.graph.GetEntityExact(ctx, liveImpossible.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := baseMut.Reconcile(ctx, projection.ReconcileMutation{
			Contract: projectioncontract.CompanionBondHint.Contract,
			Group:    projectioncontract.CompanionBondHint.Group,
			EntityID: liveImpossible.ids.bond, ExpectedRevision: impStartRev,
			Desired: []message.Triple{
				{
					Subject: liveImpossible.ids.bond, Predicate: vocabulary.CompanionBondHintLevel.String(),
					Object: string(vocabulary.HintLevelNextStep), Source: "companion-hint-ladder",
					Timestamp: time.Now().UTC(), Confidence: 1, Context: liveImpossible.ids.bond,
				},
				{
					Subject: liveImpossible.ids.bond, Predicate: vocabulary.CompanionBondHintResetRevision.String(),
					Object: "101", Source: "companion-hint-ladder",
					Timestamp: time.Now().UTC(), Confidence: 1, Context: liveImpossible.ids.bond,
				},
			},
			Metadata: projection.MutationMetadata{Source: "companion-hint-ladder"},
		}); err != nil {
			t.Fatalf("inject impossible next-step+101 alongside world-import: %v", err)
		}
		_, impInjectedRev, err := liveImpossible.graph.GetEntityExact(ctx, liveImpossible.ids.bond)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := liveImpossible.authority.ValidateBond(ctx, liveImpossible.ids.bond, liveImpossible.ids.player, liveImpossible.ids.companion); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ValidateBond(impossible next-step+101) = %v, want ErrBondIntegrity", err)
		}
		if _, err := liveImpossible.authority.ResetHintForKnowledge(ctx, liveImpossible.ids.companion, 101); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ResetHintForKnowledge(impossible next-step+101) = %v, want ErrBondIntegrity", err)
		}
		if _, err := liveImpossible.authority.ResetHint(ctx, liveImpossible.ids.bond); !errors.Is(err, companion.ErrBondIntegrity) {
			t.Fatalf("ResetHint(impossible next-step+101) = %v, want ErrBondIntegrity", err)
		}
		impAfterState, impAfterRev, err := liveImpossible.graph.GetEntityExact(ctx, liveImpossible.ids.bond)
		if err != nil || impAfterRev != impInjectedRev {
			t.Fatalf("impossible combination mutated revision: got %d want %d (err=%v)", impAfterRev, impInjectedRev, err)
		}
		if totalImp, bySrcImp := countPredicateTriples(impAfterState, vocabulary.CompanionBondHintLevel); totalImp != 2 || bySrcImp[payload.WorldImportSource] != 1 {
			t.Fatalf("impossible combination retired world-import seed: total=%d bySource=%v", totalImp, bySrcImp)
		}
	})
}
