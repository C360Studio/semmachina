package persona

import (
	"fmt"
	"slices"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// The names the personas exit through.
const (
	// VerdictToolName is the adjudicator's single exit.
	VerdictToolName = "submit_verdict"
	// NarrationToolName is the narrator's single exit.
	NarrationToolName = "submit_narration"
	// CaseDecisionToolName is the casekeeper's single exit.
	CaseDecisionToolName = "submit_case_decision"
	// CompanionDecisionToolName is the companion persona's structural exit.
	CompanionDecisionToolName = "submit_companion_decision"
	// ChroniclerToolName is the background chronicler persona's single exit.
	ChroniclerToolName = "submit_chronicle"
)

func companionDecisionToolDefinition() payload.ToolDefinition {
	kinds := payload.CompanionDecisionKinds()
	kindValues := make([]string, len(kinds))
	for index, kind := range kinds {
		kindValues[index] = string(kind)
	}
	slices.Sort(kindValues)

	hintValues := make([]string, 0, len(vocabulary.HintLevels())+1)
	hintValues = append(hintValues, "")
	for _, hint := range vocabulary.HintLevels() {
		hintValues = append(hintValues, string(hint))
	}
	slices.Sort(hintValues)

	return payload.ToolDefinition{
		Name: CompanionDecisionToolName,
		Description: "Exit once with the companion's structural decision. Dialogue and rationale belong to " +
			"the narrator and are not accepted here.",
		Strict: true,
		Parameters: map[string]any{
			"type": "object", "additionalProperties": false,
			"required": []string{"kind", "hint_level", "evidence_refs", "target_ref"},
			"properties": map[string]any{
				"kind": map[string]any{"type": "string", "enum": kindValues},
				"hint_level": map[string]any{"type": "string", "enum": hintValues,
					"description": "One closed hint level for hint; otherwise an empty string."},
				"evidence_refs": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "Zero to eight evidence references already known by this companion."},
				"target_ref": map[string]any{"type": "string",
					"description": "Optional structural target entity ID; use an empty string for none."},
			},
		},
	}
}

func caseDecisionToolDefinition() payload.ToolDefinition {
	kinds := payload.CaseDecisionKinds()
	kindValues := make([]string, len(kinds))
	for idx, kind := range kinds {
		kindValues[idx] = string(kind)
	}
	slices.Sort(kindValues)

	ref := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	refs := func(description string) map[string]any {
		return map[string]any{
			"type": "array", "description": description,
			"items": map[string]any{"type": "string"},
		}
	}
	return payload.ToolDefinition{
		Name: CaseDecisionToolName,
		Description: "Exit once with the closed structural interpretation of the player's mystery action. " +
			"Use empty accusation-reference strings for every non-accuse kind.",
		Strict: true,
		Parameters: map[string]any{
			"type": "object", "additionalProperties": false,
			"required": []string{"kind", "target_refs", "reveal_refs", "culprit_ref", "method_ref", "motive_ref"},
			"properties": map[string]any{
				"kind": map[string]any{"type": "string", "enum": kindValues,
					"description": "The closed interpretation kind."},
				"target_refs": refs("Zero to eight entity references actually targeted by the player's action prose. " +
					"Never add a target merely to qualify evidence for revelation."),
				"reveal_refs": refs("Zero to twelve evidence references proposed for revelation. For observe/investigate, " +
					"include evidence only when authored eligibility admits that kind, the case reached its minimum phase, " +
					"an actual target intersects its eligible targets, and it is not solution-locked. If none qualify, use " +
					"reveal_refs=[]."),
				"culprit_ref": ref("For accuse only: the proposed culprit entity ID; otherwise an empty string."),
				"method_ref":  ref("For accuse only: the proposed method entity ID; otherwise an empty string."),
				"motive_ref":  ref("For accuse only: the proposed motive entity ID; otherwise an empty string."),
			},
		},
	}
}

