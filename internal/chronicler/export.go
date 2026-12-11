// Package chronicler consumes CAMPAIGN_LEDGER manifests, reconciles latest
// scene salience markers, dispatches background chronicler tasks for eligible
// turns, commits ObjectStore-first chronicle vignettes + public world.chronicle
// entities, and atomically exports deterministic Markdown vignettes.
package chronicler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/pkg/types"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

const (
	// MaxSlugBytes caps on-demand ASCII filename slugs so exported filenames stay
	// compact across filesystems without truncating the stored title fact.
	MaxSlugBytes = 48
	// DefaultSlug is the fallback filename slug when a title contains zero ASCII
	// alphanumeric characters.
	DefaultSlug = "vignette"
	// DefaultReconcilePageLimit bounds each prefix page during startup file repair.
	DefaultReconcilePageLimit = 128
)

// Entry carries the complete vignette and graph metadata for one Markdown
// chronicle export.
type Entry struct {
	ChronicleID    string
	TurnID         string
	Sequence       int64
	Title          string
	Summary        string
	Prose          string
	SalienceLevel  vocabulary.SalienceLevel
	SalienceMarker vocabulary.SalienceMarker
	SceneID        string
	LocationID     string
	ActorIDs       []string
	VignetteRef    string
	NarrationRef   string
	VerdictRef     string
	RollRef        string
	EffectsRef     string
}

// Validate checks that an Entry has every required provenance and prose field
// before formatting or writing to disk.
func (e Entry) Validate() error {
	if err := vocabulary.ValidateIDSegment(e.TurnID); err != nil {
		return fmt.Errorf("chronicle export entry turn_id: %w", err)
	}
	chronicleEntity, err := types.ParseEntityID(e.ChronicleID)
	if err != nil {
		return fmt.Errorf("chronicle export entry chronicle_id: %w", err)
	}
	if chronicleEntity.Domain != vocabulary.DomainWorld ||
		chronicleEntity.Type != string(vocabulary.EntityKindChronicle) ||
		chronicleEntity.Instance != e.TurnID {
		return fmt.Errorf("chronicle export entry chronicle_id %q must be world.chronicle.%s",
			e.ChronicleID, e.TurnID)
	}
	if e.Sequence <= 0 {
		return fmt.Errorf("chronicle export entry sequence must be positive, got %d", e.Sequence)
	}
	title := strings.TrimSpace(e.Title)
	if title == "" || len(title) > content.MaxChronicleTitleBytes {
		return fmt.Errorf("chronicle export entry title must be 1..%d non-whitespace bytes",
			content.MaxChronicleTitleBytes)
	}
	summary := strings.TrimSpace(e.Summary)
	if summary == "" || len(summary) > content.MaxChronicleSummaryBytes {
		return fmt.Errorf("chronicle export entry summary must be 1..%d non-whitespace bytes",
			content.MaxChronicleSummaryBytes)
	}
	prose := strings.TrimSpace(e.Prose)
	if prose == "" || len(e.Prose) > content.MaxProseBytes {
		return fmt.Errorf("chronicle export entry prose must be 1..%d non-whitespace bytes",
			content.MaxProseBytes)
	}
	if !e.SalienceLevel.Positive() {
		return fmt.Errorf("chronicle export entry salience_level %q must be positive", e.SalienceLevel)
	}
	if !e.SalienceMarker.Valid() || e.SalienceMarker == vocabulary.SalienceMarkerNone {
		return fmt.Errorf("chronicle export entry salience_marker %q must be a positive registered marker", e.SalienceMarker)
	}
	if err := validateWorldEntityKind("scene_id", e.SceneID, chronicleEntity, vocabulary.EntityKindScene); err != nil {
		return err
	}
	if err := validateWorldEntityKind("location_id", e.LocationID, chronicleEntity, vocabulary.EntityKindLocation); err != nil {
		return err
	}
	for _, actorID := range e.ActorIDs {
		if err := validateWorldEntityKind("actor_id", actorID, chronicleEntity, vocabulary.EntityKindCharacter); err != nil {
			return err
		}
	}
	for _, refSpec := range []struct {
		name  string
		value string
		kind  content.SubjectKind
		pred  vocabulary.Predicate
		req   bool
	}{
		{"vignette_ref", e.VignetteRef, content.SubjectChronicle, vocabulary.ChronicleVignetteRef, true},
		{"narration_ref", e.NarrationRef, content.SubjectTurn, vocabulary.TurnNarrationRef, true},
		{"verdict_ref", e.VerdictRef, content.SubjectTurn, vocabulary.TurnVerdictRef, true},
		{"roll_ref", e.RollRef, content.SubjectTurn, vocabulary.TurnRollRef, false},
		{"effects_ref", e.EffectsRef, content.SubjectTurn, vocabulary.TurnEffectsRef, false},
	} {
		if refSpec.value == "" {
			if refSpec.req {
				return fmt.Errorf("chronicle export entry requires %s", refSpec.name)
			}
			continue
		}
		parsed, parseErr := content.ParseRef(refSpec.value)
		if parseErr != nil || parsed.IsZero() {
			return fmt.Errorf("chronicle export entry %s %q: %w", refSpec.name, refSpec.value, parseErr)
		}
		wantKey, keyErr := content.KeyFor(refSpec.pred, refSpec.kind, e.TurnID)
		if keyErr != nil {
			return keyErr
		}
		if parsed.Key != wantKey {
			return fmt.Errorf("chronicle export entry %s %q has key %q, want %q",
				refSpec.name, refSpec.value, parsed.Key, wantKey)
		}
	}
	return nil
}

