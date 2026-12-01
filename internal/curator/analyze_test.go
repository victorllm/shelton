package curator

import (
	"strings"
	"testing"
	"time"
)

func TestAnalyzeMemoryPressure(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	suggestions := Analyze(AnalysisInput{
		Now: now,
		Memory: []MemorySummary{
			{Target: targetMemory, Chars: 1900, Limit: 2200, Percent: 86},
			{Target: targetUser, Chars: 100, Limit: 1375, Percent: 7},
		},
	})
	if len(suggestions) != 1 {
		t.Fatalf("suggestions = %+v, want 1", suggestions)
	}
	suggestion := suggestions[0]
	if suggestion.Kind != KindMemoryUsage || suggestion.Target != targetMemory || suggestion.Source != SourceDeterministic {
		t.Fatalf("suggestion = %+v", suggestion)
	}
	if !strings.Contains(suggestion.Reason, "86%") || !strings.Contains(suggestion.Reason, "MEMORY.md") {
		t.Fatalf("reason = %q", suggestion.Reason)
	}
}

func TestAnalyzeMemoryPressureDeduplicatesPending(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	pending := []Suggestion{{
		Kind:   KindMemoryUsage,
		Target: targetMemory,
		Reason: "already pending",
		Status: StatusPending,
	}}
	suggestions := Analyze(AnalysisInput{
		Now:     now,
		Memory:  []MemorySummary{{Target: targetMemory, Chars: 2100, Limit: 2200, Percent: 95}},
		Pending: pending,
	})
	if len(suggestions) != 0 {
		t.Fatalf("suggestions = %+v, want none", suggestions)
	}
}

func TestAnalyzeStaleAndFailingSkills(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	skills := []SkillInfo{
		{Name: "old", Source: "local"},
		{Name: "flaky", Source: "local"},
		{Name: "healthy", Source: "local"},
		{Name: "external", Source: "external"},
		{Name: "readonly", Source: "local", ReadOnly: true},
		{Name: "never-used", Source: "local"},
	}
	stats := []SkillStat{
		{Name: "old", Loads: 3, Successes: 3, LastUsedAt: now.Add(-45 * 24 * time.Hour)},
		{Name: "flaky", Loads: 6, Successes: 2, Failures: 4, LastUsedAt: now.Add(-time.Hour)},
		{Name: "healthy", Loads: 5, Successes: 5, LastUsedAt: now.Add(-time.Hour)},
		{Name: "external", Loads: 9, Failures: 9, LastUsedAt: now.Add(-90 * 24 * time.Hour)},
		{Name: "readonly", Loads: 9, Failures: 9, LastUsedAt: now.Add(-90 * 24 * time.Hour)},
	}
	suggestions := Analyze(AnalysisInput{
		Now:        now,
		StaleAfter: 30 * 24 * time.Hour,
		Stats:      stats,
		Skills:     skills,
	})
	if len(suggestions) != 2 {
		t.Fatalf("suggestions = %+v, want 2", suggestions)
	}
	bySkill := make(map[string]Suggestion, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.Kind != KindSkillStale {
			t.Fatalf("kind = %s", suggestion.Kind)
		}
		bySkill[suggestion.Skill] = suggestion
	}
	if _, ok := bySkill["old"]; !ok {
		t.Fatalf("missing stale suggestion for old: %+v", suggestions)
	}
	flaky, ok := bySkill["flaky"]
	if !ok {
		t.Fatalf("missing failure suggestion for flaky: %+v", suggestions)
	}
	if !strings.Contains(flaky.Reason, "failed in 4 of 6") {
		t.Fatalf("flaky reason = %q", flaky.Reason)
	}
	for _, name := range []string{"healthy", "external", "readonly", "never-used"} {
		if _, ok := bySkill[name]; ok {
			t.Errorf("unexpected suggestion for %s", name)
		}
	}
}

func TestAnalyzeSortsAndBoundsSkillSuggestions(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	skills := make([]SkillInfo, 0, 30)
	stats := make([]SkillStat, 0, 30)
	for index := 0; index < 30; index++ {
		name := strings.Repeat("s", index%5+1) + string(rune('a'+index))
		skills = append(skills, SkillInfo{Name: name, Source: "local"})
		stats = append(stats, SkillStat{Name: name, Loads: 1, Successes: 1, LastUsedAt: now.Add(-60 * 24 * time.Hour)})
	}
	suggestions := Analyze(AnalysisInput{
		Now:        now,
		StaleAfter: 30 * 24 * time.Hour,
		Stats:      stats,
		Skills:     skills,
	})
	if len(suggestions) > maxStaleSuggestions {
		t.Fatalf("suggestions = %d, want <= %d", len(suggestions), maxStaleSuggestions)
	}
}
