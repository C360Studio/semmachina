package chronicler_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/pkg/projection"
	"github.com/c360studio/semengine/processor/rule/expression"
	"github.com/c360studio/semengine/storage"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/accusation"
	"github.com/c360studio/semmachina/internal/chronicler"
	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/epistemic"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/ledger"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/stage"
	"github.com/c360studio/semmachina/internal/turn"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// spec: chronicler / Numeric ledger-append-sequence Markdown chronicle export and startup repair
func FuzzSlugProperties(f *testing.F) {
	for _, seed := range []string{
		"",
		"   ---   ",
		"../../../etc/passwd",
		"The Gatehouse Falls at Dusk!",
		"日本語とemoji🔥のみ",
		strings.Repeat("A1-", 40),
		strings.Repeat("a", 47) + "-b",
		"Chapter 12: Hollis's Last Watch",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, title string) {
		got := chronicler.Slug(title)
		if len(got) == 0 || len(got) > chronicler.MaxSlugBytes {
			t.Fatalf("Slug(%q) length = %d, want 1..%d (%q)", title, len(got), chronicler.MaxSlugBytes, got)
		}
		if !slugPattern.MatchString(got) {
			t.Fatalf("Slug(%q) = %q, does not match %s", title, got, slugPattern)
		}
		if strings.Contains(got, "..") || strings.ContainsAny(got, `/\`) {
			t.Fatalf("Slug(%q) = %q contains path traversal characters", title, got)
		}
		if second := chronicler.Slug(got); second != got {
			t.Fatalf("Slug is not idempotent: Slug(%q)=%q, Slug(%q)=%q", title, got, got, second)
		}
		hasASCIIAlnum := false
		for i := 0; i < len(title); i++ {
			b := title[i]
			if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
				hasASCIIAlnum = true
				break
			}
		}
		if !hasASCIIAlnum && got != chronicler.DefaultSlug {
			t.Fatalf("Slug(%q) = %q, want fallback %q when input has zero ASCII alphanumerics",
				title, got, chronicler.DefaultSlug)
		}
	})
}

// spec: chronicler / Numeric ledger-append-sequence Markdown chronicle export and startup repair
func TestFilenameAndMarkdownExport_NumericSequenceGapsWideningAndStartupRepair(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}

	for _, tc := range []struct {
		seq   int64
		title string
		want  string
	}{
		{1, "The Gatehouse Falls!", "0001-the-gatehouse-falls.md"},
		{3, "Hollis's Last Watch", "0003-hollis-s-last-watch.md"},
		{4, "A Late Repaired Turn", "0004-a-late-repaired-turn.md"},
		{9999, "Before Ten Thousand", "9999-before-ten-thousand.md"},
		{10000, "Ten Thousand And Beyond", "10000-ten-thousand-and-beyond.md"},
		{42, "??? --- !!!", "0042-vignette.md"},
	} {
		got, err := chronicler.Filename(tc.seq, tc.title)
		if err != nil {
			t.Fatalf("Filename(%d, %q): %v", tc.seq, tc.title, err)
		}
		if got != tc.want {
			t.Fatalf("Filename(%d, %q) = %q, want %q", tc.seq, tc.title, got, tc.want)
		}
	}
	if _, err := chronicler.Filename(0, "zero"); err == nil {
		t.Fatal("Filename(0, ...) succeeded, want rejection of non-positive sequence")
	}

	memContent := newMemContentStore(t)
	memGraph := newFakeChroniclerGraph()
	chronDir := t.TempDir()

	exporter, err := chronicler.NewExporter(
		chronDir, "c360", "local", "world1", memGraph, memContent,
		chronicler.WithReconcilePageLimit(1),
	)
	if err != nil {
		t.Fatalf("NewExporter: %v", err)
	}
	exec, err := chronicler.NewExecutor(memContent, memGraph, exporter,
		chronicler.WithClock(func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) }))
	if err != nil {
		t.Fatalf("NewExecutor: %v", err)
	}

	commitEntry := func(actionSuffix string, seq int64, title, summary, prose, rollRef string) string {
		t.Helper()
		actionID := "act-" + actionSuffix
		turnID := payload.TurnIDForAction(actionID)
		meta := persona.ChroniclerMetadata{
			Identity: persona.Identity{
				TurnEntityID: "c360.local.world1.engine.turn." + turnID,
				TurnID:       turnID,
				ActionID:     actionID,
				SceneID:      "c360.local.world1.world.scene.gatehouse",
			},
			LedgerSequence: seq,
			SalienceLevel:  vocabulary.SalienceHigh,
			SalienceMarker: vocabulary.SalienceMarkerCharacterDeath,
			LocationID:     "c360.local.world1.world.location.gatehouse-place",
			ActorIDs: []string{
				"c360.local.world1.world.character.hollis",
				"c360.local.world1.world.character.rook",
			},
			NarrationRef: "obj://objectstore/turn/" + turnID + "/narration",
			VerdictRef:   "obj://objectstore/turn/" + turnID + "/verdict",
			RollRef:      rollRef,
			EffectsRef:   "obj://objectstore/turn/" + turnID + "/effects",
		}
		stamped := map[string]any{
			persona.MetadataKeyTurnID:       turnID,
			persona.MetadataKeyTurnEntityID: "c360.local.world1.engine.turn." + turnID,
			persona.MetadataKeyActionID:     actionID,
			persona.MetadataKeySceneID:      "c360.local.world1.world.scene.gatehouse",
		}
		if stampErr := meta.StampTo(stamped); stampErr != nil {
			t.Fatalf("StampTo: %v", stampErr)
		}
		res, execErr := exec.Execute(t.Context(), persona.ToolCall{
			ID:   "call-" + turnID,
			Name: persona.ChroniclerToolName,
			Arguments: map[string]any{
				"title":   title,
				"summary": summary,
				"prose":   prose,
			},
			Metadata: stamped,
		})
		if execErr != nil || res.Error != "" || !res.StopLoop {
			t.Fatalf("Execute(%s): res=%+v err=%v", turnID, res, execErr)
		}
		path, pathErr := exporter.PathFor(seq, title)
		if pathErr != nil {
			t.Fatalf("PathFor: %v", pathErr)
		}
		return path
	}

	path1 := commitEntry(
		"1", 1,
		"The Gatehouse Falls",
		"Rook takes the gatehouse without a roll.",
		"Cold iron gives without a sound.",
		"", // no-roll turn omits roll_ref
	)
	turn3ID := payload.TurnIDForAction("act-3")
	path3 := commitEntry(
		"3", 3,
		"Hollis's Last Watch",
		"Hollis falls beside the winch housing.",
		"The lantern gutters out on the wet stones.",
		"obj://objectstore/turn/"+turn3ID+"/roll",
	)
	path10000 := commitEntry(
		"10000", 10000,
		"Ten Thousand Winters",
		"The campaign crosses five digits.",
		"Snow buries the old road.",
		"",
	)

	raw1, err := os.ReadFile(path1)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path1, err)
	}
	doc1 := string(raw1)
	if strings.Contains(doc1, "roll_ref:") {
		t.Fatalf("no-roll chronicle frontmatter included roll_ref:\n%s", doc1)
	}
	for _, want := range []string{
		"sequence: 1\n",
		`title: "The Gatehouse Falls"`,
		"# The Gatehouse Falls\n\nCold iron gives without a sound.\n",
	} {
		if !strings.Contains(doc1, want) {
			t.Fatalf("exported Markdown missing %q:\n%s", want, doc1)
		}
	}

	raw3, err := os.ReadFile(path3)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path3, err)
	}
	if !strings.Contains(string(raw3), `roll_ref: "obj://objectstore/turn/`+turn3ID+`/roll"`) {
		t.Fatalf("rolled chronicle frontmatter omitted roll_ref:\n%s", raw3)
	}
	if filepath.Base(path10000) != "10000-ten-thousand-winters.md" {
		t.Fatalf("10000th filename = %q, want 10000-ten-thousand-winters.md", filepath.Base(path10000))
	}

	// Verify zero temporary files remain in <chronicle_dir>/<world_ns>/.
	dirEntries, err := os.ReadDir(exporter.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, de := range dirEntries {
		if strings.HasSuffix(de.Name(), ".tmp") {
			t.Fatalf("leftover temporary file %q in %s", de.Name(), exporter.Dir())
		}
	}

	// Remove 0003-... before startup repair; ReconcileFiles must reconstruct the
	// byte-identical file from ENTITY_STATES + ObjectStore without touching existing files.
	if err := os.Remove(path3); err != nil {
		t.Fatalf("Remove(%s): %v", path3, err)
	}
	repaired, err := exporter.ReconcileFiles(t.Context())
	if err != nil {
		t.Fatalf("ReconcileFiles: %v", err)
	}
	if repaired != 1 {
		t.Fatalf("ReconcileFiles repaired %d files, want 1", repaired)
	}
	restored3, err := os.ReadFile(path3)
	if err != nil {
		t.Fatalf("ReadFile restored %s: %v", path3, err)
	}
	if string(restored3) != string(raw3) {
		t.Fatalf("restored file differs from original:\ngot:\n%s\nwant:\n%s", restored3, raw3)
	}
}

// spec: chronicler / ObjectStore-first vignette, source-turn accusation routing, and audience-safe fields
func TestExecutor_ObjectStoreBeforeGraphBirthAndOptionalRollRefOmission(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}

	memContent := newMemContentStore(t)
	memGraph := newFakeChroniclerGraph()
	chronDir := t.TempDir()
	exporter, err := chronicler.NewExporter(chronDir, "c360", "local", "world1", memGraph, memContent)
	if err != nil {
		t.Fatalf("NewExporter: %v", err)
	}

	var journal []string
	memGraph.onCreate = func(entity *graph.EntityState) {
		journal = append(journal, "graph_create")
		// At the moment CreateEntity runs, the referenced ObjectStore vignette
		// MUST already be readable (ObjectStore-before-graph ordering), and the
		// Markdown export MUST NOT exist yet (graph-before-export ordering).
		var refStr string
		for _, tr := range entity.Triples {
			if tr.Predicate == vocabulary.ChronicleVignetteRef.String() {
				refStr, _ = tr.Object.(string)
			}
		}
		ref, parseErr := content.ParseRef(refStr)
		if parseErr != nil {
			t.Fatalf("ParseRef(%q) inside CreateEntity: %v", refStr, parseErr)
		}
		if _, getErr := memContent.GetChronicleVignette(t.Context(), ref); getErr != nil {
			t.Fatalf("vignette %s was NOT present in ObjectStore before graph birth: %v", ref, getErr)
		}
		if len(journal) == 1 {
			targetPath, _ := exporter.PathFor(1, "Quiet Victory")
			if _, statErr := os.Stat(targetPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("Markdown file %s existed before first graph CreateEntity completed", targetPath)
			}
		}
	}

	recordingStore := &journalVignetteWriter{
		inner: memContent,
		onPut: func() { journal = append(journal, "objectstore_put") },
	}
	exec, err := chronicler.NewExecutor(recordingStore, memGraph, exporter)
	if err != nil {
		t.Fatalf("NewExecutor: %v", err)
	}

	// Reject malformed / oversized / extra-field calls with model-correctable ToolErrorInvalidArgs.
	for _, badArgs := range []map[string]any{
		{"title": "", "summary": "valid", "prose": "valid"},
		{"title": "valid", "summary": strings.Repeat("x", content.MaxChronicleSummaryBytes+1), "prose": "valid"},
		{"title": "valid", "summary": "valid", "prose": "valid", "extra": true},
	} {
		res, execErr := exec.Execute(t.Context(), persona.ToolCall{
			ID:        "bad",
			Name:      persona.ChroniclerToolName,
			Arguments: badArgs,
		})
		if execErr != nil || res.ErrorKind != persona.ToolErrorInvalidArgs {
			t.Fatalf("bad arguments %v produced res=%+v err=%v, want ToolErrorInvalidArgs", badArgs, res, execErr)
		}
	}

	actionID := "act-noroll"
	turnID := payload.TurnIDForAction(actionID)
	meta := persona.ChroniclerMetadata{
		Identity: persona.Identity{
			TurnEntityID: "c360.local.world1.engine.turn." + turnID,
			TurnID:       turnID,
			ActionID:     actionID,
			SceneID:      "c360.local.world1.world.scene.gatehouse",
		},
		LedgerSequence: 1,
		SalienceLevel:  vocabulary.SalienceModerate,
		SalienceMarker: vocabulary.SalienceMarkerNarrativeTurn,
		LocationID:     "c360.local.world1.world.location.gatehouse-place",
		ActorIDs:       []string{"c360.local.world1.world.character.rook"},
		NarrationRef:   "obj://objectstore/turn/" + turnID + "/narration",
		VerdictRef:     "obj://objectstore/turn/" + turnID + "/verdict",
		RollRef:        "", // no-roll turn
		EffectsRef:     "obj://objectstore/turn/" + turnID + "/effects",
	}
	stamped := map[string]any{
		persona.MetadataKeyTurnID:       turnID,
		persona.MetadataKeyTurnEntityID: "c360.local.world1.engine.turn." + turnID,
		persona.MetadataKeyActionID:     actionID,
		persona.MetadataKeySceneID:      "c360.local.world1.world.scene.gatehouse",
	}
	if err := meta.StampTo(stamped); err != nil {
		t.Fatalf("StampTo: %v", err)
	}
	proseBody := "Rook slips past the iron grate while the rain drowns the winch."
	call := persona.ToolCall{
		ID:   "call-1",
		Name: persona.ChroniclerToolName,
		Arguments: map[string]any{
			"title":   "Quiet Victory",
			"summary": "Rook slips past the gatehouse grate unseen.",
			"prose":   proseBody,
		},
		Metadata: stamped,
	}
	res, err := exec.Execute(t.Context(), call)
	if err != nil || res.Error != "" || !res.StopLoop {
		t.Fatalf("Execute: res=%+v err=%v", res, err)
	}
	if !slices.Equal(journal, []string{"objectstore_put", "graph_create"}) {
		t.Fatalf("write ordering journal = %v, want [objectstore_put graph_create]", journal)
	}

	chronicleID := "c360.local.world1.world.chronicle." + turnID
	created, err := memGraph.GetEntity(t.Context(), chronicleID)
	if err != nil {
		t.Fatalf("GetEntity(%s): %v", chronicleID, err)
	}
	for _, tr := range created.Triples {
		if tr.Predicate == vocabulary.ChronicleProvenanceRollRef.String() {
			t.Fatalf("no-roll chronicle entity unexpectedly stored %s = %v", tr.Predicate, tr.Object)
		}
		if s, ok := tr.Object.(string); ok && strings.Contains(s, proseBody) {
			t.Fatalf("chronicle entity inlined vignette prose in KV predicate %s (violates M3)", tr.Predicate)
		}
	}

	// Idempotent retry when world.chronicle.<turnID> already exists converges cleanly.
	retryRes, retryErr := exec.Execute(t.Context(), call)
	if retryErr != nil || retryRes.Error != "" || !retryRes.StopLoop {
		t.Fatalf("idempotent retry failed: res=%+v err=%v", retryRes, retryErr)
	}
}

// spec: chronicler / CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
func TestIntake_StaleRepairOrderingPackTieBreakAndTurnBoundAccusationHistory(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}

	rules := mustCompileSalienceRules(t)
	baseTime := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)

	// Part 1: Deterministic overlapping equal-level pack tie-break + turn-bound
	// mystery case.accusation_outcome + stale repair protection + pre-existing
	// chronicle suppression + CAS conflict retry.
	memContent := newMemContentStore(t)
	memGraph := newFakeChroniclerGraph()
	memGraph.failNextReconcileConflict = true // exercise RetryRevisionConflict CAS reread

	const (
		worldPrefix = "c360.local.world1"
		sceneID     = worldPrefix + ".world.scene.gatehouse"
		locationID  = worldPrefix + ".world.location.gatehouse-place"
		playerID    = worldPrefix + ".world.player.one"
		rookID      = worldPrefix + ".world.character.rook"
		caseID      = worldPrefix + ".mystery.case.bellweather"
	)
	memGraph.putScene(sceneID, locationID)

	turnAID := payload.TurnIDForAction("act-a")
	turnBID := payload.TurnIDForAction("act-b")
	turnCID := payload.TurnIDForAction("act-c")

	// Turn A: earlier investigation turn (case.accusation_outcome == not-applicable -> ""),
	// narrator salience "none" -> level=none, marker=none (ineligible even when repaired
	// AFTER Turn B enters denouement!).
	manifestA := seedCompletedTurn(t, memContent, memGraph, seededTurnInput{
		actionID:      "act-a",
		sceneID:       sceneID,
		playerID:      playerID,
		recordedAt:    baseTime.Add(1 * time.Minute),
		plausibility:  vocabulary.PlausibilityPlausible,
		risk:          vocabulary.RiskLow,
		consequence:   vocabulary.ConsequenceNone,
		requiresRoll:  false,
		narrationMark: vocabulary.SalienceNone,
		accusation: &content.AccusationRecord{
			TurnID: turnAID,
			Status: content.AccusationNotApplicable,
		},
	})

	decisionBID := strings.Repeat("b", 64)
	// Turn B: solving accusation turn (case.accusation_outcome == "correct" -> high / case-milestone).
	manifestB := seedCompletedTurn(t, memContent, memGraph, seededTurnInput{
		actionID:      "act-b",
		sceneID:       sceneID,
		playerID:      playerID,
		recordedAt:    baseTime.Add(2 * time.Minute),
		plausibility:  vocabulary.PlausibilityCertain,
		risk:          vocabulary.RiskLow,
		consequence:   vocabulary.ConsequenceNone,
		requiresRoll:  false,
		narrationMark: vocabulary.SalienceNone,
		accusation: &content.AccusationRecord{
			TurnID: turnBID,
			Status: content.AccusationResultRecorded,
			Result: &payload.AccusationResult{
				ResultID:   payload.AccusationResultID(turnBID, caseID, decisionBID),
				TurnID:     turnBID,
				CaseID:     caseID,
				DecisionID: decisionBID,
				Outcome:    payload.AccusationCorrect,
			},
		},
	})

	// Turn C: modified natural-12 roll (Dice=[6,6], ModifierTotal=+1 -> dice_total=12, total=13)
	// with high risk AND character death status AND narrator salience "high".
	// Pack order puts character-death BEFORE critical-outcome, so marker MUST be character-death!
	manifestC := seedCompletedTurn(t, memContent, memGraph, seededTurnInput{
		actionID:      "act-c",
		sceneID:       sceneID,
		playerID:      playerID,
		recordedAt:    baseTime.Add(3 * time.Minute),
		plausibility:  vocabulary.PlausibilityPlausible,
		risk:          vocabulary.RiskHigh,
		consequence:   vocabulary.ConsequenceHarm,
		requiresRoll:  true,
		dice:          []int{6, 6},
		modifierTotal: 1,
		effectStatus:  vocabulary.StatusDead,
		narrationMark: vocabulary.SalienceHigh,
	})

	projector := &recordingWorldProjector{
		graph:      memGraph,
		sceneID:    sceneID,
		locationID: locationID,
		playerID:   playerID,
		actorID:    rookID,
	}
	router, err := accusation.NewNarrationRouter(memGraph, memContent, projector, caseID)
	if err != nil {
		t.Fatalf("NewNarrationRouter: %v", err)
	}
	// Freeze each turn's narrator projection at its resolution moment (matching RoleNarrator stage.Spawner).
	for _, m := range []*payload.TurnManifest{manifestA, manifestB, manifestC} {
		freezeTurnProjection(t, memContent, router, worldPrefix+".engine.turn."+m.TurnID, m.TurnID)
	}

	builder, err := persona.NewBuilder(memContent)
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	pub := &recordingTaskPublisher{}
	intake, err := chronicler.NewIntake(chronicler.IntakeConfig{
		Graph:     memGraph,
		Artifacts: memContent,
		Builder:   builder,
		Publisher: pub,
		Threshold: vocabulary.SalienceThresholdModerate,
		Rules:     rules,
	})
	if err != nil {
		t.Fatalf("NewIntake: %v", err)
	}

	// Deliver solving Turn B FIRST (seq 1), then overlapping Turn C SECOND (seq 2),
	// then late-repaired older investigation Turn A THIRD (seq 3)!
	if err := intake.HandleManifest(t.Context(), manifestB, 1); err != nil {
		t.Fatalf("HandleManifest(B): %v", err)
	}
	if err := intake.HandleManifest(t.Context(), manifestC, 2); err != nil {
		t.Fatalf("HandleManifest(C): %v", err)
	}
	if err := intake.HandleManifest(t.Context(), manifestA, 3); err != nil {
		t.Fatalf("HandleManifest(A repaired late): %v", err)
	}

	// Scene salience MUST still reflect newest Turn C (character-death at baseTime+3m),
	// NOT late-repaired older Turn A!
	sceneState, err := memGraph.GetEntity(t.Context(), sceneID)
	if err != nil {
		t.Fatalf("GetEntity(scene): %v", err)
	}
	if got := tripleString(sceneState, vocabulary.SceneSalienceTurn); got != worldPrefix+".engine.turn."+turnCID {
		t.Fatalf("scene.salience.turn = %q, want newest %s (stale repair overwrote scene!)", got, turnCID)
	}
	if got := tripleString(sceneState, vocabulary.SceneSalienceLevel); got != string(vocabulary.SalienceHigh) {
		t.Fatalf("scene.salience.level = %q, want high", got)
	}
	if got := tripleString(sceneState, vocabulary.SceneSalienceMarker); got != string(vocabulary.SalienceMarkerCharacterDeath) {
		t.Fatalf("scene.salience.marker = %q, want first matching high pack rule %q",
			got, vocabulary.SalienceMarkerCharacterDeath)
	}

	// Only B (PurposeDenouement) and C (PurposeNarrator) published chronicler tasks;
	// repaired pre-denouement Turn A stayed ineligible even after B solved the case!
	if len(pub.published) != 2 {
		t.Fatalf("published %d chronicler tasks, want 2 (turn-b and turn-c)", len(pub.published))
	}
	if pub.published[0].msgID != "chronicler-"+turnBID || pub.published[1].msgID != "chronicler-"+turnCID {
		t.Fatalf("published task IDs = [%s, %s], want [chronicler-%s, chronicler-%s]",
			pub.published[0].msgID, pub.published[1].msgID, turnBID, turnCID)
	}
	if projector.purposes[turnBID] != epistemic.PurposeDenouement {
		t.Fatalf("turn-b projected with purpose %q, want %q", projector.purposes[turnBID], epistemic.PurposeDenouement)
	}
	if projector.purposes[turnCID] != epistemic.PurposeNarrator {
		t.Fatalf("turn-c projected with purpose %q, want %q", projector.purposes[turnCID], epistemic.PurposeNarrator)
	}

	// Birth world.chronicle.<turnCID> and redeliver manifestC: pre-publish existence check
	// must skip publishing a duplicate task.
	exec, err := chronicler.NewExecutor(memContent, memGraph, nil)
	if err != nil {
		t.Fatalf("NewExecutor: %v", err)
	}
	var taskEnv struct {
		Payload payload.TaskMessage `json:"payload"`
	}
	if err := json.Unmarshal(pub.published[1].data, &taskEnv); err != nil {
		t.Fatalf("Unmarshal taskC: %v", err)
	}
	if _, err := exec.Execute(t.Context(), persona.ToolCall{
		ID:        "c1",
		Name:      persona.ChroniclerToolName,
		Arguments: map[string]any{"title": "Winch Fall", "summary": "Hollis falls.", "prose": "The winch stops."},
		Metadata:  taskEnv.Payload.Metadata,
	}); err != nil {
		t.Fatalf("Execute turn-c chronicle: %v", err)
	}
	if err := intake.HandleManifest(t.Context(), manifestC, 2); err != nil {
		t.Fatalf("redeliver HandleManifest(C): %v", err)
	}
	if len(pub.published) != 2 {
		t.Fatalf("redelivered manifest after chronicle birth published %d tasks, want still 2", len(pub.published))
	}

	// Part 2: Generated order-dependent history property check against an independent
	// reference model across arbitrary permutations of timestamped turns (including
	// equal-timestamp turn-ID tie-breaks).
	checkStaleRepairReferenceHistory(t, rules, baseTime)
}

func checkStaleRepairReferenceHistory(t *testing.T, rules []world.SalienceRule, baseTime time.Time) {
	t.Helper()
	const (
		worldPrefix = "c360.local.world1"
		sceneID     = worldPrefix + ".world.scene.gatehouse"
		locationID  = worldPrefix + ".world.location.gatehouse-place"
		playerID    = worldPrefix + ".world.player.one"
		rookID      = worldPrefix + ".world.character.rook"
	)
	prop := func(seed int64) bool {
		rng := rand.New(rand.NewSource(seed))
		g := newFakeChroniclerGraph()
		c := newMemContentStore(t)
		g.putScene(sceneID, locationID)
		proj := &recordingWorldProjector{
			graph:      g,
			sceneID:    sceneID,
			locationID: locationID,
			playerID:   playerID,
			actorID:    rookID,
		}
		b, bErr := persona.NewBuilder(c)
		if bErr != nil {
			t.Logf("NewBuilder: %v", bErr)
			return false
		}
		p := &recordingTaskPublisher{}
		in, inErr := chronicler.NewIntake(chronicler.IntakeConfig{
			Graph:     g,
			Artifacts: c,
			Builder:   b,
			Publisher: p,
			Threshold: vocabulary.SalienceThresholdModerate,
			Rules:     rules,
		})
		if inErr != nil {
			t.Logf("NewIntake: %v", inErr)
			return false
		}

		type expectedTurn struct {
			manifest     *payload.TurnManifest
			turnEntityID string
			at           time.Time
			level        vocabulary.SalienceLevel
			marker       vocabulary.SalienceMarker
		}
		marks := []vocabulary.SalienceLevel{
			vocabulary.SalienceNone,
			vocabulary.SalienceLow,
			vocabulary.SalienceModerate,
			vocabulary.SalienceHigh,
		}
		history := make([]expectedTurn, 5)
		for idx := range history {
			actionID := fmt.Sprintf("act-p%d", idx+1)
			turnID := payload.TurnIDForAction(actionID)
			at := baseTime.Add(time.Duration(rng.Intn(4)) * time.Second)
			mark := marks[rng.Intn(len(marks))]
			m := seedCompletedTurn(t, c, g, seededTurnInput{
				actionID:      actionID,
				sceneID:       sceneID,
				playerID:      playerID,
				recordedAt:    at,
				plausibility:  vocabulary.PlausibilityCertain,
				risk:          vocabulary.RiskNone,
				consequence:   vocabulary.ConsequenceNone,
				requiresRoll:  false,
				narrationMark: mark,
			})
			freezeTurnProjection(t, c, proj, worldPrefix+".engine.turn."+turnID, turnID)
			wantMarker := vocabulary.SalienceMarkerNone
			if mark.Positive() {
				wantMarker = vocabulary.SalienceMarkerNarrativeTurn
			}
			history[idx] = expectedTurn{
				manifest:     m,
				turnEntityID: worldPrefix + ".engine.turn." + turnID,
				at:           at.UTC(),
				level:        mark,
				marker:       wantMarker,
			}
		}

		perm := rng.Perm(len(history))
		var oracle expectedTurn
		for step, idx := range perm {
			item := history[idx]
			if err := in.HandleManifest(t.Context(), item.manifest, int64(step+1)); err != nil {
				t.Logf("HandleManifest(%s): %v", item.manifest.TurnID, err)
				return false
			}
			if step == 0 ||
				item.at.After(oracle.at) ||
				(item.at.Equal(oracle.at) && item.turnEntityID > oracle.turnEntityID) {
				oracle = item
			}
		}

		finalScene, getErr := g.GetEntity(t.Context(), sceneID)
		if getErr != nil {
			t.Logf("GetEntity(scene): %v", getErr)
			return false
		}
		return tripleString(finalScene, vocabulary.SceneSalienceTurn) == oracle.turnEntityID &&
			tripleString(finalScene, vocabulary.SceneSalienceLevel) == string(oracle.level) &&
			tripleString(finalScene, vocabulary.SceneSalienceMarker) == string(oracle.marker) &&
			tripleString(finalScene, vocabulary.SceneSalienceAt) == oracle.at.Format(time.RFC3339Nano)
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 40}); err != nil {
		t.Fatalf("stale-repair reference-model property failed: %v", err)
	}
}

// spec: chronicler / CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
// spec: chronicler / ObjectStore-first vignette, source-turn accusation routing, and audience-safe fields
// spec: chronicler / Numeric ledger-append-sequence Markdown chronicle export and startup repair
func TestIntake_LiveAndDelayedManifestAgreeAcrossLocationAndCastChange(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatalf("RegisterPredicates: %v", err)
	}
	const (
		worldPrefix = "c360.local.world1"
		sceneID     = worldPrefix + ".world.scene.gatehouse"
		loc1ID      = worldPrefix + ".world.location.gatehouse-place"
		loc2ID      = worldPrefix + ".world.location.courtyard-place"
		playerID    = worldPrefix + ".world.player.one"
		rookID      = worldPrefix + ".world.character.rook"
		charXID     = worldPrefix + ".world.character.wren-present-on-turn-a"
		charYID     = worldPrefix + ".world.character.stranger-arrived-later"
	)
	rules := mustCompileSalienceRules(t)
	baseTime := time.Date(2026, 12, 11, 16, 0, 0, 0, time.UTC)

	runScenario := func(t *testing.T, mutateRoomBeforeIntake bool) (string, *graph.EntityState, string) {
		t.Helper()
		store := newMemContentStore(t)
		g := newFakeChroniclerGraph()
		g.putScene(sceneID, loc1ID)

		manifestA := seedCompletedTurn(t, store, g, seededTurnInput{
			actionID:      "act-cast-a",
			sceneID:       sceneID,
			playerID:      playerID,
			recordedAt:    baseTime,
			plausibility:  vocabulary.PlausibilityPlausible,
			risk:          vocabulary.RiskHigh,
			consequence:   vocabulary.ConsequenceEscalation,
			requiresRoll:  false,
			narrationMark: vocabulary.SalienceHigh,
		})
		turnEntityID := worldPrefix + ".engine.turn." + manifestA.TurnID

		// Freeze Turn A's resolved narrator projection while Rook and Character X are at loc1ID.
		projSurface := &recordingWorldProjector{
			graph:      g,
			sceneID:    sceneID,
			locationID: loc1ID,
			playerID:   playerID,
			actorID:    rookID,
		}
		frozenA, err := projSurface.Project(t.Context(), epistemic.NarratorAudience(manifestA.TurnID, turnEntityID))
		if err != nil {
			t.Fatalf("project Turn A at resolution: %v", err)
		}
		frozenA.LocationID = loc1ID
		frozenA.Members = append(frozenA.Members, epistemic.Entity{
			ID: charXID,
			Facts: []epistemic.Fact{
				{Predicate: vocabulary.WorldEntityKind, Object: string(vocabulary.EntityKindCharacter)},
				{Predicate: vocabulary.WorldEntityName, Object: "Wren"},
			},
		})
		frozenA.Neighbours = append(frozenA.Neighbours, epistemic.Entity{
			ID: loc1ID,
			Facts: []epistemic.Fact{
				{Predicate: vocabulary.WorldEntityKind, Object: string(vocabulary.EntityKindLocation)},
				{Predicate: vocabulary.WorldEntityName, Object: "Gatehouse Place"},
			},
		})
		frozenBytes, err := epistemic.MarshalTurnProjection(manifestA.TurnID, frozenA)
		if err != nil {
			t.Fatalf("MarshalTurnProjection: %v", err)
		}
		if _, err := store.ClaimTurnProjectionBytes(t.Context(), manifestA.TurnID, frozenBytes); err != nil {
			t.Fatalf("ClaimTurnProjectionBytes: %v", err)
		}

		// In the delayed path, Character X leaves, Character Y arrives, and scene.location.current
		// moves to loc2ID BEFORE Turn A's manifest reaches chronicler.Intake.
		if mutateRoomBeforeIntake {
			g.putScene(sceneID, loc2ID)
		}

		builder, err := persona.NewBuilder(store)
		if err != nil {
			t.Fatalf("NewBuilder: %v", err)
		}
		expDir := t.TempDir()
		exporter, err := chronicler.NewExporter(expDir, "c360", "local", "world1", g, store)
		if err != nil {
			t.Fatalf("NewExporter: %v", err)
		}
		pub := &recordingTaskPublisher{}
		intake, err := chronicler.NewIntake(chronicler.IntakeConfig{
			Graph:     g,
			Artifacts: store,
			Builder:   builder,
			Publisher: pub,
			Exporter:  exporter,
			Threshold: vocabulary.SalienceThresholdModerate,
			Rules:     rules,
		})
		if err != nil {
			t.Fatalf("NewIntake: %v", err)
		}
		if err := intake.HandleManifest(t.Context(), manifestA, 1); err != nil {
			t.Fatalf("HandleManifest: %v", err)
		}
		if len(pub.published) != 1 {
			t.Fatalf("published %d chronicler tasks, want 1", len(pub.published))
		}
		task := decodePublishedTask(t, pub.published[0].data)

		exec, err := chronicler.NewExecutor(store, g, exporter, chronicler.WithClock(func() time.Time { return baseTime }))
		if err != nil {
			t.Fatalf("NewExecutor: %v", err)
		}
		res, err := exec.Execute(t.Context(), persona.ToolCall{
			ID:   "call-1",
			Name: persona.ChroniclerToolName,
			Arguments: map[string]any{
				"title":   "Watch at the Gate",
				"summary": "Rook and Wren held the arch.",
				"prose":   "Torchlight caught the iron bar as Wren leaned on the winch.",
			},
			Metadata: task.Metadata,
		})
		if err != nil || res.Error != "" {
			t.Fatalf("Executor.Execute: res=%+v err=%v", res, err)
		}

		chronID := worldPrefix + ".world.chronicle." + manifestA.TurnID
		chronState, err := g.GetEntity(t.Context(), chronID)
		if err != nil {
			t.Fatalf("GetEntity(%s): %v", chronID, err)
		}
		mdBytes, err := os.ReadFile(filepath.Join(expDir, "world1", "0001-watch-at-the-gate.md"))
		if err != nil {
			t.Fatalf("read exported Markdown: %v", err)
		}
		return task.Prompt, chronState, string(mdBytes)
	}

	livePrompt, liveEntity, liveMD := runScenario(t, false)
	delayedPrompt, delayedEntity, delayedMD := runScenario(t, true)

	if livePrompt != delayedPrompt {
		t.Fatalf("delayed chronicler prompt drifted after cast/location change:\n--- live ---\n%s\n--- delayed ---\n%s",
			livePrompt, delayedPrompt)
	}
	if strings.Contains(delayedPrompt, charYID) || strings.Contains(delayedPrompt, "LaterStranger") ||
		strings.Contains(delayedPrompt, loc2ID) {
		t.Fatalf("delayed chronicler prompt leaked present-day cast or location:\n%s", delayedPrompt)
	}
	if !strings.Contains(delayedPrompt, charXID) || !strings.Contains(delayedPrompt, loc1ID) {
		t.Fatalf("delayed chronicler prompt lost source-turn participant or location:\n%s", delayedPrompt)
	}

	if got := tripleString(delayedEntity, vocabulary.ChronicleSourceLocation); got != loc1ID {
		t.Fatalf("delayed chronicle.source.location = %q, want source-turn %q", got, loc1ID)
	}
	wantActors := []string{rookID, charXID}
	slices.Sort(wantActors)
	gotLiveActors := tripleStrings(liveEntity, vocabulary.ChronicleSourceActor)
	gotDelayedActors := tripleStrings(delayedEntity, vocabulary.ChronicleSourceActor)
	if !slices.Equal(gotDelayedActors, wantActors) || !slices.Equal(gotLiveActors, gotDelayedActors) {
		t.Fatalf("chronicle.source.actor live=%v delayed=%v, want %v", gotLiveActors, gotDelayedActors, wantActors)
	}

	if liveMD != delayedMD {
		t.Fatalf("exported Markdown drifted between live and delayed intake:\n--- live ---\n%s\n--- delayed ---\n%s",
			liveMD, delayedMD)
	}
	if strings.Contains(delayedMD, charYID) || strings.Contains(delayedMD, loc2ID) {
		t.Fatalf("exported Markdown leaked present-day cast or location:\n%s", delayedMD)
	}

	// Sub-case A: Narrator publish-ack loss followed by room & cast change before retry:
	// Narrator task 1, narrator task 2, chronicler prompt, world.chronicle entity, and
	// exported Markdown must ALL describe the winning original room & cast (loc1ID / Wren).
	t.Run("narrator_puback_loss_retry_and_chronicler_share_winning_projection", func(t *testing.T) {
		store := newMemContentStore(t)
		g := newFakeChroniclerGraph()
		g.putScene(sceneID, loc1ID)

		manifestRetry := seedCompletedTurn(t, store, g, seededTurnInput{
			actionID:      "act-puback-retry",
			sceneID:       sceneID,
			playerID:      playerID,
			recordedAt:    baseTime,
			plausibility:  vocabulary.PlausibilityPlausible,
			risk:          vocabulary.RiskHigh,
			consequence:   vocabulary.ConsequenceEscalation,
			requiresRoll:  false,
			narrationMark: vocabulary.SalienceHigh,
		})
		turnEntityID := worldPrefix + ".engine.turn." + manifestRetry.TurnID

		// Before narration commits, turn entity has no turn.narration.ref yet so Guard returns DecisionRun.
		preNarrState, err := g.GetEntity(t.Context(), turnEntityID)
		if err != nil {
			t.Fatalf("GetEntity(turn): %v", err)
		}
		narratingTriples := make([]message.Triple, 0, len(preNarrState.Triples))
		var narrRefTriple message.Triple
		for _, tr := range preNarrState.Triples {
			if tr.Predicate == vocabulary.TurnNarrationRef.String() {
				narrRefTriple = tr
				continue
			}
			if tr.Predicate == vocabulary.TurnPhaseCurrent.String() {
				tr.Object = string(vocabulary.PhaseNarrating)
			}
			narratingTriples = append(narratingTriples, tr)
		}
		g.entities[turnEntityID] = &graph.EntityState{ID: turnEntityID, Triples: narratingTriples, UpdatedAt: baseTime}

		baseProj := &recordingWorldProjector{
			graph:      g,
			sceneID:    sceneID,
			locationID: loc1ID,
			playerID:   playerID,
			actorID:    rookID,
		}
		mutatingProj := &castChangingProjector{
			inner:        baseProj,
			presentActor: charXID,
			presentName:  "Wren",
			locationID:   loc1ID,
		}
		builder, err := persona.NewBuilder(store)
		if err != nil {
			t.Fatalf("NewBuilder: %v", err)
		}
		guard, err := persona.NewGuard(g)
		if err != nil {
			t.Fatalf("NewGuard: %v", err)
		}
		narratorPub := &firstPublishLosesAckPublisher{}
		spawner, err := stage.NewSpawner(
			persona.Narrator(),
			&stubNarratingRecorder{},
			guard,
			mutatingProj,
			builder,
			narratorPub,
			stage.WithTurnProjectionStore(store),
		)
		if err != nil {
			t.Fatalf("NewSpawner(narrator): %v", err)
		}
		trig := stage.Trigger{
			TurnEntityID: turnEntityID,
			TurnID:       manifestRetry.TurnID,
			Subject:      "semmachina.turn.narrating",
		}

		// Attempt 1 publishes narrator task 1 at loc1ID/Wren and loses its PubAck.
		if err := spawner.Run(t.Context(), trig); err == nil {
			t.Fatal("first Spawner.Run with lost PubAck returned nil, want error")
		}
		// Room and cast mutate to loc2ID / LaterStranger BEFORE Attempt 2 retries.
		g.putScene(sceneID, loc2ID)
		mutatingProj.locationID = loc2ID
		mutatingProj.presentActor = charYID
		mutatingProj.presentName = "LaterStranger"

		if err := spawner.Run(t.Context(), trig); err != nil {
			t.Fatalf("second Spawner.Run after lost PubAck: %v", err)
		}
		if len(narratorPub.published) != 2 {
			t.Fatalf("narrator publish count = %d, want 2", len(narratorPub.published))
		}
		narrTask1 := decodePublishedTask(t, narratorPub.published[0].data)
		narrTask2 := decodePublishedTask(t, narratorPub.published[1].data)
		if narrTask1.Prompt != narrTask2.Prompt {
			t.Fatalf("narrator retry prompt drifted after room change:\n1: %s\n2: %s",
				narrTask1.Prompt, narrTask2.Prompt)
		}

		// Complete the turn and run chronicler intake + executor + Markdown export while room is STILL loc2ID/LaterStranger.
		completedTriples := append(narratingTriples, narrRefTriple)
		for idx := range completedTriples {
			if completedTriples[idx].Predicate == vocabulary.TurnPhaseCurrent.String() {
				completedTriples[idx].Object = string(vocabulary.PhaseComplete)
			}
		}
		g.entities[turnEntityID] = &graph.EntityState{ID: turnEntityID, Triples: completedTriples, UpdatedAt: baseTime}

		expDir := t.TempDir()
		exporter, err := chronicler.NewExporter(expDir, "c360", "local", "world1", g, store)
		if err != nil {
			t.Fatalf("NewExporter: %v", err)
		}
		chronPub := &recordingTaskPublisher{}
		intake, err := chronicler.NewIntake(chronicler.IntakeConfig{
			Graph:     g,
			Artifacts: store,
			Builder:   builder,
			Publisher: chronPub,
			Exporter:  exporter,
			Threshold: vocabulary.SalienceThresholdModerate,
			Rules:     rules,
		})
		if err != nil {
			t.Fatalf("NewIntake: %v", err)
		}
		if err := intake.HandleManifest(t.Context(), manifestRetry, 1); err != nil {
			t.Fatalf("HandleManifest: %v", err)
		}
		if len(chronPub.published) != 1 {
			t.Fatalf("chronicler published %d tasks, want 1", len(chronPub.published))
		}
		chronTask := decodePublishedTask(t, chronPub.published[0].data)

		exec, err := chronicler.NewExecutor(store, g, exporter, chronicler.WithClock(func() time.Time { return baseTime }))
		if err != nil {
			t.Fatalf("NewExecutor: %v", err)
		}
		res, err := exec.Execute(t.Context(), persona.ToolCall{
			ID:        "c-retry",
			Name:      persona.ChroniclerToolName,
			Arguments: map[string]any{"title": "Gatehouse Stand", "summary": "Wren held fast.", "prose": "The arch held."},
			Metadata:  chronTask.Metadata,
		})
		if err != nil || res.Error != "" {
			t.Fatalf("Executor.Execute: res=%+v err=%v", res, err)
		}

		chronState, err := g.GetEntity(t.Context(), worldPrefix+".world.chronicle."+manifestRetry.TurnID)
		if err != nil {
			t.Fatalf("GetEntity(chronicle): %v", err)
		}
		mdBytes, err := os.ReadFile(filepath.Join(expDir, "world1", "0001-gatehouse-stand.md"))
		if err != nil {
			t.Fatalf("ReadFile(Markdown): %v", err)
		}
		for surface, text := range map[string]string{
			"narrator_task":     narrTask1.Prompt,
			"chronicler_prompt": chronTask.Prompt,
			"markdown_export":   string(mdBytes),
		} {
			if !strings.Contains(text, loc1ID) || !strings.Contains(text, charXID) {
				t.Fatalf("%s omitted winning source-turn room/cast:\n%s", surface, text)
			}
			if strings.Contains(text, loc2ID) || strings.Contains(text, charYID) || strings.Contains(text, "LaterStranger") {
				t.Fatalf("%s leaked post-mutation room/cast:\n%s", surface, text)
			}
		}
		if got := tripleString(chronState, vocabulary.ChronicleSourceLocation); got != loc1ID {
			t.Fatalf("chronicle.source.location = %q, want %q", got, loc1ID)
		}
		if gotActors := tripleStrings(chronState, vocabulary.ChronicleSourceActor); !slices.Equal(gotActors, wantActors) {
			t.Fatalf("chronicle.source.actor = %v, want %v", gotActors, wantActors)
		}
	})

	// Sub-case B: Pre-existing completed turn with NO frozen projection snapshot (structural salience rule match):
	// Intake derives salience strictly from durable turn evidence (reconciling scene.salience.*)
	// and surfaces ErrHistoricalProjectionUnavailable explicitly before publishing any chronicler
	// task or historical source edges (never falling back to live LaterStranger / loc2ID).
	t.Run("absent_snapshot_on_eligible_turn_refuses_live_fallback_and_surfaces_explicit_error", func(t *testing.T) {
		store := newMemContentStore(t)
		g := newFakeChroniclerGraph()
		g.putScene(sceneID, loc2ID) // scene already moved to loc2ID

		manifestLegacy := seedCompletedTurn(t, store, g, seededTurnInput{
			actionID:      "act-legacy-no-snapshot",
			sceneID:       sceneID,
			playerID:      playerID,
			recordedAt:    baseTime,
			plausibility:  vocabulary.PlausibilityPlausible,
			risk:          vocabulary.RiskHigh,
			consequence:   vocabulary.ConsequenceHarm,
			requiresRoll:  false,
			effectStatus:  vocabulary.StatusDead, // matches structural character_death rule!
			narrationMark: vocabulary.SalienceNone,
		})

		builder, err := persona.NewBuilder(store)
		if err != nil {
			t.Fatalf("NewBuilder: %v", err)
		}
		reg := payloadregistry.New()
		if err := payload.RegisterAllPayloads(reg); err != nil {
			t.Fatalf("RegisterAllPayloads: %v", err)
		}
		pub := &recordingTaskPublisher{}
		intake, err := chronicler.NewIntake(chronicler.IntakeConfig{
			Graph:     g,
			Artifacts: store,
			Builder:   builder,
			Publisher: pub,
			Streams:   &singleSeqStreamLookup{seq: 7},
			Decoder:   message.NewDecoder(reg),
			Threshold: vocabulary.SalienceThresholdModerate,
			Rules:     rules,
		})
		if err != nil {
			t.Fatalf("NewIntake: %v", err)
		}

		err = intake.HandleManifest(t.Context(), manifestLegacy, 7)
		if !errors.Is(err, chronicler.ErrHistoricalProjectionUnavailable) || !errors.Is(err, content.ErrArtifactNotFound) {
			t.Fatalf("HandleManifest(absent snapshot) err = %v, want ErrHistoricalProjectionUnavailable wrapping ErrArtifactNotFound", err)
		}
		if len(pub.published) != 0 {
			t.Fatalf("absent snapshot published %d chronicler task(s), want 0", len(pub.published))
		}
		// Durable turn evidence DID establish scene salience without touching historical room/cast.
		sceneAfter, err := g.GetEntity(t.Context(), sceneID)
		if err != nil {
			t.Fatalf("GetEntity(scene): %v", err)
		}
		if got := tripleString(sceneAfter, vocabulary.SceneSalienceMarker); got != string(vocabulary.SalienceMarkerCharacterDeath) {
			t.Fatalf("scene.salience.marker from durable turn evidence = %q, want %q",
				got, vocabulary.SalienceMarkerCharacterDeath)
		}

		// Consumer Handle terminates unrecoverable missing-snapshot delivery permanently.
		rawEnv, err := json.Marshal(message.NewBaseMessage(manifestLegacy.Schema(), manifestLegacy, "ledger"))
		if err != nil {
			t.Fatalf("marshal manifest envelope: %v", err)
		}
		handleErr := intake.Handle(t.Context(), rawEnv)
		var permErr *natsclient.PermanentDeliveryError
		if !errors.As(handleErr, &permErr) || !errors.Is(handleErr, chronicler.ErrHistoricalProjectionUnavailable) {
			t.Fatalf("Intake.Handle(absent snapshot) err = %v, want PermanentDeliveryError wrapping ErrHistoricalProjectionUnavailable",
				handleErr)
		}
		if len(pub.published) != 0 {
			t.Fatalf("Intake.Handle(absent snapshot) published %d task(s), want 0", len(pub.published))
		}
	})
}

type castChangingProjector struct {
	inner        *recordingWorldProjector
	presentActor string
	presentName  string
	locationID   string
}

func (c *castChangingProjector) Project(
	ctx context.Context,
	audience epistemic.AuthenticatedAudience,
) (*epistemic.Projection, error) {
	p, err := c.inner.Project(ctx, audience)
	if err != nil {
		return nil, err
	}
	p.LocationID = c.locationID
	p.Scene.Facts = []epistemic.Fact{
		{Predicate: vocabulary.WorldEntityKind, Object: string(vocabulary.EntityKindScene)},
		{Predicate: vocabulary.SceneLocationCurrent, Object: c.locationID},
	}
	p.Members = append(p.Members, epistemic.Entity{
		ID: c.presentActor,
		Facts: []epistemic.Fact{
			{Predicate: vocabulary.WorldEntityKind, Object: string(vocabulary.EntityKindCharacter)},
			{Predicate: vocabulary.WorldEntityName, Object: c.presentName},
		},
	})
	return p, nil
}

func decodePublishedTask(t *testing.T, raw []byte) payload.TaskMessage {
	t.Helper()
	var env struct {
		Payload payload.TaskMessage `json:"payload"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode task envelope: %v", err)
	}
	return env.Payload
}

func tripleStrings(state *graph.EntityState, pred vocabulary.Predicate) []string {
	var out []string
	for _, tr := range state.Triples {
		if tr.Predicate == pred.String() {
			if s, ok := tr.Object.(string); ok {
				out = append(out, s)
			}
		}
	}
	slices.Sort(out)
	return out
}

// test doubles ---------------------------------------------------------------

type journalVignetteWriter struct {
	inner *content.Store
	onPut func()
}

func (j *journalVignetteWriter) PutChronicleVignette(
	ctx context.Context,
	v *content.ChronicleVignette,
) (content.Ref, error) {
	if j.onPut != nil {
		j.onPut()
	}
	return j.inner.PutChronicleVignette(ctx, v)
}

type memBackend struct {
	objects map[string][]byte
	claims  map[string][]byte
}

func (m *memBackend) InstanceName() string { return content.ManagedStorageInstance }

func (m *memBackend) Put(_ context.Context, key string, data []byte) error {
	m.objects[key] = slices.Clone(data)
	return nil
}

func (m *memBackend) Get(_ context.Context, key string) ([]byte, error) {
	raw, ok := m.objects[key]
	if !ok {
		return nil, storage.ErrObjectNotFound
	}
	return slices.Clone(raw), nil
}

func (m *memBackend) ClaimExact(_ context.Context, key string, data []byte) ([]byte, error) {
	if m.claims == nil {
		m.claims = map[string][]byte{}
	}
	winner, exists := m.claims[key]
	if !exists {
		winner = slices.Clone(data)
		m.claims[key] = winner
	}
	if resident, hasObj := m.objects[key]; !hasObj {
		m.objects[key] = slices.Clone(winner)
	} else if !slices.Equal(resident, winner) {
		return nil, content.ErrArtifactCorrupt
	}
	return slices.Clone(winner), nil
}

type stubNarratingRecorder struct{}

func (*stubNarratingRecorder) Advance(
	_ context.Context, _, _ string, to vocabulary.TurnPhase,
) (turn.Transition, error) {
	return turn.Transition{Phase: to, Outcome: turn.OutcomeAdvanced}, nil
}

type firstPublishLosesAckPublisher struct {
	published []publishedTask
}

func (p *firstPublishLosesAckPublisher) PublishToStreamWithMsgID(
	_ context.Context, subject string, data []byte, msgID string,
) error {
	p.published = append(p.published, publishedTask{
		subject: subject,
		msgID:   msgID,
		data:    slices.Clone(data),
	})
	if len(p.published) == 1 {
		return errors.New("simulated lost PubAck after broker stored first narrator task")
	}
	return nil
}

type singleSeqStreamLookup struct {
	jetstream.Stream
	seq uint64
}

func (s *singleSeqStreamLookup) GetStream(_ context.Context, name string) (jetstream.Stream, error) {
	if name != ledger.Stream {
		return nil, fmt.Errorf("unexpected stream %q", name)
	}
	return s, nil
}

func (s *singleSeqStreamLookup) GetLastMsgForSubject(_ context.Context, subject string) (*jetstream.RawStreamMsg, error) {
	return &jetstream.RawStreamMsg{Subject: subject, Sequence: s.seq}, nil
}

func freezeTurnProjection(
	t *testing.T,
	store *content.Store,
	projector interface {
		Project(context.Context, epistemic.AuthenticatedAudience) (*epistemic.Projection, error)
	},
	turnEntityID, turnID string,
) {
	t.Helper()
	proj, err := projector.Project(t.Context(), epistemic.NarratorAudience(turnID, turnEntityID))
	if err != nil {
		t.Fatalf("project turn %s at narration: %v", turnID, err)
	}
	raw, err := epistemic.MarshalTurnProjection(turnID, proj)
	if err != nil {
		t.Fatalf("MarshalTurnProjection(%s): %v", turnID, err)
	}
	if _, err := store.ClaimTurnProjectionBytes(t.Context(), turnID, raw); err != nil {
		t.Fatalf("ClaimTurnProjectionBytes(%s): %v", turnID, err)
	}
}

func newMemContentStore(t *testing.T) *content.Store {
	t.Helper()
	store, err := content.NewStore(&memBackend{objects: map[string][]byte{}})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store
}

type fakeChroniclerGraph struct {
	entities                  map[string]*graph.EntityState
	revisions                 map[string]uint64
	failNextReconcileConflict bool
	onCreate                  func(*graph.EntityState)
}

func newFakeChroniclerGraph() *fakeChroniclerGraph {
	return &fakeChroniclerGraph{
		entities:  map[string]*graph.EntityState{},
		revisions: map[string]uint64{},
	}
}

func (g *fakeChroniclerGraph) putScene(sceneID, locationID string) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	g.entities[sceneID] = &graph.EntityState{
		ID: sceneID,
		Triples: []message.Triple{
			{Subject: sceneID, Predicate: vocabulary.WorldEntityKind.String(), Object: string(vocabulary.EntityKindScene), Source: "world-import", Timestamp: now, Confidence: 1},
			{Subject: sceneID, Predicate: vocabulary.SceneLocationCurrent.String(), Object: locationID, Source: "world-import", Timestamp: now, Confidence: 1},
		},
		UpdatedAt: now,
	}
	g.revisions[sceneID] = 1
}

