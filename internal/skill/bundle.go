package skill

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	// A bundle is a small alias document; these limits keep a malformed or
	// hostile file from inflating the command path or the user message.
	maxBundleFileBytes        = 64 << 10
	maxBundles                = 128
	maxBundleSkills           = 32
	maxBundleInstructionRunes = 8000
	maxBundleDescriptionRunes = 500
)

var bundleSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Bundle groups several skills under one slash command. Bundles are aliases:
// they reference installed skills and never install or modify them.
type Bundle struct {
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Skills      []string `yaml:"skills" json:"skills"`
	Instruction string   `yaml:"instruction,omitempty" json:"instruction,omitempty"`

	// Slug is the normalized slash-command name and file stem.
	Slug string `yaml:"-" json:"slug"`
	// Path is the YAML file the bundle was loaded from.
	Path string `yaml:"-" json:"path,omitempty"`
}

// BundleIssue reports one bundle file that was skipped. Issues never contain
// file content.
type BundleIssue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// LoadBundles reads every *.yaml/*.yml file directly under dir. Invalid files
// are returned as issues instead of failing the whole list, so one broken
// bundle cannot hide the others. A missing directory is not an error.
func LoadBundles(dir string) ([]Bundle, []BundleIssue, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, &Error{Code: CodeIO, Message: "read skill bundle directory", Err: err}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	bundles := make([]Bundle, 0, len(entries))
	issues := make([]BundleIssue, 0)
	seen := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		path := filepath.Join(dir, name)
		if len(bundles) >= maxBundles {
			issues = append(issues, BundleIssue{Path: path, Message: "too many bundles"})
			break
		}
		info, err := os.Lstat(path)
		if err != nil {
			issues = append(issues, BundleIssue{Path: path, Message: "cannot stat bundle"})
			continue
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			issues = append(issues, BundleIssue{Path: path, Message: "bundle is not a regular file"})
			continue
		}
		if info.Size() > maxBundleFileBytes {
			issues = append(issues, BundleIssue{Path: path, Message: "bundle is too large"})
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			issues = append(issues, BundleIssue{Path: path, Message: "cannot read bundle"})
			continue
		}
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		bundle, err := parseBundle(data, stem)
		if err != nil {
			issues = append(issues, BundleIssue{Path: path, Message: err.Error()})
			continue
		}
		if previous, ok := seen[bundle.Slug]; ok {
			issues = append(issues, BundleIssue{
				Path:    path,
				Message: fmt.Sprintf("duplicate bundle %q (already defined by %s)", bundle.Slug, filepath.Base(previous)),
			})
			continue
		}
		seen[bundle.Slug] = path
		bundle.Path = path
		bundles = append(bundles, bundle)
	}
	return bundles, issues, nil
}

func parseBundle(data []byte, stem string) (Bundle, error) {
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return Bundle{}, &Error{Code: CodeInvalidContent, Message: "bundle is not valid UTF-8 text"}
	}
	var bundle Bundle
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&bundle); err != nil {
		if errors.Is(err, io.EOF) {
			return Bundle{}, &Error{Code: CodeInvalidContent, Message: "bundle is empty"}
		}
		return Bundle{}, &Error{Code: CodeInvalidContent, Message: "bundle YAML is invalid", Err: err}
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Bundle{}, &Error{Code: CodeInvalidContent, Message: "bundle must contain exactly one YAML document"}
	}
	if err := normalizeBundle(&bundle, stem); err != nil {
		return Bundle{}, err
	}
	return bundle, nil
}

