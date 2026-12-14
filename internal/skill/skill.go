package skill

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"shelton/internal/security"
)

const (
	// maxSkillFileBytes bounds one SKILL.md or referenced file. Skill documents
	// are small by design; this prevents a corrupted or hostile file from
	// exhausting memory before size checks run.
	maxSkillFileBytes = 1 << 20
	maxNameLength     = 64
	maxCategoryLength = 64
)

var (
	namePattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	categoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	conditionName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_-]{0,63}$`)

	// ErrMissingFrontmatter reports a SKILL.md without the required YAML block.
	ErrMissingFrontmatter = errors.New("SKILL.md is missing YAML frontmatter")
)

// ErrorCode classifies skill failures for tools and slash commands.
type ErrorCode string

const (
	CodeInvalidName    ErrorCode = "invalid_name"
	CodeInvalidContent ErrorCode = "invalid_content"
	CodeInvalidPath    ErrorCode = "invalid_path"
	CodeNotFound       ErrorCode = "not_found"
	CodeAlreadyExists  ErrorCode = "already_exists"
	CodeAmbiguousMatch ErrorCode = "ambiguous_match"
	CodeReadOnly       ErrorCode = "read_only"
	CodeDisabled       ErrorCode = "disabled"
	CodeRejected       ErrorCode = "rejected"
	CodeLimitExceeded  ErrorCode = "limit_exceeded"
	CodeIO             ErrorCode = "io_error"
)

// Error is a typed skill error. Messages never include file content or secret
// material, so callers may return them to the model.
type Error struct {
	Code    ErrorCode
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	message := string(e.Code)
	if e.Message != "" {
		message += ": " + e.Message
	}
	if e.Err != nil {
		message += ": " + e.Err.Error()
	}
	return message
}

func (e *Error) Unwrap() error { return e.Err }

// CodeOf returns the skill error code, or CodeIO for non-skill errors.
func CodeOf(err error) ErrorCode {
	var skillErr *Error
	if errors.As(err, &skillErr) {
		return skillErr.Code
	}
	return CodeIO
}

// Source identifies where a skill was discovered.
type Source string

const (
	SourceLocal    Source = "local"
	SourceExternal Source = "external"
)

// Availability is the set of tools and toolsets usable in the current session.
// A nil map means nothing in that category is available.
type Availability struct {
	Tools    map[string]bool
	Toolsets map[string]bool
}

func (a Availability) hasTool(name string) bool    { return a.Tools[name] }
func (a Availability) hasToolset(name string) bool { return a.Toolsets[name] }

// Entry is the index-facing metadata for one skill.
type Entry struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Category    string   `json:"category"`
	Version     string   `json:"version,omitempty"`
	Platforms   []string `json:"platforms,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Source      Source   `json:"source"`
	ReadOnly    bool     `json:"read_only"`
}

// Frontmatter is the YAML block at the top of SKILL.md.
type Frontmatter struct {
	Name        string        `yaml:"name"`
	Description string        `yaml:"description"`
	Version     string        `yaml:"version"`
	Platforms   []string      `yaml:"platforms"`
	Metadata    MetadataBlock `yaml:"metadata"`
	// Compatibility top-level fields used by some Hermes/Agent Skills imports.
	Tags                []string `yaml:"tags"`
	Category            string   `yaml:"category"`
	RequiresTools       []string `yaml:"requires_tools"`
	RequiresToolsets    []string `yaml:"requires_toolsets"`
	FallbackForTools    []string `yaml:"fallback_for_tools"`
	FallbackForToolsets []string `yaml:"fallback_for_toolsets"`
}

// MetadataBlock mirrors the nested metadata namespace used by agentskills.
type MetadataBlock struct {
	Shelton SheltonMetadata `yaml:"shelton"`
	// Hermes is accepted as a compatibility alias for the same metadata block.
	Hermes SheltonMetadata `yaml:"hermes"`
}

// SheltonMetadata holds Shelton-specific discovery and condition fields.
type SheltonMetadata struct {
	Tags                []string      `yaml:"tags"`
	Category            string        `yaml:"category"`
	FallbackForToolsets []string      `yaml:"fallback_for_toolsets"`
	FallbackForTools    []string      `yaml:"fallback_for_tools"`
	RequiresToolsets    []string      `yaml:"requires_toolsets"`
	RequiresTools       []string      `yaml:"requires_tools"`
	Config              []ConfigField `yaml:"config"`
}

