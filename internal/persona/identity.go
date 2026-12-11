package persona

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/c360studio/semengine/pkg/types"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// requireEntityID rejects anything that is not a canonical six-part entity ID.
//
// The rule is upstream's; this wrapper adds the name of the field that carried
// the bad value, which is the whole difference between a diagnosable spawn
// failure and a parser complaint about a string.
func requireEntityID(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if err := types.ValidateEntityID(value); err != nil {
		return fmt.Errorf("%s %q is not a canonical six-part entity ID: %w", field, value, err)
	}
	return nil
}

// The metadata keys a spawner stamps on a persona task and a terminal tool
// reads back.
//
// This is the injection channel, and its whole value is that the model cannot
// reach it. TaskMessage.Metadata is domain context the SPAWNER attaches; the
// agentic loop merges it onto every tool call it dispatches; the model writes
// only the tool call's ARGUMENTS. So a value that arrives here was put there by
// the engine, and a schema that never mentions these names cannot invite a model
// to invent one.
//
// They are namespaced under the engine rather than dropped in bare because they
// share one map with the framework's own keys (agent.run_id, agent.role,
// agent.decide.action_allowlist) and with whatever a future rule attaches.
const (
	// MetadataKeyTurnID carries the turn identity — the instance segment of the
	// turn entity's six-part ID.
	MetadataKeyTurnID = "semmachina.turn.id"
	// MetadataKeyTurnEntityID carries the turn's six-part entity ID: the subject
	// every triple a terminal tool writes lands on.
	MetadataKeyTurnEntityID = "semmachina.turn.entity_id"
	// MetadataKeyActionID carries the originating action identity.
	MetadataKeyActionID = "semmachina.action.id"
	// MetadataKeySceneID carries the scene the turn is happening in.
	MetadataKeySceneID = "semmachina.scene.id"
	// MetadataKeyCaseID carries the active mystery case for the casekeeper.
	MetadataKeyCaseID = "semmachina.case.id"
	// MetadataKeyActorID carries the acting character whose action is interpreted.
	MetadataKeyActorID     = "semmachina.actor.id"
	MetadataKeyContextRef  = "semmachina.companion.context_ref"
	MetadataKeyPlayerID    = "semmachina.companion.player_id"
	MetadataKeyCompanionID = "semmachina.companion.character_id"
	MetadataKeyBondID      = "semmachina.companion.bond_id"
	// MetadataKeyBand carries the outcome band a narration voices. It is the
	// dice's answer or the verdict's declined-the-dice `auto`, and it is engine
	// knowledge for exactly the same reason the identifiers are: a narrator asked
	// which band it was voicing could answer wrongly, and nothing would notice.
	MetadataKeyBand = "semmachina.outcome.band"

	// Chronicler-only engine-injected provenance and source-edge coordinates.
	MetadataKeyLocationID     = "semmachina.chronicler.location_id"
	MetadataKeyActorIDs       = "semmachina.chronicler.actor_ids"
	MetadataKeyLedgerSequence = "semmachina.chronicler.ledger_sequence"
	MetadataKeySalienceLevel  = "semmachina.chronicler.salience_level"
	MetadataKeySalienceMarker = "semmachina.chronicler.salience_marker"
	MetadataKeyNarrationRef   = "semmachina.chronicler.narration_ref"
	MetadataKeyVerdictRef     = "semmachina.chronicler.verdict_ref"
	MetadataKeyRollRef        = "semmachina.chronicler.roll_ref"
	MetadataKeyEffectsRef     = "semmachina.chronicler.effects_ref"
)

// Identity is who a persona task is about.
//
// Every field is engine knowledge, and none of it appears in any terminal tool's
// schema. A persona is told the world and the player's words; it is never asked
// to repeat an identifier back, because a repeated identifier is one a live
// model can get wrong and a scripted one cannot be written at all — the mock
// would have to know the turn id the harness happened to mint.
type Identity struct {
	// TurnID is the turn, and the instance segment of TurnEntityID.
	TurnID string
	// TurnEntityID is the turn's six-part entity ID.
	TurnEntityID string
	// ActionID is the originating player action.
	ActionID string
	// SceneID is the scene entity the turn is happening in.
	SceneID string
	// CaseID and ActorID are present together only for the private casekeeper.
	CaseID      string
	ActorID     string
	ContextRef  string
	PlayerID    string
	CompanionID string
	BondID      string
}

