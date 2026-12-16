package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/cron"
	"shelton/internal/dashboard"
	"shelton/internal/localapi"
	"shelton/internal/localapi/localapitest"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
	"shelton/internal/testutil"
)

const dashboardTestToken = "dashboard-test-token"

func startDashboardAPI(t *testing.T, runtime *Runtime) *httptest.Server {
	t.Helper()
	dash, err := dashboard.New(dashboard.Options{Data: runtime, Logger: runtime.Logger()})
	if err != nil {
		t.Fatalf("dashboard.New() error = %v", err)
	}
	api, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime:   runtime,
		Token:     dashboardTestToken,
		Version:   "test",
		Logger:    runtime.Logger(),
		Health:    healthReporter{runtime: runtime},
		Dashboard: dash,
	})
	if err != nil {
		t.Fatalf("localapitest.NewLegacyServer() error = %v", err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	return server
}

func dashboardFetch(t *testing.T, server *httptest.Server, method, path, token string, body string, headers map[string]string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, server.URL+path, reader)
	if err != nil {
		t.Fatalf("NewRequest(%s %s): %v", method, path, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return response.StatusCode, payload
}

func decodeDashboard[T any](t *testing.T, payload []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(payload, &value); err != nil {
		t.Fatalf("decode %s: %v", payload, err)
	}
	return value
}

func TestDashboardServesDataWithoutLeakingSecrets(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	writeAppMemory(t, home, "USER.md", "- prefers concise answers\n")
	writeAppSkill(t, home, "deploy", "Deploy the service", "Run the deploy script.\n")

	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := runtime.store.CreateConversation(ctx, model.Conversation{
		ID: "conv-dashboard", Kind: model.ConversationCLI, Title: "Dashboard demo",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation() error = %v", err)
	}
	if err := runtime.store.CreateSession(ctx, model.Session{
		ID: "sess-dashboard", ConversationID: "conv-dashboard", Source: model.SourceCLI,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if err := runtime.store.BindSession(ctx, sqlite.Binding{
		SessionKey: "cli:local:dashboard", ConversationID: "conv-dashboard",
		ActiveSessionID: "sess-dashboard", UpdatedAt: now,
	}); err != nil {
		t.Fatalf("BindSession() error = %v", err)
	}
	queuedAt := now.Add(-30 * time.Second)
	if err := runtime.store.EnqueueSessionMessage(ctx, model.SessionQueueMessage{
		ID: "q-dashboard", SessionKey: "cli:local:dashboard", ConversationID: "conv-dashboard",
		Text: "queued text must not leak", State: model.SessionQueueQueued,
		Priority: 50, CreatedAt: queuedAt,
	}); err != nil {
		t.Fatalf("EnqueueSessionMessage() error = %v", err)
	}
	for _, message := range []model.Message{
		model.UserMessage("hello with api_key=sk-dashboard-secret-value"),
		model.AssistantMessage("acknowledged"),
	} {
		if _, err := runtime.store.AppendMessage(ctx, "sess-dashboard", message); err != nil {
			t.Fatalf("AppendMessage() error = %v", err)
		}
	}
	job, err := runtime.cronService.Create(ctx, cron.CreateRequest{
		Name: "dashboard-job", ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h", Prompt: "say hello", Paused: true,
	})
	if err != nil {
		t.Fatalf("cron Create() error = %v", err)
	}

	server := startDashboardAPI(t, runtime)

	// The static shell is public so a browser can load it before it has a token.
	status, shell := dashboardFetch(t, server, http.MethodGet, "/dashboard/", "", "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /dashboard/ status = %d body=%s", status, shell)
	}
	if !strings.Contains(string(shell), "Shelton Dashboard") {
		t.Errorf("dashboard shell does not contain the title")
	}
	status, _ = dashboardFetch(t, server, http.MethodGet, "/dashboard/app.js", "", "", nil)
	if status != http.StatusOK {
		t.Errorf("GET /dashboard/app.js status = %d", status)
	}

	// Data endpoints require the local API bearer token.
	status, payload := dashboardFetch(t, server, http.MethodGet, "/local/dashboard/sessions", "", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated sessions status = %d body=%s", status, payload)
	}
	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/sessions", "wrong-token", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("wrong-token sessions status = %d body=%s", status, payload)
	}

	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/sessions", dashboardTestToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET sessions status = %d body=%s", status, payload)
	}
	sessions := decodeDashboard[[]dashboard.SessionInfo](t, payload)
	if len(sessions) != 1 || sessions[0].ID != "sess-dashboard" {
		t.Fatalf("sessions = %+v", sessions)
	}
	if sessions[0].ConversationTitle != "Dashboard demo" {
		t.Errorf("conversation title = %q", sessions[0].ConversationTitle)
	}
	if sessions[0].Queue.Queued != 1 || sessions[0].Queue.OldestQueuedAt == nil ||
		sessions[0].Queue.OldestQueuedAt.Unix() != queuedAt.Unix() {
		t.Errorf("queue projection = %+v", sessions[0].Queue)
	}
	if bytes.Contains(payload, []byte("queued text must not leak")) {
		t.Error("queue payload leaked message text")
	}
	if !sessions[0].Live {
		t.Errorf("live capability = %v, want true", sessions[0].Live)
	}
	var rawSessions []map[string]any
	if err := json.Unmarshal(payload, &rawSessions); err != nil {
		t.Fatalf("decode raw sessions: %v", err)
	}
	for _, raw := range rawSessions {
		testutil.AssertObjectAllowedFields(t, raw,
			"id", "conversation_kind", "conversation_title", "live",
			"archived", "source", "model", "status", "started_at", "ended_at",
			"end_reason", "message_count", "tool_call_count", "usage", "queue")
	}
	testutil.AssertNoFieldSubstrings(t, payload, "conversation_id", "session_key",
		"active_session_id", "parent_session_id", "session_keys", "segments", "bindings")

	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/sessions/sess-dashboard", dashboardTestToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET session detail status = %d body=%s", status, payload)
	}
	rawDetail := testutil.AssertAllowedFields(t, payload,
		"id", "conversation_kind", "conversation_title", "live", "archived",
		"source", "model", "status", "started_at", "ended_at", "end_reason",
		"message_count", "tool_call_count", "usage", "queue", "messages", "truncated")
	testutil.AssertNoFieldSubstrings(t, payload, "conversation_id", "session_key",
		"active_session_id", "parent_session_id", "session_keys", "segments", "bindings")
	if messages, ok := rawDetail["messages"].([]any); ok {
		for _, item := range messages {
			message, ok := item.(map[string]any)
			if !ok {
				continue
			}
			testutil.AssertObjectAllowedFields(t, message,
				"id", "role", "tool_name", "text", "has_tool_calls", "created_at")
		}
	}
	detail := decodeDashboard[dashboard.SessionDetail](t, payload)
	if len(detail.Messages) != 2 {
		t.Fatalf("messages = %+v", detail.Messages)
	}
	if detail.Queue.Queued != 1 {
		t.Errorf("detail queue = %+v", detail.Queue)
	}
	for _, message := range detail.Messages {
		if strings.Contains(message.Text, "sk-dashboard-secret-value") {
			t.Errorf("transcript leaked an API key: %q", message.Text)
		}
	}
	if !strings.Contains(detail.Messages[0].Text, "[REDACTED]") {
		t.Errorf("transcript was not redacted: %q", detail.Messages[0].Text)
	}

	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/memory", dashboardTestToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET memory status = %d body=%s", status, payload)
	}
	sections := decodeDashboard[[]dashboard.MemorySection](t, payload)
	if len(sections) != 2 {
		t.Fatalf("memory sections = %+v", sections)
	}
	joined, _ := json.Marshal(sections)
	if strings.Contains(string(joined), "sk-dashboard-secret-value") {
		t.Errorf("memory payload leaked an API key: %s", joined)
	}

	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/skills", dashboardTestToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET skills status = %d body=%s", status, payload)
	}
	skills := decodeDashboard[[]dashboard.SkillInfo](t, payload)
	if len(skills) != 1 || skills[0].Name != "deploy" {
		t.Fatalf("skills = %+v", skills)
	}

	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/config", dashboardTestToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET config status = %d body=%s", status, payload)
	}
	if strings.Contains(string(payload), "api_key") && strings.Contains(string(payload), "sk-") {
		t.Errorf("config payload contains key material: %s", payload)
	}

	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/cron", dashboardTestToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET cron status = %d body=%s", status, payload)
	}
	jobs := decodeDashboard[[]dashboard.CronJobInfo](t, payload)
	if len(jobs) != 1 || jobs[0].ID != job.ID || !jobs[0].Paused {
		t.Fatalf("cron jobs = %+v", jobs)
	}

	headers := map[string]string{
		"X-Shelton-Dashboard": "1",
		"Origin":              server.URL,
	}
	status, payload = dashboardFetch(t, server, http.MethodPost,
		"/local/dashboard/cron/"+job.ID+"/resume", dashboardTestToken, `{"confirm":true}`, headers)
	if status != http.StatusOK {
		t.Fatalf("resume status = %d body=%s", status, payload)
	}
	resumed := decodeDashboard[dashboard.CronJobInfo](t, payload)
	if resumed.Paused {
		t.Errorf("job still paused after resume: %+v", resumed)
	}

	status, payload = dashboardFetch(t, server, http.MethodPost,
		"/local/dashboard/cron/"+job.ID+"/pause", dashboardTestToken, `{"confirm":false}`, headers)
	if status != http.StatusBadRequest {
		t.Fatalf("unconfirmed pause status = %d body=%s", status, payload)
	}
	status, payload = dashboardFetch(t, server, http.MethodPost,
		"/local/dashboard/cron/"+job.ID+"/pause", dashboardTestToken, `{"confirm":true}`,
		map[string]string{"X-Shelton-Dashboard": "1", "Origin": "http://evil.example"})
	if status != http.StatusForbidden {
		t.Fatalf("cross-origin pause status = %d body=%s", status, payload)
	}
	status, payload = dashboardFetch(t, server, http.MethodPost,
		"/local/dashboard/cron/"+job.ID+"/pause", dashboardTestToken, `{"confirm":true}`, headers)
	if status != http.StatusOK {
		t.Fatalf("pause status = %d body=%s", status, payload)
	}
	paused := decodeDashboard[dashboard.CronJobInfo](t, payload)
	if !paused.Paused {
		t.Errorf("job not paused: %+v", paused)
	}

	// Flush the asynchronous JSONL exporter before checking the export file.
	if err := runtime.audit.ExportPending(context.Background()); err != nil {
		t.Fatalf("ExportPending: %v", err)
	}
	// The confirmed mutation must reach the audit trail, and the dashboard can
	// read that trail back.
	logsPath := filepath.Join(runtime.paths.LogsDir(), "audit-"+time.Now().UTC().Format("2006-01-02")+".jsonl")
	raw, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if !strings.Contains(string(raw), `"dashboard.action"`) {
		t.Errorf("audit log missing dashboard.action: %s", raw)
	}
	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/logs?limit=50", dashboardTestToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET logs status = %d body=%s", status, payload)
	}
	events := decodeDashboard[[]dashboardAuditEvent](t, payload)
	found := false
	for _, event := range events {
		if event.Type == "dashboard.action" && event.Platform == "dashboard" {
			found = true
		}
	}
	if !found {
		t.Errorf("logs endpoint has no dashboard.action event: %+v", events)
	}

	status, payload = dashboardFetch(t, server, http.MethodGet, "/local/dashboard/usage?model=local/test-model", dashboardTestToken, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET usage status = %d body=%s", status, payload)
	}

	status, payload = dashboardFetch(t, server, http.MethodGet, "/healthz", "", "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /healthz status = %d body=%s", status, payload)
	}
	health := decodeDashboard[localapi.HealthReport](t, payload)
	if health.Status != localapi.HealthOK {
		t.Errorf("health status = %q body=%s", health.Status, payload)
	}
}

