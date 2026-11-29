package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func sessionTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	configBody := `config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: "http://127.0.0.1:1"
`
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(configBody), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("SHELTON_HOME", home)
	return home
}

// seedSessionMessage writes one user/assistant pair into the profile's state
// database without going through a runtime and returns the session id.
func seedSessionMessage(t *testing.T, home, profile, text string) string {
	t.Helper()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home, Profile: profile})
	if err != nil {
		t.Fatalf("resolve %s paths: %v", profile, err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure %s dirs: %v", profile, err)
	}
	ctx := context.Background()
	store, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		t.Fatalf("open %s store: %v", profile, err)
	}
	defer func() { _ = store.Close() }()

	now := time.Now().UTC()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	conversationID := "conv-" + profile + "-" + suffix
	sessionID := "sess-" + profile + "-" + suffix
	if err := store.CreateConversation(ctx, model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create %s conversation: %v", profile, err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID:             sessionID,
		ConversationID: conversationID,
		Source:         model.SourceCLI,
		Status:         model.SessionActive,
		StartedAt:      now,
	}); err != nil {
		t.Fatalf("create %s session: %v", profile, err)
	}
	if _, err := store.AppendMessages(ctx, sessionID, []model.Message{
		model.UserMessage(text),
		model.AssistantMessage("acknowledged " + text),
	}); err != nil {
		t.Fatalf("append %s messages: %v", profile, err)
	}
	return sessionID
}

func runSessionCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runSession(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestRunSessionUsageAndValidation(t *testing.T) {
	sessionTestHome(t)
	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "no args", args: nil, want: 2},
		{name: "help", args: []string{"help"}, want: 0},
		{name: "flag help", args: []string{"--help"}, want: 0},
		{name: "unknown", args: []string{"explode"}, want: 2},
		{name: "missing query", args: []string{"search"}, want: 2},
		{name: "bad limit", args: []string{"search", "--limit", "0", "needle"}, want: 2},
		{name: "bad context", args: []string{"search", "--context", "11", "needle"}, want: 2},
		{name: "bad after", args: []string{"search", "--after", "yesterday", "needle"}, want: 2},
		{name: "reversed range", args: []string{"search", "--after", "2026-02-01", "--before", "2026-01-01", "needle"}, want: 2},
		{name: "bad source", args: []string{"search", "--source", "pigeon", "needle"}, want: 2},
		{name: "bad flag", args: []string{"search", "--nope", "needle"}, want: 2},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			_, _, code := runSessionCLI(t, test.args...)
			if code != test.want {
				t.Fatalf("exit code = %d, want %d", code, test.want)
			}
		})
	}
}

func TestRunSessionSearchIsProfileIsolated(t *testing.T) {
	home := sessionTestHome(t)
	seedSessionMessage(t, home, "default", "default-profile needle")
	seedSessionMessage(t, home, "other", "other-profile needle")

	out, errOut, code := runSessionCLI(t, "search", "needle", "--home", home)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "default-profile needle") {
		t.Fatalf("default profile hit missing: %s", out)
	}
	if strings.Contains(out, "other-profile needle") {
		t.Fatalf("named profile data leaked into default search: %s", out)
	}

	out, errOut, code = runSessionCLI(t, "search", "needle", "--home", home, "--profile", "other")
	if code != 0 {
		t.Fatalf("other profile exit code = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "other-profile needle") {
		t.Fatalf("named profile hit missing: %s", out)
	}
	if strings.Contains(out, "default-profile needle") {
		t.Fatalf("default profile data leaked into named search: %s", out)
	}
}

func TestRunSessionSearchJSONAndFilters(t *testing.T) {
	home := sessionTestHome(t)
	firstSession := seedSessionMessage(t, home, "default", "json needle first")
	seedSessionMessage(t, home, "default", "json needle second")

	out, errOut, code := runSessionCLI(t, "search", "--json", "--limit", "1", "--context", "0", "needle", "--home", home)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, errOut)
	}
	var result model.SessionSearchResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode JSON output: %v\n%s", err, out)
	}
	if len(result.Hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(result.Hits))
	}
	if result.Hits[0].Source != model.SourceCLI {
		t.Fatalf("source = %q", result.Hits[0].Source)
	}
	if len(result.Hits[0].Before) != 0 || len(result.Hits[0].After) != 0 {
		t.Fatalf("context = %+v, want none", result.Hits[0])
	}
	if result.NextScroll == "" {
		t.Fatal("expected a next scroll token for two matches")
	}

	// A session filter narrows the result set to one segment.
	out, errOut, code = runSessionCLI(t, "search", "--json", "--limit", "10", "--context", "0",
		"--session", firstSession, "needle", "--home", home)
	if code != 0 {
		t.Fatalf("session filter exit code = %d, stderr = %s", code, errOut)
	}
	var filtered model.SessionSearchResult
	if err := json.Unmarshal([]byte(out), &filtered); err != nil {
		t.Fatalf("decode session filter output: %v", err)
	}
	if len(filtered.Hits) == 0 {
		t.Fatal("session filter returned no hits")
	}
	for _, hit := range filtered.Hits {
		if hit.SessionID != firstSession {
			t.Fatalf("session filter hit from %s, want only %s", hit.SessionID, firstSession)
		}
	}

	// The cursor must page through the same query; the fingerprint covers the
	// filters, so this repeats the unfiltered search parameters.
	out, errOut, code = runSessionCLI(t, "search", "--json", "--limit", "1", "--context", "0",
		"--scroll", result.NextScroll, "needle", "--home", home)
	if code != 0 {
		t.Fatalf("scroll exit code = %d, stderr = %s", code, errOut)
	}
	var second model.SessionSearchResult
	if err := json.Unmarshal([]byte(out), &second); err != nil {
		t.Fatalf("decode scroll output: %v", err)
	}
	if len(second.Hits) != 1 {
		t.Fatalf("scroll hits = %d, want 1", len(second.Hits))
	}
	if second.Hits[0].Message.ID == result.Hits[0].Message.ID {
		t.Fatal("scroll returned the same hit")
	}
}

func TestRunSessionSearchNoMatches(t *testing.T) {
	home := sessionTestHome(t)
	seedSessionMessage(t, home, "default", "some content")
	out, errOut, code := runSessionCLI(t, "search", "missing-token", "--home", home)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "no matches") {
		t.Fatalf("output = %q", out)
	}
}
