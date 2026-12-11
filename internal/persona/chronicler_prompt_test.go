package persona_test

import (
	"context"
	"strings"
	"testing"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"

	"github.com/c360studio/semmachina/internal/accusation"
	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/epistemic"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

type routerProjectionStub struct {
	caseID     string
	states     map[string]*graph.EntityState
	accusation map[string]*content.AccusationRecord
}

func (s *routerProjectionStub) GetEntity(_ context.Context, id string) (*graph.EntityState, error) {
	st, ok := s.states[id]
	if !ok {
		return nil, content.ErrArtifactNotFound
	}
	return st, nil
}

func (s *routerProjectionStub) GetAccusationRecord(_ context.Context, ref content.Ref) (*content.AccusationRecord, error) {
	rec, ok := s.accusation[ref.Key]
	if !ok {
		return nil, content.ErrArtifactNotFound
	}
	return rec, nil
}

func (s *routerProjectionStub) PutAccusationRecord(
	_ context.Context, _ string, record *content.AccusationRecord,
) (content.Ref, error) {
	key, err := content.KeyFor(vocabulary.TurnAccusationRef, content.SubjectTurn, record.TurnID)
	if err != nil {
		return content.Ref{}, err
	}
	s.accusation[key] = record
	return content.Ref{Instance: testInstance, Key: key}, nil
}

func (s *routerProjectionStub) Project(
	_ context.Context, audience epistemic.AuthenticatedAudience,
) (*epistemic.Projection, error) {
	p := audience.Purpose()
	proj := &epistemic.Projection{
		Purpose:      p,
		TurnID:       testTurnID,
		TurnEntityID: testTurnEntityID,
		SceneID:      testSceneID,
	}
	if p == epistemic.PurposeDenouement {
		proj.HasSolution = true
		proj.Solution = epistemic.Solution{
			Culprit: "c360.semmachina.world1.starter.character.judith-solution-canary",
			Method:  "c360.semmachina.world1.starter.item.wire-solution-canary",
			Motive:  "c360.semmachina.world1.starter.evidence.motive-solution-canary",
		}
	}
	return proj, nil
}

// spec: chronicler / ObjectStore-first vignette, source-turn accusation routing, and audience-safe fields
func TestBuilderChronicle_AudienceSafeArtifactsNoRollAndNarrationRouterIsolation(t *testing.T) {
	// 1. Eligible no-roll turn: includes audience-safe committed fields, omits unselected bands & CaseDecisionRecord.
	f := newPromptFixture(t)
	f.view.Purpose = epistemic.PurposeNarrator
	f.view.Actor.PlayerID = testPlayerID
	f.view.Actor.CharacterID = testCharacterID

	verdictRef := refFor(t, vocabulary.TurnVerdictRef)
	effectsRef := refFor(t, vocabulary.TurnEffectsRef)
	narrationRef := refFor(t, vocabulary.TurnNarrationRef)
	caseDecisionRef := refFor(t, vocabulary.TurnCaseDecisionRef)

	f.artifacts.decisions[caseDecisionRef.Key] = &payload.CaseDecisionRecord{
		TurnID: testTurnID,
		Status: payload.CaseDecisionStatusDecision,
		Decision: &payload.CaseDecision{
			DecisionID: "PRIVATE-CASE-DECISION-CANARY",
			TurnID:     testTurnID,
			CaseID:     "c360.semmachina.world1.mystery.case.secret",
			ActorID:    testCharacterID,
			Kind:       payload.CaseDecisionObserve,
		},
	}
	f.artifacts.verdicts[verdictRef.Key] = &payload.Verdict{
		TurnID: testTurnID,
		Scalars: payload.VerdictScalars{
			Plausibility: vocabulary.PlausibilityCertain,
			Risk:         vocabulary.RiskNone,
			Consequence:  vocabulary.ConsequenceNone,
			RequiresRoll: false,
		},
		Bands: map[vocabulary.OutcomeBand][]payload.EffectIntent{
			vocabulary.BandAuto: {{
				Type:   vocabulary.EffectSetStatus,
				Target: testSentryID,
				Status: vocabulary.StatusFrightened,
			}},
			vocabulary.BandMiss: {{
				Type:   vocabulary.EffectSetStatus,
				Target: "c360.semmachina.world1.starter.character.unselected-band-canary",
				Status: vocabulary.StatusDead,
			}},
		},
		Rationale: "RATIONALE-SAFE-CANARY",
	}
	f.artifacts.effects[effectsRef.Key] = &payload.EffectBatch{
		BatchID: "batch-1",
		TurnID:  testTurnID,
		Band:    vocabulary.BandAuto,
		Intents: []payload.EffectIntent{{
			Type:   vocabulary.EffectSetStatus,
			Target: testSentryID,
			Status: vocabulary.StatusFrightened,
		}},
	}
	f.artifacts.narrations[narrationRef.Key] = &content.Narration{
		TurnID:   testTurnID,
		Band:     vocabulary.BandAuto,
		Prose:    "NARRATION-PROSE-SAFE-CANARY",
		Salience: vocabulary.SalienceHigh,
	}

	noRollManifest := &payload.TurnManifest{
		TurnID:         testTurnID,
		ActionID:       testActionID,
		CampaignID:     "c360.semmachina.world1.engine.campaign.main",
		SceneID:        testSceneID,
		PlayerID:       testPlayerID,
		Phase:          vocabulary.PhaseComplete,
		ActionRef:      refFor(t, vocabulary.TurnActionRef).String(),
		VerdictRef:     verdictRef.String(),
		RollRef:        "",
		EffectBatchRef: effectsRef.String(),
		NarrationRef:   narrationRef.String(),
		RecordedAt:     testTime,
	}

	req, err := f.builder.Chronicle(t.Context(), f.view, noRollManifest)
	if err != nil {
		t.Fatalf("Builder.Chronicle (no-roll): %v", err)
	}
	for _, want := range []string{
		testActionText,
		"RATIONALE-SAFE-CANARY",
		"band: auto (no roll)",
		string(vocabulary.StatusFrightened),
		"NARRATION-PROSE-SAFE-CANARY",
		"salience: high",
		persona.ChroniclerToolName,
	} {
		if !strings.Contains(req.Prompt, want) {
			t.Fatalf("chronicler prompt missing expected field %q:\n%s", want, req.Prompt)
		}
	}
	for _, forbidden := range []string{
		"unselected-band-canary",
		"PRIVATE-CASE-DECISION-CANARY",
		"Authorized canonical solution",
	} {
		if strings.Contains(req.Prompt, forbidden) {
			t.Fatalf("chronicler prompt leaked forbidden field %q:\n%s", forbidden, req.Prompt)
		}
	}

	// 2. Source-turn NarrationRouter isolation when live case is ALREADY in denouement:
	//    pre-denouement repaired Turn A stays on PurposeNarrator (solution withheld),
	//    while solving Turn B upgrades to PurposeDenouement (solution included).
	const caseID = "c360.semmachina.world1.mystery.case.bellweather"
	accRef := refFor(t, vocabulary.TurnAccusationRef)
	stub := &routerProjectionStub{
		caseID: caseID,
		states: map[string]*graph.EntityState{
			caseID: {
				ID: caseID,
				Triples: []message.Triple{{
					Subject:   caseID,
					Predicate: vocabulary.CaseLifecyclePhase.String(),
					Object:    string(vocabulary.CasePhaseDenouement),
				}},
			},
			testTurnEntityID: {
				ID: testTurnEntityID,
				Triples: []message.Triple{{
					Subject:   testTurnEntityID,
					Predicate: vocabulary.TurnAccusationRef.String(),
					Object:    accRef.String(),
				}},
			},
		},
		accusation: map[string]*content.AccusationRecord{
			accRef.Key: {
				TurnID: testTurnID,
				Status: content.AccusationNotApplicable,
			},
		},
	}
	router, err := accusation.NewNarrationRouter(stub, stub, stub, caseID)
	if err != nil {
		t.Fatalf("NewNarrationRouter: %v", err)
	}

	// Turn A: turn.accusation.ref is not-applicable even though live case is denouement.
	projA, err := router.Project(t.Context(), epistemic.NarratorAudience(testTurnID, testTurnEntityID))
	if err != nil {
		t.Fatalf("router.Project Turn A: %v", err)
	}
	projA.Turn = f.view.Turn
	projA.Scene = f.view.Scene
	projA.Actor = f.view.Actor
	projA.Members = f.view.Members
	projA.Neighbours = f.view.Neighbours
	reqA, err := f.builder.Chronicle(t.Context(), projA, noRollManifest)
	if err != nil {
		t.Fatalf("Builder.Chronicle Turn A: %v", err)
	}
	if projA.Purpose != epistemic.PurposeNarrator || strings.Contains(reqA.Prompt, "solution-canary") {
		t.Fatalf("repaired pre-denouement Turn A leaked canonical solution (purpose=%s):\n%s", projA.Purpose, reqA.Prompt)
	}

	// Turn B: turn.accusation.ref carries AccusationCorrect -> upgrades to PurposeDenouement.
	decID := strings.Repeat("a", 64)
	stub.accusation[accRef.Key] = &content.AccusationRecord{
		TurnID: testTurnID,
		Status: content.AccusationResultRecorded,
		Result: &payload.AccusationResult{
			ResultID:   payload.AccusationResultID(testTurnID, caseID, decID),
			TurnID:     testTurnID,
			CaseID:     caseID,
			DecisionID: decID,
			Outcome:    payload.AccusationCorrect,
		},
	}
	projB, err := router.Project(t.Context(), epistemic.NarratorAudience(testTurnID, testTurnEntityID))
	if err != nil {
		t.Fatalf("router.Project Turn B: %v", err)
	}
	projB.Turn = f.view.Turn
	projB.Scene = f.view.Scene
	projB.Actor = f.view.Actor
	projB.Members = f.view.Members
	projB.Neighbours = f.view.Neighbours
	reqB, err := f.builder.Chronicle(t.Context(), projB, noRollManifest)
	if err != nil {
		t.Fatalf("Builder.Chronicle Turn B: %v", err)
	}
	if projB.Purpose != epistemic.PurposeDenouement || !strings.Contains(reqB.Prompt, "judith-solution-canary") {
		t.Fatalf("solving Turn B missing authorized denouement solution (purpose=%s):\n%s", projB.Purpose, reqB.Prompt)
	}
}

// spec: chronicler / ObjectStore-first vignette, source-turn accusation routing, and audience-safe fields
// spec: epistemic-projection / One audience selector controls persona context
func TestBuilderChronicleAndNarrate_EnforceEffectAudienceAuthorizationAcrossAllIntentTypes(t *testing.T) {
	const (
		authLocID       = "c360.local.world1.world.location.gatehouse-authorized"
		offViewLocID    = "c360.local.world1.world.location.secret-vault-canary"
		offViewTargetID = "c360.local.world1.world.character.offview-culprit-canary"
		offViewObjectID = "c360.local.world1.world.item.offview-murder-wire-canary"
		offViewCompID   = "c360.local.world1.world.character.offview-companion-canary"
	)

	f := newPromptFixture(t,
		fact(vocabulary.TurnEffectsBatch, payload.BatchIDForTurn(testTurnID)),
	)
	f.view.Purpose = epistemic.PurposeNarrator
	f.view.LocationID = authLocID
	f.view.Neighbours = append(f.view.Neighbours, entityWith(authLocID,
		triple(authLocID, vocabulary.WorldEntityKind, string(vocabulary.EntityKindLocation)),
		triple(authLocID, vocabulary.WorldEntityName, "Authorized Gatehouse Place"),
	))

	stamina := 3
	intents := []payload.EffectIntent{
		// Authorized controls across all 5 closed EffectTypes:
		{Type: vocabulary.EffectSetAttribute, Target: testCharacterID, Attribute: vocabulary.AttributeStamina, Value: &stamina},
		{Type: vocabulary.EffectSetStatus, Target: testSentryID, Status: vocabulary.StatusWounded},
		{Type: vocabulary.EffectMoveEntity, Target: testCharacterID, Location: authLocID},
		{Type: vocabulary.EffectAddRelationship, Target: testCharacterID, Relation: vocabulary.RelationAlliedWith, Object: testSentryID},
		{Type: vocabulary.EffectRemoveRelationship, Target: testCharacterID, Relation: vocabulary.RelationCarries, Object: testCrowbarID},
		// Off-view destination on visible actor (exact reviewer overlay probe):
		{Type: vocabulary.EffectMoveEntity, Target: testSentryID, Location: offViewLocID},
		// Off-view target across status, attribute, move, and relationship intents:
		{Type: vocabulary.EffectSetStatus, Target: offViewTargetID, Status: vocabulary.StatusDead},
		{Type: vocabulary.EffectSetAttribute, Target: offViewTargetID, Attribute: vocabulary.AttributeHealth, Value: &stamina},
		{Type: vocabulary.EffectMoveEntity, Target: offViewTargetID, Location: authLocID},
		{Type: vocabulary.EffectAddRelationship, Target: offViewTargetID, Relation: vocabulary.RelationKnows, Object: testCharacterID},
		// Off-view relationship object on visible actor (add + remove):
		{Type: vocabulary.EffectAddRelationship, Target: testCharacterID, Relation: vocabulary.RelationCarries, Object: offViewObjectID},
		{Type: vocabulary.EffectRemoveRelationship, Target: testSentryID, Relation: vocabulary.RelationKnows, Object: offViewObjectID},
	}

	verdict := &payload.Verdict{
		TurnID: testTurnID, ActionID: testActionID, SceneID: testSceneID,
		Scalars: payload.VerdictScalars{
			Plausibility: vocabulary.PlausibilityCertain,
			Risk:         vocabulary.RiskNone,
			Consequence:  vocabulary.ConsequenceNone,
			RequiresRoll: false,
		},
		Bands:     payload.EffectBands{vocabulary.BandAuto: intents},
		Rationale: "Testing effect audience filtering.",
	}
	verdictRef := f.storeVerdict(t, verdict)
	effectsRef := refFor(t, vocabulary.TurnEffectsRef)
	narrationRef := refFor(t, vocabulary.TurnNarrationRef)
	f.artifacts.effects[effectsRef.Key] = &payload.EffectBatch{
		BatchID: payload.BatchIDForTurn(testTurnID),
		TurnID:  testTurnID,
		Band:    vocabulary.BandAuto,
		Intents: intents,
	}
	f.artifacts.narrations[narrationRef.Key] = &content.Narration{
		TurnID:   testTurnID,
		Band:     vocabulary.BandAuto,
		Prose:    "The scuffle settles.",
		Salience: vocabulary.SalienceModerate,
	}
	manifest := &payload.TurnManifest{
		TurnID:         testTurnID,
		ActionID:       testActionID,
		CampaignID:     "c360.semmachina.world1.engine.campaign.main",
		SceneID:        testSceneID,
		PlayerID:       testPlayerID,
		Phase:          vocabulary.PhaseComplete,
		ActionRef:      refFor(t, vocabulary.TurnActionRef).String(),
		VerdictRef:     verdictRef.String(),
		EffectBatchRef: effectsRef.String(),
		NarrationRef:   narrationRef.String(),
		RecordedAt:     testTime,
	}

	chronReq, err := f.builder.Chronicle(t.Context(), f.view, manifest)
	if err != nil {
		t.Fatalf("Builder.Chronicle: %v", err)
	}
	narrReq, err := f.builder.Narrate(t.Context(), f.view)
	if err != nil {
		t.Fatalf("Builder.Narrate: %v", err)
	}

	wantAuthorizedLines := []string{
		"- " + testCharacterID + ": stamina is now 3",
		"- " + testSentryID + ": is now wounded",
		"- " + testCharacterID + ": is now at " + authLocID,
		"- " + testCharacterID + ": now allied-with " + testSentryID,
		"- " + testCharacterID + ": no longer carries " + testCrowbarID,
		"- " + testSentryID + ": moved",
	}
	forbiddenOffViewIDs := []string{
		offViewLocID,
		offViewTargetID,
		offViewObjectID,
	}
	for surface, prompt := range map[string]string{
		"Builder.Chronicle": chronReq.Prompt,
		"Builder.Narrate":   narrReq.Prompt,
	} {
		for _, wantLine := range wantAuthorizedLines {
			if !strings.Contains(prompt, wantLine) {
				t.Fatalf("%s omitted authorized intent line %q:\n%s", surface, wantLine, prompt)
			}
		}
		for _, forbidden := range forbiddenOffViewIDs {
			if strings.Contains(prompt, forbidden) {
				t.Fatalf("%s leaked off-view entity %q:\n%s", surface, forbidden, prompt)
			}
		}
	}

	// Non-empty EffectBatch containing ONLY off-view targets must omit off-view IDs AND
	// must NOT falsely claim "No structural world changes were committed."
	offViewOnlyIntents := []payload.EffectIntent{
		{Type: vocabulary.EffectSetStatus, Target: offViewTargetID, Status: vocabulary.StatusDead},
		{Type: vocabulary.EffectAddRelationship, Target: testCharacterID, Relation: vocabulary.RelationCarries, Object: offViewObjectID},
	}
	f.artifacts.verdicts[verdictRef.Key].Bands = payload.EffectBands{vocabulary.BandAuto: offViewOnlyIntents}
	f.artifacts.effects[effectsRef.Key] = &payload.EffectBatch{
		BatchID: payload.BatchIDForTurn(testTurnID),
		TurnID:  testTurnID,
		Band:    vocabulary.BandAuto,
		Intents: offViewOnlyIntents,
	}
	offViewOnlyChron, err := f.builder.Chronicle(t.Context(), f.view, manifest)
	if err != nil {
		t.Fatalf("Builder.Chronicle (off-view-only batch): %v", err)
	}
	offViewOnlyNarr, err := f.builder.Narrate(t.Context(), f.view)
	if err != nil {
		t.Fatalf("Builder.Narrate (off-view-only batch): %v", err)
	}
	if strings.Contains(offViewOnlyChron.Prompt, "No structural world changes were committed.") {
		t.Fatalf("Builder.Chronicle falsely claimed zero structural changes when all effects were off-view:\n%s",
			offViewOnlyChron.Prompt)
	}
	for surface, prompt := range map[string]string{
		"Builder.Chronicle(off-view-only)": offViewOnlyChron.Prompt,
		"Builder.Narrate(off-view-only)":   offViewOnlyNarr.Prompt,
	} {
		if !strings.Contains(prompt, "Nothing visible in this scene changed.") {
			t.Fatalf("%s missing filtered-empty visibility wording:\n%s", surface, prompt)
		}
		for _, forbidden := range forbiddenOffViewIDs {
			if strings.Contains(prompt, forbidden) {
				t.Fatalf("%s leaked off-view entity %q:\n%s", surface, forbidden, prompt)
			}
		}
	}

	// Sibling narrationContext check: off-view CompanionDecision.CompanionID must fail closed.
	compDecisionRef := refFor(t, vocabulary.TurnCompanionDecisionRef)
	compStageRef := refFor(t, vocabulary.TurnCompanionStageRef)
	dec := &payload.CompanionDecision{
		TurnID: testTurnID, ContextRef: testSceneID, PlayerID: testPlayerID,
		CompanionID: offViewCompID, Kind: payload.CompanionDecisionHint,
		HintLevel: vocabulary.HintLevelNudge,
	}
	dec.DecisionID = payload.CompanionDecisionID(dec.TurnID, dec.ContextRef, dec.PlayerID, dec.CompanionID)
	f.artifacts.companionDecisions[compDecisionRef.Key] = dec
	f.artifacts.companionStages[compStageRef.Key] = &payload.CompanionStageRecord{
		TurnID: testTurnID, PlayerID: testPlayerID, CompanionID: offViewCompID,
		BondID: "c360.local.world1.companion.companion-bond.offview",
		Status: payload.CompanionStageDecision, TriggerKind: vocabulary.CompanionTriggerPlayerHint,
		TriggerSource: vocabulary.CompanionTriggerSourceCaseDecision, DecisionRef: compDecisionRef.String(),
	}
	f.view.Turn.Facts = append(f.view.Turn.Facts, epistemic.Fact{
		Predicate: vocabulary.TurnCompanionDecisionRef, Object: compDecisionRef.String(),
	})
	if _, err := f.builder.Chronicle(t.Context(), f.view, manifest); err == nil {
		t.Fatal("Builder.Chronicle accepted off-view CompanionDecision.CompanionID")
	}
	if _, err := f.builder.Narrate(t.Context(), f.view); err == nil {
		t.Fatal("Builder.Narrate accepted off-view CompanionDecision.CompanionID")
	}
}
