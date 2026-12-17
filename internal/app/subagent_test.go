package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/policy/policytest"
	"shelton/internal/provider"
	"shelton/internal/store/sqlite"
	"shelton/internal/subagent"
	"shelton/internal/tool"
)

func TestInheritedSubagentToolsFiltersAndDeduplicates(t *testing.T) {
	inherited := []string{
		"read_file", " delegate_task ", "memory", "skill_manage", "cronjob",
		"code_execution", "clarify", "send_message", "terminal", "read_file", "",
		"skills_list", "session_search",
	}
	got := inheritedSubagentTools(inherited)
	want := []string{"read_file", "terminal", "skills_list", "session_search"}
	if len(got) != len(want) {
		t.Fatalf("inherited tools = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("inherited tools = %v, want %v", got, want)
		}
	}
	if got := inheritedSubagentTools([]string{"delegate_task", "memory"}); len(got) != 0 {
		t.Errorf("all-excluded result = %v", got)
	}
}

func TestChildPromptIncludesGoalAndContextOnly(t *testing.T) {
	prompt := childPrompt(subagent.ExecutorRequest{Goal: "inspect alpha", Context: "context detail"})
	if !strings.Contains(prompt, "Goal:\ninspect alpha") ||
		!strings.Contains(prompt, "Context:\ncontext detail") {
		t.Fatalf("prompt = %q", prompt)
	}
	if strings.Contains(prompt, "please delegate") {
		t.Error("child prompt leaked parent text")
	}
}

func TestChatWithoutDelegationDoesNotAdvertiseDelegateTask(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	var mu sync.Mutex
	var toolNames []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var request capturedWireRequest
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		toolNames = toolNames[:0]
		for _, definition := range request.Tools {
			toolNames = append(toolNames, definition.Function.Name)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, m1CompletionJSON(t, "no delegation"))
	}))
	t.Cleanup(server.Close)
	writeM1Config(t, home, server.URL, workspace, "delegation:\n  enabled: false\n")

	var out, errOut bytes.Buffer
	if _, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("hello"),
		Out:     &out,
		Err:     &errOut,
	}); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	mu.Lock()
	names := append([]string(nil), toolNames...)
	mu.Unlock()
	for _, name := range names {
		if name == "delegate_task" {
			t.Fatalf("delegate_task was advertised with delegation disabled: %v", names)
		}
	}
	if len(names) == 0 {
		t.Fatal("no tools were advertised")
	}
}

func TestSetupSubagentDelegationDisabled(t *testing.T) {
	manager, err := setupSubagentDelegation(&config.Config{Delegation: config.DelegationConfig{Enabled: false}},
		config.Paths{}, &sqlite.Store{}, &provider.Router{}, nil, nil, nil,
		tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()}), nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("setupSubagentDelegation() error = %v", err)
	}
	if manager != nil {
		t.Fatal("manager is non-nil when delegation is disabled")
	}
}

type capturedWireRequest struct {
	Messages []wireMessage `json:"messages"`
	Tools    []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func batchIDFromToolMessages(messages []wireMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != "tool" {
			continue
		}
		var payload struct {
			BatchID string `json:"batch_id"`
		}
		if err := json.Unmarshal([]byte(messages[i].Content), &payload); err == nil && payload.BatchID != "" {
			return payload.BatchID
		}
	}
	return ""
}

