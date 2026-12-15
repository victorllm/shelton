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
	"shelton/internal/testutil"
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
		{name: "list bad limit", args: []string{"list", "--limit", "0"}, want: 2},
		{name: "list over limit", args: []string{"list", "--limit", "201"}, want: 2},
		{name: "list bad source", args: []string{"list", "--source", "pigeon"}, want: 2},
		{name: "list operand", args: []string{"list", "extra"}, want: 2},
		{name: "show missing operand", args: []string{"show"}, want: 2},
		{name: "show too many operands", args: []string{"show", "a", "b"}, want: 2},
		{name: "delete neither", args: []string{"delete", "--yes"}, want: 2},
		{name: "delete both", args: []string{"delete", "--session", "a", "--conversation", "b", "--yes"}, want: 2},
		{name: "delete operand", args: []string{"delete", "--session", "a", "extra", "--yes"}, want: 2},
		{name: "delete missing yes", args: []string{"delete", "--session", "a"}, want: 2},
		{name: "delete bad flag", args: []string{"delete", "--nope", "--yes"}, want: 2},
		{name: "delete online no key", args: []string{"delete", "--online", "--yes"}, want: 2},
		{name: "delete online conversation", args: []string{"delete", "--conversation", "c", "--online", "--yes"}, want: 2},
		{name: "delete online operand and session", args: []string{"delete", "abc", "--session", "s", "--online", "--yes"}, want: 2},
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

