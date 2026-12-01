// Package curator maintains background memory and skill hygiene for one
// profile. It records how often skills are loaded, detects stale or failing
// skills and memory pressure, optionally asks an auxiliary model to review a
// recent conversation, and persists suggestions for manual confirmation.
//
// Nothing is applied automatically unless memory.auto_curate is enabled, and
// even then only additive memory suggestions that pass the memory scanner are
// applied. Every applied change is backed up for rollback and written to a
// JSONL audit log. State lives under <home>/curator/ so the curator does not
// require a database migration.
package curator

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind identifies one suggestion's effect.
type Kind string

const (
	// KindMemoryAdd appends one entry to a memory file.
	KindMemoryAdd Kind = "memory_add"
	// KindMemoryReplace replaces one existing memory entry with new text.
	KindMemoryReplace Kind = "memory_replace"
	// KindMemoryRemove removes one existing memory entry.
	KindMemoryRemove Kind = "memory_remove"
	// KindMemoryUsage reports that a memory file is close to its rune limit.
	KindMemoryUsage Kind = "memory_usage"
	// KindSkillStale marks a skill as unused, failing or expensive.
	KindSkillStale Kind = "skill_stale"
)

// Source identifies what produced a suggestion.
type Source string

const (
	// SourceDeterministic suggestions come from local usage and capacity
	// measurements and never contain generated memory text.
	SourceDeterministic Source = "deterministic"
	// SourceModel suggestions come from the optional auxiliary model review.
	SourceModel Source = "model"
)

// Status is one suggestion's lifecycle state.
type Status string

const (
	StatusPending    Status = "pending"
	StatusApplied    Status = "applied"
	StatusDismissed  Status = "dismissed"
	StatusRolledBack Status = "rolled_back"
)

const (
	// targetMemory and targetUser mirror memory.Target values without making
	// the persistence layer depend on the memory implementation.
	targetMemory = "memory"
	targetUser   = "user"
)

const (
	// MaxSuggestions bounds the persisted list. Pending suggestions are never
	// pruned; resolved ones are dropped oldest first.
	MaxSuggestions = 200
	// MaxTrackedSkills bounds the usage table.
	MaxTrackedSkills = 500
	// MaxPendingPerKey prevents one hot skill or memory file from flooding
	// the list.
	MaxPendingPerKey = 3
	// AutoApplyEntryRunes is the largest additive entry auto_curate applies.
	// Larger additions always require confirmation.
	AutoApplyEntryRunes = 500
	// DefaultStaleAfter marks a skill stale when it has not been loaded for
	// this long.
	DefaultStaleAfter = 30 * 24 * time.Hour
	// DefaultReviewDelay is the idle debounce used by the resident runtime.
	DefaultReviewDelay = 2 * time.Minute
)

const (
	maxReasonRunes        = 500
	maxModelSuggestions   = 8
	maxSuggestionEntry    = 4000
	maxTranscriptMessages = 40
	maxTranscriptRunes    = 30_000
)

// Suggestion is one proposed memory or skill change. Entry carries the text to
// add or remove; for KindMemoryReplace it is the existing entry and NewEntry is
// the replacement. PreviousEntries stores the full pre-apply memory file for
// exact rollback and is only populated for applied suggestions.
type Suggestion struct {
	ID       string `json:"id"`
	Kind     Kind   `json:"kind"`
	Target   string `json:"target,omitempty"`
	Entry    string `json:"entry,omitempty"`
	NewEntry string `json:"new_entry,omitempty"`
	Skill    string `json:"skill,omitempty"`
	Reason   string `json:"reason"`
	Source   Source `json:"source"`
	Status   Status `json:"status"`
	// AutoApplied records that memory.auto_curate applied this suggestion
	// without a human confirmation.
	AutoApplied bool       `json:"auto_applied,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	AppliedAt   *time.Time `json:"applied_at,omitempty"`

	PreviousEntries []string `json:"previous_entries,omitempty"`
}

// SkillStat is one skill's aggregated usage.
type SkillStat struct {
	Name       string    `json:"name"`
	Loads      int       `json:"loads"`
	Successes  int       `json:"successes"`
	Failures   int       `json:"failures"`
	Tokens     int64     `json:"tokens"`
	LastUsedAt time.Time `json:"last_used_at"`
}

// FailureRate returns the failure ratio in [0, 1] and false when the skill has
// never been loaded.
func (s SkillStat) FailureRate() (float64, bool) {
	if s.Loads <= 0 {
		return 0, false
	}
	return float64(s.Failures) / float64(s.Loads), true
}

// AverageTokens returns the mean estimated tokens per load.
func (s SkillStat) AverageTokens() int64 {
	if s.Loads <= 0 {
		return 0
	}
	return s.Tokens / int64(s.Loads)
}

// Snapshot is the curator state shown by CLI status.
type Snapshot struct {
	Skills      []SkillStat     `json:"skills"`
	Suggestions []Suggestion    `json:"suggestions"`
	Pending     int             `json:"pending"`
	Memory      []MemorySummary `json:"memory"`
}

// MemorySummary reports one memory file's capacity without exposing entries.
type MemorySummary struct {
	Target  string `json:"target"`
	Chars   int    `json:"chars"`
	Limit   int    `json:"limit"`
	Percent int    `json:"percent"`
}

// ReviewResult reports one review pass.
type ReviewResult struct {
	// Suggestions are the newly added suggestions in this pass.
	Suggestions []Suggestion `json:"suggestions"`
	// AutoApplied is the number of suggestions applied automatically.
	AutoApplied int `json:"auto_applied"`
	// ModelUsed reports whether the auxiliary model was called.
	ModelUsed bool `json:"model_used"`
	// ModelError is set when the model review failed. Deterministic results
	// are still returned.
	ModelError string `json:"model_error,omitempty"`
}

// AuditEvent is one JSONL audit record. It never contains memory entry text.
type AuditEvent struct {
	Time         time.Time `json:"time"`
	Event        string    `json:"event"`
	SuggestionID string    `json:"suggestion_id,omitempty"`
	Kind         Kind      `json:"kind,omitempty"`
	Target       string    `json:"target,omitempty"`
	Skill        string    `json:"skill,omitempty"`
	Source       Source    `json:"source,omitempty"`
	Auto         bool      `json:"auto,omitempty"`
	Detail       string    `json:"detail,omitempty"`
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("curator: "+format, args...)
}

func trimRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return strings.TrimSpace(string(runes[:limit])) + "…"
}

func cleanLine(text string) string {
	var out strings.Builder
	for _, char := range text {
		switch {
		case char == '\n' || char == '\r' || char == '\t':
			out.WriteRune(' ')
		case char < 0x20 || char == 0x7f:
			// Drop other control characters rather than persisting them.
		default:
			out.WriteRune(char)
		}
	}
	return strings.TrimSpace(out.String())
}
