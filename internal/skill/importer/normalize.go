// Package importer normalizes external skill formats (Hermes and Claude Code)
// into the canonical Shelton SKILL.md schema before the core parser sees them.
package importer

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"shelton/internal/security"
)

type Format string

const (
	FormatCanonical Format = "canonical"
	FormatHermes    Format = "hermes"
	FormatClaude    Format = "claude"
)

type Normalized struct {
	Format        Format
	CanonicalRaw  []byte
	Warnings      []string
	IgnoredFields []string
}

type metadataCompat struct {
	Category            string   `yaml:"category"`
	Tags                []string `yaml:"tags"`
	RequiresTools       []string `yaml:"requires_tools"`
	RequiresToolsets    []string `yaml:"requires_toolsets"`
	FallbackForTools    []string `yaml:"fallback_for_tools"`
	FallbackForToolsets []string `yaml:"fallback_for_toolsets"`
}

type compatFrontmatter struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Version     string   `yaml:"version"`
	Platforms   []string `yaml:"platforms"`
	Metadata    struct {
		Shelton metadataCompat `yaml:"shelton"`
		Hermes  metadataCompat `yaml:"hermes"`
	} `yaml:"metadata"`
	Tags                []string `yaml:"tags"`
	Category            string   `yaml:"category"`
	RequiresTools       []string `yaml:"requires_tools"`
	RequiresToolsets    []string `yaml:"requires_toolsets"`
	FallbackForTools    []string `yaml:"fallback_for_tools"`
	FallbackForToolsets []string `yaml:"fallback_for_toolsets"`
}

type canonicalMetadata struct {
	Shelton metadataCompat `yaml:"shelton"`
}
type canonicalFrontmatter struct {
	Name        string            `yaml:"name"`
	Description string            `yaml:"description"`
	Version     string            `yaml:"version,omitempty"`
	Platforms   []string          `yaml:"platforms,omitempty"`
	Metadata    canonicalMetadata `yaml:"metadata"`
}

var knownTopLevel = map[string]bool{
	"name": true, "description": true, "version": true, "platforms": true,
	"metadata": true, "tags": true, "category": true,
	"requires_tools": true, "requires_toolsets": true,
	"fallback_for_tools": true, "fallback_for_toolsets": true,
}

// Normalize detects Hermes/Claude compatibility fields and returns canonical
// SKILL.md bytes. Both the original and normalized content are scanned.
func Normalize(raw []byte) (Normalized, error) {
	if !utf8.Valid(raw) {
		return Normalized{}, errors.New("skill is not valid UTF-8")
	}
	if strings.ContainsRune(string(raw), 0) {
		return Normalized{}, errors.New("skill contains a NUL byte")
	}
	rawScan := security.ScanSkill(string(raw))
	if !rawScan.Clean() {
		return Normalized{}, fmt.Errorf("skill rejected: %s", rawScan.Summary())
	}
	text := strings.ReplaceAll(strings.ReplaceAll(strings.TrimPrefix(string(raw), "\ufeff"), "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return Normalized{}, errors.New("missing YAML frontmatter")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return Normalized{}, errors.New("unterminated YAML frontmatter")
	}
	frontRaw := strings.Join(lines[1:end], "\n")
	body := strings.TrimSpace(strings.Join(lines[end+1:], "\n"))
	if body == "" {
		return Normalized{}, errors.New("skill body is empty")
	}

	var rawMap map[string]any
	if err := yaml.Unmarshal([]byte(frontRaw), &rawMap); err != nil {
		return Normalized{}, fmt.Errorf("YAML frontmatter is invalid: %w", err)
	}
	var fm compatFrontmatter
	if err := yaml.Unmarshal([]byte(frontRaw), &fm); err != nil {
		return Normalized{}, fmt.Errorf("YAML frontmatter is invalid: %w", err)
	}
	format := detectFormat(rawMap)
	var warnings, ignored []string
	for key := range rawMap {
		if !knownTopLevel[key] {
			ignored = append(ignored, key)
			warnings = append(warnings, "ignored unsupported field "+key)
		}
	}
	if _, ok := rawMap["allowed-tools"]; ok {
		warnings = append(warnings, "Claude allowed-tools is ignored; use metadata.shelton.requires_tools for visibility")
	}
	if _, ok := rawMap["license"]; ok {
		warnings = append(warnings, "license is accepted but not interpreted")
	}
	merged := merge(fm)
	canonical := canonicalFrontmatter{
		Name: strings.TrimSpace(fm.Name), Description: strings.TrimSpace(fm.Description),
		Version: strings.TrimSpace(fm.Version), Platforms: fm.Platforms,
		Metadata: canonicalMetadata{Shelton: merged},
	}
	frontBytes, err := yaml.Marshal(canonical)
	if err != nil {
		return Normalized{}, err
	}
	canonicalRaw := append([]byte("---\n"), frontBytes...)
	canonicalRaw = append(canonicalRaw, []byte("---\n\n"+body+"\n")...)
	canonicalScan := security.ScanSkill(string(canonicalRaw))
	if !canonicalScan.Clean() {
		return Normalized{}, fmt.Errorf("normalized skill rejected: %s", canonicalScan.Summary())
	}
	return Normalized{Format: format, CanonicalRaw: canonicalRaw, Warnings: warnings, IgnoredFields: ignored}, nil
}

func detectFormat(raw map[string]any) Format {
	if metadata, ok := raw["metadata"].(map[string]any); ok {
		if _, ok := metadata["shelton"]; ok {
			return FormatCanonical
		}
		if _, ok := metadata["hermes"]; ok {
			return FormatHermes
		}
	}
	for key := range raw {
		if key == "tags" || key == "category" || strings.HasPrefix(key, "requires_") || strings.HasPrefix(key, "fallback_for_") {
			return FormatHermes
		}
	}
	for key := range raw {
		if key == "allowed-tools" || key == "license" || key == "model" || key == "context" || key == "agent" || key == "hooks" {
			return FormatClaude
		}
	}
	return FormatCanonical
}

func merge(fm compatFrontmatter) metadataCompat {
	out := metadataCompat{
		Category: fm.Category, Tags: fm.Tags, RequiresTools: fm.RequiresTools,
		RequiresToolsets: fm.RequiresToolsets, FallbackForTools: fm.FallbackForTools,
		FallbackForToolsets: fm.FallbackForToolsets,
	}
	mergeInto(&out, fm.Metadata.Hermes)
	mergeInto(&out, fm.Metadata.Shelton)
	return out
}

func mergeInto(dst *metadataCompat, src metadataCompat) {
	if len(src.Tags) > 0 {
		dst.Tags = src.Tags
	}
	if strings.TrimSpace(src.Category) != "" {
		dst.Category = src.Category
	}
	if len(src.RequiresTools) > 0 {
		dst.RequiresTools = src.RequiresTools
	}
	if len(src.RequiresToolsets) > 0 {
		dst.RequiresToolsets = src.RequiresToolsets
	}
	if len(src.FallbackForTools) > 0 {
		dst.FallbackForTools = src.FallbackForTools
	}
	if len(src.FallbackForToolsets) > 0 {
		dst.FallbackForToolsets = src.FallbackForToolsets
	}
}