func TestRunSessionListShowDelete(t *testing.T) {
	home := sessionTestHome(t)
	sessionID := seedSessionMessage(t, home, "default", "admin cli needle")

	out, errOut, code := runSessionCLI(t, "list", "--json", "--home", home)
	if code != 0 {
		t.Fatalf("list exit code = %d, stderr = %s", code, errOut)
	}
	var listed model.SessionListResult
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("decode list JSON: %v\n%s", err, out)
	}
	if len(listed.Sessions) != 1 || listed.Sessions[0].ID != sessionID {
		t.Fatalf("listed = %+v", listed.Sessions)
	}
	if listed.Sessions[0].MessageCount != 2 || listed.Sessions[0].Usage.Total() != 0 {
		t.Fatalf("summary = %+v", listed.Sessions[0])
	}
	listBody := testutil.AssertAllowedFields(t, []byte(out), "sessions")
	listRows, _ := listBody["sessions"].([]any)
	if len(listRows) != 1 {
		t.Fatalf("raw session list = %+v", listBody)
	}
	for _, row := range listRows {
		summary, _ := row.(map[string]any)
		testutil.AssertObjectAllowedFields(t, summary,
			"id", "conversation_kind", "title", "source", "model", "status",
			"started_at", "ended_at", "end_reason", "message_count",
			"tool_call_count", "usage")
		testutil.AssertObjectNoFields(t, summary, "conversation_id",
			"parent_session_id", "session_keys")
	}
	testutil.AssertNoFieldSubstrings(t, []byte(out), "conversation_id",
		"parent_session_id", "session_keys", "segments", "bindings")

	out, errOut, code = runSessionCLI(t, "list", "--source", "cron", "--home", home)
	if code != 0 {
		t.Fatalf("filtered list exit code = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "no sessions") {
		t.Fatalf("filtered list output = %q", out)
	}

	out, errOut, code = runSessionCLI(t, "show", "--json", sessionID, "--home", home)
	if code != 0 {
		t.Fatalf("show exit code = %d, stderr = %s", code, errOut)
	}
	var detail model.SessionDetail
	if err := json.Unmarshal([]byte(out), &detail); err != nil {
		t.Fatalf("decode show JSON: %v\n%s", err, out)
	}
	if detail.Session.ID != sessionID || detail.Session.MessageCount != 2 {
		t.Fatalf("detail = %+v", detail)
	}
	if strings.Contains(out, "admin cli needle") {
		t.Fatal("show leaked message text")
	}
	showBody := testutil.AssertAllowedFields(t, []byte(out),
		"session", "conversation", "usage", "context", "subagent_jobs")
	for _, hidden := range []string{
		"conversation_id", "parent_session_id", "session_keys",
		"segments", "bindings",
	} {
		testutil.AssertObjectNoFields(t, showBody, hidden)
	}
	testutil.AssertNoFieldSubstrings(t, []byte(out),
		"conversation_id", "parent_session_id", "session_keys", "segments", "bindings")
	textShow, errOut, code := runSessionCLI(t, "show", sessionID, "--home", home)
	if code != 0 {
		t.Fatalf("text show exit = %d, stderr = %s", code, errOut)
	}
	for _, hidden := range []string{"conversation:", "binding:", "segments:"} {
		if strings.Contains(textShow, hidden) {
			t.Fatalf("text show exposes internal field %q: %s", hidden, textShow)
		}
	}

	// Missing --yes refuses before touching the database.
	if _, errOut, code = runSessionCLI(t, "delete", "--session", sessionID, "--home", home); code != 2 {
		t.Fatalf("delete without --yes exit code = %d, stderr = %s", code, errOut)
	} else if !strings.Contains(errOut, "refusing") {
		t.Fatalf("delete without --yes stderr = %q", errOut)
	}

	// Dry-run prints counts and writes nothing.
	out, errOut, code = runSessionCLI(t, "delete", "--session", sessionID, "--dry-run", "--json", "--home", home)
	if code != 0 {
		t.Fatalf("dry-run exit code = %d, stderr = %s", code, errOut)
	}
	var plan model.SessionDeletePlan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("decode dry-run JSON: %v\n%s", err, out)
	}
	if plan.Counts.Messages != 2 || plan.Counts.Sessions != 1 {
		t.Fatalf("dry-run plan = %+v", plan)
	}
	if _, errOut, code = runSessionCLI(t, "show", sessionID, "--home", home); code != 0 {
		t.Fatalf("show after dry-run exit code = %d, stderr = %s", code, errOut)
	}

	out, errOut, code = runSessionCLI(t, "delete", "--session", sessionID, "--yes", "--home", home)
	if code != 0 {
		t.Fatalf("delete exit code = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "deleted conversation") {
		t.Fatalf("delete output = %q", out)
	}
	out, errOut, code = runSessionCLI(t, "list", "--json", "--home", home)
	if code != 0 {
		t.Fatalf("list after delete exit code = %d, stderr = %s", code, errOut)
	}
	var empty model.SessionListResult
	if err := json.Unmarshal([]byte(out), &empty); err != nil {
		t.Fatalf("decode empty list: %v", err)
	}
	if len(empty.Sessions) != 0 {
		t.Fatalf("sessions after delete = %+v", empty.Sessions)
	}
	if _, _, code = runSessionCLI(t, "show", sessionID, "--home", home); code != 1 {
		t.Fatalf("show after delete exit code = %d, want 1", code)
	}
	if _, _, code = runSessionCLI(t, "delete", "--session", "sess-missing", "--yes", "--home", home); code != 1 {
		t.Fatalf("missing delete exit code = %d, want 1", code)
	}
}

// TestRunSessionDeleteOnlineUnreachable exercises the online branch and proves
// the endpoint flags are parsed as value flags, not operands.
func TestRunSessionDeleteOnlineUnreachable(t *testing.T) {
	home := sessionTestHome(t)
	out, errOut, code := runSessionCLI(t, "delete", "cli:local:unreachable", "--online",
		"--server", "http://127.0.0.1:1", "--token", "test-token", "--dry-run", "--json", "--home", home)
	if code != 1 {
		t.Fatalf("exit code = %d, stdout = %q, stderr = %q", code, out, errOut)
	}
	if !strings.Contains(errOut, "delete offline without --online") {
		t.Fatalf("stderr = %q, want offline guidance", errOut)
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
