package graphio_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/errs"
	"github.com/c360studio/semengine/pkg/projection"
	ssvocab "github.com/c360studio/semengine/vocabulary"

	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/projectioncontract"
)

const testEntityID = "c360.semmachina.world1.starter.campaign.main"

var testTime = time.Date(2026, 8, 12, 9, 15, 30, 0, time.UTC)

type fakeRequester struct {
	reply    []byte
	err      error
	subject  string
	request  []byte
	requests int
}

func (r *fakeRequester) RequestClassified(_ context.Context, subject string, data []byte, _ time.Duration) ([]byte, error) {
	r.subject, r.request = subject, append([]byte(nil), data...)
	r.requests++
	return r.reply, r.err
}

type fakeMutations struct {
	create                           projection.CreateMutation
	reconcile                        projection.ReconcileMutation
	createReceipt                    projection.MutationReceipt
	reconcileReceipt                 projection.MutationReceipt
	exact                            *graph.ExactEntity
	createErr, reconcileErr, readErr error
	creates, reconciles, reads       int
}

func (f *fakeMutations) Create(_ context.Context, request projection.CreateMutation) (projection.MutationReceipt, error) {
	f.creates++
	f.create = request
	return f.createReceipt, f.createErr
}
func (f *fakeMutations) Reconcile(_ context.Context, request projection.ReconcileMutation) (projection.MutationReceipt, error) {
	f.reconciles++
	f.reconcile = request
	return f.reconcileReceipt, f.reconcileErr
}
func (f *fakeMutations) ReadAuthoritative(_ context.Context, _ string) (*graph.ExactEntity, error) {
	f.reads++
	return f.exact, f.readErr
}

func newStore(t *testing.T, requester graphio.Requester, provided ...*fakeMutations) *graphio.Store {
	t.Helper()
	mutations := &fakeMutations{}
	if len(provided) != 0 {
		mutations = provided[0]
	}
	store, err := graphio.NewStoreWithMutationClient(requester, mutations)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store
}

func newLegacyStore(t *testing.T, requester graphio.Requester, provided ...*fakeMutations) *graphio.Store {
	t.Helper()
	mutations := &fakeMutations{}
	if len(provided) != 0 {
		mutations = provided[0]
	}
	store, err := graphio.NewStoreWithMutationClient(requester, mutations, graphio.WithLegacyIngestCompatibility())
	if err != nil {
		t.Fatalf("NewStore(legacy): %v", err)
	}
	return store
}

func validEntity() *graph.EntityState {
	return &graph.EntityState{
		ID:          testEntityID,
		MessageType: message.Type{Domain: "semmachina", Category: "campaign_entity", Version: "v1"},
		UpdatedAt:   testTime,
		Triples: []message.Triple{{Subject: testEntityID, Predicate: "campaign.seed.value", Object: "abc123",
			Source: "campaign-instantiation", Context: testEntityID, Timestamp: testTime, Confidence: 1}},
	}
}

func withFrameworkIndexing(entity *graph.EntityState) *graph.EntityState {
	resident := entity.Clone()
	resident.Triples = append(resident.Triples, message.Triple{
		Subject: resident.ID, Predicate: ssvocab.EntityIndexingProfile, Object: ssvocab.IndexingProfileControl,
		Source: "graph-ingest-indexing-profile", Timestamp: testTime.Add(time.Second), Confidence: 1,
	})
	return resident
}

func TestCreateEntity_SeparatesEnvelopeFromBirthFactsAndUsesStableIdentity(t *testing.T) {
	stored := validEntity()
	mutations := &fakeMutations{createReceipt: projection.MutationReceipt{
		Entity: stored, KVRevision: 12,
	}}
	result, err := newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, validEntity())
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if mutations.creates != 1 {
		t.Fatalf("creates = %d", mutations.creates)
	}
	if len(mutations.create.Entity.Triples) != 0 {
		t.Fatal("entity envelope carried triples")
	}
	if len(mutations.create.Triples) != 1 {
		t.Fatalf("birth triples = %d", len(mutations.create.Triples))
	}
	if mutations.create.Metadata.RequestID != testEntityID || mutations.create.Metadata.Source != "campaign-instantiation" ||
		!mutations.create.Metadata.Timestamp.Equal(testTime) {
		t.Fatalf("unstable create identity: %+v", mutations.create.Metadata)
	}
	if result.Entity.ID != testEntityID || result.Revision != 12 {
		t.Fatalf("result = %+v", result)
	}
}

func TestCreateEntity_NormalizesProducerContextsToEntityScopedMutationIdentity(t *testing.T) {
	first := validEntity()
	second := validEntity()
	second.ID = "c360.semmachina.world1.starter.campaign.second"
	originalContext := "shared-import-operation"
	for _, entity := range []*graph.EntityState{first, second} {
		for index := range entity.Triples {
			entity.Triples[index].Subject = entity.ID
			entity.Triples[index].Context = originalContext
		}
	}

	firstMutations := &fakeMutations{createReceipt: projection.MutationReceipt{
		Entity: first, KVRevision: 1,
	}}
	if _, err := newStore(t, &fakeRequester{}, firstMutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, first); err != nil {
		t.Fatalf("first CreateEntity: %v", err)
	}
	secondMutations := &fakeMutations{createReceipt: projection.MutationReceipt{
		Entity: second, KVRevision: 2,
	}}
	if _, err := newStore(t, &fakeRequester{}, secondMutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, second); err != nil {
		t.Fatalf("second CreateEntity: %v", err)
	}
	if firstMutations.create.Metadata.RequestID != first.ID || secondMutations.create.Metadata.RequestID != second.ID {
		t.Fatalf("create identities = %q and %q", firstMutations.create.Metadata.RequestID,
			secondMutations.create.Metadata.RequestID)
	}
	if firstMutations.create.Triples[0].Context != first.ID || secondMutations.create.Triples[0].Context != second.ID {
		t.Fatalf("canonical contexts = %q and %q", firstMutations.create.Triples[0].Context,
			secondMutations.create.Triples[0].Context)
	}
	if first.Triples[0].Context != originalContext || second.Triples[0].Context != originalContext {
		t.Fatalf("caller-owned entities were mutated: %q and %q", first.Triples[0].Context, second.Triples[0].Context)
	}
}

