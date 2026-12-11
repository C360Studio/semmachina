package world

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	enginepersona "github.com/c360studio/semmachina/internal/persona"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// PacksFile is the optional, versioned experience catalog.
const PacksFile = "packs.yaml"

// PackCatalog is the validated set of package-authored experience choices.
// File lists are package-relative, sorted, and safe to copy into a Plan.
type PackCatalog struct {
	Version                     int
	DefaultPersonaPack          string
	DefaultMechanicsPack        string
	PersonaPacks                map[string][]string
	MechanicsPacks              map[string][]string
	MechanicsSalienceThresholds map[string]vocabulary.SalienceThreshold
	MechanicsSalienceRules      map[string][]SalienceRule
	personaCoverage             map[string]personaRoleCoverage
}

type personaRoleCoverage uint8

const (
	coversAdjudicator personaRoleCoverage = 1 << iota
	coversNarrator
	coversChronicler
	requiredPersonaCoverage = coversAdjudicator | coversNarrator
)

type catalogWire struct {
	Version        int                          `yaml:"version"`
	Defaults       catalogDefaultsWire          `yaml:"defaults"`
	PersonaPacks   map[string]packWire          `yaml:"persona_packs"`
	MechanicsPacks map[string]mechanicsPackWire `yaml:"mechanics_packs"`
}

type catalogDefaultsWire struct {
	PersonaPack   string `yaml:"persona_pack"`
	MechanicsPack string `yaml:"mechanics_pack"`
}

type packWire struct {
	Files []string `yaml:"files"`
}

type mechanicsPackWire struct {
	Files             []string           `yaml:"files"`
	SalienceThreshold string             `yaml:"salience_threshold"`
	SalienceRules     []salienceRuleWire `yaml:"salience_rules"`
}

func loadCatalog(
	fsys fs.FS, legacyPersonaFiles []string,
) (PackCatalog, bool, error) {
	data, err := fs.ReadFile(fsys, PacksFile)
	if errors.Is(err, fs.ErrNotExist) {
		catalog := implicitCatalog(legacyPersonaFiles)
		coverage, coverageErr := personaCoverageForFiles(fsys, legacyPersonaFiles)
		if coverageErr != nil {
			return PackCatalog{}, false, coverageErr
		}
		catalog.personaCoverage = map[string]personaRoleCoverage{"default": coverage}
		return catalog, false, nil
	}
	if err != nil {
		return PackCatalog{}, false, fmt.Errorf("read %s: %w", PacksFile, err)
	}

	catalog, err := parseCatalog(fsys, data)
	if err != nil {
		return PackCatalog{}, true, err
	}
	return catalog, true, nil
}

func implicitCatalog(personaFiles []string) PackCatalog {
	personas := cloneStrings(personaFiles)
	sort.Strings(personas)
	return PackCatalog{
		Version:                     1,
		DefaultPersonaPack:          "default",
		DefaultMechanicsPack:        "default",
		PersonaPacks:                map[string][]string{"default": personas},
		MechanicsPacks:              map[string][]string{"default": {}},
		MechanicsSalienceThresholds: map[string]vocabulary.SalienceThreshold{"default": vocabulary.SalienceThresholdDisabled},
		MechanicsSalienceRules:      map[string][]SalienceRule{"default": nil},
	}
}