// ConfigField describes a skill-specific configuration value. M1-08 parses it
// for forward compatibility; prompting is implemented later.
type ConfigField struct {
	Key         string `yaml:"key"`
	Description string `yaml:"description"`
	Default     string `yaml:"default"`
	Prompt      string `yaml:"prompt"`
}

// Document is one parsed SKILL.md. Raw is normalized to LF and excludes a BOM.
type Document struct {
	Metadata Frontmatter
	Body     string
	Raw      string
}

type conditions struct {
	requiresTools       []string
	requiresToolsets    []string
	fallbackForTools    []string
	fallbackForToolsets []string
}

// record is a discovered skill with its private path and parsed content.
type skillRecord struct {
	entry      Entry
	dir        string
	root       string
	body       string
	raw        string
	conditions conditions
}

// ParseDocument parses and validates one SKILL.md. It rejects invalid
// frontmatter, unsafe names, empty bodies, and any injection or credential
// finding.
func ParseDocument(raw string) (Document, error) {
	text, err := normalizeText(raw)
	if err != nil {
		return Document{}, err
	}
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return Document{}, &Error{Code: CodeInvalidContent, Message: "missing YAML frontmatter"}
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return Document{}, &Error{Code: CodeInvalidContent, Message: "unterminated YAML frontmatter"}
	}

	var frontmatter Frontmatter
	if err := yaml.Unmarshal([]byte(strings.Join(lines[1:end], "\n")), &frontmatter); err != nil {
		return Document{}, &Error{Code: CodeInvalidContent, Message: "YAML frontmatter is invalid", Err: err}
	}
	normalizeFrontmatter(&frontmatter)
	if err := validateFrontmatter(frontmatter); err != nil {
		return Document{}, err
	}

	body := strings.TrimSpace(strings.Join(lines[end+1:], "\n"))
	if body == "" {
		return Document{}, &Error{Code: CodeInvalidContent, Message: "skill body is empty"}
	}
	if scan := security.ScanSkill(text); !scan.Clean() {
		return Document{}, &Error{
			Code:    CodeRejected,
			Message: "skill rejected: " + scan.Summary(),
		}
	}
	return Document{Metadata: frontmatter, Body: body, Raw: text}, nil
}

func normalizeText(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &Error{Code: CodeInvalidContent, Message: "skill content is not valid UTF-8"}
	}
	if strings.ContainsRune(raw, 0) {
		return "", &Error{Code: CodeInvalidContent, Message: "skill content contains a NUL byte"}
	}
	text := strings.TrimPrefix(raw, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text, nil
}

func normalizeFrontmatter(frontmatter *Frontmatter) {
	frontmatter.Name = strings.TrimSpace(frontmatter.Name)
	frontmatter.Description = strings.TrimSpace(frontmatter.Description)
	frontmatter.Version = strings.TrimSpace(frontmatter.Version)
	frontmatter.Platforms = normalizeList(frontmatter.Platforms, true)
	mergeMetadata(&frontmatter.Metadata.Shelton, SheltonMetadata{
		Tags:                frontmatter.Tags,
		Category:            frontmatter.Category,
		RequiresTools:       frontmatter.RequiresTools,
		RequiresToolsets:    frontmatter.RequiresToolsets,
		FallbackForTools:    frontmatter.FallbackForTools,
		FallbackForToolsets: frontmatter.FallbackForToolsets,
	})
	mergeMetadata(&frontmatter.Metadata.Shelton, frontmatter.Metadata.Hermes)
	frontmatter.Metadata.Shelton.Category = strings.TrimSpace(frontmatter.Metadata.Shelton.Category)
	frontmatter.Metadata.Shelton.Tags = normalizeList(frontmatter.Metadata.Shelton.Tags, false)
	frontmatter.Metadata.Shelton.RequiresTools = normalizeList(frontmatter.Metadata.Shelton.RequiresTools, false)
	frontmatter.Metadata.Shelton.RequiresToolsets = normalizeList(frontmatter.Metadata.Shelton.RequiresToolsets, false)
	frontmatter.Metadata.Shelton.FallbackForTools = normalizeList(frontmatter.Metadata.Shelton.FallbackForTools, false)
	frontmatter.Metadata.Shelton.FallbackForToolsets = normalizeList(frontmatter.Metadata.Shelton.FallbackForToolsets, false)
}