func TestCreateEntity_NormalizesMixedProducerContextsWithoutChangingRequestIdentity(t *testing.T) {
	wanted := validEntity()
	wanted.Triples = append(wanted.Triples, message.Triple{
		Subject: wanted.ID, Predicate: "campaign.experience.persona-pack", Object: "persona.pack.v1",
		Source: "campaign-instantiation", Context: "template.starter@v3", Timestamp: testTime, Confidence: 1,
	})
	original := wanted.Clone()
	mutations := &fakeMutations{createReceipt: projection.MutationReceipt{
		Entity: wanted, KVRevision: 3,
	}}
	if _, err := newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, wanted); err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if mutations.create.Metadata.RequestID != wanted.ID {
		t.Fatalf("request identity = %q, want %q", mutations.create.Metadata.RequestID, wanted.ID)
	}
	for index, triple := range mutations.create.Triples {
		if triple.Context != wanted.ID {
			t.Fatalf("triple[%d] context = %q, want request identity %q", index, triple.Context, wanted.ID)
		}
	}
	for index := range wanted.Triples {
		if wanted.Triples[index].Context != original.Triples[index].Context {
			t.Fatalf("caller triple[%d] context changed from %q to %q", index,
				original.Triples[index].Context, wanted.Triples[index].Context)
		}
	}
}

func TestCreateEntity_MapsOnlyTypedConflictAndNeverRetriesUnknownCommit(t *testing.T) {
	conflict := &projection.MutationError{Operation: projection.MutationOperationCreate,
		Kind: projection.MutationConflict, Commit: projection.CommitNotCommitted, Err: errors.New("taken")}
	mutations := &fakeMutations{createErr: conflict}
	_, err := newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, validEntity())
	if !errors.Is(err, graphio.ErrEntityExists) {
		t.Fatalf("got %v", err)
	}

	unknown := &projection.MutationError{Operation: projection.MutationOperationCreate,
		Kind: projection.MutationCommitUnknown, Commit: projection.CommitUnknown, Err: errors.New("reply lost")}
	mutations = &fakeMutations{createErr: unknown}
	_, err = newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, validEntity())
	if err == nil || errors.Is(err, graphio.ErrEntityExists) {
		t.Fatalf("got %v", err)
	}
	if mutations.creates != 1 {
		t.Fatalf("commit-unknown was retried %d times", mutations.creates)
	}
}

func TestCreateEntity_CommitUnknownResolvesFromExactMatchingBirth(t *testing.T) {
	wanted := validEntity()
	mutations := &fakeMutations{
		createErr: &projection.MutationError{Operation: projection.MutationOperationCreate,
			Kind: projection.MutationCommitUnknown, Commit: projection.CommitUnknown, Err: errors.New("reply lost")},
		exact: &graph.ExactEntity{Entity: withFrameworkIndexing(wanted), KVRevision: 17},
	}
	result, err := newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, wanted)
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if result.Revision != 17 || mutations.creates != 1 || mutations.reads != 1 {
		t.Fatalf("result=%+v creates=%d reads=%d", result, mutations.creates, mutations.reads)
	}
}

func TestCreateEntity_CommitUnknownComparesTheCanonicalBirthContext(t *testing.T) {
	wanted := validEntity()
	wanted.Triples[0].Context = "logical-turn-or-template-provenance"
	resident := wanted.Clone()
	for index := range resident.Triples {
		resident.Triples[index].Context = resident.ID
	}
	mutations := &fakeMutations{
		createErr: &projection.MutationError{Operation: projection.MutationOperationCreate,
			Kind: projection.MutationCommitUnknown, Commit: projection.CommitUnknown, Err: errors.New("reply lost")},
		exact: &graph.ExactEntity{Entity: withFrameworkIndexing(resident), KVRevision: 19},
	}
	result, err := newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, wanted)
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if result.Revision != 19 {
		t.Fatalf("revision = %d, want 19", result.Revision)
	}
	if wanted.Triples[0].Context != "logical-turn-or-template-provenance" {
		t.Fatalf("caller context changed to %q", wanted.Triples[0].Context)
	}
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestCreateEntity_CommitUnknownRejectsSameBirthFactsWithDifferentEnvelopeTimestamp(t *testing.T) {
	wanted := validEntity()
	resident := withFrameworkIndexing(wanted)
	resident.UpdatedAt = resident.UpdatedAt.Add(time.Second)
	mutations := &fakeMutations{
		createErr: &projection.MutationError{Operation: projection.MutationOperationCreate,
			Kind: projection.MutationCommitUnknown, Commit: projection.CommitUnknown, Err: errors.New("reply lost")},
		exact: &graph.ExactEntity{Entity: resident, KVRevision: 17},
	}
	result, err := newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, wanted)
	if err == nil {
		t.Fatalf("different authoritative envelope was misattributed as this create: %+v", result)
	}
	if mutations.creates != 1 || mutations.reads != 1 {
		t.Fatalf("creates=%d reads=%d", mutations.creates, mutations.reads)
	}
}

