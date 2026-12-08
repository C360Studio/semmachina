package graphio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/projection"
	semtypes "github.com/c360studio/semengine/pkg/types"

	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

const subjectMutationReconcile = "graph.mutation.entity.reconcile"

// isLegacyExactRevisionError detects the wire-JSON mismatch between
// semengine/pkg/projection.MutationClient (decodes "kv_revision") and
// semstreams@v1.0.0-beta.160 graph-ingest (encodes "kvRevision").
// It intentionally does NOT match native statement-metadata failures so
// invalid native entities are never rescued by the legacy fallback.
// shortcut: remove in #7 when boot/graph-ingest/lifecycle move from semstreams to semengine
func isLegacyExactRevisionError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "exact entity response has zero KV revision")
}

// backfillLegacyLifecycleSource fills Source on semstreams/pkg/lifecycle
// triples (which emit empty Source in beta.160) so SemEngine's ADR-110
// statement-metadata validation passes without weakening checks on any other
// predicate.
// shortcut: remove in #7 when boot/graph-ingest/lifecycle move from semstreams to semengine
func backfillLegacyLifecycleSource(entities []graph.EntityState) {
	for i := range entities {
		for j := range entities[i].Triples {
			t := &entities[i].Triples[j]
			if t.Source == "" && !t.Timestamp.IsZero() &&
				(t.Predicate == vocabulary.CaseLifecyclePhase.String() ||
					strings.HasPrefix(t.Predicate, "lifecycle.") ||
					strings.Contains(t.Predicate, ".transition.")) {
				t.Source = "semstreams-lifecycle"
			}
		}
	}
}

// isLegacyMixedSourceError detects when a caller (such as effect.Applier
// preserving world-import siblings alongside new effect triples) submits a
// mixed-source reconcile set against semstreams graph-ingest, which replaces
// the entire predicate group across sources.
// shortcut: remove in #7 when boot/graph-ingest/lifecycle move from semstreams to semengine
func isLegacyMixedSourceError(err error, desired []message.Triple) bool {
	if err == nil || !strings.Contains(err.Error(), "source conflicts with mutation metadata") {
		return false
	}
	var first string
	for _, triple := range desired {
		if triple.Source == "" {
			continue
		}
		if first == "" {
			first = triple.Source
		} else if triple.Source != first {
			return true
		}
	}
	return false
}

// readLegacyExactEntity reads graph.ingest.query.entity accepting semstreams'
// camelCase "kvRevision" field until #6 cuts graph-ingest over to SemEngine.
// shortcut: remove in #7 when boot/graph-ingest/lifecycle move from semstreams to semengine
func (s *Store) readLegacyExactEntity(ctx context.Context, id string) (*graph.EntityState, uint64, error) {
	request, err := json.Marshal(graph.EntityRequest{ID: id})
	if err != nil {
		return nil, 0, fmt.Errorf("encode exact entity request %s: %w", id, err)
	}
	reply, err := s.requester.RequestClassified(ctx, SubjectQueryEntity, request, s.timeout)
	if err != nil {
		return nil, 0, err
	}
	var exact struct {
		Entity           *graph.EntityState `json:"entity"`
		KVRevision       uint64             `json:"kv_revision"`
		LegacyKVRevision uint64             `json:"kvRevision"`
	}
	if err := json.Unmarshal(reply, &exact); err != nil {
		return nil, 0, fmt.Errorf("decode exact entity response %s: %w", id, err)
	}
	if exact.KVRevision != 0 || exact.LegacyKVRevision == 0 || exact.Entity == nil {
		return nil, 0, fmt.Errorf("get entity %s: invalid exact authority response", id)
	}
	if exact.Entity.ID != id {
		return nil, 0, fmt.Errorf("get entity %s: response entity id %q does not match requested id", id, exact.Entity.ID)
	}
	entities := []graph.EntityState{*exact.Entity.Clone()}
	backfillLegacyLifecycleSource(entities)
	if err := graph.ValidateDecodedEntityStates(entities); err != nil {
		return nil, 0, fmt.Errorf("get entity %s: %w", id, err)
	}
	return &entities[0], exact.LegacyKVRevision, nil
}