func validateWorldEntityKind(
	field, value string,
	anchor types.EntityID,
	wantKind vocabulary.EntityKind,
) error {
	parsed, err := types.ParseEntityID(value)
	if err != nil {
		return fmt.Errorf("chronicle export entry %s %q: %w", field, value, err)
	}
	if parsed.Org != anchor.Org || parsed.Platform != anchor.Platform || parsed.System != anchor.System {
		return fmt.Errorf("chronicle export entry %s %q belongs to world %s.%s.%s, want %s.%s.%s",
			field, value, parsed.Org, parsed.Platform, parsed.System, anchor.Org, anchor.Platform, anchor.System)
	}
	wantDomain, ok := vocabulary.DomainForKind(wantKind)
	if !ok || parsed.Domain != wantDomain || parsed.Type != string(wantKind) {
		return fmt.Errorf("chronicle export entry %s %q has kind %s.%s, want %s.%s",
			field, value, parsed.Domain, parsed.Type, wantDomain, wantKind)
	}
	return nil
}

// Slug derives an on-demand path-safe ASCII slug (`[a-z0-9]+(-[a-z0-9]+)*`,
// `<= 48` bytes, fallback `"vignette"`) from title with zero stored graph state.
func Slug(title string) string {
	var buf [MaxSlugBytes]byte
	n := 0
	pendingHyphen := false

	for i := 0; i < len(title); i++ {
		b := title[i]
		var out byte
		switch {
		case b >= 'a' && b <= 'z':
			out = b
		case b >= 'A' && b <= 'Z':
			out = b + ('a' - 'A')
		case b >= '0' && b <= '9':
			out = b
		default:
			if n > 0 {
				pendingHyphen = true
			}
			continue
		}
		if pendingHyphen {
			if n+2 > MaxSlugBytes {
				break
			}
			buf[n] = '-'
			n++
			pendingHyphen = false
		} else if n+1 > MaxSlugBytes {
			break
		}
		buf[n] = out
		n++
	}
	for n > 0 && buf[n-1] == '-' {
		n--
	}
	if n == 0 {
		return DefaultSlug
	}
	return string(buf[:n])
}

// Filename formats `<04d-seq>-<slug>.md`, using minimum width 4 digits and
// widening naturally past 4 digits at `10000+` without truncation.
func Filename(sequence int64, title string) (string, error) {
	if sequence <= 0 {
		return "", fmt.Errorf("chronicle filename requires a positive ledger sequence, got %d", sequence)
	}
	return fmt.Sprintf("%04d-%s.md", sequence, Slug(title)), nil
}