func parseCatalog(fsys fs.FS, data []byte) (PackCatalog, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	var wire catalogWire
	if err := decoder.Decode(&wire); err != nil {
		return PackCatalog{}, fmt.Errorf("%s: %w", PacksFile, err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("contains more than one YAML document")
		}
		return PackCatalog{}, fmt.Errorf("%s: %w", PacksFile, err)
	}
	if wire.Version != 1 {
		return PackCatalog{}, catalogError("version", fmt.Errorf("got %d, want 1", wire.Version))
	}
	if wire.Defaults.PersonaPack == "" {
		return PackCatalog{}, catalogError("defaults.persona_pack", errors.New("is required"))
	}
	if wire.Defaults.MechanicsPack == "" {
		return PackCatalog{}, catalogError("defaults.mechanics_pack", errors.New("is required"))
	}
	if wire.PersonaPacks == nil {
		return PackCatalog{}, catalogError("persona_packs", errors.New("is required"))
	}
	if wire.MechanicsPacks == nil {
		return PackCatalog{}, catalogError("mechanics_packs", errors.New("is required"))
	}

	personas, err := validatePacks(fsys, "persona_packs", PersonasDir, wire.PersonaPacks, false, checkPersonaRecord)
	if err != nil {
		return PackCatalog{}, err
	}
	mechanicsWireAsPacks := make(map[string]packWire, len(wire.MechanicsPacks))
	for name, mp := range wire.MechanicsPacks {
		mechanicsWireAsPacks[name] = packWire{Files: mp.Files}
	}
	mechanics, err := validatePacks(fsys, "mechanics_packs", RulesDir, mechanicsWireAsPacks, true, checkRuleFile)
	if err != nil {
		return PackCatalog{}, err
	}
	thresholds := make(map[string]vocabulary.SalienceThreshold, len(wire.MechanicsPacks))
	salienceRules := make(map[string][]SalienceRule, len(wire.MechanicsPacks))
	mechNames := make([]string, 0, len(wire.MechanicsPacks))
	for name := range wire.MechanicsPacks {
		mechNames = append(mechNames, name)
	}
	sort.Strings(mechNames)
	for _, name := range mechNames {
		mp := wire.MechanicsPacks[name]
		threshold := vocabulary.SalienceThresholdDisabled
		if mp.SalienceThreshold != "" {
			parsed, parseErr := vocabulary.ParseSalienceThreshold(mp.SalienceThreshold)
			if parseErr != nil {
				return PackCatalog{}, catalogError("mechanics_packs."+name+".salience_threshold", parseErr)
			}
			threshold = parsed
		}
		compiled, ruleErr := compileSalienceRules(name, mp.SalienceRules)
		if ruleErr != nil {
			return PackCatalog{}, ruleErr
		}
		thresholds[name] = threshold
		salienceRules[name] = compiled
	}
	if _, ok := personas[wire.Defaults.PersonaPack]; !ok {
		return PackCatalog{}, catalogError("defaults.persona_pack",
			fmt.Errorf("%q names no persona pack", wire.Defaults.PersonaPack))
	}
	if _, ok := mechanics[wire.Defaults.MechanicsPack]; !ok {
		return PackCatalog{}, catalogError("defaults.mechanics_pack",
			fmt.Errorf("%q names no mechanics pack", wire.Defaults.MechanicsPack))
	}
	personaCoverage := make(map[string]personaRoleCoverage, len(personas))
	anyCoversChronicler := false
	for name, files := range personas {
		coverage, err := personaCoverageForFiles(fsys, files)
		if err != nil {
			return PackCatalog{}, err
		}
		personaCoverage[name] = coverage
		if coverage&coversChronicler != 0 {
			anyCoversChronicler = true
		}
	}
	for _, name := range mechNames {
		if thresholds[name].Enabled() && !anyCoversChronicler {
			return PackCatalog{}, catalogError("mechanics_packs."+name+".salience_threshold",
				fmt.Errorf("mechanics pack %q enables salience_threshold %q, but no persona_packs entry covers role %q",
					name, thresholds[name], enginepersona.RoleChronicler))
		}
	}
	if defaultThreshold := thresholds[wire.Defaults.MechanicsPack]; defaultThreshold.Enabled() {
		if err := validatePersonaCoverage(
			wire.Defaults.PersonaPack, personaCoverage[wire.Defaults.PersonaPack], defaultThreshold,
		); err != nil {
			return PackCatalog{}, catalogError("defaults.persona_pack", err)
		}
	}

	return PackCatalog{
		Version:                     1,
		DefaultPersonaPack:          wire.Defaults.PersonaPack,
		DefaultMechanicsPack:        wire.Defaults.MechanicsPack,
		PersonaPacks:                personas,
		MechanicsPacks:              mechanics,
		MechanicsSalienceThresholds: thresholds,
		MechanicsSalienceRules:      salienceRules,
		personaCoverage:             personaCoverage,
	}, nil
}

