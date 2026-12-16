package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"shelton/internal/app/agentops"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/agent"
	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/subagent"
)

// budgetModelServer answers the first request with an assistant tool call that
// spends exactly the configured per-turn token cap. A correct budget boundary
// cancels the tool batch, so any second request means the guard failed to stop
// the turn.
type budgetModelServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests int
}

func newBudgetModelServer(t *testing.T) *budgetModelServer {
	t.Helper()
	server := &budgetModelServer{}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		server.mu.Lock()
		server.requests++
		index := server.requests
		server.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if index == 1 {
			fmt.Fprint(w, `{
				"id": "chatcmpl-budget-1",
				"model": "test-model",
				"choices": [{"index": 0, "message": {"role": "assistant", "content": "",
					"tool_calls": [{"id": "call-budget-1", "type": "function",
						"function": {"name": "read_file", "arguments": "{\"path\":\"notes.txt\"}"}}]},
					"finish_reason": "tool_calls"}],
				"usage": {"prompt_tokens": 10, "completion_tokens": 0, "total_tokens": 10}
			}`)
			return
		}
		fmt.Fprint(w, `{
			"id": "chatcmpl-budget-2",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "unexpected follow-up"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 10, "completion_tokens": 1, "total_tokens": 11}
		}`)
	}))
	t.Cleanup(server.Close)
	return server
}