func (g *fakeChroniclerGraph) CreateEntity(
	_ context.Context,
	contract string,
	entity *graph.EntityState,
) (graphio.CreateResult, error) {
	if g.onCreate != nil {
		g.onCreate(entity)
	}
	if _, exists := g.entities[entity.ID]; exists {
		return graphio.CreateResult{}, graphio.ErrEntityExists
	}
	allowed := map[string]bool{}
	for _, pred := range projectioncontract.BirthPredicates(contract) {
		allowed[pred] = true
	}
	for _, tr := range entity.Triples {
		if !allowed[tr.Predicate] {
			return graphio.CreateResult{}, fmt.Errorf("predicate %s is not declared in birth contract %s", tr.Predicate, contract)
		}
	}
	cloned := entity.Clone()
	g.entities[entity.ID] = cloned
	g.revisions[entity.ID] = 1
	return graphio.CreateResult{Entity: cloned.Clone(), Revision: 1}, nil
}

func (g *fakeChroniclerGraph) GetEntity(_ context.Context, id string) (*graph.EntityState, error) {
	state, ok := g.entities[id]
	if !ok {
		return nil, graphio.ErrEntityNotFound
	}
	return state.Clone(), nil
}

func (g *fakeChroniclerGraph) GetEntityExact(_ context.Context, id string) (*graph.EntityState, uint64, error) {
	state, ok := g.entities[id]
	if !ok {
		return nil, 0, graphio.ErrEntityNotFound
	}
	return state.Clone(), g.revisions[id], nil
}

