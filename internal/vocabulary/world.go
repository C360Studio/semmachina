package vocabulary

import (
	"fmt"
	"slices"
	"strings"

	"github.com/c360studio/semengine/pkg/types"
)

// EntityKind is the declared type of a world entity.
//
// It is doing two jobs at once, deliberately. It is the object of
// WorldEntityKind (so a rule can match on what a thing IS without parsing an
// ID), and it is the `type` segment of the six-part entity ID the world
// importer composes. Deriving both from one declaration is what makes them
// unable to disagree: an entity cannot be a `character` in the graph and an
// `item` in its own address.
type EntityKind string

// The closed entity-kind set, sized to the starter scene.
//
// Deliberately short. `location`, `campaign`, and `faction` are the obvious
// next members, and each should arrive with the capability that consumes it
// rather than as speculative vocabulary nothing reads.
const (
	// EntityKindCharacter is any acting creature — the player's character and
	// every NPC. NPCs are not a separate kind: the difference between a player
	// character and an NPC is which player entity points at it, not what it is.
	EntityKindCharacter EntityKind = "character"
	// EntityKindItem is a carriable or usable object.
	EntityKindItem EntityKind = "item"
	// EntityKindScene is a bounded situation that occurs at one location.
	EntityKindScene EntityKind = "scene"
	// EntityKindLocation is a persistent place shared by scenes and occupants.
	EntityKindLocation EntityKind = "location"
	// EntityKindPlayer is the human at the table, as a durable graph entity.
	// Player identity is never a connection ID, so it needs a home in the
	// graph; the binding to a played character is PlayerCharacterCurrent.
	EntityKindPlayer        EntityKind = "player"
	EntityKindCase          EntityKind = "case"
	EntityKindEvidence      EntityKind = "evidence"
	EntityKindEvent         EntityKind = "event"
	EntityKindBelief        EntityKind = "belief"
	EntityKindKnowledge     EntityKind = "knowledge"
	EntityKindRevelation    EntityKind = "revelation"
	EntityKindCompanionBond EntityKind = "companion-bond"
	EntityKindChronicle     EntityKind = "chronicle"
)

var entityKindEnum = newEnum(KindEntityKind,
	EntityKindCharacter, EntityKindItem, EntityKindScene, EntityKindLocation, EntityKindPlayer,
	EntityKindCase, EntityKindEvidence, EntityKindEvent, EntityKindBelief,
	EntityKindKnowledge, EntityKindRevelation, EntityKindCompanionBond, EntityKindChronicle)

// EntityKinds returns the closed entity-kind set.
func EntityKinds() []EntityKind { return entityKindEnum.all() }

// Valid reports whether k is in the closed entity-kind set.
func (k EntityKind) Valid() bool { return entityKindEnum.valid(k) }

// ParseEntityKind accepts only registered entity kinds.
func ParseEntityKind(s string) (EntityKind, error) { return entityKindEnum.parse(s) }

