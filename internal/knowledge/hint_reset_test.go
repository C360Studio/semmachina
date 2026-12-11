package knowledge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"

	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

type resetCall struct {
	companionID string
	rev         uint64
}

type recordingResetter struct {
	journal *[]string
	calls   []resetCall
	err     error
}

func (r *recordingResetter) ResetHintForKnowledge(_ context.Context, companionID string, rev uint64) (bool, error) {
	if r.journal != nil {
		*r.journal = append(*r.journal, fmt.Sprintf("reset-hint:%s:%d", companionID, rev))
	}
	r.calls = append(r.calls, resetCall{companionID: companionID, rev: rev})
	if r.err != nil {
		return false, r.err
	}
	return true, nil
}

type revisionedJournalGraph struct {
	journal        *[]string
	entities       map[string]*graph.EntityState
	revisions      map[string]uint64
	nextRev        uint64
	failRevelation bool
}

func newRevisionedJournalGraph(journal *[]string) *revisionedJournalGraph {
	return &revisionedJournalGraph{
		journal:   journal,
		entities:  map[string]*graph.EntityState{},
		revisions: map[string]uint64{},
		nextRev:   10,
	}
}

func (s *revisionedJournalGraph) seedEntity(entity *graph.EntityState) uint64 {
	s.nextRev++
	s.entities[entity.ID] = entity.Clone()
	s.revisions[entity.ID] = s.nextRev
	return s.nextRev
}

func (s *revisionedJournalGraph) CreateEntity(_ context.Context, _ string, entity *graph.EntityState) (graphio.CreateResult, error) {
	kind := fmt.Sprint(entity.Triples[0].Object)
	*s.journal = append(*s.journal, "create-"+kind)
	if kind == string(vocabulary.EntityKindRevelation) && s.failRevelation {
		s.failRevelation = false
		return graphio.CreateResult{}, errors.New("injected crash before turn ref")
	}
	if _, ok := s.entities[entity.ID]; ok {
		return graphio.CreateResult{}, graphio.ErrEntityExists
	}
	s.nextRev++
	cloned := entity.Clone()
	s.entities[entity.ID] = cloned
	s.revisions[entity.ID] = s.nextRev
	return graphio.CreateResult{Entity: cloned.Clone(), Revision: s.nextRev}, nil
}

func (s *revisionedJournalGraph) GetEntityExact(_ context.Context, id string) (*graph.EntityState, uint64, error) {
	*s.journal = append(*s.journal, "verify-existing-exact")
	state := s.entities[id]
	if state == nil {
		return nil, 0, graphio.ErrEntityNotFound
	}
	return state.Clone(), s.revisions[id], nil
}

func (s *revisionedJournalGraph) GetEntity(ctx context.Context, id string) (*graph.EntityState, error) {
	state, _, err := s.GetEntityExact(ctx, id)
	return state, err
}

func (s *revisionedJournalGraph) EntitiesByPredicateValue(_ context.Context, predicate, value string, limit int) ([]string, error) {
	allIDs := make([]string, 0, len(s.entities))
	for id := range s.entities {
		allIDs = append(allIDs, id)
	}
	slices.Sort(allIDs)
	var ids []string
	for _, id := range allIDs {
		state := s.entities[id]
		for _, triple := range state.Triples {
			if triple.Predicate == predicate && triple.Object == value {
				ids = append(ids, id)
				break
			}
		}
		if len(ids) == limit {
			break
		}
	}
	return ids, nil
}

func (s *revisionedJournalGraph) EntitiesWithPrefix(_ context.Context, prefix, cursor string, limit int) (graphio.PrefixPage, error) {
	if limit <= 0 || limit > 100 {
		limit = 100 // small deterministic page size exercises multi-page cursor continuation
	}
	matchPrefix := prefix + "."
	var matched []string
	for id := range s.entities {
		if strings.HasPrefix(id, matchPrefix) && (cursor == "" || id > cursor) {
			matched = append(matched, id)
		}
	}
	slices.Sort(matched)
	end := min(len(matched), limit)
	page := graphio.PrefixPage{Entities: make([]graph.EntityState, 0, end)}
	for _, id := range matched[:end] {
		page.Entities = append(page.Entities, *s.entities[id].Clone())
	}
	if end < len(matched) {
		page.NextCursor = matched[end-1]
	}
	return page, nil
}

func (s *revisionedJournalGraph) GetEntities(_ context.Context, ids []string) (graphio.BatchResult, error) {
	var out graphio.BatchResult
	for _, id := range ids {
		if st := s.entities[id]; st != nil {
			out.Entities = append(out.Entities, *st.Clone())
		} else {
			out.Missing = append(out.Missing, graph.MissingEntity{ID: id})
		}
	}
	return out, nil
}

func (s *revisionedJournalGraph) Reconcile(_ context.Context, target projectioncontract.Target, _ string, _ []message.Triple) (*graph.EntityState, error) {
	*s.journal = append(*s.journal, "turn-ref-last")
	if target != projectioncontract.TurnKnowledge {
		return nil, errors.New("unexpected target")
	}
	return &graph.EntityState{}, nil
}

