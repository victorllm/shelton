package skill

import (
	"fmt"
	"strings"

	"shelton/internal/ctxmgr"
)

const indexIntro = "Available skills (use skills_list/skill_view to load):"

// formatIndex renders L0 within the configured token budget. Entries arrive
// sorted by category and name, so truncation is deterministic. When entries do
// not fit, the tail is replaced by a hint pointing at skills_list.
func formatIndex(entries []Entry, budget int) string {
	if len(entries) == 0 || budget <= 0 {
		return ""
	}
	included := 0
	for included < len(entries) {
		candidate := renderIndex(entries[:included+1], 0)
		if ctxmgr.EstimateTokens(candidate) > budget {
			break
		}
		included++
	}
	if included == len(entries) {
		return renderIndex(entries, 0)
	}
	for included >= 0 {
		omitted := len(entries) - included
		candidate := renderIndex(entries[:included], omitted)
		if ctxmgr.EstimateTokens(candidate) <= budget {
			return candidate
		}
		if included == 0 {
			notice := omittedNotice(omitted)
			if ctxmgr.EstimateTokens(notice) <= budget {
				return notice
			}
			return ""
		}
		included--
	}
	return ""
}

func renderIndex(entries []Entry, omitted int) string {
	lines := make([]string, 0, len(entries)+2)
	lines = append(lines, indexIntro)
	for _, entry := range entries {
		lines = append(lines, formatEntry(entry))
	}
	if omitted > 0 {
		lines = append(lines, omittedNotice(omitted))
	}
	return strings.Join(lines, "\n")
}

func formatEntry(entry Entry) string {
	description := strings.Join(strings.Fields(entry.Description), " ")
	category := strings.TrimSpace(entry.Category)
	if category == "" || category == "uncategorized" {
		return fmt.Sprintf("- %s: %s", entry.Name, description)
	}
	return fmt.Sprintf("- %s (%s): %s", entry.Name, category, description)
}

func omittedNotice(omitted int) string {
	return fmt.Sprintf("(%d more skills omitted; call skills_list for the full list)", omitted)
}
