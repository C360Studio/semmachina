//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/fixtures"
	"github.com/c360studio/semmachina/internal/boot"
	"github.com/c360studio/semmachina/internal/chronicler"
	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/epistemic"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/ledger"
	"github.com/c360studio/semmachina/internal/mockmodel"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/playersocket"
	"github.com/c360studio/semmachina/internal/rulepack"
	"github.com/c360studio/semmachina/internal/scene"
	"github.com/c360studio/semmachina/internal/stage"
	"github.com/c360studio/semmachina/internal/turn"
	"github.com/c360studio/semmachina/internal/vocabulary"
	worldpkg "github.com/c360studio/semmachina/internal/world"
)

func withChronicleDir(dir string) worldOption {
	return func(cfg *boot.Config) { cfg.ChronicleDir = dir }
}

// spec: chronicler / Numeric ledger-append-sequence Markdown chronicle export and startup repair
func TestE2E_ChroniclerSalientSequenceObjectStorePublicEntityAndStartupFileRepair(t *testing.T) {
	replaceBrokerWithFresh(t)

	chronDir := t.TempDir()
	w := newWorld(
		t,
		chroniclerSeqWorldNS,
		"chronicler-sequence",
		withCampaignSeed(pinnedSeed(t)),
		withChronicleDir(chronDir),
	)
	player := w.dial(t)

	// Turn 1 (ledger sequence 1): eligible no-roll turn elevated by narrator salience "moderate".
	resp1 := player.submit(t, "chron-seq-1", "I slip the warm loaf under my coat before taking the road.")
	if resp1.Status != payload.StatusAccepted {
		t.Fatalf("turn 1 submission refused: %+v", resp1.Refusal)
	}
	turn1EntityID := w.turnEntity(t, resp1.TurnID)
	if phase := awaitTerminal(t, turn1EntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn 1 ended in %s", phase)
	}
	_ = player.await(t, playersocket.FrameTurnDelivery, turnBudget)
	manifest1 := awaitManifest(t, resp1.TurnID)
	if manifest1.RollRef != "" {
		t.Fatalf("no-roll turn 1 manifest unexpectedly carried RollRef %q", manifest1.RollRef)
	}

	// Turn 2 (ledger sequence 2): ordinary unchronicled turn creating a numeric sequence gap (1 -> 3).
	resp2 := player.submit(t, "chron-seq-2", "I wait under the dripping portcullis and listen.")
	if resp2.Status != payload.StatusAccepted {
		t.Fatalf("turn 2 submission refused: %+v", resp2.Refusal)
	}
	turn2EntityID := w.turnEntity(t, resp2.TurnID)
	if phase := awaitTerminal(t, turn2EntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn 2 ended in %s", phase)
	}
	_ = player.await(t, playersocket.FrameTurnDelivery, turnBudget)
	_ = awaitManifest(t, resp2.TurnID)

	// Turn 3 (ledger sequence 3): pinned modified natural-12 ([6, 6] + 1 = 13) high-risk turn
	// that also marks Hollis dead while narrator marks "high". Both character_death (high) and
	// critical_outcome (high) match; pack order puts character_death first.
	resp3 := player.submit(t, chroniclerNat12Key, "I throw my weight on the crowbar and drop the counterweight.")
	if resp3.Status != payload.StatusAccepted {
		t.Fatalf("turn 3 submission refused: %+v", resp3.Refusal)
	}
	if resp3.TurnID != chroniclerNat12TurnID {
		t.Fatalf("turn 3 derived ID %q, want pinned %q", resp3.TurnID, chroniclerNat12TurnID)
	}
	turn3EntityID := w.turnEntity(t, resp3.TurnID)
	if phase := awaitTerminal(t, turn3EntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn 3 ended in %s", phase)
	}
	_ = player.await(t, playersocket.FrameTurnDelivery, turnBudget)
	manifest3 := awaitManifest(t, resp3.TurnID)
	if manifest3.RollRef == "" {
		t.Fatal("rolled turn 3 manifest omitted RollRef")
	}

	chron1ID := w.entity(string(vocabulary.EntityKindChronicle), resp1.TurnID)
	chron2ID := w.entity(string(vocabulary.EntityKindChronicle), resp2.TurnID)
	chron3ID := w.entity(string(vocabulary.EntityKindChronicle), resp3.TurnID)

	awaitFact(t, chron1ID, vocabulary.ChronicleVignetteRef, turnBudget)
	awaitFact(t, chron3ID, vocabulary.ChronicleVignetteRef, turnBudget)

	if _, err := graphStore(t).GetEntity(t.Context(), chron2ID); !errors.Is(err, graphio.ErrEntityNotFound) {
		t.Fatalf("ordinary turn 2 unexpectedly birthed %s (err=%v)", chron2ID, err)
	}

	// Verify Markdown exports 0001-<slug1>.md and 0003-<slug3>.md (with no 0002-*.md).
	exportDir := filepath.Join(chronDir, chroniclerSeqWorldNS)
	path1 := filepath.Join(exportDir, "0001-bread-taken-at-dusk.md")
	path3 := filepath.Join(exportDir, "0003-hollis-s-last-watch.md")
	awaitFile(t, path1, turnBudget)
	awaitFile(t, path3, turnBudget)

	entries, err := os.ReadDir(exportDir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", exportDir, err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	wantFiles := []string{"0001-bread-taken-at-dusk.md", "0003-hollis-s-last-watch.md"}
	if !slices.Equal(names, wantFiles) {
		t.Fatalf("exported chronicle files = %v, want %v", names, wantFiles)
	}

	md1, err := os.ReadFile(path1)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path1, err)
	}
	if strings.Contains(string(md1), "roll_ref:") {
		t.Fatalf("no-roll chronicle Markdown 0001 included roll_ref:\n%s", md1)
	}
	md3, err := os.ReadFile(path3)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path3, err)
	}
	if !strings.Contains(string(md3), "roll_ref:") || !strings.Contains(string(md3), `salience_marker: "character-death"`) {
		t.Fatalf("rolled overlapping chronicle Markdown 0003 missing roll_ref or character-death marker:\n%s", md3)
	}

	// Verify ObjectStore vignettes, no-roll roll-ref omission, overlapping pack-order marker
	// selection ("character-death"), scene salience triples, public epistemic projection, and spend.
	chron1State := entityState(t, chron1ID)
	requireAbsent(t, chron1ID, vocabulary.ChronicleProvenanceRollRef,
		"no-roll turn 1 must omit chronicle.provenance.roll-ref")
	if got := stringObject(t, chron1State, vocabulary.ChronicleEntrySequence); got != "1" {
		t.Fatalf("chronicle 1 sequence = %q, want 1", got)
	}
	if got := stringObject(t, chron1State, vocabulary.ChronicleSalienceMarker); got != string(vocabulary.SalienceMarkerNarrativeTurn) {
		t.Fatalf("chronicle 1 marker = %q, want %q", got, vocabulary.SalienceMarkerNarrativeTurn)
	}

	chron3State := entityState(t, chron3ID)
	if got := stringObject(t, chron3State, vocabulary.ChronicleEntrySequence); got != "3" {
		t.Fatalf("chronicle 3 sequence = %q, want 3", got)
	}
	if got := stringObject(t, chron3State, vocabulary.ChronicleSalienceMarker); got != string(vocabulary.SalienceMarkerCharacterDeath) {
		t.Fatalf("chronicle 3 marker = %q, want pack-order winner %q", got, vocabulary.SalienceMarkerCharacterDeath)
	}
	if got := stringObject(t, chron3State, vocabulary.ChronicleProvenanceRollRef); got != manifest3.RollRef {
		t.Fatalf("chronicle 3 roll-ref = %q, want %q", got, manifest3.RollRef)
	}

	store := w.contentStore(t)
	vigRef1, err := content.ParseRef(stringObject(t, chron1State, vocabulary.ChronicleVignetteRef))
	if err != nil {
		t.Fatalf("ParseRef(vig1): %v", err)
	}
	vig1, err := store.GetChronicleVignette(t.Context(), vigRef1)
	if err != nil || !strings.Contains(vig1.Prose, "northern road") {
		t.Fatalf("GetChronicleVignette(1) = %+v, err=%v", vig1, err)
	}
	vigRef3, err := content.ParseRef(stringObject(t, chron3State, vocabulary.ChronicleVignetteRef))
	if err != nil {
		t.Fatalf("ParseRef(vig3): %v", err)
	}
	vig3, err := store.GetChronicleVignette(t.Context(), vigRef3)
	if err != nil || !strings.Contains(vig3.Prose, "counterweight thundered") {
		t.Fatalf("GetChronicleVignette(3) = %+v, err=%v", vig3, err)
	}

	sceneState := entityState(t, w.sceneID)
	if got := stringObject(t, sceneState, vocabulary.SceneSalienceMarker); got != string(vocabulary.SalienceMarkerCharacterDeath) {
		t.Fatalf("scene.salience.marker = %q, want %q", got, vocabulary.SalienceMarkerCharacterDeath)
	}
	if got := stringObject(t, sceneState, vocabulary.SceneSalienceTurn); got != turn3EntityID {
		t.Fatalf("scene.salience.turn = %q, want %q", got, turn3EntityID)
	}

	// Verify world.chronicle is public in epistemic.Projector when present in a projection batch.
	requireChroniclePubliclyProjectable(t, w, turn3EntityID, chron1ID, chron3ID)

	// Verify attributable spend on agent.spend.chronicler and exact call budget (3 turns, 2 chronicles).
	requireCallBudget(t, w, 3, 3)
	if got := len(w.mock.CallsFor("chronicler")); got != 2 {
		t.Fatalf("chronicler calls = %d, want 2", got)
	}
	requireChroniclerSpendEvents(t, w, 2)

	// Delete 0003-hollis-s-last-watch.md, delete semmachina-chronicler-intake so replay re-evaluates
	// CAMPAIGN_LEDGER from sequence 1, and restart: startup repair + replay must reconstruct
	// 0003-hollis-s-last-watch.md byte-identically, preserve pack-order marker "character-death",
	// and make ZERO additional model calls!
	w.crash()
	if err := os.Remove(path3); err != nil {
		t.Fatalf("Remove(%s): %v", path3, err)
	}
	if err := jetStream(t).DeleteConsumer(t.Context(), ledger.Stream, chronicler.ConsumerName); err != nil {
		t.Fatalf("DeleteConsumer(%s): %v", chronicler.ConsumerName, err)
	}
	w.boot(t)
	awaitConsumerAckFloor(t, ledger.Stream, chronicler.ConsumerName, 3, turnBudget)

	repaired3, err := os.ReadFile(path3)
	if err != nil {
		t.Fatalf("ReadFile repaired %s: %v", path3, err)
	}
	if !bytes.Equal(repaired3, md3) {
		t.Fatalf("repaired 0003 file differs after restart:\ngot:\n%s\nwant:\n%s", repaired3, md3)
	}
	if got := stringObject(t, entityState(t, chron3ID), vocabulary.ChronicleSalienceMarker); got != string(vocabulary.SalienceMarkerCharacterDeath) {
		t.Fatalf("after replay chronicle 3 marker = %q, want %q", got, vocabulary.SalienceMarkerCharacterDeath)
	}
	if got := stringObject(t, entityState(t, w.sceneID), vocabulary.SceneSalienceMarker); got != string(vocabulary.SalienceMarkerCharacterDeath) {
		t.Fatalf("after replay scene.salience.marker = %q, want %q", got, vocabulary.SalienceMarkerCharacterDeath)
	}
	if got := len(w.mock.CallsFor("chronicler")); got != 2 {
		t.Fatalf("restart + replay made %d total chronicler calls, want still 2 (zero extra calls)", got)
	}
}