func (g *fakeChroniclerGraph) ReconcileAt(
	_ context.Context,
	target projectioncontract.Target,
	entityID string,
	expectedRevision uint64,
	desired []message.Triple,
) (*graph.EntityState, uint64, error) {
	state, ok := g.entities[entityID]
	if !ok {
		return nil, 0, graphio.ErrEntityNotFound
	}
	if g.failNextReconcileConflict {
		g.failNextReconcileConflict = false
		g.revisions[entityID]++
		return nil, 0, &projection.MutationError{
			Kind:   projection.MutationRevisionConflict,
			Commit: projection.CommitNotCommitted,
		}
	}
	if expectedRevision != 0 && expectedRevision != g.revisions[entityID] {
		return nil, 0, &projection.MutationError{
			Kind:   projection.MutationRevisionConflict,
			Commit: projection.CommitNotCommitted,
		}
	}
	groupPreds := map[string]bool{}
	for _, pred := range projectioncontract.Predicates(target) {
		groupPreds[pred] = true
	}
	kept := make([]message.Triple, 0, len(state.Triples)+len(desired))
	for _, tr := range state.Triples {
		if !groupPreds[tr.Predicate] {
			kept = append(kept, tr)
		}
	}
	for _, tr := range desired {
		if !groupPreds[tr.Predicate] {
			return nil, 0, fmt.Errorf("predicate %s not in %s/%s", tr.Predicate, target.Contract, target.Group)
		}
		kept = append(kept, tr)
	}
	updated := state.Clone()
	updated.Triples = kept
	g.revisions[entityID]++
	g.entities[entityID] = updated
	return updated.Clone(), g.revisions[entityID], nil
}

