package gateway

import "strings"

// SplitText splits text into platform-sized chunks measured in runes. It
// prefers paragraph breaks, then line breaks, then spaces, and avoids cutting
// inside a fenced code block when a boundary after the halfway point exists.
func SplitText(text string, limit int) []string {
	if limit <= 0 {
		return nil
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	runes := []rune(text)
	if len(runes) == 0 {
		return nil
	}
	var parts []string
	for len(runes) > 0 {
		if len(runes) <= limit {
			if chunk := strings.TrimRight(string(runes), " \t\n"); chunk != "" {
				parts = append(parts, chunk)
			}
			break
		}
		window := string(runes[:limit])
		cut := chooseCut(window, limit)
		if cut <= 0 {
			cut = limit
		}
		chunk := strings.TrimRight(string(runes[:cut]), " \t\n")
		if chunk != "" {
			parts = append(parts, chunk)
		}
		runes = runes[cut:]
		for len(runes) > 0 && runes[0] == '\n' {
			runes = runes[1:]
		}
	}
	return parts
}

func chooseCut(window string, limit int) int {
	minimum := limit / 2
	if minimum < 1 {
		minimum = 1
	}
	cut := limit
	for _, boundary := range []struct {
		separator string
		extra     int
	}{
		{"\n\n", 2},
		{"\n", 1},
		{" ", 1},
	} {
		index := strings.LastIndex(window, boundary.separator)
		if index < 0 {
			continue
		}
		candidate := index + boundary.extra
		if candidate >= minimum && candidate <= limit {
			cut = candidate
			break
		}
	}
	if insideCodeFence(window[:cut]) {
		if index := strings.LastIndex(window[:cut], "```"); index >= minimum {
			cut = index
		}
	}
	return cut
}

func insideCodeFence(text string) bool {
	return strings.Count(text, "```")%2 == 1
}
