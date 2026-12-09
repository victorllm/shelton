package acp

import "testing"

func TestAvailableCommands(t *testing.T) {
	commands := AvailableCommands()
	seen := make(map[string]bool, len(commands))
	for _, command := range commands {
		seen[command.Name] = true
		if command.Usage == "" || command.Summary == "" || command.RunningPolicy == "" {
			t.Fatalf("incomplete command metadata: %+v", command)
		}
	}
	for _, want := range []string{"session", "budget", "status", "help"} {
		if !seen[want] {
			t.Errorf("missing command %q", want)
		}
	}
	if seen["exit"] {
		t.Error("exit was advertised")
	}
}