func lookupLegacyContract(target projectioncontract.Target) (projection.Contract, projection.PredicateGroup, error) {
	for _, contract := range projectioncontract.Contracts() {
		if contract.Name != target.Contract {
			continue
		}
		for _, group := range contract.Groups {
			if group.Name == target.Group {
				if group.Mode != projection.ModeReconcile {
					return projection.Contract{}, projection.PredicateGroup{},
						fmt.Errorf("contract %q group %q is not reconcile mode", target.Contract, target.Group)
				}
				return contract, group, nil
			}
		}
	}
	return projection.Contract{}, projection.PredicateGroup{},
		fmt.Errorf("unknown projection target %s/%s", target.Contract, target.Group)
}

func validateLegacyReconcileInputs(
	contract projection.Contract,
	group projection.PredicateGroup,
	entityID string,
	desired []message.Triple,
) error {
	matches, err := semtypes.MatchEntityIDPattern(contract.EntityPattern, entityID)
	if err != nil {
		return err
	}
	if !matches {
		return fmt.Errorf("entity %q is outside contract %q pattern", entityID, contract.Name)
	}
	allowed := make(map[string]struct{}, len(group.Predicates))
	for _, predicate := range group.Predicates {
		allowed[predicate] = struct{}{}
	}
	for index, triple := range desired {
		if triple.Subject != entityID {
			return fmt.Errorf("triple[%d] subject %q does not match entity %q", index, triple.Subject, entityID)
		}
		if _, ok := allowed[triple.Predicate]; !ok {
			return fmt.Errorf("predicate %q is outside group %q", triple.Predicate, group.Name)
		}
	}
	return nil
}

func validateLegacyResidentEntity(contract projection.Contract, entityID string, resident *graph.EntityState) error {
	if resident == nil {
		return errors.New("resident entity is required")
	}
	if err := semtypes.ValidateEntityID(resident.ID); err != nil {
		return err
	}
	if resident.ID != entityID {
		return fmt.Errorf("resident entity %q does not match requested %q", resident.ID, entityID)
	}
	matches, err := semtypes.MatchEntityIDPattern(contract.EntityPattern, resident.ID)
	if err != nil {
		return err
	}
	if !matches {
		return fmt.Errorf("entity %q is outside contract %q pattern", resident.ID, contract.Name)
	}
	if !resident.MessageType.IsValid() {
		return errors.New("entity message type is required")
	}
	if contract.MessageType.IsValid() && !resident.MessageType.Equal(contract.MessageType) {
		return fmt.Errorf("entity message type %q does not match contract %q message type %q",
			resident.MessageType.Key(), contract.Name, contract.MessageType.Key())
	}
	return nil
}