func validatePacks(
	fsys fs.FS,
	field, dir string,
	packs map[string]packWire,
	emptyAllowed bool,
	check func([]byte) error,
) (map[string][]string, error) {
	out := make(map[string][]string, len(packs))
	names := make([]string, 0, len(packs))
	for name := range packs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		pack := packs[name]
		if err := vocabulary.ValidateIDSegment(name); err != nil {
			return nil, catalogError(field, fmt.Errorf("pack name %q: %w", name, err))
		}
		if pack.Files == nil {
			return nil, catalogError(field+"."+name+".files", errors.New("is required"))
		}
		if len(pack.Files) == 0 && !emptyAllowed {
			return nil, catalogError(field+"."+name+".files", errors.New("persona pack is empty"))
		}

		seen := make(map[string]bool, len(pack.Files))
		files := make([]string, 0, len(pack.Files))
		for _, file := range pack.Files {
			if err := validatePackPath(file, dir); err != nil {
				return nil, catalogError(field+"."+name+".files", err)
			}
			if seen[file] {
				return nil, catalogError(field+"."+name+".files",
					fmt.Errorf("duplicate file %q", file))
			}
			seen[file] = true
			data, err := fs.ReadFile(fsys, file)
			if err != nil {
				return nil, catalogError(field+"."+name+".files", fmt.Errorf("read %q: %w", file, err))
			}
			if err := check(data); err != nil {
				return nil, catalogError(field+"."+name+".files", fmt.Errorf("%s: %w", file, err))
			}
			files = append(files, file)
		}
		sort.Strings(files)
		out[name] = files
	}
	return out, nil
}

func validatePackPath(file, dir string) error {
	if file == "" {
		return errors.New("file path is empty")
	}
	if !fs.ValidPath(file) || path.Clean(file) != file {
		return fmt.Errorf("file path %q is not a clean package-relative path", file)
	}
	if !strings.HasPrefix(file, dir+"/") {
		return fmt.Errorf("file path %q must remain below %s/", file, dir)
	}
	if path.Ext(file) != ".json" {
		return fmt.Errorf("file path %q must have the .json extension", file)
	}
	return nil
}

func catalogError(field string, err error) error {
	return &FieldError{File: PacksFile, Field: field, Err: err}
}

func catalogFiles(packs map[string][]string) []string {
	seen := make(map[string]bool)
	for _, files := range packs {
		for _, file := range files {
			seen[file] = true
		}
	}
	files := make([]string, 0, len(seen))
	for file := range seen {
		files = append(files, file)
	}
	sort.Strings(files)
	return files
}

func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	return append(make([]string, 0, len(in)), in...)
}

func clonePackCatalog(in PackCatalog) PackCatalog {
	out := PackCatalog{
		Version:              in.Version,
		DefaultPersonaPack:   in.DefaultPersonaPack,
		DefaultMechanicsPack: in.DefaultMechanicsPack,
	}
	if in.PersonaPacks != nil {
		out.PersonaPacks = make(map[string][]string, len(in.PersonaPacks))
		for name, files := range in.PersonaPacks {
			out.PersonaPacks[name] = cloneStrings(files)
		}
	}
	if in.MechanicsPacks != nil {
		out.MechanicsPacks = make(map[string][]string, len(in.MechanicsPacks))
		for name, files := range in.MechanicsPacks {
			out.MechanicsPacks[name] = cloneStrings(files)
		}
	}
	if in.MechanicsSalienceThresholds != nil {
		out.MechanicsSalienceThresholds = make(map[string]vocabulary.SalienceThreshold, len(in.MechanicsSalienceThresholds))
		for name, th := range in.MechanicsSalienceThresholds {
			out.MechanicsSalienceThresholds[name] = th
		}
	}
	if in.MechanicsSalienceRules != nil {
		out.MechanicsSalienceRules = make(map[string][]SalienceRule, len(in.MechanicsSalienceRules))
		for name, rules := range in.MechanicsSalienceRules {
			out.MechanicsSalienceRules[name] = cloneSalienceRules(rules)
		}
	}
	if in.personaCoverage != nil {
		out.personaCoverage = make(map[string]personaRoleCoverage, len(in.personaCoverage))
		for name, coverage := range in.personaCoverage {
			out.personaCoverage[name] = coverage
		}
	}
	return out
}

func isZeroCatalog(catalog PackCatalog) bool {
	return catalog.Version == 0 &&
		catalog.DefaultPersonaPack == "" &&
		catalog.DefaultMechanicsPack == "" &&
		catalog.PersonaPacks == nil &&
		catalog.MechanicsPacks == nil &&
		catalog.MechanicsSalienceThresholds == nil &&
		catalog.MechanicsSalienceRules == nil &&
		catalog.personaCoverage == nil
}

func personaCoverageForFiles(fsys fs.FS, files []string) (personaRoleCoverage, error) {
	var coverage personaRoleCoverage
	for _, file := range files {
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return 0, fmt.Errorf("%s: read persona roles from %s: %w", PacksFile, file, err)
		}
		record, err := DecodePersonaRecord(data)
		if err != nil {
			return 0, fmt.Errorf("%s: decode persona roles from %s: %w", PacksFile, file, err)
		}
		coverage |= personaCoverageForRecords([]enginepersona.Record{*record})
	}
	return coverage, nil
}