func (g *fakeChroniclerGraph) EntitiesWithPrefix(
	_ context.Context,
	prefix, cursor string,
	limit int,
) (graphio.PrefixPage, error) {
	var ids []string
	wantPrefix := prefix + "."
	for id := range g.entities {
		if strings.HasPrefix(id, wantPrefix) && id > cursor {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	next := ""
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
		next = ids[len(ids)-1]
	}
	out := make([]graph.EntityState, len(ids))
	for i, id := range ids {
		out[i] = *g.entities[id].Clone()
	}
	return graphio.PrefixPage{Entities: out, NextCursor: next}, nil
}

type recordingWorldProjector struct {
	graph      *fakeChroniclerGraph
	sceneID    string
	locationID string
	playerID   string
	actorID    string
	purposes   map[string]epistemic.Purpose
}

func (p *recordingWorldProjector) Project(
	_ context.Context,
	audience epistemic.AuthenticatedAudience,
) (*epistemic.Projection, error) {
	if p.purposes == nil {
		p.purposes = map[string]epistemic.Purpose{}
	}
	turnID, turnEntityID := audience.TurnIdentity()
	p.purposes[turnID] = audience.Purpose()

	var turnFacts []epistemic.Fact
	if turnState, ok := p.graph.entities[turnEntityID]; ok {
		for _, tr := range turnState.Triples {
			turnFacts = append(turnFacts, epistemic.Fact{
				Predicate: vocabulary.Predicate(tr.Predicate),
				Object:    tr.Object,
			})
		}
	}

	proj := &epistemic.Projection{
		Purpose:      audience.Purpose(),
		TurnID:       turnID,
		TurnEntityID: turnEntityID,
		SceneID:      p.sceneID,
		LocationID:   p.locationID,
		Actor:        epistemic.Actor{PlayerID: p.playerID, CharacterID: p.actorID},
		Turn:         epistemic.Entity{ID: turnEntityID, Facts: turnFacts},
		Scene: epistemic.Entity{
			ID: p.sceneID,
			Facts: []epistemic.Fact{
				{Predicate: vocabulary.WorldEntityKind, Object: string(vocabulary.EntityKindScene)},
				{Predicate: vocabulary.SceneLocationCurrent, Object: p.locationID},
			},
		},
		Members: []epistemic.Entity{
			{
				ID: p.actorID,
				Facts: []epistemic.Fact{
					{Predicate: vocabulary.WorldEntityKind, Object: string(vocabulary.EntityKindCharacter)},
					{Predicate: vocabulary.WorldEntityName, Object: "Rook"},
				},
			},
		},
	}
	if audience.Purpose() == epistemic.PurposeDenouement {
		proj.HasSolution = true
		proj.Solution = epistemic.Solution{
			Culprit: "c360.local.world1.world.character.hollis",
			Method:  "c360.local.world1.mystery.evidence.poison",
			Motive:  "c360.local.world1.mystery.evidence.debt",
		}
	}
	return proj, nil
}

type publishedTask struct {
	subject string
	msgID   string
	data    []byte
}

type recordingTaskPublisher struct {
	published []publishedTask
}

func (p *recordingTaskPublisher) PublishToStreamWithMsgID(
	_ context.Context,
	subject string,
	data []byte,
	msgID string,
) error {
	p.published = append(p.published, publishedTask{
		subject: subject,
		msgID:   msgID,
		data:    slices.Clone(data),
	})
	return nil
}

type seededTurnInput struct {
	actionID      string
	sceneID       string
	playerID      string
	recordedAt    time.Time
	plausibility  vocabulary.Plausibility
	risk          vocabulary.Risk
	consequence   vocabulary.ConsequenceClass
	requiresRoll  bool
	dice          []int
	modifierTotal int
	effectStatus  vocabulary.Status
	narrationMark vocabulary.SalienceLevel
	accusation    *content.AccusationRecord
}

func seedCompletedTurn(
	t *testing.T,
	store *content.Store,
	g *fakeChroniclerGraph,
	in seededTurnInput,
) *payload.TurnManifest {
	t.Helper()
	ctx := t.Context()
	turnID := payload.TurnIDForAction(in.actionID)
	turnEntityID := "c360.local.world1.engine.turn." + turnID

	campaignID := "c360.local.world1.engine.campaign.main"
	actionRef, err := store.PutAction(ctx, turnEntityID, &payload.PlayerAction{
		ActionID:   in.actionID,
		PlayerID:   in.playerID,
		CampaignID: campaignID,
		SceneID:    in.sceneID,
		Text:       "I test action for " + turnID + ".",
		ArrivedAt:  in.recordedAt,
		Channel:    payload.ChannelBinding{Adapter: vocabulary.AdapterWebSocket, ReplyTo: "sess-1"},
	})
	if err != nil {
		t.Fatalf("PutAction: %v", err)
	}

	var intents []payload.EffectIntent
	if in.effectStatus != "" {
		intents = []payload.EffectIntent{{
			Type:   vocabulary.EffectSetStatus,
			Target: "c360.local.world1.world.character.rook",
			Status: in.effectStatus,
		}}
	}
	bands := map[vocabulary.OutcomeBand][]payload.EffectIntent{}
	selectedBand := vocabulary.BandAuto
	if in.requiresRoll {
		selectedBand = vocabulary.BandFull
		bands[vocabulary.BandMiss] = []payload.EffectIntent{}
		bands[vocabulary.BandPartial] = []payload.EffectIntent{}
		bands[vocabulary.BandFull] = intents
	} else {
		bands[vocabulary.BandAuto] = intents
	}
	var modifiers []payload.Modifier
	if in.modifierTotal != 0 {
		modifiers = []payload.Modifier{{
			Source: vocabulary.ModifierEquipment,
			Value:  in.modifierTotal,
			Note:   "lever purchase",
		}}
	}
	scalars := payload.VerdictScalars{
		Plausibility: in.plausibility,
		Risk:         in.risk,
		Consequence:  in.consequence,
		RequiresRoll: in.requiresRoll,
	}
	verdictRef, err := store.PutVerdict(ctx, turnEntityID, &payload.Verdict{
		TurnID:    turnID,
		ActionID:  in.actionID,
		SceneID:   in.sceneID,
		Scalars:   scalars,
		Modifiers: modifiers,
		Bands:     bands,
		Rationale: "Scripted test rationale.",
	})
	if err != nil {
		t.Fatalf("PutVerdict: %v", err)
	}

	var rollRefStr string
	if in.requiresRoll {
		diceSum := 0
		for _, d := range in.dice {
			diceSum += d
		}
		rollRef, rollErr := store.PutRoll(ctx, turnEntityID, &payload.RollResult{
			TurnID:        turnID,
			Mechanic:      vocabulary.Mechanic2d6PbtaV1,
			RNGVersion:    vocabulary.RNGPCGV1,
			Seed:          payload.SeedSource{CampaignID: campaignID, TurnID: turnID},
			Dice:          in.dice,
			Modifiers:     modifiers,
			ModifierTotal: in.modifierTotal,
			Total:         diceSum + in.modifierTotal,
			Band:          selectedBand,
		})
		if rollErr != nil {
			t.Fatalf("PutRoll: %v", rollErr)
		}
		rollRefStr = rollRef.String()
	}

	effectsRef, err := store.PutEffectBatch(ctx, turnEntityID, payload.NewEffectBatch(turnID, selectedBand, intents))
	if err != nil {
		t.Fatalf("PutEffectBatch: %v", err)
	}

	knowledgeRef, err := store.PutKnowledgeReceipt(ctx, turnEntityID, &content.KnowledgeReceipt{
		TurnID: turnID,
		Status: content.KnowledgeNotApplicable,
	})
	if err != nil {
		t.Fatalf("PutKnowledgeReceipt: %v", err)
	}

	compStageRef, err := store.PutCompanionStageRecord(ctx, turnEntityID, &payload.CompanionStageRecord{
		TurnID:   turnID,
		PlayerID: in.playerID,
		Status:   payload.CompanionStageNoActiveBond,
	})
	if err != nil {
		t.Fatalf("PutCompanionStageRecord: %v", err)
	}

	narrationRef, err := store.PutNarration(ctx, turnEntityID, &content.Narration{
		TurnID:   turnID,
		Band:     selectedBand,
		Prose:    "Scripted narration for " + turnID + ".",
		Salience: in.narrationMark,
	})
	if err != nil {
		t.Fatalf("PutNarration: %v", err)
	}

	triples := []message.Triple{
		{Subject: turnEntityID, Predicate: vocabulary.TurnPhaseCurrent.String(), Object: string(vocabulary.PhaseComplete), Source: "test", Timestamp: in.recordedAt},
		{Subject: turnEntityID, Predicate: vocabulary.TurnActionPlayer.String(), Object: in.playerID, Source: "test", Timestamp: in.recordedAt},
		{Subject: turnEntityID, Predicate: vocabulary.TurnActionScene.String(), Object: in.sceneID, Source: "test", Timestamp: in.recordedAt},
		{Subject: turnEntityID, Predicate: vocabulary.TurnActionRef.String(), Object: actionRef.String(), Source: "test", Timestamp: in.recordedAt},
		{Subject: turnEntityID, Predicate: vocabulary.TurnVerdictRef.String(), Object: verdictRef.String(), Source: "test", Timestamp: in.recordedAt},
		{Subject: turnEntityID, Predicate: vocabulary.TurnEffectsRef.String(), Object: effectsRef.String(), Source: "test", Timestamp: in.recordedAt},
		{Subject: turnEntityID, Predicate: vocabulary.TurnKnowledgeRef.String(), Object: knowledgeRef.String(), Source: "test", Timestamp: in.recordedAt},
		{Subject: turnEntityID, Predicate: vocabulary.TurnCompanionStageRef.String(), Object: compStageRef.String(), Source: "test", Timestamp: in.recordedAt},
		{Subject: turnEntityID, Predicate: vocabulary.TurnNarrationRef.String(), Object: narrationRef.String(), Source: "test", Timestamp: in.recordedAt},
	}
	if rollRefStr != "" {
		triples = append(triples, message.Triple{
			Subject: turnEntityID, Predicate: vocabulary.TurnRollRef.String(), Object: rollRefStr, Source: "test", Timestamp: in.recordedAt,
		})
	}
	if in.accusation != nil {
		accRef, accErr := store.PutAccusationRecord(ctx, turnEntityID, in.accusation)
		if accErr != nil {
			t.Fatalf("PutAccusationRecord: %v", accErr)
		}
		triples = append(triples, message.Triple{
			Subject: turnEntityID, Predicate: vocabulary.TurnAccusationRef.String(), Object: accRef.String(), Source: "test", Timestamp: in.recordedAt,
		})
	}
	g.entities[turnEntityID] = &graph.EntityState{ID: turnEntityID, Triples: triples, UpdatedAt: in.recordedAt}
	g.revisions[turnEntityID] = 1

	gate, err := scalars.RollGate()
	if err != nil {
		t.Fatalf("RollGate: %v", err)
	}
	return &payload.TurnManifest{
		TurnID:         turnID,
		ActionID:       in.actionID,
		CampaignID:     "c360.local.world1.engine.campaign.main",
		PlayerID:       in.playerID,
		SceneID:        in.sceneID,
		Phase:          vocabulary.PhaseComplete,
		RecordedAt:     in.recordedAt,
		RollGate:       &gate,
		ActionRef:      actionRef.String(),
		VerdictRef:     verdictRef.String(),
		RollRef:        rollRefStr,
		EffectBatchRef: effectsRef.String(),
		NarrationRef:   narrationRef.String(),
	}
}

func mustCompileSalienceRules(t *testing.T) []world.SalienceRule {
	t.Helper()
	rules := []world.SalienceRule{
		{
			ID: "character_death",
			Conditions: []expression.ConditionExpression{
				{Field: "effects.statuses", Operator: expression.OpArrayContains, Value: "dead"},
			},
			Level:  vocabulary.SalienceHigh,
			Marker: vocabulary.SalienceMarkerCharacterDeath,
		},
		{
			ID:    "critical_outcome",
			Logic: expression.LogicAnd,
			Conditions: []expression.ConditionExpression{
				{Field: "roll.dice_total", Operator: expression.OpIn, Value: []any{float64(2), float64(12)}},
				{Field: "verdict.risk", Operator: expression.OpEqual, Value: "high"},
			},
			Level:  vocabulary.SalienceHigh,
			Marker: vocabulary.SalienceMarkerCriticalOutcome,
		},
		{
			ID: "case_solved",
			Conditions: []expression.ConditionExpression{
				{Field: "case.accusation_outcome", Operator: expression.OpEqual, Value: "correct"},
			},
			Level:  vocabulary.SalienceHigh,
			Marker: vocabulary.SalienceMarkerCaseMilestone,
		},
	}
	for i := range rules {
		if err := expression.Compile(rules[i].Conditions); err != nil {
			t.Fatalf("Compile(%s): %v", rules[i].ID, err)
		}
	}
	return rules
}

func tripleString(state *graph.EntityState, pred vocabulary.Predicate) string {
	for _, tr := range state.Triples {
		if tr.Predicate == pred.String() {
			s, _ := tr.Object.(string)
			return s
		}
	}
	return ""
}
