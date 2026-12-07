package vocabulary

import (
	"fmt"
	"slices"

	sevocab "github.com/c360studio/semengine/vocabulary"
	// shortcut: legacy semstreams/vocabulary mirror for live semstreams/processor/rule consumer; remove in #7 when processor/rule migrates to semengine
	legacyvocab "github.com/c360studio/semstreams/vocabulary"
)

// ruleOpaquePredicates are predicates rules must never use as conditions.
//
// There are two reasons for membership. WorldEntityName and
// WorldEntityDescription carry author-written fiction, which rules may not
// parse. The mystery solution, evidence classification, and targeted belief
// predicates are structurally private authored facts: their objects are IDs or
// closed values, but branching on them would bypass epistemic projection and
// reveal private truth. RuleOpaque is therefore an authorization boundary as
// well as the fiction boundary.
//
// Storage-reference predicates are deliberately not opaque merely because
// they end in `*.ref`. A storage pointer tells a rule that a stage finished and
// nothing about the content behind it. Turn sequencing closes a turn by
// matching turn.narration.ref, so classifying all references as opaque would
// fail the engine's own rule pack. Mystery solution and belief references are
// opaque for their private meaning, not their wire shape.
// TestRegisterPredicates_LeavesEveryStorageReferenceRuleMatchable holds that
// line from the other side.
//
// What the flag buys is M1 enforced by the SUBSTRATE. Upstream's rule-config
// validator rejects any rule whose condition field names a rule-opaque
// predicate, on both the file-load and the hot-reload path, so neither prose
// nor structurally private authored facts can become rule conditions.
var ruleOpaquePredicates = []Predicate{
	// The display name a persona speaks. Author-written text, and a rule
	// branching on a character's name would be a rule reading the fiction.
	WorldEntityName,
	// Author-written flavor text, fed to personas verbatim.
	WorldEntityDescription,
	// Authored canonical truth and private belief state are never legitimate
	// rule conditions. Structural revelation and knowledge references remain
	// matchable for the authorization workflows that commit them.
	CaseSolutionCulprit,
	CaseSolutionMethod,
	CaseSolutionMotive,
	EvidenceTruthStatusCurrent,
	EvidenceRevealPhase,
	EvidenceRevealKindPredicate,
	EvidenceRevealTarget,
	BeliefActorHolder,
	BeliefEvidenceRef,
	BeliefStanceCurrent,
}

var immutablePredicates = []Predicate{
	CaseSolutionCulprit,
	CaseSolutionMethod,
	CaseSolutionMotive,
	EvidenceTruthStatusCurrent,
}

// ImmutablePredicates returns canonical mystery truth predicates that only a
// fully validated package seed may author.
func ImmutablePredicates() []Predicate { return slices.Clone(immutablePredicates) }

// IsProtectedPredicate reports whether p is immutable authored truth.
func IsProtectedPredicate(p Predicate) bool { return slices.Contains(immutablePredicates, p) }

// RuleOpaquePredicates returns prose-bearing and structurally private authored
// predicates that may never appear in a rule condition.
func RuleOpaquePredicates() []Predicate { return slices.Clone(ruleOpaquePredicates) }

// CorePack builds SemMachina's declarative SemEngine vocabulary pack from the
// compiled Go predicate and entity-type constants. Registering it via
// sevocab.RegisterPack at the composition root commits predicates and entity
// types atomically and latches RuleOpaque monotonically.
func CorePack() sevocab.PackSpec {
	opaque := make(map[Predicate]bool, len(ruleOpaquePredicates))
	for _, predicate := range ruleOpaquePredicates {
		opaque[predicate] = true
	}

	predicates := make([]sevocab.PredicateSpec, 0, len(allPredicates))
	for _, predicate := range allPredicates {
		spec := sevocab.PredicateSpec{
			Name:       predicate.String(),
			RuleOpaque: opaque[predicate],
		}
		switch predicate {
		case CampaignTemplateID, CampaignExperiencePersonaPack, CampaignExperienceMechanicsPack:
			spec.DataType = "string"
		}
		predicates = append(predicates, spec)
	}

	kinds := EntityKinds()
	entityTypes := make([]sevocab.EntityTypeSpec, 0, len(kinds)+2)
	for _, kind := range kinds {
		domainType, _ := DomainTypeForKind(kind)
		entityTypes = append(entityTypes, sevocab.EntityTypeSpec{
			DomainType: domainType,
		})
	}
	entityTypes = append(entityTypes,
		sevocab.EntityTypeSpec{DomainType: DomainEngine + ".campaign"},
		sevocab.EntityTypeSpec{DomainType: DomainEngine + ".turn"},
	)

	return sevocab.PackSpec{
		Name:        "semmachina-core",
		Version:     "0.1.0",
		Predicates:  predicates,
		EntityTypes: entityTypes,
	}
}

// RegisterPredicates declares SemMachina's core predicates and entity types in
// SemEngine's process-global vocabulary registry via CorePack and RegisterPack.
// Call it once at the composition root before rule loading or projection
// validation.
func RegisterPredicates() error {
	for _, predicate := range ruleOpaquePredicates {
		if !slices.Contains(allPredicates, predicate) {
			return fmt.Errorf(
				"predicate %q is marked rule-opaque but is not one this engine writes; a flag on a predicate "+
					"nothing produces protects nothing", predicate)
		}
	}
	for _, predicate := range allPredicates {
		if err := ValidatePredicate(predicate); err != nil {
			return fmt.Errorf("cannot declare predicate %q: %w", predicate, err)
		}
	}

	pack := CorePack()
	if err := sevocab.RegisterPack(pack); err != nil {
		return fmt.Errorf("register core vocabulary pack %q: %w", pack.Name, err)
	}

	// shortcut: mirror CorePack predicates into semstreams/vocabulary for live semstreams/processor/rule consumer; remove in #7 when processor/rule migrates to semengine
	for _, spec := range pack.Predicates {
		legacyvocab.RegisterPredicate(legacyvocab.PredicateMetadata{
			Name:       spec.Name,
			DataType:   spec.DataType,
			RuleOpaque: spec.RuleOpaque,
		})
	}
	return nil
}