// FormatMarkdown renders deterministic fixed-order YAML frontmatter followed by
// `# <Title>` and prose, omitting optional `roll_ref` and `effects_ref` keys
// when empty.
func FormatMarkdown(entry Entry) ([]byte, error) {
	if err := entry.Validate(); err != nil {
		return nil, err
	}
	actors := sortedUniqueStrings(entry.ActorIDs)
	title := strings.TrimSpace(entry.Title)
	summary := strings.TrimSpace(entry.Summary)
	prose := strings.TrimRight(entry.Prose, "\r\n")

	var buf bytes.Buffer
	buf.WriteString("---\n")
	writeYAMLString(&buf, "chronicle_id", entry.ChronicleID)
	writeYAMLString(&buf, "turn_id", entry.TurnID)
	fmt.Fprintf(&buf, "sequence: %d\n", entry.Sequence)
	writeYAMLString(&buf, "title", title)
	writeYAMLString(&buf, "summary", summary)
	writeYAMLString(&buf, "salience_level", string(entry.SalienceLevel))
	writeYAMLString(&buf, "salience_marker", string(entry.SalienceMarker))
	writeYAMLString(&buf, "scene_id", entry.SceneID)
	writeYAMLString(&buf, "location_id", entry.LocationID)
	if len(actors) == 0 {
		buf.WriteString("actor_ids: []\n")
	} else {
		buf.WriteString("actor_ids:\n")
		for _, actor := range actors {
			buf.WriteString("  - ")
			buf.WriteString(strconv.Quote(actor))
			buf.WriteByte('\n')
		}
	}
	writeYAMLString(&buf, "vignette_ref", entry.VignetteRef)
	writeYAMLString(&buf, "narration_ref", entry.NarrationRef)
	writeYAMLString(&buf, "verdict_ref", entry.VerdictRef)
	if entry.RollRef != "" {
		writeYAMLString(&buf, "roll_ref", entry.RollRef)
	}
	if entry.EffectsRef != "" {
		writeYAMLString(&buf, "effects_ref", entry.EffectsRef)
	}
	buf.WriteString("---\n\n# ")
	buf.WriteString(title)
	buf.WriteString("\n\n")
	buf.WriteString(prose)
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

func writeYAMLString(buf *bytes.Buffer, key, value string) {
	buf.WriteString(key)
	buf.WriteString(": ")
	buf.WriteString(strconv.Quote(value))
	buf.WriteByte('\n')
}

// PrefixReader enumerates committed chronicle entities during startup repair.
type PrefixReader interface {
	EntitiesWithPrefix(ctx context.Context, prefix, cursor string, limit int) (graphio.PrefixPage, error)
}

// VignetteReader resolves committed chronicle vignette prose from ObjectStore.
type VignetteReader interface {
	GetChronicleVignette(ctx context.Context, ref content.Ref) (*content.ChronicleVignette, error)
}

// Exporter atomically writes `<chronicle_dir>/<world_ns>/<04d-seq>-<slug>.md`
// files and repairs missing files on startup from committed truth.
type Exporter struct {
	chronicleDir    string
	worldNS         string
	chroniclePrefix string
	graph           PrefixReader
	store           VignetteReader
	pageLimit       int
}

// ExporterOption configures an Exporter.
type ExporterOption func(*Exporter)

// WithReconcilePageLimit overrides the prefix-enumeration page size used during
// startup missing-file reconciliation.
func WithReconcilePageLimit(limit int) ExporterOption {
	return func(e *Exporter) {
		if limit > 0 {
			e.pageLimit = limit
		}
	}
}

// NewExporter builds a Markdown chronicle exporter. An empty chronicleDir
// constructs a disabled exporter whose Write and ReconcileFiles are no-ops.
func NewExporter(
	chronicleDir, org, platform, worldNS string,
	graphReader PrefixReader,
	store VignetteReader,
	opts ...ExporterOption,
) (*Exporter, error) {
	trimmedDir := strings.TrimSpace(chronicleDir)
	if trimmedDir == "" {
		return &Exporter{}, nil
	}
	if err := vocabulary.ValidateIDSegment(org); err != nil {
		return nil, fmt.Errorf("chronicle exporter org: %w", err)
	}
	if err := vocabulary.ValidateIDSegment(platform); err != nil {
		return nil, fmt.Errorf("chronicle exporter platform: %w", err)
	}
	if err := vocabulary.ValidateIDSegment(worldNS); err != nil {
		return nil, fmt.Errorf("chronicle exporter world_ns: %w", err)
	}
	if graphReader == nil {
		return nil, errors.New("chronicle exporter requires a graph prefix reader")
	}
	if store == nil {
		return nil, errors.New("chronicle exporter requires a vignette reader")
	}
	exp := &Exporter{
		chronicleDir: trimmedDir,
		worldNS:      worldNS,
		chroniclePrefix: fmt.Sprintf("%s.%s.%s.%s.%s",
			org, platform, worldNS, vocabulary.DomainWorld, vocabulary.EntityKindChronicle),
		graph:     graphReader,
		store:     store,
		pageLimit: DefaultReconcilePageLimit,
	}
	for _, opt := range opts {
		opt(exp)
	}
	return exp, nil
}

// Enabled reports whether filesystem Markdown export is configured.
func (e *Exporter) Enabled() bool {
	return e != nil && e.chronicleDir != ""
}

// Dir returns `<chronicle_dir>/<world_ns>`, or "" when export is disabled.
func (e *Exporter) Dir() string {
	if !e.Enabled() {
		return ""
	}
	return filepath.Join(e.chronicleDir, e.worldNS)
}

// PathFor computes `<chronicle_dir>/<world_ns>/<04d-seq>-<slug>.md`.
func (e *Exporter) PathFor(sequence int64, title string) (string, error) {
	if !e.Enabled() {
		return "", nil
	}
	name, err := Filename(sequence, title)
	if err != nil {
		return "", err
	}
	return filepath.Join(e.Dir(), name), nil
}

// Write atomically writes one Markdown chronicle file via temp file + rename in
// `<chronicle_dir>/<world_ns>`.
func (e *Exporter) Write(entry Entry) (string, error) {
	if !e.Enabled() {
		return "", nil
	}
	data, err := FormatMarkdown(entry)
	if err != nil {
		return "", err
	}
	dir := e.Dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create chronicle directory %s: %w", dir, err)
	}
	targetPath, err := e.PathFor(entry.Sequence, entry.Title)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".chronicle-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temporary chronicle file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temporary chronicle file %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("sync temporary chronicle file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temporary chronicle file %s: %w", tmpName, err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return "", fmt.Errorf("chmod temporary chronicle file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return "", fmt.Errorf("rename chronicle file to %s: %w", targetPath, err)
	}
	cleanup = false
	return targetPath, nil
}

