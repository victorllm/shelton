package curator

import (
	"fmt"
	"time"
)

const (
	memoryPressurePercent = 85
	maxStaleSuggestions   = 20
)

// SkillInfo is the minimal skill metadata deterministic analysis needs. Local
// writable skills are the only archive candidates; bundled and external skills
// are maintained elsewhere.
type SkillInfo struct {
	Name     string
	Source   string
	ReadOnly bool
}

// AnalysisInput is one deterministic pass over local state.
type AnalysisInput struct {
	Now        time.Time
	StaleAfter time.Duration
	Stats      []SkillStat
	Skills     []SkillInfo
	Memory     []MemorySummary
	Pending    []Suggestion
}

// Analyze produces deterministic suggestions: memory pressure reports and
// stale or failing local skills. It never generates memory text and never
// proposes deleting a skill file; skill suggestions are advisory only.
func Analyze(input AnalysisInput) []Suggestion {
	now := input.Now
	if now.IsZero() {
		now = time.Now()
	}
	staleAfter := input.StaleAfter
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	pending := make(map[string]bool, len(input.Pending))
	for _, suggestion := range input.Pending {
		if suggestion.Status == StatusPending {
			pending[fingerprint(suggestion)] = true
		}
	}
	nowValue := now.UTC()
	out := make([]Suggestion, 0, 4)

	for _, summary := range input.Memory {
		if summary.Limit <= 0 || summary.Percent < memoryPressurePercent {
			continue
		}
		candidate := Suggestion{
			Kind:      KindMemoryUsage,
			Target:    summary.Target,
			Reason:    fmt.Sprintf("%s is %d%% full (%d/%d characters); consider consolidating or removing stale entries", memoryFileName(summary.Target), summary.Percent, summary.Chars, summary.Limit),
			Source:    SourceDeterministic,
			Status:    StatusPending,
			CreatedAt: nowValue,
			UpdatedAt: nowValue,
		}
		if pending[fingerprint(candidate)] {
			continue
		}
		pending[fingerprint(candidate)] = true
		out = append(out, candidate)
	}

	stats := make(map[string]SkillStat, len(input.Stats))
	for _, stat := range input.Stats {
		stats[stat.Name] = stat
	}
	staleCount := 0
	for _, info := range input.Skills {
		if staleCount >= maxStaleSuggestions {
			break
		}
		if info.Source != "local" || info.ReadOnly {
			continue
		}
		stat, ok := stats[info.Name]
		if !ok || stat.Loads == 0 || stat.LastUsedAt.IsZero() {
			continue
		}
		reason, stale := staleReason(stat, nowValue, staleAfter)
		if !stale {
			continue
		}
		candidate := Suggestion{
			Kind:      KindSkillStale,
			Skill:     info.Name,
			Reason:    reason,
			Source:    SourceDeterministic,
			Status:    StatusPending,
			CreatedAt: nowValue,
			UpdatedAt: nowValue,
		}
		if pending[fingerprint(candidate)] {
			continue
		}
		pending[fingerprint(candidate)] = true
		out = append(out, candidate)
		staleCount++
	}
	return out
}

func staleReason(stat SkillStat, now time.Time, staleAfter time.Duration) (string, bool) {
	if stat.Loads >= 4 && stat.Failures*2 >= stat.Loads {
		rate, _ := stat.FailureRate()
		return fmt.Sprintf("failed in %d of %d loads (%d%% failure rate); review or repair the skill",
			stat.Failures, stat.Loads, int(rate*100+0.5)), true
	}
	idle := now.Sub(stat.LastUsedAt)
	if idle >= staleAfter {
		days := int(idle / (24 * time.Hour))
		if days < 1 {
			days = 1
		}
		return fmt.Sprintf("last used %d days ago (loads: %d); archive it if the workflow is obsolete",
			days, stat.Loads), true
	}
	return "", false
}

func memoryFileName(target string) string {
	switch target {
	case targetUser:
		return "USER.md"
	default:
		return "MEMORY.md"
	}
}