type fixedWitness struct{ id string }

func (w fixedWitness) Witness(context.Context, string, []string) (string, bool, error) {
	return w.id, true, nil
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestGranter_ResetsCompanionHintBeforeTurnRefAndOnCrashRedelivery(t *testing.T) {
	const (
		kitID = "c360.semmachina.test.bellweather.character.kit"
		turn  = "c360.semmachina.test.bellweather.turn.turn-act-1"
	)
	journal := []string{}
	graphStore := newRevisionedJournalGraph(&journal)
	graphStore.failRevelation = true // crash AFTER knowledge birth, BEFORE reset & turn ref
	resetter := &recordingResetter{journal: &journal}

	granter, err := NewGranter(graphStore, &journalArtifacts{journal: &journal}, WithCompanionHintResetter(resetter))
	if err != nil {
		t.Fatalf("NewGranter: %v", err)
	}

	// First attempt creates knowledge grants then crashes before reset and turn.knowledge.ref.
	if _, err := granter.GrantWithWitnesses(t.Context(), turn, validPreflight(), fakeShareAuthorizer{}, fixedWitness{id: kitID}); err == nil {
		t.Fatal("expected injected crash before turn ref")
	}
	if len(resetter.calls) != 0 {
		t.Fatalf("resetter called before revelations finished: %+v", resetter.calls)
	}

	// Redelivery verifies existing runtime grants via GetEntityExact, recovers the original
	// grant revision, calls ResetHintForKnowledge BEFORE aggregate-receipt and turn-ref-last.
	journal = nil
	if _, err := granter.GrantWithWitnesses(t.Context(), turn, validPreflight(), fakeShareAuthorizer{}, fixedWitness{id: kitID}); err != nil {
		t.Fatalf("redelivery GrantWithWitnesses: %v", err)
	}
	kitResetIdx := -1
	turnRefIdx := -1
	for i, step := range journal {
		if step == fmt.Sprintf("reset-hint:%s:12", kitID) {
			kitResetIdx = i
		}
		if step == "turn-ref-last" {
			turnRefIdx = i
		}
	}
	if kitResetIdx < 0 || turnRefIdx < 0 || kitResetIdx >= turnRefIdx {
		t.Fatalf("expected kit reset at original rev=12 before turn-ref-last; journal = %v, calls = %+v", journal, resetter.calls)
	}
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestGranter_ExcludesAuthoredSeedKnowledgeAndRejectedGrantsFromHintReset(t *testing.T) {
	const (
		kitID = "c360.semmachina.test.bellweather.character.kit"
		turn  = "c360.semmachina.test.bellweather.turn.turn-act-2"
	)
	preflight := validPreflight()
	evidenceID := preflight.Decision.RevealRefs[0]

	journal := []string{}
	graphStore := newRevisionedJournalGraph(&journal)
	// Seed authored WorldEntity knowledge for Kit + the exact same evidence.
	at := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	graphStore.seedEntity(&graph.EntityState{
		ID:          "c360.semmachina.test.bellweather.knowledge.seed-kit-clue",
		MessageType: (&payload.WorldEntity{}).Schema(),
		UpdatedAt:   at,
		Triples: []message.Triple{
			{Subject: "c360.semmachina.test.bellweather.knowledge.seed-kit-clue", Predicate: vocabulary.WorldEntityKind.String(), Object: string(vocabulary.EntityKindKnowledge), Source: payload.WorldImportSource, Timestamp: at},
			{Subject: "c360.semmachina.test.bellweather.knowledge.seed-kit-clue", Predicate: vocabulary.KnowledgeActorHolder.String(), Object: kitID, Source: payload.WorldImportSource, Timestamp: at},
			{Subject: "c360.semmachina.test.bellweather.knowledge.seed-kit-clue", Predicate: vocabulary.KnowledgeEvidenceRef.String(), Object: evidenceID, Source: payload.WorldImportSource, Timestamp: at},
		},
	})

	resetter := &recordingResetter{journal: &journal}
	granter, err := NewGranter(graphStore, &journalArtifacts{journal: &journal}, WithCompanionHintResetter(resetter))
	if err != nil {
		t.Fatalf("NewGranter: %v", err)
	}
	if _, err := granter.GrantWithWitnesses(t.Context(), turn, preflight, fakeShareAuthorizer{}, fixedWitness{id: kitID}); err != nil {
		t.Fatalf("GrantWithWitnesses: %v", err)
	}
	for _, call := range resetter.calls {
		if call.companionID == kitID {
			t.Fatalf("authored seed knowledge for kit triggered hint reset: %+v", resetter.calls)
		}
	}

	// Rejected grant must never invoke resetter.
	resetter.calls = nil
	rejected := validPreflight()
	rejected.Decision.ActorID = "c360.semmachina.test.bellweather.character.someone-else"
	if _, err := granter.GrantWithWitnesses(t.Context(), turn, rejected, fakeShareAuthorizer{}, fixedWitness{id: kitID}); err == nil {
		t.Fatal("expected AuthorizationError on rejected grant")
	}
	if len(resetter.calls) != 0 {
		t.Fatalf("rejected grant invoked resetter: %+v", resetter.calls)
	}
}

// spec: companion-support / Hint ladder is deterministic and bounded
func TestGranter_AuthoredSeedBeyond256KnowledgeRecordsStillExcludedWhileNewGrantResets(t *testing.T) {
	const (
		kitID = "c360.semmachina.test.bellweather.character.kit"
		turn1 = "c360.semmachina.test.bellweather.turn.turn-act-page-seed"
		turn2 = "c360.semmachina.test.bellweather.turn.turn-act-page-new"
	)
	preflightSeeded := validPreflight()
	seededEvidenceID := preflightSeeded.Decision.RevealRefs[0]
	freshEvidenceID := "c360.semmachina.test.bellweather.evidence.fresh-clue-271"

	journal := []string{}
	graphStore := newRevisionedJournalGraph(&journal)
	at := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

	// Populate 270 prior runtime knowledge records on Kit sorting BEFORE the authored seed
	// so EntitiesByPredicateValue(..., 256) truncates and omits the authored seed.
	for i := range 270 {
		id := fmt.Sprintf("c360.semmachina.test.epistemic.knowledge.k-%04d", i)
		evID := fmt.Sprintf("c360.semmachina.test.bellweather.evidence.other-%04d", i)
		graphStore.seedEntity(&graph.EntityState{
			ID:          id,
			MessageType: knowledgeEntityType,
			UpdatedAt:   at,
			Triples: []message.Triple{
				{Subject: id, Predicate: vocabulary.WorldEntityKind.String(), Object: string(vocabulary.EntityKindKnowledge), Source: Source, Timestamp: at},
				{Subject: id, Predicate: vocabulary.KnowledgeActorHolder.String(), Object: kitID, Source: Source, Timestamp: at},
				{Subject: id, Predicate: vocabulary.KnowledgeEvidenceRef.String(), Object: evID, Source: Source, Timestamp: at},
			},
		})
	}
	// Authored WorldEntity seed sorts after all 270 runtime records.
	seedID := "c360.semmachina.test.epistemic.knowledge.zzz-seed-kit-clue"
	graphStore.seedEntity(&graph.EntityState{
		ID:          seedID,
		MessageType: (&payload.WorldEntity{}).Schema(),
		UpdatedAt:   at,
		Triples: []message.Triple{
			{Subject: seedID, Predicate: vocabulary.WorldEntityKind.String(), Object: string(vocabulary.EntityKindKnowledge), Source: payload.WorldImportSource, Timestamp: at},
			{Subject: seedID, Predicate: vocabulary.KnowledgeActorHolder.String(), Object: kitID, Source: payload.WorldImportSource, Timestamp: at},
			{Subject: seedID, Predicate: vocabulary.KnowledgeEvidenceRef.String(), Object: seededEvidenceID, Source: payload.WorldImportSource, Timestamp: at},
		},
	})

	resetter := &recordingResetter{journal: &journal}
	granter, err := NewGranter(graphStore, &journalArtifacts{journal: &journal}, WithCompanionHintResetter(resetter))
	if err != nil {
		t.Fatalf("NewGranter: %v", err)
	}

	// Granting the authored seed evidence must still be excluded despite >256 holder matches.
	if _, err := granter.GrantWithWitnesses(t.Context(), turn1, preflightSeeded, fakeShareAuthorizer{}, fixedWitness{id: kitID}); err != nil {
		t.Fatalf("seeded duplicate GrantWithWitnesses: %v", err)
	}
	for _, call := range resetter.calls {
		if call.companionID == kitID {
			t.Fatalf("authored seed past 256 records falsely reset companion hint: %+v", resetter.calls)
		}
	}

	// A genuinely new runtime grant to the same companion (still >256 records) must reset once.
	resetter.calls = nil
	preflightFresh := validPreflight()
	preflightFresh.Decision.TurnID = "turn-act-page-new"
	preflightFresh.Decision.DecisionID = "dec-page-new"
	preflightFresh.Decision.RevealRefs = []string{freshEvidenceID}
	preflightFresh.CaseEvidence[freshEvidenceID] = true
	preflightFresh.Eligibility[freshEvidenceID] = eligibility{
		MinimumPhase: vocabulary.CasePhaseInvestigation,
		Kinds:        []vocabulary.EvidenceRevealKind{vocabulary.EvidenceRevealInvestigate},
		Targets:      []string{preflightFresh.Decision.TargetRefs[0]},
	}
	if _, err := granter.GrantWithWitnesses(t.Context(), turn2, preflightFresh, fakeShareAuthorizer{}, fixedWitness{id: kitID}); err != nil {
		t.Fatalf("fresh grant GrantWithWitnesses: %v", err)
	}
	kitCalls := 0
	for _, call := range resetter.calls {
		if call.companionID == kitID {
			kitCalls++
		}
	}
	if kitCalls != 1 {
		t.Fatalf("fresh runtime grant past 256 records produced %d kit resets, want 1 (%+v)", kitCalls, resetter.calls)
	}
}