// VerdictToolDefinition validates contract and builds the adjudicator's
// terminal-tool definition from the injected VerdictContract with zero
// package-global vocabulary.Sets() reads.
func VerdictToolDefinition(contract VerdictContract) (payload.ToolDefinition, error) {
	if err := contract.Validate(); err != nil {
		return payload.ToolDefinition{}, err
	}
	return verdictToolDefinition(contract), nil
}

// verdictToolDefinition builds the adjudicator's terminal-tool definition from
// an injected, canonically sorted VerdictContract.
//
// Strict is deliberately FALSE: the band set is a discriminated union (rolling
// verdicts declare roll bands; no-roll verdicts declare auto), so VerdictExecutor
// is the enforcement of record and returns ToolErrorInvalidArgs for in-loop
// self-correction.
func verdictToolDefinition(contract VerdictContract) payload.ToolDefinition {
	bandProps := make(map[string]any, 1+len(contract.RollBands))
	for _, band := range contract.AllBands() {
		bandProps[band] = intentArraySchema(contract, contract.bandDescription(band))
	}

	return payload.ToolDefinition{
		Name: VerdictToolName,
		Description: "Exit with your judgment of the player's action. Call this exactly once. " +
			"Report the fiction's own answer: whether it admits the action, what is at stake, what shape a " +
			"failure takes, whether the dice should be consulted at all, and what would change in the world " +
			"under each outcome you are entitled to declare. Every value is drawn from a closed vocabulary " +
			"and an unlisted value is rejected and returned to you for correction.",
		Parameters: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"scalars", "bands", "rationale"},
			"properties": map[string]any{
				"scalars": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"plausibility", "risk", "consequence", "requires_roll"},
					"properties": map[string]any{
						"plausibility": contractEnumProperty(contract.Plausibilities,
							"Whether the fiction admits the action at all."),
						"risk": contractEnumProperty(contract.Risks,
							"What is at stake if the action goes wrong."),
						"consequence": contractEnumProperty(contract.Consequences,
							"The shape a miss or a partial success takes."),
						"requires_roll": map[string]any{
							"type": "boolean",
							"description": "Whether the dice are consulted. This judgment is yours and is " +
								"read from the fiction, never from a table. True means you must declare the " +
								"miss, partial and full bands; false means you must declare exactly the auto " +
								"band, which is whatever the fiction already determined and is not necessarily " +
								"success.",
						},
					},
				},
				"modifiers": map[string]any{
					"type": "array",
					"description": fmt.Sprintf(
						"Typed adjustments to the roll. At most %d, each between %d and %+d, and they must "+
							"sum to between %d and %+d so that every band stays reachable — a verdict may not "+
							"pre-decide what the dice say.",
						contract.MaxModifiers, contract.MinModifierValue, contract.MaxModifierValue,
						contract.MinModifierTotal, contract.MaxModifierTotal),
					"maxItems": contract.MaxModifiers,
					"items": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"required":             []string{"source", "value"},
						"properties": map[string]any{
							"source": contractEnumProperty(contract.ModifierSources,
								"Where this adjustment comes from in the fiction."),
							"value": map[string]any{
								"type":    "integer",
								"minimum": contract.MinModifierValue,
								"maximum": contract.MaxModifierValue,
							},
							"note": map[string]any{
								"type":      "string",
								"maxLength": contract.MaxModifierNoteBytes,
								"description": "One clause naming the fact in the scene this adjustment " +
									"reads from.",
							},
						},
					},
				},
				"bands": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"description": "Proposed world changes per outcome. Declare exactly miss, partial and " +
						"full when requires_roll is true, or exactly auto when it is false. A band may be " +
						"empty; a band you were not entitled to declare is rejected.",
					"properties": bandProps,
				},
				"rationale": map[string]any{
					"type":      "string",
					"maxLength": contract.MaxRationaleBytes,
					"description": "Your reasoning, in a short paragraph, for the player's resolution card. " +
						"It is never read by a rule.",
				},
			},
		},
	}
}