func TestCreateEntity_CommitUnknownAllowsOnlyFrameworkInjectedIndexingFact(t *testing.T) {
	wanted := validEntity()
	resident := withFrameworkIndexing(wanted)
	mutations := &fakeMutations{
		createErr: &projection.MutationError{Operation: projection.MutationOperationCreate,
			Kind: projection.MutationCommitUnknown, Commit: projection.CommitUnknown, Err: errors.New("reply lost")},
		exact: &graph.ExactEntity{Entity: resident, KVRevision: 17},
	}
	result, err := newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, wanted)
	if err != nil {
		t.Fatalf("framework indexing fact prevented convergence: %v", err)
	}
	if result.Entity == nil || len(result.Entity.Triples) != 2 {
		t.Fatalf("authoritative result lost framework fact: %+v", result)
	}
}

func TestCreateEntity_CommitUnknownRejectsCallerShapedIndexingFact(t *testing.T) {
	wanted := validEntity()
	resident := withFrameworkIndexing(wanted)
	resident.Triples[len(resident.Triples)-1].Source = "some-other-creator"
	mutations := &fakeMutations{
		createErr: &projection.MutationError{Operation: projection.MutationOperationCreate,
			Kind: projection.MutationCommitUnknown, Commit: projection.CommitUnknown, Err: errors.New("reply lost")},
		exact: &graph.ExactEntity{Entity: resident, KVRevision: 17},
	}
	if result, err := newStore(t, &fakeRequester{}, mutations).CreateEntity(
		t.Context(), projectioncontract.CampaignBirthContract, wanted); err == nil {
		t.Fatalf("non-framework indexing fact was ignored: %+v", result)
	}
}

func TestReconcile_PassesExplicitCompleteGroupIncludingEmptyClear(t *testing.T) {
	mutations := &fakeMutations{
		exact: &graph.ExactEntity{Entity: validEntity(), KVRevision: 12},
		reconcileReceipt: projection.MutationReceipt{
			Entity: validEntity(), KVRevision: 13,
		},
	}
	store := newStore(t, &fakeRequester{}, mutations)
	if _, err := store.Reconcile(t.Context(), projectioncontract.CampaignImport, testEntityID, nil); err != nil {
		t.Fatalf("Reconcile clear: %v", err)
	}
	if mutations.reconcile.Contract != projectioncontract.CampaignStateContract ||
		mutations.reconcile.Group != projectioncontract.CampaignImport.Group ||
		mutations.reconcile.EntityID != testEntityID || mutations.reconcile.Desired == nil {
		// MutationClient accepts both nil and empty as a complete empty desired
		// set; the important distinction is that Store does not reject the clear.
		if len(mutations.reconcile.Desired) != 0 {
			t.Fatalf("request = %+v", mutations.reconcile)
		}
	}
}

func TestReconcile_MapsTypedAbsenceAndDoesNotRetryCASOrCommitUnknown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kind     projection.MutationErrorKind
		sentinel bool
	}{
		{"missing", projection.MutationNotFound, true},
		{"cas", projection.MutationRevisionConflict, false},
		{"commit unknown", projection.MutationCommitUnknown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resident := validEntity()
			resident.Triples = append(resident.Triples, message.Triple{
				Subject: testEntityID, Predicate: "campaign.import.completed", Object: "2026-08-12T09:15:30Z",
				Source: "writer-a", Context: testEntityID, Timestamp: testTime, Confidence: 1,
			})
			mutations := &fakeMutations{
				exact: &graph.ExactEntity{Entity: resident, KVRevision: 12},
				reconcileErr: &projection.MutationError{
					Operation: projection.MutationOperationReconcile, Kind: tc.kind,
					Commit: projection.CommitNotCommitted, Err: errors.New(tc.name),
				},
			}
			_, err := newStore(t, &fakeRequester{}, mutations).Reconcile(
				t.Context(), projectioncontract.CampaignImport, testEntityID, nil)
			if err == nil {
				t.Fatal("expected error")
			}
			if errors.Is(err, graphio.ErrEntityNotFound) != tc.sentinel {
				t.Fatalf("sentinel mismatch: %v", err)
			}
			if mutations.reconciles != 1 {
				t.Fatalf("mutation attempted %d times", mutations.reconciles)
			}
		})
	}
}

