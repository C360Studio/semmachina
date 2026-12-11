// Package companion owns durable player-companion bond authority and the
// structural companion decision commit boundary.
package companion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/projection"
	"github.com/c360studio/semengine/pkg/types"

	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
	"github.com/c360studio/semmachina/internal/world"
)

// ErrBondIntegrity marks permanent malformed or ambiguous bond state.
var ErrBondIntegrity = errors.New("companion bond integrity failure")

const hintLadderSource = payload.CompanionHintLadderSource

// Graph is the authoritative NATS-direct bond read surface.
type Graph interface {
	GetEntity(context.Context, string) (*graph.EntityState, error)
	EntitiesByPredicateValue(context.Context, string, string, int) ([]string, error)
}

type exactGraphReader interface {
	GetEntityExact(context.Context, string) (*graph.EntityState, uint64, error)
}

type exactGraphWriter interface {
	ReconcileAt(context.Context, projectioncontract.Target, string, uint64, []message.Triple) (*graph.EntityState, uint64, error)
}

var (
	_ Graph            = (*graphio.Store)(nil)
	_ exactGraphReader = (*graphio.Store)(nil)
	_ exactGraphWriter = (*graphio.Store)(nil)
)

// Bond is the verified structural relationship used by every authorization path.
type Bond struct {
	ID, PlayerID, CharacterID string
	Policy                    vocabulary.CompanionPolicy
	HintLevel                 vocabulary.HintLevel
	Revision                  uint64
	HintResetRevision         uint64
}

// LadderTransaction is the single process-local critical section for one
// bond's read/decide/commit sequence. Callers must not retain it after the
// callback passed to WithBondTransaction returns.
type LadderTransaction struct {
	authority  *Authority
	bond       *Bond
	hintSource string
}

// Bond returns the freshly validated bond snapshot owned by this transaction.
func (t *LadderTransaction) Bond() Bond { return *t.bond }

// AdvanceHint advances the ladder without trying to acquire the bond lock a
// second time.
func (t *LadderTransaction) AdvanceHint(
	ctx context.Context, emitted vocabulary.HintLevel,
) (*Bond, error) {
	return t.authority.advanceHintLocked(ctx, t.bond, t.hintSource, emitted)
}

// Authority is the one graph-backed interpreter of companion bonds.
type Authority struct{ graph Graph }

var bondLocks sync.Map