// worldFactSubjectKinds records which entity kinds may legally carry each
// world-fact predicate.
//
// This is the "health does not land on a scene" rule, stated once. Two
// independent consumers need it — the world loader rejecting a bad starting
// fact at import, and the effect applier rejecting a bad intent at runtime —
// and a rule that important, re-derived per consumer, is a rule that ends up
// enforced on one path and not the other.
//
// Only WORLD FACTS appear here. Turn and campaign predicates describe engine
// bookkeeping entities that carry no EntityKind, so asking which kind may hold
// turn.phase.current is a category error, and SubjectKindsFor says so by
// returning false rather than an empty list.
var worldFactSubjectKinds = map[Predicate][]EntityKind{
	WorldEntityName: {EntityKindCharacter, EntityKindItem, EntityKindScene, EntityKindLocation, EntityKindPlayer,
		EntityKindCase, EntityKindEvidence, EntityKindEvent, EntityKindChronicle},
	WorldEntityKind: {EntityKindCharacter, EntityKindItem, EntityKindScene, EntityKindLocation, EntityKindPlayer,
		EntityKindCase, EntityKindEvidence, EntityKindEvent, EntityKindBelief, EntityKindKnowledge,
		EntityKindRevelation, EntityKindCompanionBond, EntityKindChronicle},
	WorldEntityDescription: {EntityKindCharacter, EntityKindItem, EntityKindScene, EntityKindLocation, EntityKindPlayer,
		EntityKindCase, EntityKindEvidence, EntityKindEvent, EntityKindBelief, EntityKindChronicle},

	PlayerCharacterCurrent: {EntityKindPlayer},

	CharacterAttributeHealth:  {EntityKindCharacter},
	CharacterAttributeStamina: {EntityKindCharacter},
	CharacterAttributeResolve: {EntityKindCharacter},
	CharacterStatusCurrent:    {EntityKindCharacter},
	ItemAttributeQuantity:     {EntityKindItem},
	SceneAttributeTension:     {EntityKindScene},

	// Characters and items occupy locations; scenes carry their own placement.
	WorldLocationCurrent:       {EntityKindCharacter, EntityKindItem},
	SceneLocationCurrent:       {EntityKindScene},
	LocationRelationConnectsTo: {EntityKindLocation},
	GeoLocationLatitude:        {EntityKindLocation},
	GeoLocationLongitude:       {EntityKindLocation},

	// Relationships are asserted BY actors. An item does not befriend anything;
	// "the sword is carried by Rook" is recorded as Rook carrying the sword, so
	// the edge has one canonical direction and queries do not have to check both.
	WorldRelationAlliedWith: {EntityKindCharacter},
	WorldRelationHostileTo:  {EntityKindCharacter},
	WorldRelationKnows:      {EntityKindCharacter},
	WorldRelationCarries:    {EntityKindCharacter},
	WorldRelationOwesDebt:   {EntityKindCharacter},

	CaseSolutionCulprit:             {EntityKindCase},
	CaseSolutionMethod:              {EntityKindCase},
	CaseSolutionMotive:              {EntityKindCase},
	CaseRequirementSuspects:         {EntityKindCase},
	CaseRequirementEvidence:         {EntityKindCase},
	CaseMemberSuspect:               {EntityKindCase},
	CaseMemberEvidence:              {EntityKindCase},
	CaseMemberTimeline:              {EntityKindCase},
	CaseMemberVictim:                {EntityKindCase},
	CaseLifecyclePhase:              {EntityKindCase},
	CaseLifecycleEventID:            {EntityKindCase},
	CaseLifecycleEventKindPredicate: {EntityKindCase},
	CaseLifecycleFromPhase:          {EntityKindCase},
	CaseLifecycleToPhase:            {EntityKindCase},
	CaseTransitionSource:            {EntityKindCase},
	CaseTransitionAt:                {EntityKindCase},
	CaseTransitionFrom:              {EntityKindCase},
	CaseTimelineOrder:               {EntityKindEvent},
	EvidenceTruthStatusCurrent:      {EntityKindEvidence},
	EvidenceRevealPhase:             {EntityKindEvidence},
	EvidenceRevealKindPredicate:     {EntityKindEvidence},
	EvidenceRevealTarget:            {EntityKindEvidence},
	BeliefActorHolder:               {EntityKindBelief},
	BeliefEvidenceRef:               {EntityKindBelief},
	BeliefStanceCurrent:             {EntityKindBelief},
	KnowledgeActorHolder:            {EntityKindKnowledge},
	KnowledgeEvidenceRef:            {EntityKindKnowledge},
	RevelationEvidenceRef:           {EntityKindRevelation},
	RevelationActorHolder:           {EntityKindRevelation},
	RevelationTurnID:                {EntityKindRevelation},
	RevelationSourceActor:           {EntityKindRevelation},
	RevelationTestimonyRef:          {EntityKindRevelation},
	CompanionCandidatePolicy:        {EntityKindCharacter},
	CompanionBondPlayer:             {EntityKindCompanionBond},
	CompanionBondCharacter:          {EntityKindCompanionBond},
	CompanionBondPolicy:             {EntityKindCompanionBond},
	CompanionBondHintLevel:          {EntityKindCompanionBond},
	CompanionBondHintResetRevision:  {EntityKindCompanionBond},
	SceneSalienceLevel:              {EntityKindScene},
	SceneSalienceMarker:             {EntityKindScene},
	SceneSalienceTurn:               {EntityKindScene},
	SceneSalienceAt:                 {EntityKindScene},
	ChronicleVignetteRef:            {EntityKindChronicle},
	ChronicleEntrySequence:          {EntityKindChronicle},
	ChronicleSalienceLevel:          {EntityKindChronicle},
	ChronicleSalienceMarker:         {EntityKindChronicle},
	ChronicleSourceScene:            {EntityKindChronicle},
	ChronicleSourceLocation:         {EntityKindChronicle},
	ChronicleSourceActor:            {EntityKindChronicle},
	ChronicleProvenanceTurnID:       {EntityKindChronicle},
	ChronicleProvenanceNarrationRef: {EntityKindChronicle},
	ChronicleProvenanceVerdictRef:   {EntityKindChronicle},
	ChronicleProvenanceRollRef:      {EntityKindChronicle},
	ChronicleProvenanceEffectsRef:   {EntityKindChronicle},
}

