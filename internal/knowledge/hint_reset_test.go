package knowledge

import (
	"context"
	"errors"
	"fmt"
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
	var ids []string
	for id, state := range s.entities {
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