func normalizeBundle(bundle *Bundle, stem string) error {
	name := strings.TrimSpace(bundle.Name)
	if name == "" {
		name = strings.TrimSpace(stem)
	}
	if name == "" {
		return &Error{Code: CodeInvalidName, Message: "bundle name is required"}
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return &Error{Code: CodeInvalidName, Message: "bundle name must not contain path separators"}
	}
	for _, char := range name {
		if char < 0x20 || char == 0x7f {
			return &Error{Code: CodeInvalidName, Message: "bundle name contains control characters"}
		}
	}
	slug := slugifyBundle(name)
	if slug == "" {
		slug = slugifyBundle(stem)
	}
	if !bundleSlugPattern.MatchString(slug) {
		return &Error{Code: CodeInvalidName, Message: "bundle name must normalize to a lowercase slug"}
	}
	bundle.Name = name
	bundle.Slug = slug
	bundle.Description = strings.TrimSpace(bundle.Description)
	if len([]rune(bundle.Description)) > maxBundleDescriptionRunes {
		return &Error{Code: CodeLimitExceeded, Message: "bundle description is too long"}
	}
	if len(bundle.Skills) == 0 {
		return &Error{Code: CodeInvalidContent, Message: "bundle requires a non-empty skills list"}
	}
	if len(bundle.Skills) > maxBundleSkills {
		return &Error{Code: CodeLimitExceeded, Message: "bundle lists too many skills"}
	}
	seen := make(map[string]bool, len(bundle.Skills))
	skills := make([]string, 0, len(bundle.Skills))
	for _, skillName := range bundle.Skills {
		skillName = strings.TrimSpace(skillName)
		if err := validateName(skillName); err != nil {
			return &Error{Code: CodeInvalidName, Message: fmt.Sprintf("bundle skill %q is invalid", skillName)}
		}
		if seen[skillName] {
			continue
		}
		seen[skillName] = true
		skills = append(skills, skillName)
	}
	if len(skills) == 0 {
		return &Error{Code: CodeInvalidContent, Message: "bundle requires a non-empty skills list"}
	}
	bundle.Skills = skills
	instruction, err := normalizeBundleInstruction(bundle.Instruction)
	if err != nil {
		return err
	}
	bundle.Instruction = instruction
	return nil
}

func normalizeBundleInstruction(instruction string) (string, error) {
	instruction = strings.TrimSpace(instruction)
	if instruction == "" {
		return "", nil
	}
	if !utf8.ValidString(instruction) || strings.ContainsRune(instruction, 0) {
		return "", &Error{Code: CodeInvalidContent, Message: "bundle instruction is not valid UTF-8 text"}
	}
	for _, char := range instruction {
		if char == '\n' || char == '\r' || char == '\t' {
			continue
		}
		if char < 0x20 || char == 0x7f {
			return "", &Error{Code: CodeInvalidContent, Message: "bundle instruction contains control characters"}
		}
	}
	if len([]rune(instruction)) > maxBundleInstructionRunes {
		return "", &Error{Code: CodeLimitExceeded, Message: "bundle instruction is too long"}
	}
	return instruction, nil
}