// referenceObjectKinds records which entity kinds may be the OBJECT of each
// entity-valued world predicate.
//
// It is the object-side twin of worldFactSubjectKinds, and it exists for the
// same reason: the predicate alone does not say that a character is moved into
// a scene rather than into a crowbar, or that `carries` points at an item while
// `knows` points at a character. Without a registered rule the effect applier —
// the runtime gate against an LLM-proposed intent — would accept any entity on
// the far end of a reference, and the resulting world would be well-formed and
// nonsense.
//
// Membership in this map is also the definition of "entity-valued": a predicate
// here takes a six-part entity ID as its object, and one absent from it takes a
// literal. The two facts are the same fact, so they are stated once.
var referenceObjectKinds = map[Predicate][]EntityKind{
	WorldLocationCurrent:       {EntityKindLocation},
	SceneLocationCurrent:       {EntityKindLocation},
	LocationRelationConnectsTo: {EntityKindLocation},

	PlayerCharacterCurrent: {EntityKindCharacter},

	// Relationships between actors point at actors; possession points at a
	// thing. "Rook carries Wren" is not a v1 sentence.
	WorldRelationAlliedWith: {EntityKindCharacter},
	WorldRelationHostileTo:  {EntityKindCharacter},
	WorldRelationKnows:      {EntityKindCharacter},
	WorldRelationCarries:    {EntityKindItem},
	WorldRelationOwesDebt:   {EntityKindCharacter},
	CaseSolutionCulprit:     {EntityKindCharacter},
	CaseSolutionMethod:      {EntityKindItem},
	CaseSolutionMotive:      {EntityKindEvidence},
	CaseMemberSuspect:       {EntityKindCharacter},
	CaseMemberEvidence:      {EntityKindEvidence},
	CaseMemberTimeline:      {EntityKindEvent},
	CaseMemberVictim:        {EntityKindCharacter},
	BeliefActorHolder:       {EntityKindCharacter},
	EvidenceRevealTarget:    {EntityKindCharacter, EntityKindItem, EntityKindScene, EntityKindEvidence},
	BeliefEvidenceRef:       {EntityKindEvidence},
	KnowledgeActorHolder:    {EntityKindCharacter},
	KnowledgeEvidenceRef:    {EntityKindEvidence},
	RevelationEvidenceRef:   {EntityKindEvidence},
	RevelationActorHolder:   {EntityKindCharacter},
	RevelationSourceActor:   {EntityKindCharacter},
	CompanionBondPlayer:     {EntityKindPlayer},
	CompanionBondCharacter:  {EntityKindCharacter},
	ChronicleSourceScene:    {EntityKindScene},
	ChronicleSourceLocation: {EntityKindLocation},
	ChronicleSourceActor:    {EntityKindCharacter},
}