// intentArraySchema is one band's proposed effect intents.
func intentArraySchema(contract VerdictContract, description string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": description,
		"items": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"type", "target"},
			"properties": map[string]any{
				"type": contractEnumProperty(contract.EffectTypes,
					"Which kind of change this is. It decides which of the fields below are allowed; "+
						"carrying a field belonging to another kind is rejected."),
				"target": map[string]any{
					"type":        "string",
					"description": "The six-part entity ID of the thing that changes.",
				},
				"attribute": contractEnumProperty(contract.Attributes, "set_attribute only."),
				"value": map[string]any{
					"type":        "integer",
					"description": "set_attribute only. Bounded per attribute.",
				},
				"status":   contractEnumProperty(contract.Statuses, "set_status only."),
				"location": map[string]any{"type": "string", "description": "move_entity only: a location entity ID."},
				"relation": contractEnumProperty(contract.Relations, "add_relationship and remove_relationship only."),
				"object": map[string]any{
					"type":        "string",
					"description": "add_relationship and remove_relationship only: the other entity's ID.",
				},
			},
		},
	}
}

// narrationToolDefinition builds the narrator's terminal-tool definition.
func narrationToolDefinition() payload.ToolDefinition {
	levels := vocabulary.SalienceLevels()
	salienceValues := make([]string, len(levels))
	for i, lvl := range levels {
		salienceValues[i] = string(lvl)
	}
	slices.Sort(salienceValues)

	return payload.ToolDefinition{
		Name: NarrationToolName,
		Description: "Exit with the prose and narrative salience mark for this turn. Call this exactly once. " +
			"You are voicing an outcome that has already been decided and already changed the world: narrate it, " +
			"and do not decide, soften, or add to it.",
		Strict: true,
		Parameters: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"prose", "salience"},
			"properties": map[string]any{
				"prose": map[string]any{
					"type": "string",
					"description": fmt.Sprintf(
						"The narration the player reads. Plain prose — no headings, no lists, no mechanics. "+
							"Two to four sentences for an ordinary turn; %d bytes is the hard limit.",
						content.MaxProseBytes),
				},
				"salience": map[string]any{
					"type":        "string",
					"enum":        salienceValues,
					"description": "Closed narrative significance of this turn (`none` for routine turns, or `low`, `moderate`, `high` for turning points).",
				},
			},
		},
	}
}

// chroniclerToolDefinition builds the background chronicler's flat strict terminal tool.
func chroniclerToolDefinition() payload.ToolDefinition {
	return payload.ToolDefinition{
		Name: ChroniclerToolName,
		Description: "Exit once with the title, one-sentence searchable summary, and durable prose vignette " +
			"for this salient turn. Do not invent facts outside the committed world and turn outcome.",
		Strict: true,
		Parameters: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"title", "summary", "prose"},
			"properties": map[string]any{
				"title": map[string]any{
					"type": "string",
					"description": fmt.Sprintf(
						"Concise chapter/vignette title (at most %d bytes).",
						content.MaxChronicleTitleBytes),
				},
				"summary": map[string]any{
					"type": "string",
					"description": fmt.Sprintf(
						"One-sentence searchable summary of what happened (at most %d bytes).",
						content.MaxChronicleSummaryBytes),
				},
				"prose": map[string]any{
					"type": "string",
					"description": fmt.Sprintf(
						"Polished long-form prose vignette recording this turning point (at most %d bytes).",
						content.MaxProseBytes),
				},
			},
		},
	}
}

// strictSchemaKeywords is the conservative subset a schema declared Strict may
// use.
var strictSchemaKeywords = map[string]bool{
	"type": true, "description": true, "properties": true,
	"required": true, "additionalProperties": true, "enum": true, "items": true,
}

// StrictSchemaKeywords returns the conservative keyword subset a strict tool
// schema may use.
func StrictSchemaKeywords() map[string]bool {
	out := make(map[string]bool, len(strictSchemaKeywords))
	for keyword := range strictSchemaKeywords {
		out[keyword] = true
	}
	return out
}

func contractEnumProperty(values []string, description string) map[string]any {
	cloned := slices.Clone(values)
	slices.Sort(cloned)
	return map[string]any{
		"type":        "string",
		"enum":        cloned,
		"description": description,
	}
}
