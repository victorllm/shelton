package chatrt

import "strings"

// Action classifies one parsed interactive command result.
type Action int

const (
	ActionNotCommand Action = iota
	ActionHandled
	ActionSubmit
	ActionExit
)

// SplitSlashCommand splits a slash command line into name and arguments.
func SplitSlashCommand(line string) (name, args string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "/") {
		return "", "", false
	}
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed == "" {
		return "", "", false
	}
	if index := strings.IndexAny(trimmed, " \t\n"); index >= 0 {
		return trimmed[:index], strings.TrimSpace(trimmed[index+1:]), true
	}
	return trimmed, "", true
}