// spec: chronicler / CAMPAIGN_LEDGER intake, PERSONA_DISPATCH duplicate suppression, and background execution
func TestE2E_ChroniclerPersonaDispatchSuppressesPreBirthAndPostExhaustionDuplicates(t *testing.T) {
	replaceBrokerWithFresh(t)

	w := newWorld(t, "e2echrondedup", "chronicler-dedup-and-exhaustion")
	bgConsumer := persona.BackgroundRunnerConsumerName
	releaseBG := pauseConsumer(t, persona.TaskStream, bgConsumer)

	player := w.dial(t)

	// Turn 1: pause background runner so chronicler-<turn1> sits queued on AGENT BEFORE
	// <prefix>.world.chronicle.<turn1> exists, then enqueue a second copy on AGENT.
	resp1 := player.submit(t, "dedup-1", "I claim the rations beneath the tolling gatehouse bell.")
	if resp1.Status != payload.StatusAccepted {
		t.Fatalf("turn 1 submission refused: %+v", resp1.Refusal)
	}
	turn1EntityID := w.turnEntity(t, resp1.TurnID)
	if phase := awaitTerminal(t, turn1EntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn 1 ended in %s", phase)
	}
	_ = player.await(t, playersocket.FrameTurnDelivery, turnBudget)
	_ = awaitManifest(t, resp1.TurnID)
	requireQueued(t, persona.TaskStream, bgConsumer, 30*time.Second)

	chron1ID := w.entity(string(vocabulary.EntityKindChronicle), resp1.TurnID)
	if _, err := graphStore(t).GetEntity(t.Context(), chron1ID); !errors.Is(err, graphio.ErrEntityNotFound) {
		t.Fatalf("chronicle 1 existed before background consumer ran (err=%v)", err)
	}

	bgSubject := persona.BackgroundTaskSubjectFor(persona.RoleChronicler)
	rawTask1 := lastStreamMsgBytes(t, persona.TaskStream, bgSubject)
	if !bytes.Contains(rawTask1, []byte("chronicler-"+resp1.TurnID)) {
		t.Fatalf("captured background task does not name chronicler-%s: %s", resp1.TurnID, rawTask1)
	}
	// Publish a second copy without Nats-Msg-Id so AGENT holds TWO queued copies before entity birth.
	dupSeq1 := publishDuplicateToStream(t, persona.TaskStream, bgSubject, rawTask1)

	releaseBG()
	awaitFact(t, chron1ID, vocabulary.ChronicleVignetteRef, turnBudget)
	awaitConsumerAckFloor(t, persona.TaskStream, bgConsumer, dupSeq1, turnBudget)

	if got := len(w.mock.CallsFor("chronicler")); got != 1 {
		t.Fatalf("two pre-birth chronicler task copies made %d provider calls, want 1", got)
	}

	// Turn 2: scripted chronicler returns plain text twice, exhausting ChroniclerMaxIterations=2
	// without birthing world.chronicle.<turn2>. Source turn MUST remain PhaseComplete, and a
	// duplicate delivery after terminal exhaustion MUST buy zero additional provider calls.
	resp2 := player.submit(t, "dedup-2", "I swear beneath the iron arch that I will not return.")
	if resp2.Status != payload.StatusAccepted {
		t.Fatalf("turn 2 submission refused: %+v", resp2.Refusal)
	}
	turn2EntityID := w.turnEntity(t, resp2.TurnID)
	if phase := awaitTerminal(t, turn2EntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn 2 ended in %s", phase)
	}
	_ = player.await(t, playersocket.FrameTurnDelivery, turnBudget)
	_ = awaitManifest(t, resp2.TurnID)

	rawTask2, seq2 := awaitBackgroundTaskForTurn(t, resp2.TurnID, turnBudget)
	awaitConsumerAckFloor(t, persona.TaskStream, bgConsumer, seq2, turnBudget)
	// Also wait for LoopFailureWatcher to drain agent.failed.chronicler so we prove
	// the failure notification was processed and bypassed without touching Turn 2's phase.
	awaitLoopFailuresDrained(t, turnBudget)

	if phase := phaseOf(t, turn2EntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn 2 phase after chronicler exhaustion = %s, want %s", phase, vocabulary.PhaseComplete)
	}
	chron2ID := w.entity(string(vocabulary.EntityKindChronicle), resp2.TurnID)
	if _, err := graphStore(t).GetEntity(t.Context(), chron2ID); !errors.Is(err, graphio.ErrEntityNotFound) {
		t.Fatalf("exhausted chronicler unexpectedly birthed %s (err=%v)", chron2ID, err)
	}
	if got := len(w.mock.CallsFor("chronicler")); got != 3 {
		t.Fatalf("chronicler calls after 2-iteration exhaustion = %d, want 3 (1 + 2)", got)
	}

	// Deliver a duplicate of chronicler-<turn2> AFTER terminal failure (when still no chronicle
	// entity exists!): PERSONA_DISPATCH completion must suppress it with 0 extra provider calls.
	dupSeq2 := publishDuplicateToStream(t, persona.TaskStream, bgSubject, rawTask2)
	awaitConsumerAckFloor(t, persona.TaskStream, bgConsumer, dupSeq2, turnBudget)

	if got := len(w.mock.CallsFor("chronicler")); got != 3 {
		t.Fatalf("post-exhaustion duplicate bought %d extra chronicler call(s), want 0", got-3)
	}
	if phase := phaseOf(t, turn2EntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn 2 phase after post-exhaustion duplicate = %s, want %s", phase, vocabulary.PhaseComplete)
	}
	requireCallBudget(t, w, 2, 2)
}