// reconcileLegacyIngest completes a reconcile against semstreams graph-ingest
// when semengine's MutationClient could not read semstreams' camelCase
// "kvRevision" on graph.ingest.query.entity. ReconcilePredicatesRequest and
// EntityMutationResponse already use snake_case "kv_revision" on both sides.
// shortcut: remove in #7 when boot/graph-ingest/lifecycle move from semstreams to semengine
func (s *Store) reconcileLegacyIngest(
	ctx context.Context,
	target projectioncontract.Target,
	entityID string,
	expectedRevision uint64,
	desired []message.Triple,
) (*graph.EntityState, error) {
	contract, group, err := lookupLegacyContract(target)
	if err != nil {
		return nil, &projection.MutationError{
			Operation: projection.MutationOperationReconcile,
			Kind:      projection.MutationInvalid,
			Commit:    projection.CommitNotCommitted,
			Err:       err,
		}
	}
	if err := validateLegacyReconcileInputs(contract, group, entityID, desired); err != nil {
		return nil, &projection.MutationError{
			Operation: projection.MutationOperationReconcile,
			Kind:      projection.MutationInvalid,
			Commit:    projection.CommitNotCommitted,
			Err:       err,
		}
	}
	// Always read and validate the resident entity even when expectedRevision > 0:
	// graph-ingest's reconcile checks no contract, so this check holds the stored
	// entity to the contract's message type and pattern.
	resident, rev, err := s.readLegacyExactEntity(ctx, entityID)
	if err != nil {
		if codeOf(err) == graph.ErrorCodeEntityNotFound {
			return nil, fmt.Errorf("reconcile %s/%s into %s: %w: %w", target.Contract, target.Group, entityID, ErrEntityNotFound, err)
		}
		return nil, fmt.Errorf("reconcile %s/%s into %s: %w", target.Contract, target.Group, entityID, err)
	}
	if err := validateLegacyResidentEntity(contract, entityID, resident); err != nil {
		return nil, &projection.MutationError{
			Operation: projection.MutationOperationReconcile,
			Kind:      projection.MutationInvalid,
			Commit:    projection.CommitNotCommitted,
			Err:       err,
		}
	}
	if expectedRevision == 0 {
		expectedRevision = rev
	}
	meta := reconcileMetadata(entityID, desired)
	reqBody, err := json.Marshal(struct {
		EntityID         string           `json:"entity_id"`
		ExpectedRevision uint64           `json:"expected_revision"`
		Predicates       []string         `json:"predicates"`
		Desired          []message.Triple `json:"desired"`
		RequestID        string           `json:"request_id,omitempty"`
		TraceID          string           `json:"trace_id,omitempty"`
	}{
		EntityID:         entityID,
		ExpectedRevision: expectedRevision,
		Predicates:       group.Predicates,
		Desired:          desired,
		RequestID:        meta.RequestID,
		TraceID:          meta.TraceID,
	})
	if err != nil {
		return nil, fmt.Errorf("reconcile %s/%s into %s: encode request: %w", target.Contract, target.Group, entityID, err)
	}
	reply, err := s.requester.RequestClassified(ctx, subjectMutationReconcile, reqBody, s.timeout)
	if err != nil {
		if codeOf(err) == graph.ErrorCodeEntityNotFound {
			return nil, fmt.Errorf("reconcile %s/%s into %s: %w: %w", target.Contract, target.Group, entityID, ErrEntityNotFound, err)
		}
		if codeOf(err) == graph.ErrorCodeRevisionMismatch {
			return nil, &projection.MutationError{
				Operation: projection.MutationOperationReconcile,
				Kind:      projection.MutationRevisionConflict,
				Commit:    projection.CommitNotCommitted,
				Err:       err,
			}
		}
		return nil, fmt.Errorf("reconcile %s/%s into %s: %w", target.Contract, target.Group, entityID, err)
	}
	var resp graph.EntityMutationResponse
	if err := json.Unmarshal(reply, &resp); err != nil {
		return nil, &projection.MutationError{
			Operation: projection.MutationOperationReconcile,
			Kind:      projection.MutationCommitUnknown,
			Commit:    projection.CommitUnknown,
			Err:       fmt.Errorf("decode reconcile response: %w", err),
		}
	}
	if (resp.Outcome != graph.MutationApplied && resp.Outcome != graph.MutationUnchanged) ||
		resp.Entity == nil || resp.Entity.ID != entityID || resp.KVRevision == 0 {
		return nil, &projection.MutationError{
			Operation: projection.MutationOperationReconcile,
			Kind:      projection.MutationCommitUnknown,
			Commit:    projection.CommitUnknown,
			Err: fmt.Errorf("legacy reconcile returned incomplete reply (outcome=%q entity_id=%q rev=%d)",
				resp.Outcome, entityIDOf(resp.Entity), resp.KVRevision),
		}
	}
	return resp.Entity.Clone(), nil
}

func entityIDOf(entity *graph.EntityState) string {
	if entity == nil {
		return ""
	}
	return entity.ID
}
