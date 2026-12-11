package vocabulary

// SalienceLevel classifies the narrative significance of one completed turn.
type SalienceLevel string

// The closed salience-level set, ordered from none (rank 0) through high (rank 3).
const (
	SalienceNone     SalienceLevel = "none"
	SalienceLow      SalienceLevel = "low"
	SalienceModerate SalienceLevel = "moderate"
	SalienceHigh     SalienceLevel = "high"
)

var salienceLevelEnum = newEnum(KindSalienceLevel,
	SalienceNone, SalienceLow, SalienceModerate, SalienceHigh)

// SalienceLevels returns the closed salience-level set in ascending rank order.
func SalienceLevels() []SalienceLevel { return salienceLevelEnum.all() }

// Valid reports whether l is in the closed salience-level set.
func (l SalienceLevel) Valid() bool { return salienceLevelEnum.valid(l) }

// ParseSalienceLevel accepts only registered salience levels.
func ParseSalienceLevel(s string) (SalienceLevel, error) { return salienceLevelEnum.parse(s) }

// Rank returns the ordinal rank of l (0 for none through 3 for high), or -1
// when l is outside the closed salience-level vocabulary.
func (l SalienceLevel) Rank() int {
	switch l {
	case SalienceNone:
		return 0
	case SalienceLow:
		return 1
	case SalienceModerate:
		return 2
	case SalienceHigh:
		return 3
	default:
		return -1
	}
}

// Positive reports whether l is a valid non-none salience level.
func (l SalienceLevel) Positive() bool { return l.Rank() > 0 }

// SalienceMarker records which closed trigger category determined a turn's
// effective salience winner.
type SalienceMarker string

// The closed salience-marker set.
const (
	SalienceMarkerNone            SalienceMarker = "none"
	SalienceMarkerCharacterDeath  SalienceMarker = "character-death"
	SalienceMarkerCriticalOutcome SalienceMarker = "critical-outcome"
	SalienceMarkerCaseMilestone   SalienceMarker = "case-milestone"
	SalienceMarkerWorldReaction   SalienceMarker = "world-reaction"
	SalienceMarkerNarrativeTurn   SalienceMarker = "narrative-turn"
)

var salienceMarkerEnum = newEnum(KindSalienceMarker,
	SalienceMarkerNone,
	SalienceMarkerCharacterDeath,
	SalienceMarkerCriticalOutcome,
	SalienceMarkerCaseMilestone,
	SalienceMarkerWorldReaction,
	SalienceMarkerNarrativeTurn,
)

// SalienceMarkers returns the closed salience-marker set.
func SalienceMarkers() []SalienceMarker { return salienceMarkerEnum.all() }

// Valid reports whether m is in the closed salience-marker set.
func (m SalienceMarker) Valid() bool { return salienceMarkerEnum.valid(m) }

// ParseSalienceMarker accepts only registered salience markers.
func ParseSalienceMarker(s string) (SalienceMarker, error) { return salienceMarkerEnum.parse(s) }

// SalienceThreshold configures the minimum salience level that dispatches a
// background chronicler task for a mechanics pack, or disables chronicling.
type SalienceThreshold string

// The closed salience-threshold set.
const (
	SalienceThresholdDisabled SalienceThreshold = "disabled"
	SalienceThresholdLow      SalienceThreshold = "low"
	SalienceThresholdModerate SalienceThreshold = "moderate"
	SalienceThresholdHigh     SalienceThreshold = "high"
)

var salienceThresholdEnum = newEnum(KindSalienceThreshold,
	SalienceThresholdDisabled,
	SalienceThresholdLow,
	SalienceThresholdModerate,
	SalienceThresholdHigh,
)

// SalienceThresholds returns the closed salience-threshold set.
func SalienceThresholds() []SalienceThreshold { return salienceThresholdEnum.all() }

// Valid reports whether t is in the closed salience-threshold set.
func (t SalienceThreshold) Valid() bool { return salienceThresholdEnum.valid(t) }

// ParseSalienceThreshold accepts only registered salience thresholds.
func ParseSalienceThreshold(s string) (SalienceThreshold, error) {
	return salienceThresholdEnum.parse(s)
}

// Enabled reports whether t is a valid active threshold other than disabled.
func (t SalienceThreshold) Enabled() bool {
	return t.Valid() && t != SalienceThresholdDisabled
}

// Allows reports whether a resolved turn with effective level qualifies for
// background chronicler dispatch under threshold t.
func (t SalienceThreshold) Allows(level SalienceLevel) bool {
	if !t.Enabled() || !level.Positive() {
		return false
	}
	var minRank int
	switch t {
	case SalienceThresholdLow:
		minRank = SalienceLow.Rank()
	case SalienceThresholdModerate:
		minRank = SalienceModerate.Rank()
	case SalienceThresholdHigh:
		minRank = SalienceHigh.Rank()
	default:
		return false
	}
	return level.Rank() >= minRank
}