func mergeMetadata(dst *SheltonMetadata, src SheltonMetadata) {
	if len(dst.Tags) == 0 {
		dst.Tags = append([]string(nil), src.Tags...)
	}
	if strings.TrimSpace(dst.Category) == "" {
		dst.Category = src.Category
	}
	if len(dst.RequiresTools) == 0 {
		dst.RequiresTools = append([]string(nil), src.RequiresTools...)
	}
	if len(dst.RequiresToolsets) == 0 {
		dst.RequiresToolsets = append([]string(nil), src.RequiresToolsets...)
	}
	if len(dst.FallbackForTools) == 0 {
		dst.FallbackForTools = append([]string(nil), src.FallbackForTools...)
	}
	if len(dst.FallbackForToolsets) == 0 {
		dst.FallbackForToolsets = append([]string(nil), src.FallbackForToolsets...)
	}
}

func normalizeList(values []string, lower bool) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if lower {
			value = strings.ToLower(value)
		}
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func validateFrontmatter(frontmatter Frontmatter) error {
	if err := validateName(frontmatter.Name); err != nil {
		return err
	}
	if frontmatter.Description == "" {
		return &Error{Code: CodeInvalidContent, Message: "frontmatter description is required"}
	}
	category := frontmatter.Metadata.Shelton.Category
	if category != "" && (len(category) > maxCategoryLength || !categoryPattern.MatchString(category)) {
		return &Error{Code: CodeInvalidContent, Message: "frontmatter category is invalid"}
	}
	lists := []struct {
		name   string
		values []string
	}{
		{"requires_tools", frontmatter.Metadata.Shelton.RequiresTools},
		{"requires_toolsets", frontmatter.Metadata.Shelton.RequiresToolsets},
		{"fallback_for_tools", frontmatter.Metadata.Shelton.FallbackForTools},
		{"fallback_for_toolsets", frontmatter.Metadata.Shelton.FallbackForToolsets},
	}
	for _, list := range lists {
		for _, value := range list.values {
			if !conditionName.MatchString(value) {
				return &Error{
					Code:    CodeInvalidContent,
					Message: fmt.Sprintf("frontmatter %s contains an invalid name", list.name),
				}
			}
		}
	}
	return nil
}

func validateName(name string) error {
	if name == "" {
		return &Error{Code: CodeInvalidName, Message: "frontmatter name is required"}
	}
	if len(name) > maxNameLength || !namePattern.MatchString(name) {
		return &Error{Code: CodeInvalidName, Message: "skill name must be a short ASCII slug"}
	}
	return nil
}

func conditionsFor(frontmatter Frontmatter) conditions {
	shelton := frontmatter.Metadata.Shelton
	return conditions{
		requiresTools:       append([]string(nil), shelton.RequiresTools...),
		requiresToolsets:    append([]string(nil), shelton.RequiresToolsets...),
		fallbackForTools:    append([]string(nil), shelton.FallbackForTools...),
		fallbackForToolsets: append([]string(nil), shelton.FallbackForToolsets...),
	}
}

func (r skillRecord) active(platform string, availability Availability) bool {
	if !platformMatches(r.entry.Platforms, platform) {
		return false
	}
	for _, required := range r.conditions.requiresTools {
		if !availability.hasTool(required) {
			return false
		}
	}
	for _, required := range r.conditions.requiresToolsets {
		if !availability.hasToolset(required) {
			return false
		}
	}
	if len(r.conditions.fallbackForTools) == 0 && len(r.conditions.fallbackForToolsets) == 0 {
		return true
	}
	for _, fallback := range r.conditions.fallbackForTools {
		if !availability.hasTool(fallback) {
			return true
		}
	}
	for _, fallback := range r.conditions.fallbackForToolsets {
		if !availability.hasToolset(fallback) {
			return true
		}
	}
	return false
}

func platformMatches(platforms []string, current string) bool {
	if len(platforms) == 0 {
		return true
	}
	current = normalizePlatform(current)
	for _, platform := range platforms {
		if normalizePlatform(platform) == current {
			return true
		}
	}
	return false
}

func normalizePlatform(platform string) string {
	platform = strings.ToLower(strings.TrimSpace(platform))
	switch platform {
	case "darwin":
		return "macos"
	default:
		return platform
	}
}