// EnsureFile ensures the Markdown file for one committed `world.chronicle`
// entity exists on disk, reconstructing it from ObjectStore with zero model
// calls when absent.
func (e *Exporter) EnsureFile(ctx context.Context, state *graph.EntityState) (bool, error) {
	if !e.Enabled() {
		return false, nil
	}
	meta, err := entryMetadataFromState(state)
	if err != nil {
		return false, err
	}
	targetPath, err := e.PathFor(meta.Sequence, meta.Title)
	if err != nil {
		return false, err
	}
	if _, statErr := os.Stat(targetPath); statErr == nil {
		return false, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, fmt.Errorf("stat chronicle file %s: %w", targetPath, statErr)
	}

	vignetteRef, err := content.ParseRef(meta.VignetteRef)
	if err != nil {
		return false, fmt.Errorf("parse chronicle %s vignette ref: %w", state.ID, err)
	}
	vignette, err := e.store.GetChronicleVignette(ctx, vignetteRef)
	if err != nil {
		return false, fmt.Errorf("load chronicle %s vignette: %w", state.ID, err)
	}
	meta.Title = vignette.Title
	meta.Summary = vignette.Summary
	meta.Prose = vignette.Prose
	if _, err := e.Write(meta); err != nil {
		return false, err
	}
	return true, nil
}

// ReconcileFiles walks committed `world.chronicle` entities and repairs any
// missing `<chronicle_dir>/<world_ns>/<04d-seq>-<slug>.md` files from
// ENTITY_STATES + ObjectStore with zero model calls.
func (e *Exporter) ReconcileFiles(ctx context.Context) (int, error) {
	if !e.Enabled() {
		return 0, nil
	}
	repaired := 0
	cursor := ""
	for {
		page, err := e.graph.EntitiesWithPrefix(ctx, e.chroniclePrefix, cursor, e.pageLimit)
		if err != nil {
			return repaired, fmt.Errorf("enumerate committed chronicle entities: %w", err)
		}
		for i := range page.Entities {
			wrote, ensureErr := e.EnsureFile(ctx, &page.Entities[i])
			if ensureErr != nil {
				return repaired, ensureErr
			}
			if wrote {
				repaired++
			}
		}
		if page.NextCursor == "" {
			return repaired, nil
		}
		cursor = page.NextCursor
	}
}