func lockForBond(id string) *sync.Mutex {
	lock, _ := bondLocks.LoadOrStore(id, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

// NewAuthority builds the bond authority.
func NewAuthority(reader Graph) (*Authority, error) {
	if reader == nil {
		return nil, errors.New("companion authority requires a graph reader")
	}
	return &Authority{graph: reader}, nil
}

// WithBondTransaction serializes the complete process-local transaction for a
// bond. The callback begins with a fresh authoritative validation and remains
// mutually exclusive with hint advances and resets until it returns. This
// relies on one process per world; it is not an active-active CAS claim.
func (a *Authority) WithBondTransaction(
	ctx context.Context, bondID, expectedPlayerID, expectedCompanionID string,
	fn func(*LadderTransaction) error,
) error {
	if fn == nil {
		return errors.New("companion bond transaction requires a callback")
	}
	lock := lockForBond(bondID)
	lock.Lock()
	defer lock.Unlock()
	bond, hintSource, err := a.validateBond(ctx, bondID, expectedPlayerID, expectedCompanionID)
	if err != nil {
		return err
	}
	return fn(&LadderTransaction{authority: a, bond: bond, hintSource: hintSource})
}

// ValidateCompanionBond implements epistemic.CompanionBondValidator using the
// same complete authority used by sharing, witnessing, and terminal execution.
func (a *Authority) ValidateCompanionBond(
	ctx context.Context, bondID, playerID, companionID string,
) error {
	_, err := a.ValidateBond(ctx, bondID, playerID, companionID)
	return err
}

// ActiveBondForPlayer returns nil for no companion and fails on ambiguity.
func (a *Authority) ActiveBondForPlayer(ctx context.Context, playerID string) (*Bond, error) {
	if err := requireKindID("player_id", playerID, vocabulary.EntityKindPlayer); err != nil {
		return nil, err
	}
	ids, err := a.query(ctx, vocabulary.CompanionBondPlayer, playerID, 2)
	if err != nil {
		return nil, err
	}
	switch len(ids) {
	case 0:
		return nil, nil
	case 1:
		return a.ValidateBond(ctx, ids[0], playerID, "")
	default:
		return nil, integrity("player %s has %d active companion bonds", playerID, len(ids))
	}
}

func (a *Authority) readBondState(ctx context.Context, bondID string) (*graph.EntityState, uint64, error) {
	var (
		state *graph.EntityState
		rev   uint64
		err   error
	)
	if exact, ok := a.graph.(exactGraphReader); ok {
		state, rev, err = exact.GetEntityExact(ctx, bondID)
	} else {
		state, err = a.graph.GetEntity(ctx, bondID)
	}
	if err != nil {
		if errors.Is(err, graphio.ErrEntityNotFound) {
			return nil, 0, integrity("bond %s is missing", bondID)
		}
		return nil, 0, fmt.Errorf("read companion bond %s: %w", bondID, err)
	}
	if state == nil {
		return nil, 0, integrity("bond %s is missing", bondID)
	}
	return state, rev, nil
}

// ValidateBond re-reads and verifies the complete bond and its referents
// without mutating graph state.
func (a *Authority) ValidateBond(
	ctx context.Context, bondID, expectedPlayerID, expectedCompanionID string,
) (*Bond, error) {
	bond, _, err := a.validateBond(ctx, bondID, expectedPlayerID, expectedCompanionID)
	return bond, err
}

func (a *Authority) validateBond(
	ctx context.Context, bondID, expectedPlayerID, expectedCompanionID string,
) (*Bond, string, error) {
	if err := requireKindID("bond_id", bondID, vocabulary.EntityKindCompanionBond); err != nil {
		return nil, "", integrity("%v", err)
	}
	expectedTemplate, err := a.campaignTemplateID(ctx, bondID)
	if err != nil {
		return nil, "", err
	}
	state, rev, err := a.readBondState(ctx, bondID)
	if err != nil {
		return nil, "", err
	}
	if err := requireStateKind(state, vocabulary.EntityKindCompanionBond, expectedTemplate); err != nil {
		return nil, "", err
	}
	playerID, err := exactImportedString(state, vocabulary.CompanionBondPlayer, expectedTemplate)
	if err != nil {
		return nil, "", err
	}
	companionID, err := exactImportedString(state, vocabulary.CompanionBondCharacter, expectedTemplate)
	if err != nil {
		return nil, "", err
	}
	policyText, err := exactImportedString(state, vocabulary.CompanionBondPolicy, expectedTemplate)
	if err != nil {
		return nil, "", err
	}
	policy, err := vocabulary.ParseCompanionPolicy(policyText)
	if err != nil {
		return nil, "", integrity("bond %s policy: %v", bondID, err)
	}
	hint, resetRevision, hintSource, err := inspectBondHintGroup(state, expectedTemplate)
	if err != nil {
		return nil, "", err
	}
	if expectedPlayerID != "" && playerID != expectedPlayerID {
		return nil, "", integrity("bond %s names player %s, want %s", bondID, playerID, expectedPlayerID)
	}
	if expectedCompanionID != "" && companionID != expectedCompanionID {
		return nil, "", integrity("bond %s names companion %s, want %s", bondID, companionID, expectedCompanionID)
	}

	player, err := a.graph.GetEntity(ctx, playerID)
	if err != nil {
		return nil, "", a.referentError("player", playerID, err)
	}
	if err := requireStateKind(player, vocabulary.EntityKindPlayer, expectedTemplate); err != nil {
		return nil, "", err
	}
	controlled, err := exactImportedString(player, vocabulary.PlayerCharacterCurrent, expectedTemplate)
	if err != nil {
		return nil, "", err
	}
	if controlled == companionID {
		return nil, "", integrity("companion %s is also player %s's controlled character", companionID, playerID)
	}
	companionState, err := a.graph.GetEntity(ctx, companionID)
	if err != nil {
		return nil, "", a.referentError("companion", companionID, err)
	}
	if err := requireStateKind(companionState, vocabulary.EntityKindCharacter, expectedTemplate); err != nil {
		return nil, "", err
	}
	candidateText, err := exactImportedString(companionState, vocabulary.CompanionCandidatePolicy, expectedTemplate)
	if err != nil {
		return nil, "", fmt.Errorf("%w: companion candidate: %v", ErrBondIntegrity, err)
	}
	candidate, err := vocabulary.ParseCompanionPolicy(candidateText)
	if err != nil {
		return nil, "", integrity("companion %s candidate policy: %v", companionID, err)
	}
	if candidate == vocabulary.CompanionPolicyReactive && policy == vocabulary.CompanionPolicyBoundedInitiative {
		return nil, "", integrity("bond %s policy %s is wider than candidate policy %s", bondID, policy, candidate)
	}

	playerBonds, err := a.query(ctx, vocabulary.CompanionBondPlayer, playerID, 2)
	if err != nil {
		return nil, "", err
	}
	if len(playerBonds) != 1 || playerBonds[0] != bondID {
		return nil, "", integrity("player %s has %d active companion bonds", playerID, len(playerBonds))
	}
	companionBonds, err := a.query(ctx, vocabulary.CompanionBondCharacter, companionID, 2)
	if err != nil {
		return nil, "", err
	}
	if len(companionBonds) != 1 || companionBonds[0] != bondID {
		return nil, "", integrity("companion %s is bonded to %d players", companionID, len(companionBonds))
	}
	parsedPlayer, _ := types.ParseEntityID(playerID)
	expectedID, err := world.CompanionBondID(
		parsedPlayer.Org, parsedPlayer.Platform, parsedPlayer.System, playerID, companionID)
	if err != nil {
		return nil, "", integrity("derive bond identity: %v", err)
	}
	if bondID != expectedID {
		return nil, "", integrity("bond id %s does not match deterministic identity %s", bondID, expectedID)
	}
	return &Bond{
		ID: bondID, PlayerID: playerID, CharacterID: companionID,
		Policy: policy, HintLevel: hint, Revision: rev, HintResetRevision: resetRevision,
	}, hintSource, nil
}

func bondHintTriples(
	bondID, source string, level vocabulary.HintLevel, resetRevision uint64, at time.Time,
) []message.Triple {
	triples := []message.Triple{{
		Subject: bondID, Predicate: vocabulary.CompanionBondHintLevel.String(), Object: string(level),
		Source: source, Timestamp: at, Confidence: 1, Context: bondID,
	}}
	if resetRevision > 0 {
		triples = append(triples, message.Triple{
			Subject: bondID, Predicate: vocabulary.CompanionBondHintResetRevision.String(),
			Object: strconv.FormatUint(resetRevision, 10),
			Source: source, Timestamp: at, Confidence: 1, Context: bondID,
		})
	}
	return triples
}

// inspectBondHintGroup validates the single resident hint-level and optional
// hint-reset-revision triples on a bond without mutating graph state, and
// returns the bond's single lifetime reconciliation source namespace.
//
// Fresh imports stamp companion.bond.hint-level under companion-hint-ladder
// with template-version Context. Already-materialized base worlds carry an
// untouched world-import singleton (template-version Context, zero watermarks)
// or subsequent runtime writes retaining world-import with bond-ID Context.
// Mixed sources, duplicate values, invalid provenance, invalid levels, and
// malformed/zero watermarks are rejected with ErrBondIntegrity.
func inspectBondHintGroup(
	state *graph.EntityState, expectedTemplate string,
) (vocabulary.HintLevel, uint64, string, error) {
	var (
		levelTriples []message.Triple
		wmTriples    []message.Triple
	)
	levelPred := vocabulary.CompanionBondHintLevel.String()
	wmPred := vocabulary.CompanionBondHintResetRevision.String()
	for _, triple := range state.Triples {
		switch triple.Predicate {
		case levelPred:
			levelTriples = append(levelTriples, triple)
		case wmPred:
			wmTriples = append(wmTriples, triple)
		}
	}
	if len(levelTriples) != 1 {
		return "", 0, "", integrity("entity %s carries %d values for %s, want exactly one",
			state.ID, len(levelTriples), vocabulary.CompanionBondHintLevel)
	}
	if len(wmTriples) > 1 {
		return "", 0, "", integrity("entity %s carries %d values for %s, want at most one",
			state.ID, len(wmTriples), vocabulary.CompanionBondHintResetRevision)
	}
	levelTriple := levelTriples[0]
	source := levelTriple.Source
	if source != hintLadderSource && source != payload.WorldImportSource {
		return "", 0, "", integrity("entity %s predicate %s has unsupported source %q",
			state.ID, vocabulary.CompanionBondHintLevel, source)
	}
	isRuntimeContext := levelTriple.Context == state.ID
	if !isRuntimeContext {
		if err := hasValidTemplateContext(levelTriple, state.ID, expectedTemplate); err != nil {
			return "", 0, "", err
		}
		if len(wmTriples) != 0 {
			return "", 0, "", integrity("entity %s carries %s alongside an untouched template seed",
				state.ID, vocabulary.CompanionBondHintResetRevision)
		}
	}
	levelObj, ok := levelTriple.Object.(string)
	if !ok || strings.TrimSpace(levelObj) == "" {
		return "", 0, "", integrity("entity %s has non-string or empty %s",
			state.ID, vocabulary.CompanionBondHintLevel)
	}
	level, err := vocabulary.ParseHintLevel(levelObj)
	if err != nil {
		return "", 0, "", integrity("bond %s hint level: %v", state.ID, err)
	}
	var watermark uint64
	if len(wmTriples) == 1 {
		wm := wmTriples[0]
		if wm.Source != source {
			return "", 0, "", integrity("entity %s mixes hint sources %q and %q", state.ID, source, wm.Source)
		}
		if wm.Context != state.ID {
			return "", 0, "", integrity("entity %s predicate %s has unexpected context %q, want bond id %q",
				state.ID, vocabulary.CompanionBondHintResetRevision, wm.Context, state.ID)
		}
		wmObj, ok := wm.Object.(string)
		if !ok || strings.TrimSpace(wmObj) == "" {
			return "", 0, "", integrity("entity %s has non-string or empty %s",
				state.ID, vocabulary.CompanionBondHintResetRevision)
		}
		parsed, err := strconv.ParseUint(wmObj, 10, 64)
		if err != nil || parsed == 0 {
			return "", 0, "", integrity("entity %s has invalid %s %q",
				state.ID, vocabulary.CompanionBondHintResetRevision, wmObj)
		}
		watermark = parsed
	}
	return level, watermark, source, nil
}

func isCommitUnknown(err error) bool {
	var mutationErr *projection.MutationError
	return errors.As(err, &mutationErr) && mutationErr.Kind == projection.MutationCommitUnknown
}

func (a *Authority) advanceHintLocked(
	ctx context.Context, bond *Bond, hintSource string, emitted vocabulary.HintLevel,
) (*Bond, error) {
	_, next, err := NextHintLevel(emitted)
	if err != nil {
		return nil, err
	}
	if bond.HintLevel != emitted {
		return nil, integrity("bond %s hint level is %s while committing decision at %s",
			bond.ID, bond.HintLevel, emitted)
	}
	if next == emitted {
		return bond, nil
	}
	writer, ok := a.graph.(exactGraphWriter)
	if !ok {
		return nil, errors.New("companion authority graph is read-only; hint level cannot advance")
	}
	attempt := 0
	err = graphio.RetryRevisionConflict(ctx, func() error {
		if attempt > 0 {
			fresh, freshSource, readErr := a.validateBond(ctx, bond.ID, bond.PlayerID, bond.CharacterID)
			if readErr != nil {
				return readErr
			}
			if fresh.HintLevel != emitted {
				return integrity("bond %s hint level changed to %s while committing decision at %s",
					bond.ID, fresh.HintLevel, emitted)
			}
			*bond = *fresh
			hintSource = freshSource
		}
		attempt++
		if bond.Revision == 0 {
			return integrity("bond %s lacks an authoritative revision for conditional hint advance", bond.ID)
		}
		_, rev, writeErr := writer.ReconcileAt(ctx, projectioncontract.CompanionBondHint, bond.ID, bond.Revision,
			bondHintTriples(bond.ID, hintSource, next, bond.HintResetRevision, time.Now().UTC()))
		if isCommitUnknown(writeErr) {
			if fresh, _, readErr := a.validateBond(ctx, bond.ID, bond.PlayerID, bond.CharacterID); readErr == nil &&
				fresh.HintLevel == next && fresh.HintResetRevision == bond.HintResetRevision {
				*bond = *fresh
				return nil
			}
		}
		if writeErr != nil {
			return writeErr
		}
		if rev == 0 {
			return integrity("bond %s reconcile returned zero authoritative revision", bond.ID)
		}
		bond.HintLevel = next
		bond.Revision = rev
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("advance companion hint level: %w", err)
	}
	return bond, nil
}

// ResetHint returns the ladder to nudge. It shares the transaction's keyed critical section.
func (a *Authority) ResetHint(ctx context.Context, bondID string) (*Bond, error) {
	lock := lockForBond(bondID)
	lock.Lock()
	defer lock.Unlock()
	bond, hintSource, err := a.validateBond(ctx, bondID, "", "")
	if err != nil {
		return nil, err
	}
	return a.resetHintLocked(ctx, bond, hintSource)
}

func (a *Authority) resetHintLocked(ctx context.Context, bond *Bond, hintSource string) (*Bond, error) {
	if bond.HintLevel == vocabulary.HintLevelNudge {
		return bond, nil
	}
	writer, ok := a.graph.(exactGraphWriter)
	if !ok {
		return nil, errors.New("companion authority graph is read-only; hint level cannot reset")
	}
	attempt := 0
	err := graphio.RetryRevisionConflict(ctx, func() error {
		if attempt > 0 {
			fresh, freshSource, readErr := a.validateBond(ctx, bond.ID, bond.PlayerID, bond.CharacterID)
			if readErr != nil {
				return readErr
			}
			*bond = *fresh
			hintSource = freshSource
			if bond.HintLevel == vocabulary.HintLevelNudge {
				return nil
			}
		}
		attempt++
		if bond.Revision == 0 {
			return integrity("bond %s lacks an authoritative revision for conditional hint reset", bond.ID)
		}
		_, rev, writeErr := writer.ReconcileAt(ctx, projectioncontract.CompanionBondHint, bond.ID, bond.Revision,
			bondHintTriples(bond.ID, hintSource, vocabulary.HintLevelNudge, bond.HintResetRevision, time.Now().UTC()))
		if isCommitUnknown(writeErr) {
			if fresh, _, readErr := a.validateBond(ctx, bond.ID, bond.PlayerID, bond.CharacterID); readErr == nil &&
				fresh.HintLevel == vocabulary.HintLevelNudge && fresh.HintResetRevision == bond.HintResetRevision {
				*bond = *fresh
				return nil
			}
		}
		if writeErr != nil {
			return writeErr
		}
		if rev == 0 {
			return integrity("bond %s reconcile returned zero authoritative revision", bond.ID)
		}
		bond.HintLevel = vocabulary.HintLevelNudge
		bond.Revision = rev
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reset companion hint level: %w", err)
	}
	return bond, nil
}

// ResetHintForKnowledge conditionally resets a bonded companion's hint ladder to
// nudge and records knowledgeRev as the monotonic watermark whenever
// knowledgeRev exceeds the stored watermark (even if already at nudge).
// Unbonded actors and duplicate or stale knowledge revisions are safe no-ops.
func (a *Authority) ResetHintForKnowledge(ctx context.Context, companionID string, knowledgeRev uint64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := requireKindID("companion", companionID, vocabulary.EntityKindCharacter); err != nil {
		return false, err
	}
	if knowledgeRev == 0 {
		return false, errors.New("companion hint reset requires a positive knowledge revision")
	}
	bonds, err := a.query(ctx, vocabulary.CompanionBondCharacter, companionID, 2)
	if err != nil {
		return false, err
	}
	if len(bonds) == 0 {
		return false, nil
	}
	if len(bonds) > 1 {
		return false, integrity("companion %s is bonded to %d players", companionID, len(bonds))
	}
	bondID := bonds[0]
	writer, ok := a.graph.(exactGraphWriter)
	if !ok {
		return false, errors.New("companion authority graph is read-only; hint level cannot reset")
	}

	lock := lockForBond(bondID)
	lock.Lock()
	defer lock.Unlock()

	resetApplied := false
	err = graphio.RetryRevisionConflict(ctx, func() error {
		bond, hintSource, readErr := a.validateBond(ctx, bondID, "", companionID)
		if readErr != nil {
			return readErr
		}
		if knowledgeRev <= bond.HintResetRevision {
			resetApplied = false
			return nil
		}
		if bond.Revision == 0 {
			return integrity("bond %s lacks an authoritative revision for conditional hint reset", bond.ID)
		}
		_, _, writeErr := writer.ReconcileAt(ctx, projectioncontract.CompanionBondHint, bond.ID, bond.Revision,
			bondHintTriples(bond.ID, hintSource, vocabulary.HintLevelNudge, knowledgeRev, time.Now().UTC()))
		if isCommitUnknown(writeErr) {
			if fresh, _, rereadErr := a.validateBond(ctx, bondID, "", companionID); rereadErr == nil {
				if fresh.HintResetRevision == knowledgeRev && fresh.HintLevel == vocabulary.HintLevelNudge {
					resetApplied = true
					return nil
				}
				if fresh.HintResetRevision > knowledgeRev {
					resetApplied = false
					return nil
				}
			}
		}
		if writeErr != nil {
			return writeErr
		}
		resetApplied = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("reset companion hint for knowledge revision %d: %w", knowledgeRev, err)
	}
	return resetApplied, nil
}

// Authorized implements knowledge.ShareAuthorizer. The evidence parameter is
// intentionally not used for bond admission; knowledge preflight has already
// proved the source knows each cited evidence item before this method runs.
func (a *Authority) Authorized(
	ctx context.Context, sourceActorID, recipientID, evidenceID string,
) (bool, error) {
	if err := requireKindID("source actor", sourceActorID, vocabulary.EntityKindCharacter); err != nil {
		return false, err
	}
	if err := requireKindID("recipient", recipientID, vocabulary.EntityKindCharacter); err != nil {
		return false, err
	}
	if err := requireKindID("evidence", evidenceID, vocabulary.EntityKindEvidence); err != nil {
		return false, err
	}
	players, err := a.query(ctx, vocabulary.PlayerCharacterCurrent, sourceActorID, 2)
	if err != nil {
		return false, err
	}
	if len(players) == 0 {
		return false, nil
	}
	if len(players) > 1 {
		return false, integrity("character %s is controlled by %d players", sourceActorID, len(players))
	}
	bond, err := a.ActiveBondForPlayer(ctx, players[0])
	if err != nil {
		return false, err
	}
	return bond != nil && bond.CharacterID == recipientID, nil
}

// Witness implements knowledge.WitnessAuthorizer. It returns the single bonded
// companion only when actor and companion share the action's structural location.
func (a *Authority) Witness(
	ctx context.Context, sourceActorID string, targetRefs []string,
) (string, bool, error) {
	players, err := a.query(ctx, vocabulary.PlayerCharacterCurrent, sourceActorID, 2)
	if err != nil {
		return "", false, err
	}
	if len(players) == 0 {
		return "", false, nil
	}
	if len(players) > 1 {
		return "", false, integrity("character %s is controlled by %d players", sourceActorID, len(players))
	}
	bond, err := a.ActiveBondForPlayer(ctx, players[0])
	if err != nil || bond == nil {
		return "", false, err
	}
	source, err := a.graph.GetEntity(ctx, sourceActorID)
	if err != nil {
		return "", false, fmt.Errorf("read witnessing actor %s: %w", sourceActorID, err)
	}
	companionState, err := a.graph.GetEntity(ctx, bond.CharacterID)
	if err != nil {
		return "", false, fmt.Errorf("read witnessing companion %s: %w", bond.CharacterID, err)
	}
	sourceLocation, err := exactString(source, vocabulary.WorldLocationCurrent)
	if err != nil {
		return "", false, nil
	}
	companionLocation, err := exactString(companionState, vocabulary.WorldLocationCurrent)
	if err != nil {
		return "", false, nil
	}
	if sourceLocation != companionLocation || !slices.Contains(targetRefs, sourceLocation) {
		return "", false, nil
	}
	return bond.CharacterID, true, nil
}

func (a *Authority) query(
	ctx context.Context, predicate vocabulary.Predicate, value string, limit int,
) ([]string, error) {
	ids, err := a.graph.EntitiesByPredicateValue(ctx, predicate.String(), value, limit)
	if err != nil {
		return nil, fmt.Errorf("query %s = %s: %w", predicate, value, err)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (a *Authority) referentError(kind, id string, err error) error {
	if errors.Is(err, graphio.ErrEntityNotFound) {
		return integrity("bond %s referent %s is missing", kind, id)
	}
	return fmt.Errorf("read bond %s %s: %w", kind, id, err)
}

func (a *Authority) campaignTemplateID(ctx context.Context, bondID string) (string, error) {
	prefix, err := vocabulary.SiblingTypePrefix(bondID, vocabulary.DomainEngine, "campaign")
	if err != nil {
		return "", integrity("bond %s cannot derive campaign entity id: %v", bondID, err)
	}
	campaignID := prefix + ".main"
	campaignState, err := a.graph.GetEntity(ctx, campaignID)
	if err != nil {
		if errors.Is(err, graphio.ErrEntityNotFound) {
			return "", integrity("campaign %s is missing; imported template provenance cannot be verified", campaignID)
		}
		return "", fmt.Errorf("read campaign %s for template provenance: %w", campaignID, err)
	}
	if campaignState == nil {
		return "", integrity("campaign %s is missing; imported template provenance cannot be verified", campaignID)
	}
	templateID, err := exactString(campaignState, vocabulary.CampaignTemplateID)
	if err != nil {
		return "", err
	}
	if err := vocabulary.ValidateIDSegment(templateID); err != nil {
		return "", integrity("campaign %s has invalid %s %q: %v",
			campaignID, vocabulary.CampaignTemplateID, templateID, err)
	}
	return templateID, nil
}

func requireStateKind(state *graph.EntityState, want vocabulary.EntityKind, expectedTemplate string) error {
	if state == nil {
		return integrity("%s referent is missing", want)
	}
	wantMessage := (&payload.WorldEntity{}).Schema()
	if state.MessageType != wantMessage {
		return integrity("entity %s message type is %s, want imported world type %s",
			state.ID, state.MessageType, wantMessage)
	}
	value, err := exactImportedString(state, vocabulary.WorldEntityKind, expectedTemplate)
	if err != nil {
		return err
	}
	if value != string(want) {
		return integrity("entity %s has kind %s, want %s", state.ID, value, want)
	}
	if err := requireKindID("entity", state.ID, want); err != nil {
		return integrity("%v", err)
	}
	return nil
}

func hasValidTemplateContext(triple message.Triple, entityID, expectedTemplate string) error {
	if strings.TrimSpace(triple.Context) == "" {
		return integrity("entity %s predicate %s lacks template provenance context", entityID, triple.Predicate)
	}
	if _, err := types.ParseEntityID(entityID); err != nil {
		return integrity("entity %s provenance cannot be matched to its identity: %v", entityID, err)
	}
	provenance := strings.SplitN(triple.Context, "@", 2)
	if len(provenance) != 2 || provenance[0] != expectedTemplate || strings.TrimSpace(provenance[1]) == "" {
		return integrity("entity %s predicate %s has inconsistent template provenance %q, want %q",
			entityID, triple.Predicate, triple.Context, expectedTemplate)
	}
	return nil
}

func hasValidImportProvenance(triple message.Triple, entityID, expectedTemplate string) error {
	if triple.Source != payload.WorldImportSource {
		return integrity("entity %s predicate %s lacks world-import template provenance",
			entityID, triple.Predicate)
	}
	return hasValidTemplateContext(triple, entityID, expectedTemplate)
}

func exactImportedString(state *graph.EntityState, predicate vocabulary.Predicate, expectedTemplate string) (string, error) {
	var matches []message.Triple
	for _, triple := range state.Triples {
		if triple.Predicate == predicate.String() {
			matches = append(matches, triple)
		}
	}
	if len(matches) != 1 {
		return "", integrity("entity %s carries %d values for %s, want exactly one",
			state.ID, len(matches), predicate)
	}
	if err := hasValidImportProvenance(matches[0], state.ID, expectedTemplate); err != nil {
		return "", err
	}
	value, ok := matches[0].Object.(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", integrity("entity %s predicate %s is not one non-empty string", state.ID, predicate)
	}
	return value, nil
}

func exactString(state *graph.EntityState, predicate vocabulary.Predicate) (string, error) {
	var values []string
	for _, triple := range state.Triples {
		if triple.Predicate != predicate.String() {
			continue
		}
		value, ok := triple.Object.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return "", integrity("entity %s has non-string or empty %s", state.ID, predicate)
		}
		values = append(values, value)
	}
	if len(values) != 1 {
		return "", integrity("entity %s carries %d values for %s, want exactly one", state.ID, len(values), predicate)
	}
	return values[0], nil
}

func requireKindID(field, value string, want vocabulary.EntityKind) error {
	parsed, err := types.ParseEntityID(value)
	if err != nil {
		return fmt.Errorf("%s %q is not canonical: %w", field, value, err)
	}
	if parsed.Type != string(want) {
		return fmt.Errorf("%s %q has type %s, want %s", field, value, parsed.Type, want)
	}
	return nil
}

func integrity(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBondIntegrity, fmt.Sprintf(format, args...))
}