// sceneMembershipPredicates is the closed set of edges that put an entity at a
// scene's resolved location. The compatibility name describes the consumer —
// scene assembly — rather than the edge target.
//
// Membership is asserted BY the member — a character carries
// world.location.current pointing at a location, and the location says nothing
// about who is in it — so "who is here" is answered by reading the edges
// pointing at the location. Those edges are not all membership: topology and
// other authored references can point there too, and a reader that took every
// incoming edge as a member would hand a persona non-occupants and call them the
// room.
//
// So the set is CLOSED and stated here, next to the ontology it belongs to,
// rather than inferred at the reader.
//
// Growing it is NOT sufficient on its own: the assembler must resolve the scene
// to its location and key the reverse lookup there. This list is the vocabulary
// half of that contract rather than the whole of it.
var sceneMembershipPredicates = []Predicate{WorldLocationCurrent}

// SceneMembershipPredicates returns the closed set of occupancy edges whose
// targets are a scene's resolved location. The exported name is retained for
// compatibility with scene-assembly callers.
func SceneMembershipPredicates() []Predicate { return slices.Clone(sceneMembershipPredicates) }

// IsSceneMembership reports whether an edge pointing at a scene's resolved
// location means its source occupies that location. The exported name is
// retained for compatibility with scene-assembly callers.
func IsSceneMembership(p Predicate) bool { return slices.Contains(sceneMembershipPredicates, p) }

// SubjectKindsFor returns the entity kinds that may carry p as a fact. The
// bool is false for any predicate that is not a world fact.
func SubjectKindsFor(p Predicate) ([]EntityKind, bool) {
	kinds, ok := worldFactSubjectKinds[p]
	if !ok {
		return nil, false
	}
	return slices.Clone(kinds), true
}

// ObjectKindsFor returns the entity kinds that may be the object of p. The bool
// is false for any predicate whose object is a literal rather than a reference.
func ObjectKindsFor(p Predicate) ([]EntityKind, bool) {
	kinds, ok := referenceObjectKinds[p]
	if !ok {
		return nil, false
	}
	return slices.Clone(kinds), true
}

// AllowsObjectKind reports whether an entity of kind k may be the object of p.
func AllowsObjectKind(p Predicate, k EntityKind) bool {
	return slices.Contains(referenceObjectKinds[p], k)
}

// IsEntityReference reports whether p's object is a six-part entity ID rather
// than a literal value.
func IsEntityReference(p Predicate) bool {
	_, ok := referenceObjectKinds[p]
	return ok
}

// IsMultiValued reports whether p may hold more than one object on one entity.
//
// This is not a cosmetic distinction. The graph's merge lane replaces a
// predicate's WHOLE value set per write, so a writer that treats a multi-valued
// predicate as single-valued deletes every sibling value and gets a success
// response: adding a second carried item would drop the first. A writer owning a
// multi-valued predicate must publish the complete desired set.
//
// The relations are exactly the multi-valued predicates in v1 — a character
// carries several things and knows several people, while health, status, and
// location each hold one value by definition.
func IsMultiValued(p Predicate) bool {
	if slices.Contains([]Predicate{
		CaseMemberSuspect, CaseMemberEvidence, CaseMemberTimeline,
		EvidenceRevealKindPredicate, EvidenceRevealTarget,
		LocationRelationConnectsTo, ChronicleSourceActor,
	}, p) {
		return true
	}
	_, ok := RelationForPredicate(p)
	return ok
}

// WorldFactPredicates returns every predicate that describes a world entity,
// in AllPredicates() order so callers and error messages are deterministic.
func WorldFactPredicates() []Predicate {
	out := make([]Predicate, 0, len(worldFactSubjectKinds))
	for _, p := range allPredicates {
		if _, ok := worldFactSubjectKinds[p]; ok {
			out = append(out, p)
		}
	}
	return out
}

// EffectWritablePredicateStrings returns the complete predicate group an
// effect reconciliation may replace. The group is complete so an empty desired
// set clears a predicate without affecting facts outside effect authority.
func EffectWritablePredicateStrings() []string {
	out := make([]string, 0)
	for _, predicate := range allPredicates {
		if _, attribute := AttributeForPredicate(predicate); attribute ||
			predicate == CharacterStatusCurrent || predicate == WorldLocationCurrent {
			out = append(out, predicate.String())
			continue
		}
		if _, relation := RelationForPredicate(predicate); relation {
			out = append(out, predicate.String())
		}
	}
	return out
}