func personaCoverageForRecords(records []enginepersona.Record) personaRoleCoverage {
	var coverage personaRoleCoverage
	for _, record := range records {
		for _, role := range record.Roles {
			switch enginepersona.Role(role) {
			case enginepersona.RoleAdjudicator:
				coverage |= coversAdjudicator
			case enginepersona.RoleNarrator:
				coverage |= coversNarrator
			case enginepersona.RoleChronicler:
				coverage |= coversChronicler
			}
		}
	}
	return coverage
}

// ValidatePersonaRoleCoverage rechecks that construction-bound persona values
// collectively serve both core engine-required roles.
func ValidatePersonaRoleCoverage(pack string, records []enginepersona.Record) error {
	return validatePersonaCoverage(pack, personaCoverageForRecords(records), vocabulary.SalienceThresholdDisabled)
}

// ValidatePersonaRoleCoverageForThreshold rechecks that construction-bound
// persona values serve adjudicator, narrator, and (when threshold is active)
// chronicler.
func ValidatePersonaRoleCoverageForThreshold(
	pack string, threshold vocabulary.SalienceThreshold, records []enginepersona.Record,
) error {
	return validatePersonaCoverage(pack, personaCoverageForRecords(records), threshold)
}

func validatePersonaCoverage(
	pack string, coverage personaRoleCoverage, threshold vocabulary.SalienceThreshold,
) error {
	var missing []string
	if coverage&coversAdjudicator == 0 {
		missing = append(missing, string(enginepersona.RoleAdjudicator))
	}
	if coverage&coversNarrator == 0 {
		missing = append(missing, string(enginepersona.RoleNarrator))
	}
	if threshold.Enabled() && coverage&coversChronicler == 0 {
		missing = append(missing, string(enginepersona.RoleChronicler))
	}
	if len(missing) != 0 {
		return fmt.Errorf(
			"instance experience persona pack %q is missing required role(s): %s",
			pack, strings.Join(missing, ", "))
	}
	return nil
}

func (p *Package) resolveExperience(selection ExperienceSelection) (ResolvedExperience, error) {
	var catalog PackCatalog
	switch {
	case p.validatedCatalog != nil:
		catalog = *p.validatedCatalog
	case isZeroCatalog(p.Catalog):
		// Package values constructed directly by tests and trusted callers retain
		// the same legacy fallback as packages loaded without packs.yaml.
		catalog = implicitCatalog(p.PersonaFiles)
	default:
		return ResolvedExperience{}, errors.New(
			"package experience catalog was not validated by LoadPackage")
	}

	personaPack := selection.PersonaPack
	if personaPack == "" {
		personaPack = catalog.DefaultPersonaPack
	}
	mechanicsPack := selection.MechanicsPack
	if mechanicsPack == "" {
		mechanicsPack = catalog.DefaultMechanicsPack
	}

	personaFiles, ok := catalog.PersonaPacks[personaPack]
	if !ok {
		return ResolvedExperience{}, fmt.Errorf("instance experience persona pack %q is not declared by %s",
			personaPack, PacksFile)
	}
	mechanicsFiles, ok := catalog.MechanicsPacks[mechanicsPack]
	if !ok {
		return ResolvedExperience{}, fmt.Errorf("instance experience mechanics pack %q is not declared by %s",
			mechanicsPack, PacksFile)
	}
	threshold := vocabulary.SalienceThresholdDisabled
	if th, hasThreshold := catalog.MechanicsSalienceThresholds[mechanicsPack]; hasThreshold && th != "" {
		threshold = th
	}
	if coverage, known := catalog.personaCoverage[personaPack]; known {
		if err := validatePersonaCoverage(personaPack, coverage, threshold); err != nil {
			return ResolvedExperience{}, fmt.Errorf("%s: %w", PacksFile, err)
		}
	}

	personas := cloneStrings(personaFiles)
	mechanics := cloneStrings(mechanicsFiles)
	sort.Strings(personas)
	sort.Strings(mechanics)
	return ResolvedExperience{
		PersonaPack:       personaPack,
		MechanicsPack:     mechanicsPack,
		PersonaFiles:      personas,
		MechanicsFiles:    mechanics,
		SalienceThreshold: threshold,
		SalienceRules:     cloneSalienceRules(catalog.MechanicsSalienceRules[mechanicsPack]),
	}, nil
}