// Validate holds an identity to the same contracts the payloads do, so a
// malformed one is refused at the spawn rather than at the write.
func (i Identity) Validate() error {
	if err := payload.RequireTurnEntityID(i.TurnID, i.TurnEntityID); err != nil {
		return err
	}
	if want := payload.TurnIDForAction(i.ActionID); want != i.TurnID {
		return fmt.Errorf(
			"identity names action %q and turn %q, but the turn derived from that action is %q; turn and "+
				"action are 1:1 and the derivation is what makes a redelivery resolve to one turn",
			i.ActionID, i.TurnID, want)
	}
	if err := vocabulary.ValidateIDSegment(i.ActionID); err != nil {
		return fmt.Errorf("action_id: %w", err)
	}
	if err := requireEntityID("scene_id", i.SceneID); err != nil {
		return err
	}
	if (i.CaseID == "") != (i.ActorID == "") {
		return fmt.Errorf("case_id and actor_id must be supplied together")
	}
	if i.CaseID != "" {
		if err := requireEntityID("case_id", i.CaseID); err != nil {
			return err
		}
		if err := requireEntityID("actor_id", i.ActorID); err != nil {
			return err
		}
	}
	if i.hasAnyCompanionIdentity() {
		if !i.hasCompanionIdentity() {
			return fmt.Errorf("context_ref, player_id, companion_id, and bond_id must be supplied together")
		}
		for _, field := range []struct{ name, value string }{
			{"context_ref", i.ContextRef}, {"player_id", i.PlayerID},
			{"companion_id", i.CompanionID}, {"bond_id", i.BondID},
		} {
			if err := requireEntityID(field.name, field.value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (i Identity) hasAnyCompanionIdentity() bool {
	return i.ContextRef != "" || i.PlayerID != "" || i.CompanionID != "" || i.BondID != ""
}

func (i Identity) hasCompanionIdentity() bool {
	return i.ContextRef != "" && i.PlayerID != "" && i.CompanionID != "" && i.BondID != ""
}

// metadata renders the identity as the map a task carries.
func (i Identity) metadata() map[string]any {
	metadata := map[string]any{
		MetadataKeyTurnID:       i.TurnID,
		MetadataKeyTurnEntityID: i.TurnEntityID,
		MetadataKeyActionID:     i.ActionID,
		MetadataKeySceneID:      i.SceneID,
	}
	if i.CaseID != "" {
		metadata[MetadataKeyCaseID] = i.CaseID
		metadata[MetadataKeyActorID] = i.ActorID
	}
	if i.hasCompanionIdentity() {
		metadata[MetadataKeyContextRef] = i.ContextRef
		metadata[MetadataKeyPlayerID] = i.PlayerID
		metadata[MetadataKeyCompanionID] = i.CompanionID
		metadata[MetadataKeyBondID] = i.BondID
	}
	return metadata
}

// CompanionIdentityFrom reads the runtime-injected generic companion coordinates.
func CompanionIdentityFrom(metadata map[string]any) (Identity, error) {
	identity, err := IdentityFrom(metadata)
	if err != nil {
		return Identity{}, err
	}
	if identity.ContextRef, err = metadataString(metadata, MetadataKeyContextRef); err != nil {
		return Identity{}, err
	}
	if identity.PlayerID, err = metadataString(metadata, MetadataKeyPlayerID); err != nil {
		return Identity{}, err
	}
	if identity.CompanionID, err = metadataString(metadata, MetadataKeyCompanionID); err != nil {
		return Identity{}, err
	}
	if identity.BondID, err = metadataString(metadata, MetadataKeyBondID); err != nil {
		return Identity{}, err
	}
	if err := identity.Validate(); err != nil {
		return Identity{}, err
	}
	return identity, nil
}

// CaseIdentityFrom reads the ordinary turn identity plus the casekeeper-only
// case and actor coordinates injected by the spawner.
func CaseIdentityFrom(metadata map[string]any) (Identity, error) {
	identity, err := IdentityFrom(metadata)
	if err != nil {
		return Identity{}, err
	}
	identity.CaseID, err = metadataString(metadata, MetadataKeyCaseID)
	if err != nil {
		return Identity{}, err
	}
	identity.ActorID, err = metadataString(metadata, MetadataKeyActorID)
	if err != nil {
		return Identity{}, err
	}
	if err := identity.Validate(); err != nil {
		return Identity{}, err
	}
	return identity, nil
}

// IdentityFrom reads the injected identity back off a tool call's metadata.
//
// A missing or malformed value is a WIRING failure, not a model failure, and the
// callers treat it as one: the model cannot fix it by trying again, so the tool
// returns an internal error rather than an invalid-arguments correction it would
// burn iterations on.
func IdentityFrom(metadata map[string]any) (Identity, error) {
	turnID, err := metadataString(metadata, MetadataKeyTurnID)
	if err != nil {
		return Identity{}, err
	}
	turnEntityID, err := metadataString(metadata, MetadataKeyTurnEntityID)
	if err != nil {
		return Identity{}, err
	}
	actionID, err := metadataString(metadata, MetadataKeyActionID)
	if err != nil {
		return Identity{}, err
	}
	sceneID, err := metadataString(metadata, MetadataKeySceneID)
	if err != nil {
		return Identity{}, err
	}
	identity := Identity{
		TurnID: turnID, TurnEntityID: turnEntityID, ActionID: actionID, SceneID: sceneID,
	}
	if err := identity.Validate(); err != nil {
		return Identity{}, err
	}
	return identity, nil
}

// BandFrom reads the injected outcome band off a tool call's metadata.
func BandFrom(metadata map[string]any) (vocabulary.OutcomeBand, error) {
	value, err := metadataString(metadata, MetadataKeyBand)
	if err != nil {
		return "", err
	}
	return vocabulary.ParseOutcomeBand(value)
}

// metadataString reads one required string off the injected metadata.
//
// A JSON round trip through the task message turns every value into `any`, so
// the assertion is against string rather than against a typed field, and a
// non-string value is named by type: "the spawner put a float there" is a
// different bug from "the spawner forgot".
func metadataString(metadata map[string]any, key string) (string, error) {
	raw, ok := metadata[key]
	if !ok || raw == nil {
		return "", fmt.Errorf(
			"tool call carries no %q metadata; the engine injects a persona's identity rather than asking the "+
				"model for it, so an absent key is a spawn that did not stamp it", key)
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("tool call metadata %q is a %T, want a string", key, raw)
	}
	if value == "" {
		return "", fmt.Errorf("tool call metadata %q is empty", key)
	}
	return value, nil
}

// optionalMetadataString reads an optional string key, distinguishing an absent
// key from nil, wrong-typed, or empty/whitespace values.
func optionalMetadataString(metadata map[string]any, key string) (string, bool, error) {
	raw, present := metadata[key]
	if !present {
		return "", false, nil
	}
	if raw == nil {
		return "", true, fmt.Errorf("tool call metadata %q is nil, want a non-empty string or absent key", key)
	}
	value, ok := raw.(string)
	if !ok {
		return "", true, fmt.Errorf("tool call metadata %q is a %T, want a string", key, raw)
	}
	if strings.TrimSpace(value) == "" {
		return "", true, fmt.Errorf("tool call metadata %q is empty; omit optional key when absent", key)
	}
	return value, true, nil
}

// ChroniclerMetadata carries the runtime-injected provenance and source-edge
// coordinates for one background chronicler execution.
type ChroniclerMetadata struct {
	Identity       Identity
	LocationID     string
	ActorIDs       []string
	LedgerSequence int64
	SalienceLevel  vocabulary.SalienceLevel
	SalienceMarker vocabulary.SalienceMarker
	NarrationRef   string
	VerdictRef     string
	RollRef        string
	EffectsRef     string
}

// Validate enforces canonical entity IDs in one world namespace, expected
// entity kinds, positive ledger sequence, positive salience classification, and
// source-turn-bound storage references in their expected artifact slots.
func (m ChroniclerMetadata) Validate() error {
	if err := m.Identity.Validate(); err != nil {
		return err
	}
	turnEntity, err := types.ParseEntityID(m.Identity.TurnEntityID)
	if err != nil {
		return fmt.Errorf("turn_entity_id %q: %w", m.Identity.TurnEntityID, err)
	}
	if turnEntity.Domain != vocabulary.DomainEngine || turnEntity.Type != "turn" || turnEntity.Instance != m.Identity.TurnID {
		return fmt.Errorf("turn_entity_id %q must be an %s.turn entity for turn %q",
			m.Identity.TurnEntityID, vocabulary.DomainEngine, m.Identity.TurnID)
	}
	if err := requireWorldKindEntityID("scene_id", m.Identity.SceneID, turnEntity, vocabulary.EntityKindScene); err != nil {
		return err
	}
	if err := requireWorldKindEntityID("location_id", m.LocationID, turnEntity, vocabulary.EntityKindLocation); err != nil {
		return err
	}
	for i, actorID := range m.ActorIDs {
		if err := requireWorldKindEntityID(fmt.Sprintf("actor_ids[%d]", i), actorID, turnEntity, vocabulary.EntityKindCharacter); err != nil {
			return err
		}
	}
	if m.LedgerSequence < 1 {
		return fmt.Errorf("ledger_sequence must be >= 1, got %d", m.LedgerSequence)
	}
	lvl, err := vocabulary.ParseSalienceLevel(string(m.SalienceLevel))
	if err != nil {
		return err
	}
	if !lvl.Positive() {
		return fmt.Errorf("salience_level must be positive, got %q", m.SalienceLevel)
	}
	mkr, err := vocabulary.ParseSalienceMarker(string(m.SalienceMarker))
	if err != nil {
		return err
	}
	if mkr == vocabulary.SalienceMarkerNone {
		return fmt.Errorf("salience_marker cannot be none")
	}
	var storageInstance string
	for _, pair := range []struct {
		name string
		ref  string
		pred vocabulary.Predicate
		req  bool
	}{
		{"narration_ref", m.NarrationRef, vocabulary.TurnNarrationRef, true},
		{"verdict_ref", m.VerdictRef, vocabulary.TurnVerdictRef, true},
		{"roll_ref", m.RollRef, vocabulary.TurnRollRef, false},
		{"effects_ref", m.EffectsRef, vocabulary.TurnEffectsRef, false},
	} {
		if pair.ref == "" {
			if pair.req {
				return fmt.Errorf("%s is required", pair.name)
			}
			continue
		}
		parsed, parseErr := content.ParseRef(pair.ref)
		if parseErr != nil || parsed.IsZero() {
			return fmt.Errorf("%s %q is not a valid storage reference: %w", pair.name, pair.ref, parseErr)
		}
		wantKey, keyErr := content.KeyFor(pair.pred, content.SubjectTurn, m.Identity.TurnID)
		if keyErr != nil {
			return fmt.Errorf("%s expected key derivation failed: %w", pair.name, keyErr)
		}
		if parsed.Key != wantKey {
			return fmt.Errorf("%s %q has key %q, want %q for turn %q",
				pair.name, pair.ref, parsed.Key, wantKey, m.Identity.TurnID)
		}
		if storageInstance == "" {
			storageInstance = parsed.Instance
		} else if parsed.Instance != storageInstance {
			return fmt.Errorf("%s %q names storage instance %q, want %q",
				pair.name, pair.ref, parsed.Instance, storageInstance)
		}
	}
	return nil
}

func requireWorldKindEntityID(
	field, value string,
	worldAnchor types.EntityID,
	wantKind vocabulary.EntityKind,
) error {
	if err := requireEntityID(field, value); err != nil {
		return err
	}
	parsed, err := types.ParseEntityID(value)
	if err != nil {
		return fmt.Errorf("%s %q: %w", field, value, err)
	}
	if parsed.Org != worldAnchor.Org || parsed.Platform != worldAnchor.Platform || parsed.System != worldAnchor.System {
		return fmt.Errorf("%s %q belongs to world %s.%s.%s, want %s.%s.%s",
			field, value,
			parsed.Org, parsed.Platform, parsed.System,
			worldAnchor.Org, worldAnchor.Platform, worldAnchor.System)
	}
	wantDomain, ok := vocabulary.DomainForKind(wantKind)
	if !ok {
		return fmt.Errorf("entity kind %q has no registered domain", wantKind)
	}
	if parsed.Domain != wantDomain || parsed.Type != string(wantKind) {
		return fmt.Errorf("%s %q has kind %s.%s, want %s.%s",
			field, value, parsed.Domain, parsed.Type, wantDomain, wantKind)
	}
	return nil
}

// StampTo writes validated chronicler provenance onto task metadata.
func (m ChroniclerMetadata) StampTo(dst map[string]any) error {
	if err := m.Validate(); err != nil {
		return err
	}
	actors := slices.Clone(m.ActorIDs)
	slices.Sort(actors)
	actors = slices.Compact(actors)
	dst[MetadataKeyLocationID] = m.LocationID
	if len(actors) > 0 {
		dst[MetadataKeyActorIDs] = strings.Join(actors, ",")
	} else {
		delete(dst, MetadataKeyActorIDs)
	}
	dst[MetadataKeyLedgerSequence] = strconv.FormatInt(m.LedgerSequence, 10)
	dst[MetadataKeySalienceLevel] = string(m.SalienceLevel)
	dst[MetadataKeySalienceMarker] = string(m.SalienceMarker)
	dst[MetadataKeyNarrationRef] = m.NarrationRef
	dst[MetadataKeyVerdictRef] = m.VerdictRef
	if m.RollRef != "" {
		dst[MetadataKeyRollRef] = m.RollRef
	} else {
		delete(dst, MetadataKeyRollRef)
	}
	if m.EffectsRef != "" {
		dst[MetadataKeyEffectsRef] = m.EffectsRef
	} else {
		delete(dst, MetadataKeyEffectsRef)
	}
	return nil
}

// ChroniclerMetadataFrom extracts and validates chronicler provenance off tool-call metadata.
func ChroniclerMetadataFrom(metadata map[string]any) (ChroniclerMetadata, error) {
	for _, forbiddenKey := range []string{
		MetadataKeyCaseID,
		MetadataKeyActorID,
		MetadataKeyContextRef,
		MetadataKeyPlayerID,
		MetadataKeyCompanionID,
		MetadataKeyBondID,
		MetadataKeyBand,
	} {
		if _, present := metadata[forbiddenKey]; present {
			return ChroniclerMetadata{}, fmt.Errorf("chronicler metadata must not carry %q", forbiddenKey)
		}
	}
	id, err := IdentityFrom(metadata)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	locationID, err := metadataString(metadata, MetadataKeyLocationID)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	seqStr, err := metadataString(metadata, MetadataKeyLedgerSequence)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	seq, err := strconv.ParseInt(seqStr, 10, 64)
	if err != nil {
		return ChroniclerMetadata{}, fmt.Errorf("parse %s %q: %w", MetadataKeyLedgerSequence, seqStr, err)
	}
	lvlStr, err := metadataString(metadata, MetadataKeySalienceLevel)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	mkrStr, err := metadataString(metadata, MetadataKeySalienceMarker)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	narrationRef, err := metadataString(metadata, MetadataKeyNarrationRef)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	verdictRef, err := metadataString(metadata, MetadataKeyVerdictRef)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	var actors []string
	rawActors, hasActors, err := optionalMetadataString(metadata, MetadataKeyActorIDs)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	if hasActors {
		for _, part := range strings.Split(rawActors, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				return ChroniclerMetadata{}, fmt.Errorf("tool call metadata %q contains an empty actor entry", MetadataKeyActorIDs)
			}
			actors = append(actors, trimmed)
		}
		slices.Sort(actors)
		actors = slices.Compact(actors)
	}
	rollRef, _, err := optionalMetadataString(metadata, MetadataKeyRollRef)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	effectsRef, _, err := optionalMetadataString(metadata, MetadataKeyEffectsRef)
	if err != nil {
		return ChroniclerMetadata{}, err
	}
	out := ChroniclerMetadata{
		Identity:       id,
		LocationID:     locationID,
		ActorIDs:       actors,
		LedgerSequence: seq,
		SalienceLevel:  vocabulary.SalienceLevel(lvlStr),
		SalienceMarker: vocabulary.SalienceMarker(mkrStr),
		NarrationRef:   narrationRef,
		VerdictRef:     verdictRef,
		RollRef:        rollRef,
		EffectsRef:     effectsRef,
	}
	if err := out.Validate(); err != nil {
		return ChroniclerMetadata{}, err
	}
	return out, nil
}