// dashboardAuditEvent mirrors observability.AuditEvent for decoding without
// importing internal fields the test does not assert.
type dashboardAuditEvent struct {
	Type     string `json:"type"`
	Platform string `json:"platform"`
}

func TestDashboardAuditTailReadsNewestLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit-2026-12-02.jsonl")
	var content strings.Builder
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&content, `{"type":"event.%d","status":"ok"}`+"\n", i)
	}
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatalf("write audit file: %v", err)
	}
	events, err := readAuditTail(path, 3)
	if err != nil {
		t.Fatalf("readAuditTail() error = %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Type != "event.7" || events[2].Type != "event.9" {
		t.Errorf("events = %+v", events)
	}
}

func TestDashboardConfigOmitsLiteralKeys(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	configContent := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key: sk-literal-provider-key
`, fake.URL)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(configContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	runtime := openTestRuntime(t, home)
	config, err := runtime.DashboardConfig(context.Background())
	if err != nil {
		t.Fatalf("DashboardConfig() error = %v", err)
	}
	if len(config.Providers) != 1 {
		t.Fatalf("providers = %+v", config.Providers)
	}
	provider := config.Providers[0]
	if !provider.HasKey || provider.KeyCount != 1 {
		t.Errorf("provider credential summary = %+v", provider)
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if strings.Contains(string(encoded), "sk-literal-provider-key") {
		t.Errorf("dashboard config leaked the literal key: %s", encoded)
	}
}