// AllowsSubjectKind reports whether an entity of kind k may carry p.
func AllowsSubjectKind(p Predicate, k EntityKind) bool {
	kinds, ok := worldFactSubjectKinds[p]
	if !ok {
		return false
	}
	return slices.Contains(kinds, k)
}

// AttributeForPredicate inverts the registered attribute-to-predicate mapping.
//
// The applier needs it to find the bounds governing a predicate it is about to
// write, and the world loader needs it to reject an out-of-bounds starting
// value at import. Both would otherwise re-derive the inverse by hand, and two
// hand-derived copies of one mapping is how a bound stops being enforced on
// one of the two paths.
func AttributeForPredicate(p Predicate) (Attribute, bool) {
	for attribute, predicate := range attributePredicates {
		if predicate == p {
			return attribute, true
		}
	}
	return "", false
}

// RelationForPredicate inverts the registered relation-to-predicate mapping.
func RelationForPredicate(p Predicate) (Relation, bool) {
	for relation, predicate := range relationPredicates {
		if predicate == p {
			return relation, true
		}
	}
	return "", false
}

// Canonical ADR-102 entity-ID domains (position 4 of
// org.platform.system.domain.type.instance). Each EntityKind and engine
// bookkeeping entity maps to one domain so pos 4-5 matches EntityTypeSpec.DomainType.
const (
	DomainWorld     = "world"
	DomainMystery   = "mystery"
	DomainEpistemic = "epistemic"
	DomainCompanion = "companion"
	DomainEngine    = "engine"
)

var entityKindDomains = map[EntityKind]string{
	EntityKindCharacter:     DomainWorld,
	EntityKindItem:          DomainWorld,
	EntityKindScene:         DomainWorld,
	EntityKindLocation:      DomainWorld,
	EntityKindPlayer:        DomainWorld,
	EntityKindCase:          DomainMystery,
	EntityKindEvidence:      DomainMystery,
	EntityKindEvent:         DomainMystery,
	EntityKindBelief:        DomainEpistemic,
	EntityKindKnowledge:     DomainEpistemic,
	EntityKindRevelation:    DomainEpistemic,
	EntityKindCompanionBond: DomainCompanion,
	EntityKindChronicle:     DomainWorld,
}

// DomainForKind returns the ADR-102 domain segment for a registered EntityKind.
func DomainForKind(k EntityKind) (string, bool) {
	domain, ok := entityKindDomains[k]
	return domain, ok
}

// DomainTypeForKind returns the canonical "<domain>.<type>" EntityTypeSpec key
// for a registered EntityKind.
func DomainTypeForKind(k EntityKind) (string, bool) {
	domain, ok := entityKindDomains[k]
	if !ok {
		return "", false
	}
	return domain + "." + string(k), true
}

// DomainForType returns the ADR-102 domain segment for either a world EntityKind
// or an engine bookkeeping type segment ("campaign", "turn").
func DomainForType(typeSegment string) (string, bool) {
	if domain, ok := entityKindDomains[EntityKind(typeSegment)]; ok {
		return domain, true
	}
	switch typeSegment {
	case "campaign", "turn":
		return DomainEngine, true
	default:
		return "", false
	}
}

// MaxIDSegmentBytes bounds one position of a composed entity ID.
//
// Upstream has no per-segment bound: types.MaxEntityIDBytes is a property of
// the WHOLE composed string. That makes an oversized segment invisible to every
// check that sees only the segment, and legal-or-not to every check that sees
// the composition, depending on how long the other five positions happen to be.
// So the bound is drawn here, as a RESERVE: half the upstream budget for the
// five leading positions and their separators, half for the instance position.
//
// Being a reserve rather than the exact upstream failure point is the whole
// reason it must live with the segment rule. A 129-byte local id composes a
// 165-byte ID under the starter world's short prefix — accepted by
// types.ValidateEntityID, accepted by every composition check — and an
// oversized one under a long world namespace. Without the reserve, whether an
// author's world imports depends on a prefix they never see.
const MaxIDSegmentBytes = types.MaxEntityIDBytes / 2

