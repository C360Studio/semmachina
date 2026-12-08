package persona

import (
	"errors"
	"fmt"
	"slices"

	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// VerdictContract is the explicitly injected closed-vocabulary contract shared
// by the adjudicator's terminal-tool schema and VerdictExecutor (ADR-001
// Decision 4; docs/proposals/semvocab-ruleset-packs.md § 3).
//
// All enum slices are canonically sorted so repeated ToolDefinition builds
// serialize byte-identically regardless of Go map iteration order, preserving
// provider prompt-prefix caches.
type VerdictContract struct {
	Mechanic             vocabulary.Mechanic
	Plausibilities       []string
	Risks                []string
	Consequences         []string
	ModifierSources      []string
	EffectTypes          []string
	Attributes           []string
	Statuses             []string
	Relations            []string
	AutoBand             string
	RollBands            []string
	BandDescriptions     map[string]string
	MaxModifiers         int
	MinModifierValue     int
	MaxModifierValue     int
	MinModifierTotal     int
	MaxModifierTotal     int
	MaxModifierNoteBytes int
	MaxRationaleBytes    int
}

// DefaultVerdictContract constructs the canonically sorted 2d6-pbta/v1 verdict
// contract used during Milestone 1 cutover.
func DefaultVerdictContract() VerdictContract {
	return VerdictContract{
		Mechanic:        vocabulary.Mechanic2d6PbtaV1,
		Plausibilities:  sortedStrings(vocabulary.Plausibilities()),
		Risks:           sortedStrings(vocabulary.Risks()),
		Consequences:    sortedStrings(vocabulary.Consequences()),
		ModifierSources: sortedStrings(vocabulary.ModifierSources()),
		EffectTypes:     sortedStrings(vocabulary.EffectTypes()),
		Attributes:      sortedStrings(vocabulary.Attributes()),
		Statuses:        sortedStrings(vocabulary.Statuses()),
		Relations:       sortedStrings(vocabulary.Relations()),
		AutoBand:        string(vocabulary.BandAuto),
		RollBands:       sortedStrings(vocabulary.RollBands()),
		BandDescriptions: map[string]string{
			string(vocabulary.BandAuto):    "The single band of a verdict that declined the dice.",
			string(vocabulary.BandMiss):    "What changes on a 6 or under.",
			string(vocabulary.BandPartial): "What changes on a 7 to 9.",
			string(vocabulary.BandFull):    "What changes on a 10 or over.",
		},
		MaxModifiers:         payload.MaxModifiers,
		MinModifierValue:     payload.MinModifierValue,
		MaxModifierValue:     payload.MaxModifierValue,
		MinModifierTotal:     payload.MinModifierTotal,
		MaxModifierTotal:     payload.MaxModifierTotal,
		MaxModifierNoteBytes: payload.MaxModifierNoteBytes,
		MaxRationaleBytes:    payload.MaxRationaleBytes,
	}
}

// Validate checks that every closed set in the contract is non-empty, sorted,
// and free of duplicates, and that all numeric bounds are coherent.
func (c VerdictContract) Validate() error {
	if !c.Mechanic.Valid() {
		return fmt.Errorf("verdict contract: unknown mechanic %q", c.Mechanic)
	}
	sets := []struct {
		name   string
		values []string
	}{
		{"plausibilities", c.Plausibilities},
		{"risks", c.Risks},
		{"consequences", c.Consequences},
		{"modifier_sources", c.ModifierSources},
		{"effect_types", c.EffectTypes},
		{"attributes", c.Attributes},
		{"statuses", c.Statuses},
		{"relations", c.Relations},
		{"roll_bands", c.RollBands},
	}
	for _, set := range sets {
		if err := validateCanonicalSet(set.name, set.values); err != nil {
			return err
		}
	}
	if c.AutoBand == "" {
		return errors.New("verdict contract: auto_band is required")
	}
	if slices.Contains(c.RollBands, c.AutoBand) {
		return fmt.Errorf("verdict contract: auto_band %q overlaps roll_bands", c.AutoBand)
	}
	if c.MaxModifiers < 1 {
		return fmt.Errorf("verdict contract: max_modifiers must be positive, got %d", c.MaxModifiers)
	}
	if c.MinModifierValue > c.MaxModifierValue {
		return fmt.Errorf("verdict contract: min_modifier_value %d exceeds max_modifier_value %d",
			c.MinModifierValue, c.MaxModifierValue)
	}
	if c.MinModifierTotal > c.MaxModifierTotal {
		return fmt.Errorf("verdict contract: min_modifier_total %d exceeds max_modifier_total %d",
			c.MinModifierTotal, c.MaxModifierTotal)
	}
	if c.MaxModifierNoteBytes < 1 || c.MaxRationaleBytes < 1 {
		return errors.New("verdict contract: byte budgets must be positive")
	}
	return nil
}

// AllBands returns AutoBand followed by RollBands in canonical sorted order.
func (c VerdictContract) AllBands() []string {
	out := make([]string, 0, 1+len(c.RollBands))
	out = append(out, c.AutoBand)
	out = append(out, c.RollBands...)
	slices.Sort(out)
	return out
}

// BandsForVerdict returns the exact band keys allowed for requiresRoll.
func (c VerdictContract) BandsForVerdict(requiresRoll bool) []string {
	if requiresRoll {
		return slices.Clone(c.RollBands)
	}
	return []string{c.AutoBand}
}

// ValidateVerdict checks verdict against this contract's injected closed sets
// and bounds in addition to payload.Verdict's structural validation.
func (c VerdictContract) ValidateVerdict(v *payload.Verdict) error {
	if v == nil {
		return errors.New("verdict is nil")
	}
	if !slices.Contains(c.Plausibilities, string(v.Scalars.Plausibility)) {
		return fmt.Errorf("plausibility %q is outside the verdict contract %v",
			v.Scalars.Plausibility, c.Plausibilities)
	}
	if !slices.Contains(c.Risks, string(v.Scalars.Risk)) {
		return fmt.Errorf("risk %q is outside the verdict contract %v",
			v.Scalars.Risk, c.Risks)
	}
	if !slices.Contains(c.Consequences, string(v.Scalars.Consequence)) {
		return fmt.Errorf("consequence %q is outside the verdict contract %v",
			v.Scalars.Consequence, c.Consequences)
	}
	if len(v.Modifiers) > c.MaxModifiers {
		return fmt.Errorf("verdict declares %d modifiers; contract allows at most %d",
			len(v.Modifiers), c.MaxModifiers)
	}
	total := 0
	for i, mod := range v.Modifiers {
		if !slices.Contains(c.ModifierSources, string(mod.Source)) {
			return fmt.Errorf("modifiers[%d].source %q is outside the verdict contract %v",
				i, mod.Source, c.ModifierSources)
		}
		if mod.Value < c.MinModifierValue || mod.Value > c.MaxModifierValue {
			return fmt.Errorf("modifiers[%d].value %d is outside [%d..%d]",
				i, mod.Value, c.MinModifierValue, c.MaxModifierValue)
		}
		if len(mod.Note) > c.MaxModifierNoteBytes {
			return fmt.Errorf("modifiers[%d].note exceeds %d bytes", i, c.MaxModifierNoteBytes)
		}
		total += mod.Value
	}
	if total < c.MinModifierTotal || total > c.MaxModifierTotal {
		return fmt.Errorf("modifier total %d is outside [%d..%d]",
			total, c.MinModifierTotal, c.MaxModifierTotal)
	}
	if len(v.Rationale) > c.MaxRationaleBytes {
		return fmt.Errorf("rationale exceeds %d bytes", c.MaxRationaleBytes)
	}

	wantBands := c.BandsForVerdict(v.Scalars.RequiresRoll)
	if len(v.Bands) != len(wantBands) {
		return fmt.Errorf("verdict declares %d band(s), contract requires %v for requires_roll=%v",
			len(v.Bands), wantBands, v.Scalars.RequiresRoll)
	}
	for _, bandName := range wantBands {
		intents, ok := v.Bands[vocabulary.OutcomeBand(bandName)]
		if !ok {
			return fmt.Errorf("verdict is missing required band %q for requires_roll=%v",
				bandName, v.Scalars.RequiresRoll)
		}
		for i, intent := range intents {
			if !slices.Contains(c.EffectTypes, string(intent.Type)) {
				return fmt.Errorf("bands.%s[%d].type %q is outside the verdict contract %v",
					bandName, i, intent.Type, c.EffectTypes)
			}
			if intent.Attribute != "" && !slices.Contains(c.Attributes, string(intent.Attribute)) {
				return fmt.Errorf("bands.%s[%d].attribute %q is outside the verdict contract %v",
					bandName, i, intent.Attribute, c.Attributes)
			}
			if intent.Status != "" && !slices.Contains(c.Statuses, string(intent.Status)) {
				return fmt.Errorf("bands.%s[%d].status %q is outside the verdict contract %v",
					bandName, i, intent.Status, c.Statuses)
			}
			if intent.Relation != "" && !slices.Contains(c.Relations, string(intent.Relation)) {
				return fmt.Errorf("bands.%s[%d].relation %q is outside the verdict contract %v",
					bandName, i, intent.Relation, c.Relations)
			}
		}
	}
	return v.Validate()
}

func (c VerdictContract) bandDescription(band string) string {
	if desc, ok := c.BandDescriptions[band]; ok && desc != "" {
		return desc
	}
	return fmt.Sprintf("Proposed world changes for the %s outcome band.", band)
}

func validateCanonicalSet(name string, values []string) error {
	if len(values) == 0 {
		return fmt.Errorf("verdict contract: %s must not be empty", name)
	}
	for i, val := range values {
		if val == "" {
			return fmt.Errorf("verdict contract: %s[%d] is empty", name, i)
		}
		if i > 0 {
			if values[i-1] == val {
				return fmt.Errorf("verdict contract: %s contains duplicate %q", name, val)
			}
			if values[i-1] > val {
				return fmt.Errorf("verdict contract: %s is not canonically sorted (%q > %q)",
					name, values[i-1], val)
			}
		}
	}
	return nil
}

func sortedStrings[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = string(v)
	}
	slices.Sort(out)
	return out
}