// spec: chronicler / ObjectStore-first vignette, source-turn accusation routing, and audience-safe fields
func TestE2E_MysteryChroniclerPreservesTurnBoundEligibilityAndAudienceIsolationAcrossLateRepair(t *testing.T) {
	replaceBrokerWithFresh(t)

	const ns = "e2echronmystery"
	chronDir := t.TempDir()
	w := newMysteryChroniclerWorld(t, ns, chronDir)
	player := w.dial(t)

	caseID := w.entity("case", "bellweather-case")
	culpritID := w.entity("character", "judith-bell")
	methodID := w.entity("item", "bell-wire")
	motiveID := w.entity("evidence", "evidence-motive")
	beatriceID := w.entity("character", "beatrice-crome")
	arthurID := w.entity("character", "arthur-fenwick")
	feteLocID := w.entity("location", "fete-green-place")
	parishLocID := w.entity("location", "parish-hall-place")

	// Turn 0 (ordinary investigation turn, narrator salience "none", ledger seq 1):
	// evaluated live during discovery -> ineligible (case.accusation_outcome == "").
	resp0 := player.submit(t, "mys-chron-0", bellweatherBodyObservation)
	if resp0.Status != payload.StatusAccepted {
		t.Fatalf("turn 0 refused: %+v", resp0.Refusal)
	}
	turn0EntityID := w.turnEntity(t, resp0.TurnID)
	if phase := awaitTerminal(t, turn0EntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn 0 ended in %s", phase)
	}
	_ = player.await(t, playersocket.FrameTurnDelivery, turnBudget)
	_ = awaitManifest(t, resp0.TurnID)
	awaitConsumerAckFloor(t, ledger.Stream, chronicler.ConsumerName, 1, turnBudget)
	if got := len(w.mock.CallsFor("chronicler")); got != 0 {
		t.Fatalf("ordinary investigation turn 0 triggered %d chronicler call(s) live, want 0", got)
	}

	// Pause CAMPAIGN_LEDGER's resolved-turn writer so salient investigation Turn A completes in
	// ENTITY_STATES without being archived yet; delete its queued resolved notification to stage
	// the exact missed-notification repair ledger.Writer.Reconcile performs after Turn B enters denouement.
	releaseLedger := pauseConsumer(t, rulepack.StageStream, ledger.ConsumerName)

	respA := player.submit(t, "mys-chron-a", "I investigate the fete green and find the cut wire by the maze.")
	if respA.Status != payload.StatusAccepted {
		t.Fatalf("turn A refused: %+v", respA.Refusal)
	}
	turnAEntityID := w.turnEntity(t, respA.TurnID)
	if phase := awaitTerminal(t, turnAEntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn A ended in %s", phase)
	}
	_ = player.await(t, playersocket.FrameTurnDelivery, turnBudget)
	requireQueued(t, rulepack.StageStream, ledger.ConsumerName, 30*time.Second)
	deleteResolvedNotificationForTurn(t, turnAEntityID)
	releaseLedger()

	if count := manifestsFor(t, respA.TurnID); count != 0 {
		t.Fatalf("turn A already has %d manifest(s) before repair, want 0", count)
	}

	// Solving Turn B (case.accusation_outcome == "correct"): transitions bellweather-case into
	// denouement, archives at numeric CAMPAIGN_LEDGER sequence 2, and chronicles with authorized
	// PurposeDenouement disclosure.
	respB := player.submit(t, "mys-chron-b",
		"I accuse Judith Bell: the bell wire, motivated by Harold's dismissal threat.")
	if respB.Status != payload.StatusAccepted {
		t.Fatalf("turn B refused: %+v", respB.Refusal)
	}
	turnBEntityID := w.turnEntity(t, respB.TurnID)
	if phase := awaitTerminal(t, turnBEntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn B ended in %s", phase)
	}
	_ = player.await(t, playersocket.FrameTurnDelivery, turnBudget)
	awaitCasePhase(t, caseID, vocabulary.CasePhaseDenouement)
	_ = awaitManifest(t, respB.TurnID)

	chronBID := w.entity(string(vocabulary.EntityKindChronicle), respB.TurnID)
	awaitFact(t, chronBID, vocabulary.ChronicleVignetteRef, turnBudget)
	exportDir := filepath.Join(chronDir, ns)
	pathB := filepath.Join(exportDir, "0002-bellweather-unmasked.md")
	awaitFile(t, pathB, turnBudget)

	if got := len(w.mock.CallsFor("chronicler")); got != 1 {
		t.Fatalf("chronicler calls after solving turn B = %d, want 1", got)
	}
	chronBCallBody := w.mock.CallsFor("chronicler")[0].Body
	for _, disclosed := range []string{culpritID, methodID, motiveID} {
		if !bytes.Contains(chronBCallBody, []byte(disclosed)) {
			t.Fatalf("solving turn B chronicler prompt omitted authorized denouement solution %q:\n%s",
				disclosed, chronBCallBody)
		}
	}

	// Restart while live case phase is denouement, ALSO resetting semmachina-chronicler-intake so:
	//   1) ledger.Writer.Reconcile repairs pre-denouement Turn A onto CAMPAIGN_LEDGER at sequence 3;
	//   2) Turn 0 (seq 1) is re-evaluated after denouement and stays ineligible (case.accusation_outcome == "");
	//   3) Turn B (seq 2) skips re-dispatch because world.chronicle.<turnB> exists;
	//   4) Turn A (seq 3) runs chronicling while live case is in denouement, and accusation.NarrationRouter
	//      keeps Turn A on PurposeNarrator (zero solution or truth-status leakage in raw HTTP bytes)
	//      while scene.salience.turn preserves newer Turn B!
	w.crash()
	if err := jetStream(t).DeleteConsumer(t.Context(), ledger.Stream, chronicler.ConsumerName); err != nil {
		t.Fatalf("DeleteConsumer(%s): %v", chronicler.ConsumerName, err)
	}
	w.boot(t)

	_ = awaitManifest(t, respA.TurnID)
	chronAID := w.entity(string(vocabulary.EntityKindChronicle), respA.TurnID)
	awaitFact(t, chronAID, vocabulary.ChronicleVignetteRef, turnBudget)
	awaitConsumerAckFloor(t, ledger.Stream, chronicler.ConsumerName, 3, turnBudget)

	pathA := filepath.Join(exportDir, "0003-wire-by-the-maze.md")
	awaitFile(t, pathA, turnBudget)

	// Ordinary investigation Turn 0 MUST still have no chronicle entity even after post-denouement replay!
	chron0ID := w.entity(string(vocabulary.EntityKindChronicle), resp0.TurnID)
	if _, err := graphStore(t).GetEntity(t.Context(), chron0ID); !errors.Is(err, graphio.ErrEntityNotFound) {
		t.Fatalf("ordinary investigation turn 0 retroactively chronicled after denouement (%s, err=%v)", chron0ID, err)
	}

	if got := len(w.mock.CallsFor("chronicler")); got != 2 {
		t.Fatalf("total chronicler calls after late repair = %d, want 2 (turn B + repaired turn A)", got)
	}
	chronACallBody := w.mock.CallsFor("chronicler")[1].Body
	for _, forbidden := range []string{
		culpritID,
		"Judith Bell",
		motiveID,
		"Threatened churchwarden dismissal",
		"case.solution.culprit",
		"case.solution.method",
		"case.solution.motive",
		"belief.content.truth-status",
		"Authorized canonical solution",
	} {
		if bytes.Contains(chronACallBody, []byte(forbidden)) {
			t.Fatalf("repaired pre-denouement turn A chronicler request leaked forbidden secret %q:\n%s",
				forbidden, chronACallBody)
		}
	}
	if !bytes.Contains(chronACallBody, []byte("evidence-wire")) {
		t.Fatalf("repaired turn A chronicler request omitted Rowan's legitimately earned evidence-wire:\n%s",
			chronACallBody)
	}

	// Verify numeric CAMPAIGN_LEDGER append sequences (Turn B = 2, late-repaired Turn A = 3)
	// and verify stale repair of older Turn A did NOT overwrite newer Turn B's scene.salience.turn!
	if got := stringObject(t, entityState(t, chronBID), vocabulary.ChronicleEntrySequence); got != "2" {
		t.Fatalf("chronicle B sequence = %q, want 2", got)
	}
	if got := stringObject(t, entityState(t, chronAID), vocabulary.ChronicleEntrySequence); got != "3" {
		t.Fatalf("late-repaired chronicle A sequence = %q, want 3", got)
	}
	feteScene := entityState(t, w.sceneID)
	if got := stringObject(t, feteScene, vocabulary.SceneSalienceTurn); got != turnBEntityID {
		t.Fatalf("scene.salience.turn after repairing older turn A = %q, want newer turn B %q",
			got, turnBEntityID)
	}

	// Delayed chronicler intake across a real-broker cast change + off-view move destination:
	// Pause semmachina-chronicler-intake while Turn C completes with beatrice-crome present and
	// arthur-fenwick absent; then run Turn D moving beatrice-crome to off-view parish-hall-place
	// and arthur-fenwick onto fete-green-place; then unpause chronicler intake so Turn C is
	// processed AFTER the cast change.
	playerAfterBoot := w.dial(t)
	releaseChronicler := pauseConsumer(t, ledger.Stream, chronicler.ConsumerName)

	respC := playerAfterBoot.submit(t, "mys-chron-c", "I take Beatrice Crome's final statement by the marquee.")
	if respC.Status != payload.StatusAccepted {
		t.Fatalf("turn C refused: %+v", respC.Refusal)
	}
	turnCEntityID := w.turnEntity(t, respC.TurnID)
	if phase := awaitTerminal(t, turnCEntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn C ended in %s", phase)
	}
	_ = playerAfterBoot.await(t, playersocket.FrameTurnDelivery, turnBudget)
	_ = awaitManifest(t, respC.TurnID)

	respD := playerAfterBoot.submit(t, "mys-chron-d", "Beatrice withdraws to the parish hall as Arthur Fenwick steps onto the green.")
	if respD.Status != payload.StatusAccepted {
		t.Fatalf("turn D refused: %+v", respD.Refusal)
	}
	turnDEntityID := w.turnEntity(t, respD.TurnID)
	if phase := awaitTerminal(t, turnDEntityID); phase != vocabulary.PhaseComplete {
		t.Fatalf("turn D ended in %s", phase)
	}
	_ = playerAfterBoot.await(t, playersocket.FrameTurnDelivery, turnBudget)
	_ = awaitManifest(t, respD.TurnID)

	releaseChronicler()

	chronCID := w.entity(string(vocabulary.EntityKindChronicle), respC.TurnID)
	chronDID := w.entity(string(vocabulary.EntityKindChronicle), respD.TurnID)
	awaitFact(t, chronCID, vocabulary.ChronicleVignetteRef, turnBudget)
	awaitFact(t, chronDID, vocabulary.ChronicleVignetteRef, turnBudget)
	awaitConsumerAckFloor(t, ledger.Stream, chronicler.ConsumerName, 5, turnBudget)

	pathC := filepath.Join(exportDir, "0004-statement-by-the-marquee.md")
	pathD := filepath.Join(exportDir, "0005-changing-witnesses.md")
	awaitFile(t, pathC, turnBudget)
	awaitFile(t, pathD, turnBudget)

	if got := len(w.mock.CallsFor("chronicler")); got != 4 {
		t.Fatalf("total chronicler calls = %d, want 4", got)
	}
	chronCCallBody := w.mock.CallsFor("chronicler")[2].Body
	chronDCallBody := w.mock.CallsFor("chronicler")[3].Body

	// Delayed Turn C must preserve source-turn participant beatrice-crome and exclude later-arriving arthur-fenwick.
	for _, wantC := range []string{beatriceID, "Dr Beatrice Crome", feteLocID} {
		if !bytes.Contains(chronCCallBody, []byte(wantC)) {
			t.Fatalf("delayed turn C chronicler prompt lost source-turn fact %q:\n%s", wantC, chronCCallBody)
		}
	}
	for _, forbiddenC := range []string{arthurID, "Arthur Fenwick", parishLocID} {
		if bytes.Contains(chronCCallBody, []byte(forbiddenC)) {
			t.Fatalf("delayed turn C chronicler prompt leaked present-day cast or off-view place %q:\n%s",
				forbiddenC, chronCCallBody)
		}
	}
	// Turn D moved beatrice-crome to off-view parish-hall-place; destination ID must be omitted from prompt!
	if bytes.Contains(chronDCallBody, []byte(parishLocID)) {
		t.Fatalf("turn D chronicler prompt leaked off-view move destination %q:\n%s",
			parishLocID, chronDCallBody)
	}

	chronCState := entityState(t, chronCID)
	chronDState := entityState(t, chronDID)
	if got := stringObject(t, chronCState, vocabulary.ChronicleSourceLocation); got != feteLocID {
		t.Fatalf("delayed chronicle C source location = %q, want %q", got, feteLocID)
	}
	chronCActors := stringObjects(t, chronCState, vocabulary.ChronicleSourceActor)
	chronDActors := stringObjects(t, chronDState, vocabulary.ChronicleSourceActor)
	if !slices.Contains(chronCActors, beatriceID) || slices.Contains(chronCActors, arthurID) {
		t.Fatalf("delayed chronicle C source actors = %v, want %s present and later-arriving %s absent",
			chronCActors, beatriceID, arthurID)
	}
	if !slices.Contains(chronDActors, arthurID) || slices.Contains(chronDActors, beatriceID) {
		t.Fatalf("turn D chronicle source actors = %v, want %s present and departed %s absent",
			chronDActors, arthurID, beatriceID)
	}
	mdCBytes, err := os.ReadFile(pathC)
	if err != nil {
		t.Fatalf("read exported Turn C Markdown %s: %v", pathC, err)
	}
	if !bytes.Contains(mdCBytes, []byte(beatriceID)) || bytes.Contains(mdCBytes, []byte(arthurID)) ||
		!bytes.Contains(mdCBytes, []byte(`location_id: "`+feteLocID+`"`)) {
		t.Fatalf("exported delayed Turn C Markdown drifted from source-turn cast/location:\n%s", mdCBytes)
	}
	for _, call := range w.mock.Calls() {
		if call.Refusal != "" {
			t.Fatalf("scripted mystery model refused call [%s] (role %q)", call.Refusal, call.Role)
		}
	}
}

