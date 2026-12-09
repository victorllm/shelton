package acp

import (
	"encoding/json"
	"testing"
)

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

func TestNewSessionSendsAvailableCommandsUpdate(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	h := newHarness(t, fake)
	id := h.sendRequest("session/new", map[string]any{"cwd": fake.workspace})
	frame, notifications := h.readResponse(id, testTimeout)
	if frame.Error != nil {
		t.Fatalf("session/new: %+v", frame.Error)
	}
	found := false
	for _, notification := range notifications {
		if notification.Method != "session/update" {
			continue
		}
		var params struct {
			Update struct {
				SessionUpdate     string `json:"sessionUpdate"`
				AvailableCommands []struct {
					Name string `json:"name"`
				} `json:"availableCommands"`
			} `json:"update"`
		}
		if err := json.Unmarshal(notification.Params, &params); err != nil {
			t.Fatalf("decode update: %v", err)
		}
		if params.Update.SessionUpdate != updateAvailableCommands {
			continue
		}
		found = true
		if len(params.Update.AvailableCommands) == 0 {
			t.Fatal("available_commands_update is empty")
		}
		if params.Update.AvailableCommands[0].Name == "" {
			t.Fatal("available command has an empty name")
		}
	}
	if !found {
		t.Fatal("session/new did not send available_commands_update")
	}
}