// ValidateIDSegment rejects anything that cannot serve as one position of a
// canonical six-part entity ID.
//
// This is the F9 seam, and it is the ONLY statement of the rule: the world
// package's local ids, the manifest's template id, the instance config's
// org/namespace/player id, and every untrusted identifier an ingress adapter
// turns into an instance segment all come through here. A second copy of this
// rule is not redundancy, it is a divergence waiting to happen — the length
// bound was enforced on one of the two paths for exactly one task group, and
// the gap put a partial world in the graph.
//
// Entity-ID segments and triple predicates have DIFFERENT alphabets — a segment
// may carry uppercase and underscores (`rusty_sword` is a fine local id), a
// predicate may not (`item.condition.rust_level` is rejected at the write
// gate) — and the difference is invisible until a write fails far from the file
// that caused it.
//
// The alphabet check delegates to types.ValidateEntityIDPrefix, the same parser
// the composed ID will face. That parser accepts one to six dot-separated
// positions, so the dot rejection is ours: a dotted value is legal as a prefix
// and catastrophic as a segment, because it silently changes the composed ID's
// arity.
func ValidateIDSegment(s string) error {
	if s == "" {
		return fmt.Errorf("entity-ID segment is required")
	}
	// Length first, so a rejection reason never echoes an oversized value.
	if len(s) > MaxIDSegmentBytes {
		return fmt.Errorf(
			"entity-ID segment is %d bytes, which exceeds the %d-byte segment budget",
			len(s), MaxIDSegmentBytes)
	}
	if strings.Contains(s, ".") {
		return fmt.Errorf(
			"entity-ID segment %q contains a dot, which would add positions rather than name one", s)
	}
	if err := types.ValidateEntityIDPrefix(s); err != nil {
		return fmt.Errorf("%q is not a legal entity-ID segment: %w", s, err)
	}
	return nil
}

// ComposeEntityID builds the canonical ADR-102 six-part ID
// (org.platform.system.domain.type.instance) and validates it against the same
// contract the graph will apply.
//
// Position 1-2 (org.platform) is the configured deployment authority (never a
// hardcoded product name). Position 3 (system) is the world instance namespace
// (<world_ns>). Positions 4-5 (domain.type) match EntityTypeSpec.DomainType
// (e.g. world.character, mystery.case, engine.turn). Position 6 is the leaf
// instance ID.
func ComposeEntityID(org, platform, worldNS, domain, typeSegment, instance string) (string, error) {
	id := types.EntityID{
		Org:      org,
		Platform: platform,
		System:   worldNS,
		Domain:   domain,
		Type:     typeSegment,
		Instance: instance,
	}.Key()
	if err := types.ValidateEntityID(id); err != nil {
		return "", fmt.Errorf("composed entity id %q is not canonical: %w", id, err)
	}
	return id, nil
}

// SiblingTypePrefix returns the five-part ADR-102 entity-ID prefix
// (org.platform.system.domain.type) shared by every entity of (domain,
// typeSegment) in the same world instance as entityID.
func SiblingTypePrefix(entityID, domain, typeSegment string) (string, error) {
	if err := types.ValidateEntityID(entityID); err != nil {
		return "", fmt.Errorf("cannot derive a %s.%s prefix from %q: %w", domain, typeSegment, entityID, err)
	}
	if err := ValidateIDSegment(domain); err != nil {
		return "", fmt.Errorf("cannot derive a sibling prefix for domain %q: %w", domain, err)
	}
	if err := ValidateIDSegment(typeSegment); err != nil {
		return "", fmt.Errorf("cannot derive a sibling prefix for type %q: %w", typeSegment, err)
	}
	parts := strings.Split(entityID, ".")
	// org.platform.system + domain + typeSegment.
	prefix := strings.Join(append(parts[:3:3], domain, typeSegment), ".")
	if err := types.ValidateEntityIDPrefix(prefix); err != nil {
		return "", fmt.Errorf("%s.%s prefix %q derived from %q is not valid: %w", domain, typeSegment, prefix, entityID, err)
	}
	return prefix, nil
}