func entryMetadataFromState(state *graph.EntityState) (Entry, error) {
	if state == nil {
		return Entry{}, errors.New("chronicle state is nil")
	}
	kind, err := soleStringTriple(state, vocabulary.WorldEntityKind)
	if err != nil {
		return Entry{}, err
	}
	if kind != string(vocabulary.EntityKindChronicle) {
		return Entry{}, fmt.Errorf("entity %s has kind %q, want %q",
			state.ID, kind, vocabulary.EntityKindChronicle)
	}
	title, err := requiredStringTriple(state, vocabulary.WorldEntityName)
	if err != nil {
		return Entry{}, err
	}
	summary, err := requiredStringTriple(state, vocabulary.WorldEntityDescription)
	if err != nil {
		return Entry{}, err
	}
	seq, err := requiredInt64Triple(state, vocabulary.ChronicleEntrySequence)
	if err != nil {
		return Entry{}, err
	}
	levelRaw, err := requiredStringTriple(state, vocabulary.ChronicleSalienceLevel)
	if err != nil {
		return Entry{}, err
	}
	level, err := vocabulary.ParseSalienceLevel(levelRaw)
	if err != nil {
		return Entry{}, fmt.Errorf("entity %s: %w", state.ID, err)
	}
	markerRaw, err := requiredStringTriple(state, vocabulary.ChronicleSalienceMarker)
	if err != nil {
		return Entry{}, err
	}
	marker, err := vocabulary.ParseSalienceMarker(markerRaw)
	if err != nil {
		return Entry{}, fmt.Errorf("entity %s: %w", state.ID, err)
	}
	sceneID, err := requiredStringTriple(state, vocabulary.ChronicleSourceScene)
	if err != nil {
		return Entry{}, err
	}
	locationID, err := requiredStringTriple(state, vocabulary.ChronicleSourceLocation)
	if err != nil {
		return Entry{}, err
	}
	actors, err := allStringTriples(state, vocabulary.ChronicleSourceActor)
	if err != nil {
		return Entry{}, err
	}
	turnID, err := requiredStringTriple(state, vocabulary.ChronicleProvenanceTurnID)
	if err != nil {
		return Entry{}, err
	}
	vignetteRef, err := requiredStringTriple(state, vocabulary.ChronicleVignetteRef)
	if err != nil {
		return Entry{}, err
	}
	narrationRef, err := requiredStringTriple(state, vocabulary.ChronicleProvenanceNarrationRef)
	if err != nil {
		return Entry{}, err
	}
	verdictRef, err := requiredStringTriple(state, vocabulary.ChronicleProvenanceVerdictRef)
	if err != nil {
		return Entry{}, err
	}
	rollRef, err := soleStringTriple(state, vocabulary.ChronicleProvenanceRollRef)
	if err != nil {
		return Entry{}, err
	}
	effectsRef, err := soleStringTriple(state, vocabulary.ChronicleProvenanceEffectsRef)
	if err != nil {
		return Entry{}, err
	}

	return Entry{
		ChronicleID:    state.ID,
		TurnID:         turnID,
		Sequence:       seq,
		Title:          title,
		Summary:        summary,
		SalienceLevel:  level,
		SalienceMarker: marker,
		SceneID:        sceneID,
		LocationID:     locationID,
		ActorIDs:       sortedUniqueStrings(actors),
		VignetteRef:    vignetteRef,
		NarrationRef:   narrationRef,
		VerdictRef:     verdictRef,
		RollRef:        rollRef,
		EffectsRef:     effectsRef,
	}, nil
}

func soleStringTriple(state *graph.EntityState, pred vocabulary.Predicate) (string, error) {
	var value string
	count := 0
	for _, triple := range state.Triples {
		if triple.Predicate != pred.String() {
			continue
		}
		count++
		str, ok := triple.Object.(string)
		if !ok {
			return "", fmt.Errorf("entity %s predicate %s holds %T, want string", state.ID, pred, triple.Object)
		}
		value = str
	}
	if count > 1 {
		return "", fmt.Errorf("entity %s holds %d values for single-valued %s", state.ID, count, pred)
	}
	return value, nil
}

func requiredStringTriple(state *graph.EntityState, pred vocabulary.Predicate) (string, error) {
	val, err := soleStringTriple(state, pred)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("entity %s is missing required %s", state.ID, pred)
	}
	return val, nil
}

func allStringTriples(state *graph.EntityState, pred vocabulary.Predicate) ([]string, error) {
	var out []string
	for _, triple := range state.Triples {
		if triple.Predicate != pred.String() {
			continue
		}
		str, ok := triple.Object.(string)
		if !ok {
			return nil, fmt.Errorf("entity %s predicate %s holds %T, want string", state.ID, pred, triple.Object)
		}
		if str != "" {
			out = append(out, str)
		}
	}
	return out, nil
}

func requiredInt64Triple(state *graph.EntityState, pred vocabulary.Predicate) (int64, error) {
	var raw any
	count := 0
	for _, triple := range state.Triples {
		if triple.Predicate != pred.String() {
			continue
		}
		count++
		raw = triple.Object
	}
	if count == 0 {
		return 0, fmt.Errorf("entity %s is missing required %s", state.ID, pred)
	}
	if count > 1 {
		return 0, fmt.Errorf("entity %s holds %d values for single-valued %s", state.ID, count, pred)
	}
	switch v := raw.(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case float64:
		if math.Trunc(v) != v || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("entity %s predicate %s holds non-integer %v", state.ID, pred, v)
		}
		return int64(v), nil
	case json.Number:
		parsed, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("entity %s predicate %s: %w", state.ID, pred, err)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("entity %s predicate %s holds %T, want integer", state.ID, pred, raw)
	}
}

func sortedUniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	slices.Sort(out)
	return out
}
