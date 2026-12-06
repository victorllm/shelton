package app

import (
	"fmt"
	"strings"

	"shelton/internal/agent"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	skillstore "shelton/internal/skill"
)

// skillsListText renders the read-only skill index shared by standalone chat
// and every control-plane frontend. Keeping one formatter guarantees /skills
// reads identically no matter which transport executed it.
func skillsListText(manager *skillstore.Manager) (string, error) {
	if manager == nil {
		return "", model.NewError(model.CodeUnavailable, "app.command.skills",
			"skills are unavailable")
	}
	entries, err := manager.List()
	if err != nil {
		return "", model.WrapErrorf(model.CodeInternal, "app.command.skills", err,
			"list skills")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "skills: %d active\n", len(entries))
	for _, entry := range entries {
		fmt.Fprintf(&out, "  %s - %s\n", entry.Name, entry.Description)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

// memorySummaryText is the read-only MEMORY.md/USER.md overview. It mirrors the
// standalone chat format byte for byte. Per-target read failures are collected
// so one broken file does not hide the other; err is non-nil only when no
// target produced output.
func memorySummaryText(manager *memorystore.Manager) (string, []error, error) {
	if manager == nil {
		return "", nil, model.NewError(model.CodeUnavailable, "app.command.memory",
			"memory is unavailable")
	}
	var (
		out  strings.Builder
		errs []error
	)
	for _, target := range []memorystore.Target{memorystore.TargetMemory, memorystore.TargetUser} {
		state, err := manager.State(target)
		if err != nil {
			errs = append(errs, fmt.Errorf("read %s memory: %w", target, err))
			continue
		}
		fmt.Fprintf(&out, "%s: %d/%d chars (%d%%), %d entries\n",
			target, state.Usage.Chars, state.Usage.Limit, state.Usage.Percent, len(state.Entries))
		for _, entry := range state.Entries {
			fmt.Fprintf(&out, "  - %s\n", summarizeForStatus(entry, statusMemoryEntry))
		}
	}
	text := strings.TrimRight(out.String(), "\n")
	if text == "" && len(errs) > 0 {
		return "", errs, errs[0]
	}
	return text, errs, nil
}

// compactSummaryText returns the user-facing compaction line and an optional
// note for the deterministic fallback. Standalone chat prints the note on
// stderr; attach appends it to the reply text because the command response
// carries a single string.
func compactSummaryText(result agent.CompactResult) (text, note string) {
	if !result.Compressed {
		return "nothing to compact", ""
	}
	text = fmt.Sprintf("compacted: session %s (summarized %d messages)",
		result.SessionID, result.MessagesSummarized)
	if result.SummaryFallback {
		note = "note: summary model unavailable; used deterministic fallback"
	}
	return text, note
}