// helpers --------------------------------------------------------------------

func stringObjects(t *testing.T, state *graph.EntityState, pred vocabulary.Predicate) []string {
	t.Helper()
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

func awaitFile(t *testing.T, path string, budget time.Duration) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("file %s did not appear within %s", path, budget)
}

func awaitConsumerAckFloor(t *testing.T, stream, consumer string, minStreamSeq uint64, budget time.Duration) {
	t.Helper()
	deadline := time.Now().Add(budget)
	var lastFloor uint64
	for time.Now().Before(deadline) {
		c, err := jetStream(t).Consumer(t.Context(), stream, consumer)
		if err == nil {
			if info, infoErr := c.Info(t.Context()); infoErr == nil {
				lastFloor = info.AckFloor.Stream
				if info.AckFloor.Stream >= minStreamSeq && info.NumAckPending == 0 {
					return
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("consumer %s on %s did not reach ack floor >= %d within %s (last floor %d)",
		consumer, stream, minStreamSeq, budget, lastFloor)
}

func awaitLoopFailuresDrained(t *testing.T, budget time.Duration) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		c, err := jetStream(t).Consumer(t.Context(), persona.TaskStream, stage.LoopFailureConsumer)
		if err == nil {
			if info, infoErr := c.Info(t.Context()); infoErr == nil && info.NumPending == 0 && info.NumAckPending == 0 {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("consumer %s on %s did not drain within %s", stage.LoopFailureConsumer, persona.TaskStream, budget)
}

func lastStreamMsgBytes(t *testing.T, streamName, subject string) []byte {
	t.Helper()
	s, err := jetStream(t).Stream(t.Context(), streamName)
	if err != nil {
		t.Fatalf("open stream %s: %v", streamName, err)
	}
	raw, err := s.GetLastMsgForSubject(t.Context(), subject)
	if err != nil {
		t.Fatalf("GetLastMsgForSubject(%s, %s): %v", streamName, subject, err)
	}
	return raw.Data
}

func publishDuplicateToStream(t *testing.T, streamName, subject string, data []byte) uint64 {
	t.Helper()
	ack, err := jetStream(t).Publish(t.Context(), subject, data)
	if err != nil {
		t.Fatalf("publish duplicate to %s (%s): %v", streamName, subject, err)
	}
	return ack.Sequence
}

func awaitBackgroundTaskForTurn(t *testing.T, turnID string, budget time.Duration) ([]byte, uint64) {
	t.Helper()
	s, err := jetStream(t).Stream(t.Context(), persona.TaskStream)
	if err != nil {
		t.Fatalf("open stream %s: %v", persona.TaskStream, err)
	}
	subject := persona.BackgroundTaskSubjectFor(persona.RoleChronicler)
	want := []byte("chronicler-" + turnID)
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		raw, getErr := s.GetLastMsgForSubject(t.Context(), subject)
		if getErr == nil && bytes.Contains(raw.Data, want) {
			return raw.Data, raw.Sequence
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no background chronicler task for %s appeared on %s within %s", turnID, subject, budget)
	return nil, 0
}

func requireChroniclerSpendEvents(t *testing.T, w *world, want int) {
	t.Helper()
	s, err := jetStream(t).Stream(t.Context(), persona.TaskStream)
	if err != nil {
		t.Fatalf("open %s stream: %v", persona.TaskStream, err)
	}
	subject := persona.SpendSubjectPrefix + string(persona.RoleChronicler)
	reader, err := s.CreateConsumer(t.Context(), jetstream.ConsumerConfig{
		FilterSubject:     subject,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatalf("create chronicler spend consumer: %v", err)
	}
	batch, err := reader.FetchNoWait(32)
	if err != nil {
		t.Fatalf("fetch chronicler spend events: %v", err)
	}
	decoder := message.NewDecoder(w.cfg.Registry)
	got := 0
	for msg := range batch.Messages() {
		decoded, decErr := decoder.Decode(msg.Data())
		if decErr != nil {
			t.Fatalf("decode chronicler spend event: %v", decErr)
		}
		ev, ok := decoded.Payload().(*payload.ModelCallEvent)
		if !ok {
			t.Fatalf("spend payload = %T, want *payload.ModelCallEvent", decoded.Payload())
		}
		if ev.Role == string(persona.RoleChronicler) {
			got++
		}
	}
	if got != want {
		t.Fatalf("recorded %d ModelCallEvent(s) on %s, want %d", got, subject, want)
	}
}

func requireChroniclePubliclyProjectable(t *testing.T, w *world, turnEntityID string, chronIDs ...string) {
	t.Helper()
	store := graphStore(t)
	batch, err := store.GetEntities(t.Context(), chronIDs)
	if err != nil {
		t.Fatalf("GetEntities(chronicles): %v", err)
	}
	if len(batch.Entities) != len(chronIDs) || len(batch.Missing) != 0 {
		t.Fatalf("GetEntities(chronicles) returned %d entities and %d missing, want %d/0",
			len(batch.Entities), len(batch.Missing), len(chronIDs))
	}
	members := make([]scene.Entity, len(batch.Entities)+1)
	rookID := w.entity("character", starterCharacter)
	members[0] = scene.Entity{ID: rookID, Triples: entityState(t, rookID).Triples}
	for i := range batch.Entities {
		members[i+1] = scene.Entity{ID: batch.Entities[i].ID, Triples: batch.Entities[i].Triples}
	}
	parts := strings.Split(turnEntityID, ".")
	turnID := parts[len(parts)-1]
	stubAssembler := &fixedSceneAssembler{
		view: &scene.View{
			TurnID:       turnID,
			TurnEntityID: turnEntityID,
			SceneID:      w.sceneID,
			Turn:         scene.Entity{ID: turnEntityID, Triples: entityState(t, turnEntityID).Triples},
			Scene:        scene.Entity{ID: w.sceneID, Triples: entityState(t, w.sceneID).Triples},
			Actor:        scene.Actor{PlayerID: w.playerID, CharacterID: rookID},
			Members:      members,
		},
	}
	scope, err := epistemic.NewScope("", nil)
	if err != nil {
		t.Fatalf("NewScope: %v", err)
	}
	proj, err := epistemic.NewProjector(stubAssembler, store, scope)
	if err != nil {
		t.Fatalf("NewProjector: %v", err)
	}
	view, err := proj.Project(t.Context(), epistemic.PublicAdjudicatorAudience(turnID, turnEntityID))
	if err != nil {
		t.Fatalf("Project(PublicAdjudicatorAudience): %v", err)
	}
	for _, chronID := range chronIDs {
		ent, ok := view.Entity(chronID)
		if !ok {
			t.Fatalf("public epistemic projection omitted world.chronicle entity %s", chronID)
		}
		if len(ent.Objects(vocabulary.ChronicleVignetteRef)) != 1 {
			t.Fatalf("projected world.chronicle %s omitted chronicle.vignette.ref: %+v", chronID, ent.Facts)
		}
	}
}

type fixedSceneAssembler struct {
	view *scene.View
}

func (f *fixedSceneAssembler) Assemble(_ context.Context, _, _ string) (*scene.View, error) {
	return f.view, nil
}

func deleteResolvedNotificationForTurn(t *testing.T, turnEntityID string) {
	t.Helper()
	s, err := jetStream(t).Stream(t.Context(), rulepack.StageStream)
	if err != nil {
		t.Fatalf("open %s stream: %v", rulepack.StageStream, err)
	}
	reader, err := s.CreateConsumer(t.Context(), jetstream.ConsumerConfig{
		FilterSubject:     rulepack.SubjectResolved,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatalf("create resolved-turn reader: %v", err)
	}
	batch, err := reader.Fetch(256, jetstream.FetchMaxWait(2*time.Second))
	if err != nil {
		t.Fatalf("fetch resolved-turn messages: %v", err)
	}
	deleted := 0
	for msg := range batch.Messages() {
		ev, parseErr := ledger.ParseResolvedEvent(msg.Data())
		if parseErr != nil || ev.TurnEntityID != turnEntityID {
			continue
		}
		meta, metaErr := msg.Metadata()
		if metaErr != nil {
			t.Fatalf("msg.Metadata: %v", metaErr)
		}
		if delErr := s.DeleteMsg(t.Context(), meta.Sequence.Stream); delErr != nil {
			t.Fatalf("DeleteMsg(%d): %v", meta.Sequence.Stream, delErr)
		}
		deleted++
	}
	if deleted == 0 {
		t.Fatalf("found no resolved-turn notification for %s to delete", turnEntityID)
	}
}

func newMysteryChroniclerWorld(t *testing.T, ns, chronDir string) *world {
	t.Helper()
	client := requireBroker(t)

	rawPack := strings.ReplaceAll(mysteryChroniclerScenarioJSON, "c360.local.world1.", "c360.local."+ns+".")
	fixture, err := mockmodel.ParseFixture([]byte(rawPack))
	if err != nil {
		t.Fatalf("LoadFixture(mysteryChronicler): %v", err)
	}
	handler, err := mockmodel.New(fixture, "mystery-chronicler")
	if err != nil {
		t.Fatalf("mockmodel.New(mystery-chronicler): %v", err)
	}
	wire := &wireLog{}
	server := httptest.NewServer(wire.wrap(handler))
	t.Cleanup(server.Close)

	basePkg, err := fixtures.BellweatherMaze()
	if err != nil {
		t.Fatalf("BellweatherMaze: %v", err)
	}
	worldFS := make(fstest.MapFS)
	if err := fs.WalkDir(basePkg, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(basePkg, name)
		if readErr != nil {
			return readErr
		}
		worldFS[name] = &fstest.MapFile{Data: data}
		return nil
	}); err != nil {
		t.Fatalf("copy BellweatherMaze package: %v", err)
	}
	worldFS["personas/chronicler.json"] = &fstest.MapFile{Data: []byte(`{
  "id": "bellweather/chronicler",
  "category": 100,
  "priority": 10,
  "roles": ["chronicler"],
  "description": "Test-only mystery chronicler fragment.",
  "content": "Record salient turns of the Bellweather case using only committed authorized facts."
}`)}
	worldFS[worldpkg.PacksFile] = &fstest.MapFile{Data: []byte(`version: 1
defaults:
  persona_pack: default
  mechanics_pack: default
persona_packs:
  default:
    files:
      - personas/adjudicator.json
      - personas/casekeeper.json
      - personas/chronicler.json
      - personas/companion.json
      - personas/narrator.json
mechanics_packs:
  default:
    files: []
    salience_threshold: moderate
    salience_rules:
      - id: case_solved
        level: high
        marker: case-milestone
        conditions:
          - field: case.accusation_outcome
            operator: eq
            value: correct
`)}

	const bellweatherTemplate = "bellweather-maze"
	cfg := boot.Config{
		NATSURL:       client.URL,
		Org:           "c360",
		WorldNS:       ns,
		SceneLocalID:  "fete-green",
		ChronicleDir:  chronDir,
		ContentBucket: "E2E_" + strings.ToUpper(ns),
		Player: boot.PlayerConfig{
			LocalID:    playerLocalID,
			Name:       "The Player",
			Character:  "local:rowan-vale",
			Credential: testCredential,
		},
		Models:       mockModels(server.URL),
		World:        worldFS,
		Registry:     testRegistry(t),
		Logger:       quietLogger(),
		Socket:       playersocket.Config{Addr: "127.0.0.1:0"},
		ReadyTimeout: 45 * time.Second,
		ReadyPoll:    100 * time.Millisecond,
	}
	w := &world{
		ns:       ns,
		template: bellweatherTemplate,
		cfg:      cfg,
		mock:     handler,
		wire:     wire,
		identity: turn.Identity{Org: cfg.Org, Platform: boot.DefaultPlatform, WorldNS: ns, Template: bellweatherTemplate},
	}
	w.boot(t)
	return w
}

const mysteryChroniclerScenarioJSON = `{
  "description": "Three-turn mystery chronicler acceptance: ordinary investigation turn 0, salient pre-denouement investigation turn A repaired after denouement, and solving accusation turn B.",
  "roles": [
    {"name": "casekeeper", "match": {"tools": ["submit_case_decision"]}},
    {"name": "adjudicator", "match": {"tools": ["submit_verdict"]}},
    {"name": "narrator", "match": {"tools": ["submit_narration"]}},
    {"name": "chronicler", "match": {"model": "semmachina-mock-chronicler"}}
  ],
  "scenarios": [{
    "name": "mystery-chronicler",
    "scripts": [
      {
        "role": "casekeeper",
        "steps": [
          {"kind": "tool_call", "usage": {"prompt_tokens": 100, "completion_tokens": 20}, "tool_calls": [{"name": "submit_case_decision", "arguments": {"kind": "observe", "target_refs": ["c360.local.world1.world.character.victim-harold-wren"], "reveal_refs": [], "culprit_ref": "", "method_ref": "", "motive_ref": ""}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 100, "completion_tokens": 20}, "tool_calls": [{"name": "submit_case_decision", "arguments": {"kind": "investigate", "target_refs": ["c360.local.world1.world.scene.fete-green", "c360.local.world1.world.location.fete-green-place"], "reveal_refs": ["c360.local.world1.mystery.evidence.evidence-wire"], "culprit_ref": "", "method_ref": "", "motive_ref": ""}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 100, "completion_tokens": 20}, "tool_calls": [{"name": "submit_case_decision", "arguments": {"kind": "accuse", "target_refs": [], "reveal_refs": [], "culprit_ref": "c360.local.world1.world.character.judith-bell", "method_ref": "c360.local.world1.world.item.bell-wire", "motive_ref": "c360.local.world1.mystery.evidence.evidence-motive"}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 100, "completion_tokens": 20}, "tool_calls": [{"name": "submit_case_decision", "arguments": {"kind": "question", "target_refs": ["c360.local.world1.world.character.beatrice-crome"], "reveal_refs": [], "culprit_ref": "", "method_ref": "", "motive_ref": ""}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 100, "completion_tokens": 20}, "tool_calls": [{"name": "submit_case_decision", "arguments": {"kind": "observe", "target_refs": ["c360.local.world1.world.character.arthur-fenwick"], "reveal_refs": [], "culprit_ref": "", "method_ref": "", "motive_ref": ""}}]}
        ]
      },
      {
        "role": "adjudicator",
        "steps": [
          {"kind": "tool_call", "usage": {"prompt_tokens": 80, "completion_tokens": 16}, "tool_calls": [{"name": "submit_verdict", "arguments": {"scalars": {"plausibility": "certain", "risk": "none", "consequence": "none", "requires_roll": false}, "modifiers": [], "bands": {"auto": []}, "rationale": "Direct observation needs no roll."}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 80, "completion_tokens": 16}, "tool_calls": [{"name": "submit_verdict", "arguments": {"scalars": {"plausibility": "certain", "risk": "none", "consequence": "none", "requires_roll": false}, "modifiers": [], "bands": {"auto": []}, "rationale": "Careful investigation needs no roll."}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 80, "completion_tokens": 16}, "tool_calls": [{"name": "submit_verdict", "arguments": {"scalars": {"plausibility": "certain", "risk": "none", "consequence": "none", "requires_roll": false}, "modifiers": [], "bands": {"auto": []}, "rationale": "The complete accusation is structurally accepted."}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 80, "completion_tokens": 16}, "tool_calls": [{"name": "submit_verdict", "arguments": {"scalars": {"plausibility": "certain", "risk": "none", "consequence": "none", "requires_roll": false}, "modifiers": [], "bands": {"auto": []}, "rationale": "Taking a final witness statement needs no roll."}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 80, "completion_tokens": 16}, "tool_calls": [{"name": "submit_verdict", "arguments": {"scalars": {"plausibility": "certain", "risk": "none", "consequence": "none", "requires_roll": false}, "modifiers": [], "bands": {"auto": [{"type": "move_entity", "target": "c360.local.world1.world.character.beatrice-crome", "location": "c360.local.world1.world.location.parish-hall-place"}, {"type": "move_entity", "target": "c360.local.world1.world.character.arthur-fenwick", "location": "c360.local.world1.world.location.fete-green-place"}]}, "rationale": "Witnesses shift across the fete green."}}]}
        ]
      },
      {
        "role": "narrator",
        "steps": [
          {"kind": "tool_call", "usage": {"prompt_tokens": 90, "completion_tokens": 18}, "tool_calls": [{"name": "submit_narration", "arguments": {"prose": "Harold Wren lies still where the maze path bends.", "salience": "none"}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 90, "completion_tokens": 18}, "tool_calls": [{"name": "submit_narration", "arguments": {"prose": "A bright cut wire end glints beside the maze entrance.", "salience": "high"}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 90, "completion_tokens": 18}, "tool_calls": [{"name": "submit_narration", "arguments": {"prose": "Judith Bell's composure finally breaks as the cut bell wire and threatened churchwarden dismissal are laid bare.", "salience": "high"}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 90, "completion_tokens": 18}, "tool_calls": [{"name": "submit_narration", "arguments": {"prose": "Dr Beatrice Crome signs her statement beside the striped marquee.", "salience": "high"}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 90, "completion_tokens": 18}, "tool_calls": [{"name": "submit_narration", "arguments": {"prose": "Beatrice withdraws toward the hall as Arthur Fenwick arrives on the green.", "salience": "high"}}]}
        ]
      },
      {
        "role": "chronicler",
        "steps": [
          {"kind": "tool_call", "usage": {"prompt_tokens": 140, "completion_tokens": 40}, "tool_calls": [{"name": "submit_chronicle", "arguments": {"title": "Bellweather Unmasked", "summary": "Rowan exposes Judith Bell on the fete green.", "prose": "Before the gathered village, Rowan laid the cut bell wire beside the threat of dismissal, and Judith Bell offered no further denial."}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 140, "completion_tokens": 40}, "tool_calls": [{"name": "submit_chronicle", "arguments": {"title": "Wire by the Maze", "summary": "Rowan uncovers a freshly cut wire end at the maze entrance.", "prose": "Half-hidden in the clipped boxwood shadow at the maze entrance, a bright severed wire caught the afternoon light."}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 140, "completion_tokens": 40}, "tool_calls": [{"name": "submit_chronicle", "arguments": {"title": "Statement by the Marquee", "summary": "Beatrice Crome gives her closing account on the green.", "prose": "Beside the striped marquee, Dr Beatrice Crome set her signature to the final page before taking her leave."}}]},
          {"kind": "tool_call", "usage": {"prompt_tokens": 140, "completion_tokens": 40}, "tool_calls": [{"name": "submit_chronicle", "arguments": {"title": "Changing Witnesses", "summary": "Arthur Fenwick arrives on the fete green.", "prose": "As the afternoon lengthened, Arthur Fenwick crossed onto the fete green."}}]}
        ]
      }
    ]
  }]
}`
