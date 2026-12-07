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

	"github.com/c360studio/semmachina/internal/projectioncontract"
)

const subjectMutationReconcile = "graph.mutation.entity.reconcile"

// isLegacyExactRevisionError detects the wire-JSON mismatch between
// semengine/pkg/projection.MutationClient (decodes "kv_revision") and
// semstreams@v1.0.0-beta.160 graph-ingest (encodes "kvRevision").
// shortcut: remove in #6 when graph-ingest moves from semstreams to semengine
func isLegacyExactRevisionError(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "exact entity response has zero KV revision") ||
		strings.Contains(err.Error(), "missing_statement_metadata"))
}

// backfillLegacyLifecycleSource fills Source on semstreams/pkg/lifecycle
// triples (which emit empty Source in beta.160) so SemEngine's ADR-110
// statement-metadata validation passes without weakening checks on any other
// predicate.
// shortcut: remove in #6 when pkg/lifecycle moves from semstreams to semengine
func backfillLegacyLifecycleSource(entities []graph.EntityState) {
	for i := range entities {
		for j := range entities[i].Triples {
			t := &entities[i].Triples[j]
			if t.Source == "" && (strings.HasPrefix(t.Predicate, "lifecycle.") ||
				strings.Contains(t.Predicate, ".lifecycle.") ||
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
// shortcut: remove in #6 when graph-ingest moves to SemEngine per-source reconcile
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
// shortcut: remove in #6 when graph-ingest moves from semstreams to semengine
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
	rev := exact.KVRevision
	if rev == 0 {
		rev = exact.LegacyKVRevision
	}
	if exact.Entity == nil || rev == 0 {
		return nil, 0, fmt.Errorf("get entity %s: invalid exact authority response", id)
	}
	return exact.Entity.Clone(), rev, nil
}

// reconcileLegacyIngest completes a reconcile against semstreams graph-ingest
// when semengine's MutationClient could not read semstreams' camelCase
// "kvRevision" on graph.ingest.query.entity. ReconcilePredicatesRequest and
// EntityMutationResponse already use snake_case "kv_revision" on both sides.
// shortcut: remove in #6 when graph-ingest moves from semstreams to semengine
func (s *Store) reconcileLegacyIngest(
	ctx context.Context,
	target projectioncontract.Target,
	entityID string,
	expectedRevision uint64,
	desired []message.Triple,
) (*graph.EntityState, error) {
	predicates := projectioncontract.Predicates(target)
	if len(predicates) == 0 {
		return nil, fmt.Errorf("reconcile %s/%s into %s: unknown projection target", target.Contract, target.Group, entityID)
	}
	if expectedRevision == 0 {
		_, rev, err := s.readLegacyExactEntity(ctx, entityID)
		if err != nil {
			if codeOf(err) == graph.ErrorCodeEntityNotFound {
				return nil, fmt.Errorf("reconcile %s/%s into %s: %w: %w", target.Contract, target.Group, entityID, ErrEntityNotFound, err)
			}
			return nil, fmt.Errorf("reconcile %s/%s into %s: %w", target.Contract, target.Group, entityID, err)
		}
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
		Predicates:       predicates,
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
		if strings.Contains(err.Error(), "revision mismatch") || strings.Contains(err.Error(), "revision_mismatch") {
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
		return nil, fmt.Errorf("reconcile %s/%s into %s: decode response: %w", target.Contract, target.Group, entityID, err)
	}
	if resp.Entity == nil || resp.KVRevision == 0 {
		return nil, &projection.MutationError{
			Operation: projection.MutationOperationReconcile,
			Kind:      projection.MutationRevisionConflict,
			Commit:    projection.CommitNotCommitted,
			Err:       errors.New("legacy reconcile returned empty entity or zero revision"),
		}
	}
	return resp.Entity.Clone(), nil
}