func (s *budgetModelServer) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// writeBudgetConfig writes a config whose token cap equals the fake server's
// first response (10 input tokens) and whose cost cap is already below that
// response's estimate ($0.01 at $1000/million). The token dimension wins at
// the first boundary; the cost dimension blocks the next turn from its
// persisted baseline.
func writeBudgetConfig(t *testing.T, home, baseURL, extra string) {
	t.Helper()
	workspace := t.TempDir()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
  pricing:
    local/test-model:
      input_per_million: 1000
providers:
  local:
    type: openai_chat
    base_url: %q
agent:
  workspace: %q
  max_tokens_per_turn: 10
  max_cost_per_session_usd: 0.000001
%s`, baseURL, workspace, extra)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func TestBudgetChatOneShotStopsAtTokenBoundary(t *testing.T) {
	home := t.TempDir()
	server := newBudgetModelServer(t)
	writeBudgetConfig(t, home, server.URL, "")

	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("do the sensitive task"),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if server.requestCount() != 1 {
		t.Errorf("model requests = %d, want 1 after the token cap was reached", server.requestCount())
	}
	if !strings.Contains(out.String(), "token budget") {
		t.Errorf("stdout = %q, want the deterministic token budget summary", out.String())
	}
	if !strings.Contains(errOut.String(), "note: budget reached") {
		t.Errorf("stderr = %q, want the budget note", errOut.String())
	}

	store := openChatStore(t, home)
	history, err := store.Messages(context.Background(), result.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("persisted history is invalid: %v", err)
	}

	auditFiles, err := filepath.Glob(filepath.Join(home, "logs", "audit-*.jsonl"))
	if err != nil || len(auditFiles) == 0 {
		t.Fatalf("audit log files = %v, %v", auditFiles, err)
	}
	data, err := os.ReadFile(auditFiles[0])
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	trail := string(data)
	if !strings.Contains(trail, `"type":"budget.exceeded"`) {
		t.Errorf("audit log has no budget.exceeded event:\n%s", trail)
	}
	if strings.Contains(trail, "do the sensitive task") {
		t.Error("audit log leaked the prompt text")
	}
}

func TestBudgetRuntimeServeCountsCostAcrossTurns(t *testing.T) {
	home := t.TempDir()
	server := newBudgetModelServer(t)
	writeBudgetConfig(t, home, server.URL, "")

	runtime := openTestRuntime(t, home)
	_, client := startTestAPI(t, runtime)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	if _, err := client.Submit(ctx, runtimeTestKey, "first task", false); err != nil {
		t.Fatalf("Submit(first) error = %v", err)
	}
	first := waitTurnFinished(t, stream, 10*time.Second)
	if last := first[len(first)-1]; last.Status != string(agent.TurnStatusBudgetExceeded) {
		t.Fatalf("first turn status = %q, want budget_exceeded", last.Status)
	}
	page, err := client.Messages(ctx, runtimeTestKey, 50)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if text := lastAssistantText(t, page); !strings.Contains(text, "token budget") {
		t.Errorf("first turn summary = %q, want a token budget message", text)
	}

	// The next turn starts from the persisted conversation cost and must be
	// stopped before any model call.
	if _, err := client.Submit(ctx, runtimeTestKey, "second task", false); err != nil {
		t.Fatalf("Submit(second) error = %v", err)
	}
	second := waitTurnFinished(t, stream, 10*time.Second)
	if last := second[len(second)-1]; last.Status != string(agent.TurnStatusBudgetExceeded) {
		t.Fatalf("second turn status = %q, want budget_exceeded", last.Status)
	}
	page, err = client.Messages(ctx, runtimeTestKey, 50)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if text := lastAssistantText(t, page); !strings.Contains(text, "cost budget") {
		t.Errorf("second turn summary = %q, want a cost budget message", text)
	}
	if server.requestCount() != 1 {
		t.Errorf("model requests = %d, want 1; the second turn must fail closed", server.requestCount())
	}

	// /new starts a new conversation, so the cost cap resets and the model is
	// reachable again.
	if _, err := runtime.NewSession(ctx, runtimeTestKey); err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	stream, err = client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe(after new) error = %v", err)
	}
	if _, err := client.Submit(ctx, runtimeTestKey, "third task", false); err != nil {
		t.Fatalf("Submit(third) error = %v", err)
	}
	third := waitTurnFinished(t, stream, 10*time.Second)
	if last := third[len(third)-1]; last.Status != string(agent.TurnStatusCompleted) {
		t.Fatalf("third turn status = %q, want completed after /new", last.Status)
	}
	if server.requestCount() != 2 {
		t.Errorf("model requests = %d, want 2 after /new reset the cost baseline", server.requestCount())
	}
}

func TestBudgetCronRunUsesSummaryAsOutput(t *testing.T) {
	home := t.TempDir()
	server := newBudgetModelServer(t)
	writeBudgetConfig(t, home, server.URL, "")

	runtime := openTestRuntime(t, home)
	executor := newTestCronExecutor(t, runtime)
	executor.Audit = runtime.audit
	executor.BudgetCounters = runtime.budgetCounters

	job := model.CronJob{ID: "job-budget", Prompt: "summarize the day", Workdir: t.TempDir()}
	execution, err := executor.Execute(context.Background(), job, "run-budget")
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if execution.SessionID == "" {
		t.Error("cron run has no session id")
	}
	if !strings.Contains(execution.Output, "token budget") {
		t.Errorf("cron output = %q, want the budget summary", execution.Output)
	}
	if server.requestCount() != 1 {
		t.Errorf("model requests = %d, want 1", server.requestCount())
	}
}

func TestBudgetSubagentTerminatesIndependently(t *testing.T) {
	home := t.TempDir()
	server := newBudgetModelServer(t)
	writeBudgetConfig(t, home, server.URL, "")

	runtime := openTestRuntime(t, home)
	broker, err := newCronApprovalBroker(runtime.Config(), runtime.Logger(), runtime.audit)
	if err != nil {
		t.Fatalf("newCronApprovalBroker() error = %v", err)
	}
	executor := &agentops.SubagentExecutor{
		Cfg:            runtime.Config(),
		Paths:          runtime.Paths(),
		Store:          runtime.store,
		Router:         runtime.router,
		Memories:       runtime.memories,
		Skills:         runtime.skills,
		Approvals:      broker,
		MCP:            runtime.mcp,
		Logger:         runtime.Logger(),
		Audit:          runtime.audit,
		BudgetCounters: runtime.budgetCounters,
	}
	execution, err := executor.Execute(context.Background(), subagent.ExecutorRequest{
		JobID:          "job-budget",
		Goal:           "child task",
		InheritedTools: []string{"read_file"},
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if execution.ChildConversationID == "" {
		t.Error("child execution has no conversation id")
	}
	if !strings.HasPrefix(execution.Summary, "[budget reached] ") ||
		!strings.Contains(execution.Summary, "token budget") {
		t.Errorf("child summary = %q, want a marked budget summary", execution.Summary)
	}
	if server.requestCount() != 1 {
		t.Errorf("model requests = %d, want 1", server.requestCount())
	}
}

func TestBudgetGatewayChannelsDeliverSummaries(t *testing.T) {
	cases := []struct {
		name     string
		platform gateway.Platform
		channel  string
		authKind gateway.AuthKind
	}{
		{name: "telegram", platform: gateway.PlatformTelegram, channel: "telegram", authKind: gateway.AuthAllowlist},
		{name: "webhook", platform: gateway.PlatformWebhook, channel: "webhook", authKind: gateway.AuthHMAC},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			server := newBudgetModelServer(t)
			writeBudgetConfig(t, home, server.URL, `gateway:
  control_plane:
    enabled: true
`)

			runtime := openTestRuntime(t, home)
			plane, err := newLocalCommandPlane(runtime)
			if err != nil {
				t.Fatalf("newLocalCommandPlane() error = %v", err)
			}
			adapter := newFakeControlPlaneAdapter(tc.channel)
			spec := &externalChannelSpec{
				platform: tc.platform,
				channel:  tc.channel,
				adapter:  adapter,
				authorizer: gateway.NewAuthorizer(gateway.AuthOptions{
					Platform: tc.channel, AllowAllUsers: true,
				}, nil),
				authKind: tc.authKind,
				logger:   runtime.Logger(),
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cp, err := newGatewayControlPlane(ctx, runtime, plane, []*externalChannelSpec{spec})
			if err != nil {
				t.Fatalf("newGatewayControlPlane() error = %v", err)
			}
			defer func() { _ = cp.stop() }()
			outbox, err := startOutbox(ctx, runtime, cp)
			if err != nil {
				t.Fatalf("startOutbox() error = %v", err)
			}
			defer func() { _ = stopOutbox(outbox) }()

			event := gateway.MessageEvent{
				Platform:   tc.platform,
				ChatType:   gateway.ChatPrivate,
				ChatID:     "chat-1",
				UserID:     "user-1",
				UserName:   "Ada",
				MessageID:  "msg-1",
				Text:       "first request",
				ReceivedAt: time.Now().UTC(),
			}
			adapter.deliver(t, event)
			messages := waitForOutbound(t, adapter, 1, 10*time.Second)
			if !strings.Contains(messages[0].Text, "token budget") {
				t.Errorf("first outbound = %q, want the token budget summary", messages[0].Text)
			}

			event.MessageID = "msg-2"
			event.Text = "second request"
			event.ReceivedAt = time.Now().UTC()
			adapter.deliver(t, event)
			messages = waitForOutbound(t, adapter, 2, 10*time.Second)
			if !strings.Contains(messages[1].Text, "cost budget") {
				t.Errorf("second outbound = %q, want the cost budget summary", messages[1].Text)
			}
			if server.requestCount() != 1 {
				t.Errorf("model requests = %d, want 1", server.requestCount())
			}
		})
	}
}

func TestBudgetSubagentUsesParentConversationTreeUsage(t *testing.T) {
	home := t.TempDir()
	server := newBudgetModelServer(t)
	writeBudgetConfig(t, home, server.URL, "")

	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := runtime.store.CreateConversation(ctx, model.Conversation{
		ID: "conv-root", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := runtime.store.CreateSession(ctx, model.Session{
		ID: "sess-root", ConversationID: "conv-root", Source: model.SourceCLI,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := runtime.store.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-root", Usage: model.Usage{InputTokens: 100, CostUSD: 1},
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("RecordUsage: %v", err)
	}
	broker, err := newCronApprovalBroker(runtime.Config(), runtime.Logger(), runtime.audit)
	if err != nil {
		t.Fatalf("newCronApprovalBroker: %v", err)
	}
	executor := &agentops.SubagentExecutor{
		Cfg: runtime.Config(), Paths: runtime.Paths(), Store: runtime.store,
		Router: runtime.router, Memories: runtime.memories, Skills: runtime.skills,
		Approvals: broker, MCP: runtime.mcp, Logger: runtime.Logger(),
		Audit: runtime.audit, BudgetCounters: runtime.budgetCounters,
	}
	execution, err := executor.Execute(ctx, subagent.ExecutorRequest{
		JobID: "job-tree", ParentConversationID: "conv-root", ParentSessionID: "sess-root",
		Goal: "child task", InheritedTools: []string{"read_file"},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.HasPrefix(execution.Summary, "[budget reached] ") ||
		!strings.Contains(execution.Summary, "cost budget") {
		t.Fatalf("summary = %q, want a cost budget summary", execution.Summary)
	}
	if server.requestCount() != 0 {
		t.Fatalf("model requests = %d, want 0 before any child model call", server.requestCount())
	}
}
