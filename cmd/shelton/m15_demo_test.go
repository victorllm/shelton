package main

// M15 gate demo: real serve + ACP bridge exercise command discovery, /session,
// /budget, slash-command attachment rejection, status and paseo doctor.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestM15GateDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("M15 gate demo uses a Unix socket and process signals")
	}
	home := t.TempDir()
	workspace := t.TempDir()
	socketDir := t.TempDir()
	socket := filepath.Join(socketDir, "api.sock")

	provider := newE2EChatServer(t)
	config := fmt.Sprintf(`config_version: 1
agent:
  workspace: %q
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, workspace, provider.URL)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)

	binary := buildE2EBinary(t)
	_ = startCrashServe(t, binary, home, socket)
	_ = waitForCrashHealth(t, socket)
	acp := startACPProcess(t, binary, home, socket)

	acp.request(t, 1, "initialize", map[string]any{"protocolVersion": 1})
	frame, _ := acp.response(t, 1, 20*time.Second)
	if frame.Error != nil {
		t.Fatalf("initialize: %+v (stderr %s)", frame.Error, acp.stderr.String())
	}
	acp.request(t, 2, "session/new", map[string]any{"cwd": workspace, "mcpServers": []any{}})
	frame, _ = acp.response(t, 2, 20*time.Second)
	if frame.Error != nil {
		t.Fatalf("session/new: %+v (stderr %s)", frame.Error, acp.stderr.String())
	}
	var created struct {
		SessionID         string `json:"sessionId"`
		AvailableCommands []struct {
			Name string `json:"name"`
		} `json:"availableCommands"`
	}
	if err := json.Unmarshal(frame.Result, &created); err != nil {
		t.Fatalf("decode session/new: %v", err)
	}
	seen := map[string]bool{}
	for _, command := range created.AvailableCommands {
		seen[command.Name] = true
	}
	for _, want := range []string{"session", "budget", "status", "help"} {
		if !seen[want] {
			t.Fatalf("availableCommands missing %q: %+v", want, created.AvailableCommands)
		}
	}
	if seen["exit"] {
		t.Fatalf("availableCommands advertises unsupported exit: %+v", created.AvailableCommands)
	}

	// /session and /budget execute through the command plane and return text.
	for id, command := range map[int]string{3: "/session", 4: "/budget"} {
		acp.request(t, id, "session/prompt", map[string]any{
			"sessionId": created.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": command}},
		})
		frame, notifications := acp.response(t, id, 20*time.Second)
		if frame.Error != nil {
			t.Fatalf("%s prompt: %+v (stderr %s)", command, frame.Error, acp.stderr.String())
		}
		text := ""
		for _, notification := range notifications {
			var params struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
					Content       struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			}
			if notification.Method != "session/update" || json.Unmarshal(notification.Params, &params) != nil {
				continue
			}
			if params.Update.SessionUpdate == "agent_message_chunk" {
				text += params.Update.Content.Text
			}
		}
		want := "session:"
		if command == "/budget" {
			want = "limits:"
		}
		if !strings.Contains(text, want) {
			t.Fatalf("%s response = %q, want %q", command, text, want)
		}
	}

	// A slash command with an image must be rejected before provider work.
	before, _, _ := provider.snapshot()
	acp.request(t, 5, "session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt": []map[string]any{
			{"type": "text", "text": "/status"},
			{"type": "image", "mimeType": "image/png", "data": "aW1n"},
		},
	})
	frame, _ = acp.response(t, 5, 20*time.Second)
	if frame.Error == nil {
		t.Fatal("slash command with image was accepted")
	}
	after, _, _ := provider.snapshot()
	if len(after) != len(before) {
		t.Fatalf("provider calls changed from %d to %d after rejected command", len(before), len(after))
	}

	// Offline ACP readiness gives a clear error.
	badSocket := filepath.Join(t.TempDir(), "missing.sock")
	offline := runE2EBinary(t, binary, home, "", "acp", "--home", home,
		"--socket", badSocket, "--ensure-serve")
	if offline.code != 1 || !strings.Contains(offline.stderr, "runtime is not reachable") {
		t.Fatalf("offline ensure-serve = %d stdout=%s stderr=%s", offline.code, offline.stdout, offline.stderr)
	}

	// Status and Paseo diagnostics see the real runtime.
	status := runE2EBinary(t, binary, home, "", "status", "--home", home, "--socket", socket)
	if status.code != 0 || !strings.Contains(status.stdout, "serve: running") {
		t.Fatalf("status = %d stdout=%s stderr=%s", status.code, status.stdout, status.stderr)
	}
	paseoConfig := filepath.Join(t.TempDir(), "paseo.json")
	paseoBody := fmt.Sprintf(`{"agents":{"providers":{"shelton":{"command":[%q,"acp","--home",%q]}}}}`,
		binary, home)
	writeE2EFile(t, paseoConfig, paseoBody, 0o600)
	doctor := runE2EBinary(t, binary, home, "", "paseo", "doctor",
		"--paseo-config", paseoConfig, "--home", home, "--socket", socket, "--json")
	if doctor.code != 0 || !strings.Contains(doctor.stdout, `"serve"`) {
		t.Fatalf("paseo doctor = %d stdout=%s stderr=%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	_ = os.Remove(socket)
}