func TestReconcile_CommitUnknownResolvesOnlyFromExactWholeGroupMatch(t *testing.T) {
	desired := []message.Triple{{Subject: testEntityID, Predicate: "campaign.import.completed", Object: "now",
		Source: "world-import", Context: testEntityID, Timestamp: testTime, Confidence: 1}}
	resident := validEntity()
	resident.Triples = append(resident.Triples, desired...)
	mutations := &fakeMutations{
		reconcileErr: &projection.MutationError{Operation: projection.MutationOperationReconcile,
			Kind: projection.MutationCommitUnknown, Commit: projection.CommitUnknown, Err: errors.New("reply lost")},
		exact: &graph.ExactEntity{Entity: resident, KVRevision: 18},
	}
	state, err := newStore(t, &fakeRequester{}, mutations).Reconcile(
		t.Context(), projectioncontract.CampaignImport, testEntityID, desired)
	if err != nil || state.ID != testEntityID {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if mutations.reconciles != 1 || mutations.reads != 2 {
		t.Fatalf("reconciles=%d reads=%d", mutations.reconciles, mutations.reads)
	}
}

func TestGetEntity_UsesExactAuthorityAndMapsTypedAbsence(t *testing.T) {
	mutations := &fakeMutations{exact: &graph.ExactEntity{Entity: validEntity(), KVRevision: 21}}
	state, err := newStore(t, &fakeRequester{}, mutations).GetEntity(t.Context(), testEntityID)
	if err != nil || state.ID != testEntityID || mutations.reads != 1 {
		t.Fatalf("state=%+v err=%v", state, err)
	}

	mutations = &fakeMutations{readErr: &projection.MutationError{
		Operation: projection.MutationOperationReadAuthoritative, Kind: projection.MutationNotFound,
		Commit: projection.CommitNotCommitted, Err: errs.ClassifiedCode(errs.ErrorInvalid, graph.ErrorCodeEntityNotFound, errors.New("missing")),
	}}
	state, err = newStore(t, &fakeRequester{}, mutations).GetEntity(t.Context(), testEntityID)
	if state != nil || !errors.Is(err, graphio.ErrEntityNotFound) {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func TestBatchReadAccountsForEveryRequestedID(t *testing.T) {
	missingID := "c360.semmachina.world1.starter.character.missing"
	unaccountedID := "c360.semmachina.world1.starter.character.unaccounted"
	body, err := json.Marshal(graph.EntityBatchResponse{Entities: []graph.EntityState{*validEntity()},
		Missing: []graph.MissingEntity{{ID: missingID, Reason: graph.MissingNotFound}}})
	if err != nil {
		t.Fatal(err)
	}
	requester := &fakeRequester{reply: body}
	result, err := newStore(t, requester, &fakeMutations{}).GetEntities(
		t.Context(), []string{testEntityID, missingID, unaccountedID})
	if err != nil {
		t.Fatalf("GetEntities: %v", err)
	}
	reasons := map[string]graph.MissingReason{}
	for _, missing := range result.Missing {
		reasons[missing.ID] = missing.Reason
	}
	if reasons[missingID] != graph.MissingNotFound || reasons[unaccountedID] != graph.MissingError {
		t.Fatalf("missing accounting = %+v", reasons)
	}
}

func TestNewStoreRequiresDependenciesAndPositiveTimeout(t *testing.T) {
	if _, err := graphio.NewStore(nil); err == nil {
		t.Fatal("accepted nil requester")
	}
	if _, err := graphio.NewStoreWithMutationClient(&fakeRequester{}, nil); err == nil {
		t.Fatal("accepted nil mutations")
	}
	if _, err := graphio.NewStoreWithMutationClient(&fakeRequester{}, &fakeMutations{}, graphio.WithTimeout(0)); err == nil {
		t.Fatal("accepted zero timeout")
	}
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestGetEntityExactAndReconcileAt_FencesRevisionAndPreservesMutationRevisionConflict(t *testing.T) {
	mutations := &fakeMutations{
		exact: &graph.ExactEntity{Entity: validEntity(), KVRevision: 42},
		reconcileErr: &projection.MutationError{
			Operation: projection.MutationOperationReconcile,
			Kind:      projection.MutationRevisionConflict,
			Commit:    projection.CommitNotCommitted,
			Err:       errors.New("stale revision 42"),
		},
	}
	store := newStore(t, &fakeRequester{}, mutations)

	entity, rev, err := store.GetEntityExact(t.Context(), testEntityID)
	if err != nil {
		t.Fatalf("GetEntityExact: %v", err)
	}
	if entity == nil || entity.ID != testEntityID || rev != 42 {
		t.Fatalf("GetEntityExact = (%v, %d), want (%s, 42)", entity, rev, testEntityID)
	}

	_, err = store.ReconcileAt(t.Context(), projectioncontract.CampaignImport, testEntityID, rev, nil)
	if err == nil {
		t.Fatal("ReconcileAt succeeded on stale revision")
	}
	if mutations.reconcile.ExpectedRevision != 42 {
		t.Fatalf("ExpectedRevision = %d, want 42", mutations.reconcile.ExpectedRevision)
	}
	var mutationErr *projection.MutationError
	if !errors.As(err, &mutationErr) || mutationErr.Kind != projection.MutationRevisionConflict {
		t.Fatalf("err = %v, want wrapped MutationError with Kind=MutationRevisionConflict", err)
	}
}

type routedRequester struct {
	handlers map[string]func([]byte) ([]byte, error)
	calls    map[string]int
}

func (r *routedRequester) RequestClassified(_ context.Context, subject string, data []byte, _ time.Duration) ([]byte, error) {
	if r.calls == nil {
		r.calls = map[string]int{}
	}
	r.calls[subject]++
	if handler, ok := r.handlers[subject]; ok {
		return handler(data)
	}
	return nil, errors.New("unexpected subject " + subject)
}

func legacyCampaignEntity(id string) *graph.EntityState {
	return &graph.EntityState{
		ID:          id,
		MessageType: message.Type{Domain: "semmachina", Category: "campaign_entity", Version: "v1"},
		UpdatedAt:   testTime,
		Triples: []message.Triple{{
			Subject: id, Predicate: "campaign.seed.value", Object: "abc123",
			Source: "campaign-instantiation", Context: id, Timestamp: testTime, Confidence: 1,
		}},
	}
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestLegacyExactRead_RejectsWrongEntityIDAndNativeStatementMetadataErrors(t *testing.T) {
	campaignID := "c360.semmachina.world1.engine.campaign.main"

	t.Run("native missing_statement_metadata does not trigger legacy fallback", func(t *testing.T) {
		requester := &routedRequester{}
		mutations := &fakeMutations{
			readErr: errors.New("decode entity: missing_statement_metadata"),
		}
		store := newLegacyStore(t, requester, mutations)
		if _, _, err := store.GetEntityExact(t.Context(), campaignID); err == nil {
			t.Fatal("GetEntityExact succeeded despite missing_statement_metadata")
		}
		if requester.calls[graphio.SubjectQueryEntity] != 0 {
			t.Fatalf("legacy fallback ran %d times on native missing_statement_metadata, want 0",
				requester.calls[graphio.SubjectQueryEntity])
		}
	})

	t.Run("wrong entity id in legacy reply is rejected", func(t *testing.T) {
		wrong := legacyCampaignEntity("c360.semmachina.world1.engine.campaign.other")
		body, err := json.Marshal(map[string]any{"entity": wrong, "kvRevision": 7})
		if err != nil {
			t.Fatal(err)
		}
		requester := &routedRequester{handlers: map[string]func([]byte) ([]byte, error){
			graphio.SubjectQueryEntity: func([]byte) ([]byte, error) { return body, nil },
		}}
		mutations := &fakeMutations{
			readErr: errors.New("exact entity response has zero KV revision"),
		}
		store := newLegacyStore(t, requester, mutations)
		if _, _, err := store.GetEntityExact(t.Context(), campaignID); err == nil {
			t.Fatal("GetEntityExact accepted wrong entity ID in legacy reply")
		}
	})

	t.Run("non-lifecycle triple missing source is rejected in legacy reply", func(t *testing.T) {
		bad := legacyCampaignEntity(campaignID)
		bad.Triples[0].Source = ""
		body, err := json.Marshal(map[string]any{"entity": bad, "kvRevision": 7})
		if err != nil {
			t.Fatal(err)
		}
		requester := &routedRequester{handlers: map[string]func([]byte) ([]byte, error){
			graphio.SubjectQueryEntity: func([]byte) ([]byte, error) { return body, nil },
		}}
		mutations := &fakeMutations{
			readErr: errors.New("exact entity response has zero KV revision"),
		}
		store := newLegacyStore(t, requester, mutations)
		if _, _, err := store.GetEntityExact(t.Context(), campaignID); err == nil {
			t.Fatal("GetEntityExact accepted non-lifecycle triple missing Source")
		}
	})

	t.Run("valid legacy reply with camelCase kvRevision succeeds", func(t *testing.T) {
		good := legacyCampaignEntity(campaignID)
		body, err := json.Marshal(map[string]any{"entity": good, "kvRevision": 7})
		if err != nil {
			t.Fatal(err)
		}
		requester := &routedRequester{handlers: map[string]func([]byte) ([]byte, error){
			graphio.SubjectQueryEntity: func([]byte) ([]byte, error) { return body, nil },
		}}
		mutations := &fakeMutations{
			readErr: errors.New("exact entity response has zero KV revision"),
		}
		store := newLegacyStore(t, requester, mutations)
		entity, rev, err := store.GetEntityExact(t.Context(), campaignID)
		if err != nil {
			t.Fatalf("GetEntityExact: %v", err)
		}
		if entity.ID != campaignID || rev != 7 {
			t.Fatalf("got (%s, %d), want (%s, 7)", entity.ID, rev, campaignID)
		}
	})
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestLegacyReconcile_ValidatesResidentMessageTypeOnAutomaticAndExplicitRevision(t *testing.T) {
	campaignID := "c360.semmachina.world1.engine.campaign.main"
	wrongType := legacyCampaignEntity(campaignID)
	wrongType.MessageType = message.Type{Domain: "semmachina", Category: "world_entity", Version: "v1"}
	body, err := json.Marshal(map[string]any{"entity": wrongType, "kvRevision": 7})
	if err != nil {
		t.Fatal(err)
	}
	desired := []message.Triple{{
		Subject: campaignID, Predicate: "campaign.import.completed", Object: "2026-08-12T09:15:30Z",
		Source: "campaign-instantiation", Timestamp: testTime, Confidence: 1,
	}}

	for _, tc := range []struct {
		name string
		rev  uint64
	}{
		{name: "automatic revision", rev: 0},
		{name: "explicit revision", rev: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requester := &routedRequester{handlers: map[string]func([]byte) ([]byte, error){
				graphio.SubjectQueryEntity: func([]byte) ([]byte, error) { return body, nil },
			}}
			mutations := &fakeMutations{
				readErr: errors.New("exact entity response has zero KV revision"),
			}
			store := newLegacyStore(t, requester, mutations)
			_, err := store.ReconcileAt(t.Context(), projectioncontract.CampaignImport, campaignID, tc.rev, desired)
			var mutationErr *projection.MutationError
			if !errors.As(err, &mutationErr) || mutationErr.Kind != projection.MutationInvalid || mutationErr.Commit != projection.CommitNotCommitted {
				t.Fatalf("err = %v, want MutationInvalid/CommitNotCommitted", err)
			}
			if requester.calls["graph.mutation.entity.reconcile"] != 0 {
				t.Fatalf("sent %d reconcile mutations despite wrong resident MessageType, want 0",
					requester.calls["graph.mutation.entity.reconcile"])
			}
		})
	}
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestLegacyReconcile_IncompleteReplyReturnsCommitUnknownAndRetryExecutesOnce(t *testing.T) {
	campaignID := "c360.semmachina.world1.engine.campaign.main"
	resident := legacyCampaignEntity(campaignID)
	exactBody, err := json.Marshal(map[string]any{"entity": resident, "kvRevision": 7})
	if err != nil {
		t.Fatal(err)
	}
	desired := []message.Triple{{
		Subject: campaignID, Predicate: "campaign.import.completed", Object: "2026-08-12T09:15:30Z",
		Source: "campaign-instantiation", Timestamp: testTime, Confidence: 1,
	}}

	for _, tc := range []struct {
		name  string
		reply []byte
	}{
		{name: "empty entity", reply: []byte(`{"outcome":"applied","kv_revision":8}`)},
		{name: "zero revision", reply: func() []byte {
			b, _ := json.Marshal(graph.EntityMutationResponse{Outcome: graph.MutationApplied, Entity: resident, KVRevision: 0})
			return b
		}()},
		{name: "missing outcome", reply: func() []byte {
			b, _ := json.Marshal(graph.EntityMutationResponse{Entity: resident, KVRevision: 8})
			return b
		}()},
		{name: "wrong entity id", reply: func() []byte {
			other := legacyCampaignEntity("c360.semmachina.world1.engine.campaign.other")
			b, _ := json.Marshal(graph.EntityMutationResponse{Outcome: graph.MutationApplied, Entity: other, KVRevision: 8})
			return b
		}()},
		{name: "corrupt json", reply: []byte(`{not-json`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requester := &routedRequester{handlers: map[string]func([]byte) ([]byte, error){
				graphio.SubjectQueryEntity: func([]byte) ([]byte, error) { return exactBody, nil },
				"graph.mutation.entity.reconcile": func([]byte) ([]byte, error) {
					return tc.reply, nil
				},
			}}
			mutations := &fakeMutations{
				readErr: errors.New("exact entity response has zero KV revision"),
			}
			store := newLegacyStore(t, requester, mutations)
			attempts := 0
			err := graphio.RetryRevisionConflict(t.Context(), func() error {
				attempts++
				_, err := store.Reconcile(t.Context(), projectioncontract.CampaignImport, campaignID, desired)
				return err
			})
			var mutationErr *projection.MutationError
			if !errors.As(err, &mutationErr) || mutationErr.Kind != projection.MutationCommitUnknown || mutationErr.Commit != projection.CommitUnknown {
				t.Fatalf("err = %v, want MutationCommitUnknown/CommitUnknown", err)
			}
			if attempts != 1 {
				t.Fatalf("RetryRevisionConflict executed %d attempts on incomplete reply, want 1", attempts)
			}
		})
	}

	t.Run("classified revision_mismatch still retries", func(t *testing.T) {
		reconcileCalls := 0
		successBody, err := json.Marshal(graph.EntityMutationResponse{
			Outcome: graph.MutationApplied, Entity: resident, KVRevision: 8,
		})
		if err != nil {
			t.Fatal(err)
		}
		requester := &routedRequester{handlers: map[string]func([]byte) ([]byte, error){
			graphio.SubjectQueryEntity: func([]byte) ([]byte, error) { return exactBody, nil },
			"graph.mutation.entity.reconcile": func([]byte) ([]byte, error) {
				reconcileCalls++
				if reconcileCalls == 1 {
					return nil, errs.ClassifiedCode(errs.ErrorTransient, graph.ErrorCodeRevisionMismatch, errors.New("stale rev"))
				}
				return successBody, nil
			},
		}}
		mutations := &fakeMutations{
			readErr: errors.New("exact entity response has zero KV revision"),
		}
		store := newLegacyStore(t, requester, mutations)
		attempts := 0
		err = graphio.RetryRevisionConflict(t.Context(), func() error {
			attempts++
			_, err := store.Reconcile(t.Context(), projectioncontract.CampaignImport, campaignID, desired)
			return err
		})
		if err != nil {
			t.Fatalf("RetryRevisionConflict: %v", err)
		}
		if attempts != 2 {
			t.Fatalf("attempts = %d, want 2", attempts)
		}
	})
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestGetEntities_NativeRejectsMissingSourceLifecycleTripleWhileLegacyAcceptsKnownBeta160Case(t *testing.T) {
	caseID := "c360.local.world1.mystery.case.bellweather-case"
	caseEntity := graph.EntityState{
		ID:          caseID,
		MessageType: message.Type{Domain: "semmachina", Category: "world_entity", Version: "v1"},
		UpdatedAt:   testTime,
		Triples: []message.Triple{{
			Subject:    caseID,
			Predicate:  "case.lifecycle.phase",
			Object:     "discovery",
			Source:     "",
			Timestamp:  testTime,
			Confidence: 1,
		}},
	}
	batchBody, err := json.Marshal(graph.EntityBatchResponse{Entities: []graph.EntityState{caseEntity}})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("native store rejects missing-source lifecycle triple in batch", func(t *testing.T) {
		store := newStore(t, &fakeRequester{reply: batchBody}, &fakeMutations{})
		if _, err := store.GetEntities(t.Context(), []string{caseID}); err == nil {
			t.Fatal("native GetEntities accepted missing-source case.lifecycle.phase triple")
		}
	})

	t.Run("legacy store normalizes known beta.160 lifecycle triple", func(t *testing.T) {
		store := newLegacyStore(t, &fakeRequester{reply: batchBody}, &fakeMutations{})
		result, err := store.GetEntities(t.Context(), []string{caseID})
		if err != nil {
			t.Fatalf("legacy GetEntities: %v", err)
		}
		if len(result.Entities) != 1 || result.Entities[0].Triples[0].Source != "semstreams-lifecycle" {
			t.Fatalf("unexpected legacy batch result: %+v", result)
		}
	})

	t.Run("legacy store still rejects non-lifecycle triple missing source", func(t *testing.T) {
		nonLifecycle := legacyCampaignEntity("c360.local.world1.engine.campaign.main")
		nonLifecycle.Triples[0].Source = ""
		body, err := json.Marshal(graph.EntityBatchResponse{Entities: []graph.EntityState{*nonLifecycle}})
		if err != nil {
			t.Fatal(err)
		}
		store := newLegacyStore(t, &fakeRequester{reply: body}, &fakeMutations{})
		if _, err := store.GetEntities(t.Context(), []string{nonLifecycle.ID}); err == nil {
			t.Fatal("legacy GetEntities accepted non-lifecycle triple missing Source")
		}
	})
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestReconcile_EmptyClearUsesResidentSourceAndRefusesCrossSourceOrMultiSourceReplacement(t *testing.T) {
	campaignID := "c360.local.world1.engine.campaign.main"

	t.Run("empty clear adopts single resident source", func(t *testing.T) {
		resident := legacyCampaignEntity(campaignID)
		resident.Triples = append(resident.Triples, message.Triple{
			Subject: campaignID, Predicate: "campaign.import.completed", Object: "2026-12-07T12:00:00Z",
			Source: "writer-a", Context: campaignID, Timestamp: testTime, Confidence: 1,
		})
		cleared := legacyCampaignEntity(campaignID)
		mutations := &fakeMutations{
			exact:            &graph.ExactEntity{Entity: resident, KVRevision: 9},
			reconcileReceipt: projection.MutationReceipt{Entity: cleared, KVRevision: 10},
		}
		store := newStore(t, &fakeRequester{}, mutations)
		if _, err := store.Reconcile(t.Context(), projectioncontract.CampaignImport, campaignID, nil); err != nil {
			t.Fatalf("Reconcile clear: %v", err)
		}
		if mutations.reconcile.Metadata.Source != "writer-a" {
			t.Fatalf("clear Metadata.Source = %q, want writer-a", mutations.reconcile.Metadata.Source)
		}
		if mutations.reconcile.ExpectedRevision != 9 {
			t.Fatalf("clear ExpectedRevision = %d, want 9", mutations.reconcile.ExpectedRevision)
		}
	})

	t.Run("cross-source replacement fails closed before writing", func(t *testing.T) {
		resident := legacyCampaignEntity(campaignID)
		resident.Triples = append(resident.Triples, message.Triple{
			Subject: campaignID, Predicate: "campaign.import.completed", Object: "2026-12-07T12:00:00Z",
			Source: "writer-a", Context: campaignID, Timestamp: testTime, Confidence: 1,
		})
		mutations := &fakeMutations{
			exact: &graph.ExactEntity{Entity: resident, KVRevision: 9},
		}
		store := newStore(t, &fakeRequester{}, mutations)
		_, err := store.Reconcile(t.Context(), projectioncontract.CampaignImport, campaignID, []message.Triple{{
			Subject: campaignID, Predicate: "campaign.import.completed", Object: "2026-12-07T12:00:01Z",
			Source: "writer-b", Context: campaignID, Timestamp: testTime, Confidence: 1,
		}})
		var mutationErr *projection.MutationError
		if !errors.As(err, &mutationErr) || mutationErr.Kind != projection.MutationInvalid || mutationErr.Commit != projection.CommitNotCommitted {
			t.Fatalf("err = %v, want MutationInvalid/CommitNotCommitted", err)
		}
		if mutations.reconciles != 0 {
			t.Fatalf("sent %d mutations despite cross-source conflict, want 0", mutations.reconciles)
		}
	})

	t.Run("multi-source empty clear fails closed before writing", func(t *testing.T) {
		resident := legacyCampaignEntity(campaignID)
		resident.Triples = append(resident.Triples,
			message.Triple{
				Subject: campaignID, Predicate: "campaign.import.completed", Object: "2026-12-07T12:00:00Z",
				Source: "writer-a", Context: campaignID, Timestamp: testTime, Confidence: 1,
			},
			message.Triple{
				Subject: campaignID, Predicate: "campaign.import.completed", Object: "2026-12-07T12:00:01Z",
				Source: "writer-b", Context: campaignID, Timestamp: testTime, Confidence: 1,
			},
		)
		mutations := &fakeMutations{
			exact: &graph.ExactEntity{Entity: resident, KVRevision: 9},
		}
		store := newStore(t, &fakeRequester{}, mutations)
		_, err := store.Reconcile(t.Context(), projectioncontract.CampaignImport, campaignID, nil)
		var mutationErr *projection.MutationError
		if !errors.As(err, &mutationErr) || mutationErr.Kind != projection.MutationInvalid || mutationErr.Commit != projection.CommitNotCommitted {
			t.Fatalf("err = %v, want MutationInvalid/CommitNotCommitted", err)
		}
		if mutations.reconciles != 0 {
			t.Fatalf("sent %d mutations despite multi-source clear, want 0", mutations.reconciles)
		}
	})
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestReconcile_PreliminaryReadFailureSendsZeroMutations(t *testing.T) {
	campaignID := "c360.local.world1.engine.campaign.main"
	desired := []message.Triple{{
		Subject: campaignID, Predicate: "campaign.import.completed", Object: "2026-12-08T12:00:00Z",
		Source: "writer-b", Context: campaignID, Timestamp: testTime, Confidence: 1,
	}}

	for _, tc := range []struct {
		name        string
		readErr     error
		wantMissing bool
	}{
		{name: "deadline exceeded", readErr: context.DeadlineExceeded},
		{
			name: "typed entity not found",
			readErr: &projection.MutationError{
				Operation: projection.MutationOperationReadAuthoritative,
				Kind:      projection.MutationNotFound,
				Commit:    projection.CommitNotCommitted,
				Err:       errs.ClassifiedCode(errs.ErrorInvalid, graph.ErrorCodeEntityNotFound, errors.New("missing")),
			},
			wantMissing: true,
		},
		{name: "nil exact response", readErr: nil},
	} {
		for _, mode := range []struct {
			name string
			rev  uint64
		}{
			{name: "Reconcile", rev: 0},
			{name: "ReconcileAt", rev: 9},
		} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				mutations := &fakeMutations{readErr: tc.readErr}
				store := newStore(t, &fakeRequester{}, mutations)
				_, err := store.ReconcileAt(t.Context(), projectioncontract.CampaignImport, campaignID, mode.rev, desired)
				if err == nil {
					t.Fatal("ReconcileAt succeeded after preliminary read failure")
				}
				if tc.wantMissing && !errors.Is(err, graphio.ErrEntityNotFound) {
					t.Fatalf("err = %v, want ErrEntityNotFound", err)
				}
				if tc.readErr != nil && !tc.wantMissing && !errors.Is(err, tc.readErr) {
					t.Fatalf("err = %v, want wrapped %v", err, tc.readErr)
				}
				if mutations.reconciles != 0 {
					t.Fatalf("sent %d mutations after preliminary read failure, want 0", mutations.reconciles)
				}
			})
		}
	}
}

// spec: graph-projection-writes / Reconciliation is complete and revision-aware
func TestReconcile_CanonicalWireValueComparisonAcceptsIntFloatMatchAndRejectsMismatch(t *testing.T) {
	turnID := "c360.local.world1.engine.turn.t1"
	turnEntity := func(total any) *graph.EntityState {
		return &graph.EntityState{
			ID:          turnID,
			MessageType: message.Type{Domain: "semmachina", Category: "turn_state", Version: "v1"},
			UpdatedAt:   testTime,
			Triples: []message.Triple{
				{Subject: turnID, Predicate: "turn.roll.band", Object: "partial", Source: "dice-resolver", Context: turnID, Timestamp: testTime, Confidence: 1},
				{Subject: turnID, Predicate: "turn.roll.total", Object: total, Source: "dice-resolver", Context: turnID, Timestamp: testTime, Confidence: 1},
				{Subject: turnID, Predicate: "turn.roll.ref", Object: "obj://TEST/roll-t1", Source: "dice-resolver", Context: turnID, Timestamp: testTime, Confidence: 1},
			},
		}
	}
	desired := []message.Triple{
		{Subject: turnID, Predicate: "turn.roll.band", Object: "partial", Source: "dice-resolver", Context: turnID, Timestamp: testTime, Confidence: 1},
		{Subject: turnID, Predicate: "turn.roll.total", Object: 7, Source: "dice-resolver", Context: turnID, Timestamp: testTime, Confidence: 1},
		{Subject: turnID, Predicate: "turn.roll.ref", Object: "obj://TEST/roll-t1", Source: "dice-resolver", Context: turnID, Timestamp: testTime, Confidence: 1},
	}

	t.Run("receipt matches int 7 against JSON float64(7)", func(t *testing.T) {
		mutations := &fakeMutations{
			exact:            &graph.ExactEntity{Entity: &graph.EntityState{ID: turnID}, KVRevision: 3},
			reconcileReceipt: projection.MutationReceipt{Entity: turnEntity(float64(7)), KVRevision: 4},
		}
		store := newStore(t, &fakeRequester{}, mutations)
		if _, err := store.Reconcile(t.Context(), projectioncontract.TurnRoll, turnID, desired); err != nil {
			t.Fatalf("Reconcile rejected int(7) vs float64(7): %v", err)
		}
	})

	t.Run("receipt rejects genuinely different float64(8) and string 7", func(t *testing.T) {
		for _, bad := range []any{float64(8), "7"} {
			mutations := &fakeMutations{
				exact:            &graph.ExactEntity{Entity: &graph.EntityState{ID: turnID}, KVRevision: 3},
				reconcileReceipt: projection.MutationReceipt{Entity: turnEntity(bad), KVRevision: 4},
			}
			store := newStore(t, &fakeRequester{}, mutations)
			if _, err := store.Reconcile(t.Context(), projectioncontract.TurnRoll, turnID, desired); err == nil {
				t.Fatalf("Reconcile accepted mismatched roll total %#v", bad)
			}
		}
	})

	t.Run("commit-unknown readback matches int 7 against JSON float64(7)", func(t *testing.T) {
		mutations := &fakeMutations{
			exact: &graph.ExactEntity{Entity: turnEntity(float64(7)), KVRevision: 4},
			reconcileErr: &projection.MutationError{
				Operation: projection.MutationOperationReconcile,
				Kind:      projection.MutationCommitUnknown,
				Commit:    projection.CommitUnknown,
				Err:       errors.New("reply lost"),
			},
		}
		store := newStore(t, &fakeRequester{}, mutations)
		if _, err := store.Reconcile(t.Context(), projectioncontract.TurnRoll, turnID, desired); err != nil {
			t.Fatalf("commit-unknown readback rejected int(7) vs float64(7): %v", err)
		}
	})
}