func waitForTerminalSubagentJob(t *testing.T, store *sqlite.Store, batchID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		jobs, err := store.SubagentBatchJobs(context.Background(), batchID)
		if err == nil && len(jobs) == 1 && jobs[0].Status.Terminal() {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("subagent job %s did not reach a terminal state", batchID)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestChatDelegatesInIsolationAndDeliversSummaryNextTurn(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	extra := `delegation:
  enabled: true
  max_concurrent_children: 1
  max_iterations: 10
  max_spawn_depth: 1
`
	// A second Store instance reads job state while Chat is running. WAL allows
	// concurrent readers, which lets the fake provider wait until the child
	// completion is durable before ending the parent turn.
	readStore := openChatStore(t, home)
	var mu sync.Mutex
	var requests []capturedWireRequest
	childDone := make(chan struct{})
	var childOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var request capturedWireRequest
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, request)
		mu.Unlock()

		var all strings.Builder
		for _, message := range request.Messages {
			all.WriteString(message.Content)
			all.WriteByte('\n')
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(all.String(), "You are a subagent executing one delegated task"):
			childOnce.Do(func() { close(childDone) })
			_, _ = io.WriteString(w, m1CompletionJSON(t, "child summary: alpha inspected"))
		case strings.Contains(all.String(), "[subagent completion]"):
			_, _ = io.WriteString(w, m1CompletionJSON(t, "parent saw child summary"))
		case len(request.Messages) > 0 && request.Messages[len(request.Messages)-1].Role == "tool":
			select {
			case <-childDone:
			case <-time.After(10 * time.Second):
				t.Error("child agent did not run")
			}
			batchID := batchIDFromToolMessages(request.Messages)
			if batchID == "" {
				t.Error("parent tool request has no batch id")
			} else {
				waitForTerminalSubagentJob(t, readStore, batchID)
			}
			_, _ = io.WriteString(w, m1CompletionJSON(t, "parent turn done"))
		default:
			_, _ = io.WriteString(w, m1ToolCallJSON(t, "call-delegate", "delegate_task",
				map[string]any{"goal": "inspect alpha", "context": "context detail"}))
		}
	}))
	t.Cleanup(server.Close)

	writeM1Config(t, home, server.URL, workspace, extra)
	var out, errOut bytes.Buffer
	result, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		Version: "test",
		In:      strings.NewReader("please delegate\nnext\n"),
		Out:     &out,
		Err:     &errOut,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v\nstderr: %s", err, errOut.String())
	}
	if result.Turns != 2 {
		t.Fatalf("turns = %d, want 2", result.Turns)
	}
	output := out.String()
	if !strings.Contains(output, "parent turn done") || !strings.Contains(output, "parent saw child summary") {
		t.Fatalf("stdout = %q", output)
	}

	mu.Lock()
	all := make([]capturedWireRequest, len(requests))
	copy(all, requests)
	mu.Unlock()

	var childRequest *capturedWireRequest
	var noticeRequest *capturedWireRequest
	for i := range all {
		var joined strings.Builder
		for _, message := range all[i].Messages {
			joined.WriteString(message.Content)
		}
		text := joined.String()
		if strings.Contains(text, "You are a subagent executing one delegated task") {
			childRequest = &all[i]
		}
		if strings.Contains(text, "[subagent completion]") {
			noticeRequest = &all[i]
		}
	}
	if childRequest == nil {
		t.Fatal("no child model request was captured")
	}
	if len(childRequest.Messages) != 2 {
		t.Fatalf("child request messages = %d, want system+goal only: %+v",
			len(childRequest.Messages), childRequest.Messages)
	}
	childText := childRequest.Messages[1].Content
	if strings.Contains(childText, "please delegate") || !strings.Contains(childText, "inspect alpha") {
		t.Fatalf("child prompt = %q", childText)
	}
	for _, definition := range childRequest.Tools {
		switch definition.Function.Name {
		case "delegate_task", "memory", "skill_manage", "cronjob":
			t.Errorf("child was offered forbidden tool %q", definition.Function.Name)
		}
	}
	if noticeRequest == nil {
		t.Fatal("no completion notice reached the parent model")
	}
	noticeText := ""
	for _, message := range noticeRequest.Messages {
		if strings.Contains(message.Content, "[subagent completion]") {
			noticeText = message.Content
		}
	}
	if !strings.Contains(noticeText, "child summary: alpha inspected") {
		t.Fatalf("notice = %q", noticeText)
	}

	store := openChatStore(t, home)
	ctx := context.Background()
	parentMessages, err := store.Messages(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("parent messages: %v", err)
	}
	foundNotice := false
	for _, message := range parentMessages {
		if strings.Contains(message.Text(), "child summary: alpha inspected") {
			foundNotice = true
			if message.Role != model.RoleUser {
				t.Errorf("notice role = %q", message.Role)
			}
		}
	}
	if !foundNotice {
		t.Fatalf("parent history is missing the notice: %+v", parentMessages)
	}

	var batchID string
	for _, message := range parentMessages {
		if message.Role != model.RoleTool {
			continue
		}
		var payload struct {
			BatchID string `json:"batch_id"`
			OK      bool   `json:"ok"`
		}
		if err := json.Unmarshal([]byte(message.Text()), &payload); err == nil && payload.BatchID != "" {
			batchID = payload.BatchID
		}
	}
	if batchID == "" {
		t.Fatal("delegate_task result did not contain a batch id")
	}
	jobs, err := store.SubagentBatchJobs(ctx, batchID)
	if err != nil {
		t.Fatalf("SubagentBatchJobs() error = %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v", jobs)
	}
	job := jobs[0]
	if job.Status != model.SubagentDone || job.DeliveredAt == nil ||
		job.Result != "child summary: alpha inspected" || job.ChildConversationID == "" {
		t.Fatalf("job = %+v", job)
	}
	childSession, err := store.ActiveSession(ctx, job.ChildConversationID)
	if err != nil {
		t.Fatalf("child active session: %v", err)
	}
	if childSession.Source != model.SourceSubagent || childSession.ParentSessionID != result.SessionID {
		t.Errorf("child session = %+v", childSession)
	}
	childMessages, err := store.Messages(ctx, childSession.ID)
	if err != nil {
		t.Fatalf("child messages: %v", err)
	}
	if len(childMessages) != 2 || childMessages[0].Role != model.RoleUser ||
		childMessages[1].Text() != "child summary: alpha inspected" {
		t.Fatalf("child history = %+v", childMessages)
	}
}