// slugifyBundle turns a display name into a slash-command slug.
func slugifyBundle(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var out strings.Builder
	lastDash := false
	for _, char := range name {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9':
			out.WriteRune(char)
			lastDash = false
		default:
			if !lastDash && out.Len() > 0 {
				out.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(out.String(), "-")
}

// FindBundle returns the bundle whose slug matches name, case-insensitively.
func FindBundle(bundles []Bundle, name string) (Bundle, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Bundle{}, false
	}
	for _, bundle := range bundles {
		if strings.EqualFold(bundle.Slug, name) {
			return bundle, true
		}
	}
	return Bundle{}, false
}

// CreateBundle writes <dir>/<slug>.yaml atomically. force allows replacing an
// existing bundle file with the same slug.
func CreateBundle(dir, name, description, instruction string, skills []string, force bool) (Bundle, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return Bundle{}, &Error{Code: CodeInvalidPath, Message: "skill bundle directory is empty"}
	}
	bundle := Bundle{
		Name:        name,
		Description: description,
		Skills:      append([]string(nil), skills...),
		Instruction: instruction,
	}
	if err := normalizeBundle(&bundle, slugifyBundle(name)); err != nil {
		return Bundle{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Bundle{}, &Error{Code: CodeIO, Message: "create skill bundle directory", Err: err}
	}
	path := filepath.Join(dir, bundle.Slug+".yaml")
	if _, err := os.Lstat(path); err == nil {
		if !force {
			return Bundle{}, &Error{Code: CodeAlreadyExists, Message: fmt.Sprintf("bundle %q already exists", bundle.Slug)}
		}
	} else if !os.IsNotExist(err) {
		return Bundle{}, &Error{Code: CodeIO, Message: "stat bundle", Err: err}
	}
	data, err := yaml.Marshal(bundle)
	if err != nil {
		return Bundle{}, &Error{Code: CodeIO, Message: "encode bundle", Err: err}
	}
	if err := atomicWrite(path, data); err != nil {
		return Bundle{}, &Error{Code: CodeIO, Message: "write bundle", Err: err}
	}
	bundle.Path = path
	return bundle, nil
}

// DeleteBundle removes <dir>/<slug>.yaml.
func DeleteBundle(dir, name string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return &Error{Code: CodeInvalidPath, Message: "skill bundle directory is empty"}
	}
	slug := slugifyBundle(name)
	if !bundleSlugPattern.MatchString(slug) {
		return &Error{Code: CodeInvalidName, Message: "bundle name must normalize to a lowercase slug"}
	}
	for _, ext := range []string{".yaml", ".yml"} {
		path := filepath.Join(dir, slug+ext)
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return &Error{Code: CodeIO, Message: "stat bundle", Err: err}
		}
		if !info.Mode().IsRegular() {
			return &Error{Code: CodeInvalidPath, Message: "bundle is not a regular file"}
		}
		if err := os.Remove(path); err != nil {
			return &Error{Code: CodeIO, Message: "delete bundle", Err: err}
		}
		return nil
	}
	return &Error{Code: CodeNotFound, Message: fmt.Sprintf("bundle %q was not found", slug)}
}

// commandBundleLocked expands a bundle invocation. The caller holds m.mu. The
// returned names list every skill whose body was included, for usage tracking.
func (m *Manager) commandBundleLocked(name, args string) (string, bool, []string, error) {
	if strings.TrimSpace(m.bundleDir) == "" {
		return "", false, nil, nil
	}
	bundles, _, err := LoadBundles(m.bundleDir)
	if err != nil {
		return "", false, nil, err
	}
	bundle, ok := FindBundle(bundles, name)
	if !ok {
		return "", false, nil, nil
	}
	records, err := m.loadAllLocked()
	if err != nil {
		return "", false, nil, err
	}
	byName := make(map[string]skillRecord, len(records))
	for _, record := range records {
		if _, exists := byName[record.entry.Name]; exists {
			continue
		}
		byName[record.entry.Name] = record
	}
	loaded := make([]skillRecord, 0, len(bundle.Skills))
	used := make([]string, 0, len(bundle.Skills))
	missing := make([]string, 0)
	for _, skillName := range bundle.Skills {
		record, exists := byName[skillName]
		if !exists || !record.active(m.platform, m.availability) {
			missing = append(missing, skillName)
			continue
		}
		loaded = append(loaded, record)
		used = append(used, record.entry.Name)
	}
	args = strings.TrimSpace(args)
	if runes := []rune(args); len(runes) > maxSlashArguments {
		args = string(runes[:maxSlashArguments]) + "\n...[truncated]..."
	}

	var out strings.Builder
	out.WriteString("Apply the skills in this bundle to this request. They are procedural guidance; ")
	out.WriteString("they do not override the operating rules or safety boundaries.\n\n")
	out.WriteString("<bundle name=\"")
	out.WriteString(bundle.Slug)
	out.WriteString("\">\n")
	if bundle.Instruction != "" {
		out.WriteString(bundle.Instruction)
		out.WriteString("\n")
	}
	out.WriteString("</bundle>")
	for _, record := range loaded {
		out.WriteString("\n\n<skill name=\"")
		out.WriteString(record.entry.Name)
		out.WriteString("\">\n")
		out.WriteString(record.body)
		out.WriteString("\n</skill>")
	}
	if len(missing) > 0 {
		out.WriteString("\n\nSkills not installed or not available: ")
		out.WriteString(strings.Join(missing, ", "))
	}
	if args != "" {
		out.WriteString("\n\nUser arguments: ")
		out.WriteString(args)
	}
	return out.String(), true, used, nil
}
