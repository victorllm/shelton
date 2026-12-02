package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/provider/fake"
	"shelton/internal/store/sqlite"
)

type eventRecorder struct {
	mu     sync.Mutex
	events []model.Event
}

func (r *eventRecorder) Emit(_ context.Context, event model.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *eventRecorder) byType(eventType model.EventType) []model.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []model.Event
	for _, event := range r.events {
		if event.Type == eventType {
			out = append(out, event)
		}
	}
	return out
}

func smallContextModel() provider.ModelInfo {
	return provider.ModelInfo{
		ID:              testModelID,
		Provider:        "test",
		ContextWindow:   800,
		MaxOutputTokens: 128,
		SupportsTools:   true,
		Known:           true,
	}
}

func newContextRunner(t *testing.T, store *sqlite.Store, p provider.Provider, info provider.ModelInfo, options agent.Options) *agent.Runner {
	t.Helper()
	options.Logger = discardLogger()
	runner, err := agent.NewRunner(store, provider.Target{
		Provider:     p,
		ProviderName: "test",
		Model:        testModelID,
		Info:         info,
	}, options)
	if err != nil {
		t.Fatalf("NewRunner() error = %v", err)
	}
	return runner
}

func longText(prefix string) string {
	return prefix + "-" + strings.Repeat("context ", 30)
}

func TestRunnerCompactsBeforeModelCall(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	seed := []model.Message{
		model.UserMessage(longText("first-goal")),
		model.AssistantMessage(longText("first-reply")),
		model.UserMessage(longText("second-goal")),
		model.AssistantMessage(longText("second-reply")),
	}
	if _, err := store.AppendMessages(ctx, testSessionID, seed); err != nil {
		t.Fatalf("seed history: %v", err)
	}

	provider := fake.New("fake",
		provider.Response{Message: model.AssistantMessage("## Goal\nContinue the context work.")},
		provider.Response{Message: model.AssistantMessage("final answer")},
	)
	recorder := &eventRecorder{}
	runner := newContextRunner(t, store, provider, smallContextModel(), agent.Options{
		ProtectLastN:       2,
		PreflightThreshold: 0.5,
		EventSink:          recorder,
	})

	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: longText("third-goal")})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusCompleted {
		t.Fatalf("status = %q, want completed", result.Status)
	}
	if result.SessionID == testSessionID {
		t.Fatal("turn did not move to a compressed child session")
	}
	if got := provider.Calls(); got != 2 {
		t.Fatalf("provider calls = %d, want 2 (summary + answer)", got)
	}
	requests := provider.Requests()
	summaryRequest := requests[0]
	if len(summaryRequest.System) == 0 || !strings.Contains(summaryRequest.System[0].Text, "You compress earlier conversation") {
		t.Fatal("first provider call is not the summary request")
	}
	if !strings.Contains(summaryRequest.Messages[0].Text(), "<conversation_transcript>") {
		t.Fatal("summary request does not wrap the transcript")
	}
	answerRequest := requests[1]
	answerSystem := renderSystem(answerRequest.System)
	if !strings.Contains(answerSystem, "## Context summary") {
		t.Fatal("continuation request does not contain the context summary block")
	}
	if !strings.Contains(answerSystem, "Continue the context work.") {
		t.Fatal("continuation request lost the summary text")
	}
	if len(answerRequest.Messages) != 3 {
		t.Fatalf("continuation request has %d messages, want protected tail of 3", len(answerRequest.Messages))
	}
	if answerRequest.Messages[0].Role != model.RoleUser || !strings.Contains(answerRequest.Messages[0].Text(), "second-goal") {
		t.Fatalf("continuation tail starts with %+v", answerRequest.Messages[0])
	}

	parent, err := store.GetSession(ctx, testSessionID)
	if err != nil {
		t.Fatalf("GetSession(parent) error = %v", err)
	}
	if parent.Status != model.SessionEnded || parent.EndReason != model.SessionEndReasonCompressed {
		t.Fatalf("parent = status %q reason %q", parent.Status, parent.EndReason)
	}
	parentMessages, err := store.Messages(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Messages(parent) error = %v", err)
	}
	if len(parentMessages) != 5 {
		t.Fatalf("parent messages = %d, want 5 preserved (seed + new user)", len(parentMessages))
	}
	child, err := store.GetSession(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("GetSession(child) error = %v", err)
	}
	if child.ParentSessionID != testSessionID {
		t.Errorf("child parent = %q", child.ParentSessionID)
	}
	if summary := child.Metadata[model.SessionMetadataContextSummary]; !strings.Contains(summary, "Continue the context work.") {
		t.Errorf("child summary metadata = %q", summary)
	}
	childMessages, err := store.Messages(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("Messages(child) error = %v", err)
	}
	if len(childMessages) != 4 || childMessages[len(childMessages)-1].Text() != "final answer" {
		t.Fatalf("child messages = %+v", childMessages)
	}

	hits, err := store.SearchMessages(ctx, "first-goal", 5)
	if err != nil {
		t.Fatalf("SearchMessages() error = %v", err)
	}
	if len(hits) != 1 || hits[0].SessionID != testSessionID {
		t.Fatalf("old message not searchable: %+v", hits)
	}

	compressedEvents := recorder.byType(model.EventContextCompressed)
	if len(compressedEvents) != 1 {
		t.Fatalf("context.compressed events = %d, want 1", len(compressedEvents))
	}
	var data map[string]any
	if err := json.Unmarshal(compressedEvents[0].Data, &data); err != nil {
		t.Fatalf("decode event data: %v", err)
	}
	if data["from_session_id"] != testSessionID || data["to_session_id"] != result.SessionID {
		t.Errorf("event data = %v", data)
	}

	rawSnapshot, err := store.SessionPromptSnapshot(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("SessionPromptSnapshot() error = %v", err)
	}
	if !strings.Contains(string(rawSnapshot), "context_summary") {
		t.Fatal("persisted child prompt snapshot lacks the context summary block")
	}
}

func renderSystem(blocks []provider.Block) string {
	texts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		texts = append(texts, block.Text)
	}
	return strings.Join(texts, "\n\n")
}

func TestRunnerCompactionFallsBackWhenSummaryFails(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	seed := []model.Message{
		model.UserMessage(longText("first-goal")),
		model.AssistantMessage(longText("first-reply")),
		model.UserMessage(longText("second-goal")),
		model.AssistantMessage(longText("second-reply")),
	}
	if _, err := store.AppendMessages(ctx, testSessionID, seed); err != nil {
		t.Fatalf("seed history: %v", err)
	}

	scripted := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		if call == 1 {
			return nil, errors.New("summary provider unavailable")
		}
		return staticEvents(provider.Response{Message: model.AssistantMessage("answer after fallback")}), nil
	}}
	recorder := &eventRecorder{}
	runner := newContextRunner(t, store, scripted, smallContextModel(), agent.Options{
		ProtectLastN:       2,
		PreflightThreshold: 0.5,
		EventSink:          recorder,
	})

	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: longText("third-goal")})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusCompleted || result.Message.Text() != "answer after fallback" {
		t.Fatalf("result = %+v", result)
	}
	child, err := store.GetSession(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("GetSession(child) error = %v", err)
	}
	if summary := child.Metadata[model.SessionMetadataContextSummary]; !strings.Contains(summary, "压缩摘要降级生成") {
		t.Fatalf("deterministic fallback marker missing: %q", summary)
	}
	events := recorder.byType(model.EventContextCompressed)
	if len(events) != 1 {
		t.Fatalf("context.compressed events = %d", len(events))
	}
	var data map[string]any
	if err := json.Unmarshal(events[0].Data, &data); err != nil {
		t.Fatalf("decode event data: %v", err)
	}
	if data["summary_fallback"] != true {
		t.Errorf("event fallback flag = %v", data["summary_fallback"])
	}
}

func TestRunnerManualCompact(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	seed := []model.Message{
		model.UserMessage(longText("first-goal")),
		model.AssistantMessage(longText("first-reply")),
		model.UserMessage(longText("second-goal")),
		model.AssistantMessage(longText("second-reply")),
	}
	if _, err := store.AppendMessages(ctx, testSessionID, seed); err != nil {
		t.Fatalf("seed history: %v", err)
	}
	provider := fake.New("fake", provider.Response{
		Message: model.AssistantMessage("## Goal\nManual summary."),
	})
	runner := newContextRunner(t, store, provider, testModelInfo(), agent.Options{ProtectLastN: 2})

	compacted, err := runner.Compact(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	if !compacted.Compressed || compacted.MessagesSummarized != 2 {
		t.Fatalf("Compact() = %+v", compacted)
	}
	if compacted.SessionID == testSessionID || compacted.PreviousSessionID != testSessionID {
		t.Fatalf("session ids = %+v", compacted)
	}
	child, err := store.GetSession(ctx, compacted.SessionID)
	if err != nil {
		t.Fatalf("GetSession(child) error = %v", err)
	}
	if child.ParentSessionID != testSessionID {
		t.Errorf("child parent = %q", child.ParentSessionID)
	}

	again, err := runner.Compact(ctx, compacted.SessionID)
	if err != nil {
		t.Fatalf("second Compact() error = %v", err)
	}
	if again.Compressed {
		t.Fatal("short child history was compacted again")
	}
	if provider.Calls() != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.Calls())
	}
}

func TestRunnerMicroCompactsLargeToolResult(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	call, err := model.NewToolCall("call-big", "terminal", map[string]string{"command": "cat big.log"})
	if err != nil {
		t.Fatalf("NewToolCall: %v", err)
	}
	bigOutput := strings.Repeat("0123456789abcdef", 400)
	toolResult := model.ToolResult{CallID: "call-big", Name: "terminal", Content: bigOutput}.Message()
	if _, err := store.AppendMessages(ctx, testSessionID, []model.Message{
		model.UserMessage("run the tool"),
		{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{call}},
		toolResult,
		model.AssistantMessage("tool finished"),
	}); err != nil {
		t.Fatalf("seed history: %v", err)
	}

	artifacts := t.TempDir()
	provider := fake.New("fake", provider.Response{Message: model.AssistantMessage("done")})
	runner := newContextRunner(t, store, provider, testModelInfo(), agent.Options{
		ArtifactsDir:      artifacts,
		MicroCompactChars: 1000,
	})

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "continue"}); err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	requests := provider.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider calls = %d", len(requests))
	}
	var preview string
	for _, message := range requests[0].Messages {
		if message.Role == model.RoleTool {
			preview = message.Text()
			break
		}
	}
	if preview == "" {
		t.Fatal("request lost the tool result")
	}
	if !strings.Contains(preview, "output truncated") || !strings.Contains(preview, "artifact:") {
		t.Fatalf("tool result was not replaced by a preview: %q", preview)
	}
	if strings.Contains(preview, bigOutput) {
		t.Fatal("request still contains the full tool output")
	}

	artifactPath := filepath.Join(artifacts, testConversationID, "turn-1", "call-big.txt")
	data, err := os.ReadFile(artifactPath)
	if err != nil {
		// Turn ids are process-wide; locate the artifact instead of assuming 1.
		matches, globErr := filepath.Glob(filepath.Join(artifacts, testConversationID, "*", "call-big.txt"))
		if globErr != nil || len(matches) != 1 {
			t.Fatalf("artifact not found (%v, matches=%v)", err, matches)
		}
		artifactPath = matches[0]
		data, err = os.ReadFile(artifactPath)
		if err != nil {
			t.Fatalf("read artifact: %v", err)
		}
	}
	if string(data) != bigOutput {
		t.Fatal("artifact does not preserve the full tool output")
	}
	stored, err := store.Messages(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if stored[2].Text() != bigOutput {
		t.Fatal("persisted history was truncated by micro-compaction")
	}
}

func TestRunnerCompactionPreservesToolPairs(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	call, err := model.NewToolCall("call-1", "read_file", map[string]string{"path": "a.txt"})
	if err != nil {
		t.Fatalf("NewToolCall: %v", err)
	}
	seed := []model.Message{
		model.UserMessage(longText("first-goal")),
		model.AssistantMessage(longText("first-reply")),
		model.UserMessage(longText("tool-turn")),
		{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{call}},
		model.ToolResult{CallID: "call-1", Name: "read_file", Content: longText("file")}.Message(),
		model.AssistantMessage(longText("tool-reply")),
	}
	if _, err := store.AppendMessages(ctx, testSessionID, seed); err != nil {
		t.Fatalf("seed history: %v", err)
	}
	provider := fake.New("fake",
		provider.Response{Message: model.AssistantMessage("## Goal\nKeep tool pairs.")},
		provider.Response{Message: model.AssistantMessage("done")},
	)
	runner := newContextRunner(t, store, provider, testModelInfo(), agent.Options{ProtectLastN: 3})

	compacted, err := runner.Compact(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	if !compacted.Compressed {
		t.Fatal("expected compaction")
	}
	childMessages, err := store.Messages(ctx, compacted.SessionID)
	if err != nil {
		t.Fatalf("Messages(child) error = %v", err)
	}
	// The boundary request (last 3 messages) starts inside the tool group, so
	// the protected tail backs up to the user message and keeps the pair.
	if len(childMessages) != 4 {
		t.Fatalf("child tail = %d messages, want 4: %+v", len(childMessages), roleSummary(childMessages))
	}
	if childMessages[0].Role != model.RoleUser || childMessages[1].ToolCalls == nil {
		t.Fatalf("tool pair split: %v", roleSummary(childMessages))
	}
	if err := model.ValidateSequence(childMessages); err != nil {
		t.Fatalf("child history invalid: %v", err)
	}
}

func TestRunnerRejectsEndedSession(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if _, err := store.CompactSession(ctx, testSessionID, model.Session{
		ID:              "sess-child",
		ConversationID:  testConversationID,
		ParentSessionID: testSessionID,
		Source:          model.SourceCLI,
		Status:          model.SessionActive,
	}, []model.Message{model.UserMessage("recent")}); err != nil {
		t.Fatalf("CompactSession() error = %v", err)
	}
	provider := fake.New("fake")
	runner := newContextRunner(t, store, provider, testModelInfo(), agent.Options{})
	_, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "hello"})
	if !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("RunTurn(ended) = %v, want conflict", err)
	}
}

func roleSummary(messages []model.Message) string {
	roles := make([]string, len(messages))
	for i, message := range messages {
		roles[i] = fmt.Sprintf("%d:%s", i, message.Role)
	}
	return strings.Join(roles, ",")
}

func TestRunnerResumesCompressedSessionSnapshot(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	seed := []model.Message{
		model.UserMessage(longText("first-goal")),
		model.AssistantMessage(longText("first-reply")),
		model.UserMessage(longText("second-goal")),
		model.AssistantMessage(longText("second-reply")),
	}
	if _, err := store.AppendMessages(ctx, testSessionID, seed); err != nil {
		t.Fatalf("seed history: %v", err)
	}
	summarizer := fake.New("fake", provider.Response{
		Message: model.AssistantMessage("## Goal\nResume summary."),
	})
	firstRunner := newContextRunner(t, store, summarizer, testModelInfo(), agent.Options{ProtectLastN: 2})
	compacted, err := firstRunner.Compact(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}

	answerProvider := fake.New("fake", provider.Response{Message: model.AssistantMessage("resumed answer")})
	secondRunner := newContextRunner(t, store, answerProvider, testModelInfo(), agent.Options{ProtectLastN: 2})
	result, err := secondRunner.RunTurn(ctx, agent.TurnInput{SessionID: compacted.SessionID, Text: "continue"})
	if err != nil {
		t.Fatalf("RunTurn() after resume error = %v", err)
	}
	if result.SessionID != compacted.SessionID {
		t.Fatalf("resume created a new segment: %q -> %q", compacted.SessionID, result.SessionID)
	}
	requests := answerProvider.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(requests))
	}
	system := renderSystem(requests[0].System)
	if !strings.Contains(system, "## Context summary") || !strings.Contains(system, "Resume summary.") {
		t.Fatal("resumed prompt lost the persisted context summary")
	}
}

func TestRunnerManualCompactUsesSummaryTarget(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	seed := []model.Message{
		model.UserMessage(longText("first-goal")),
		model.AssistantMessage(longText("first-reply")),
		model.UserMessage(longText("second-goal")),
		model.AssistantMessage(longText("second-reply")),
	}
	if _, err := store.AppendMessages(ctx, testSessionID, seed); err != nil {
		t.Fatalf("seed history: %v", err)
	}

	primary := fake.New("primary")
	summary := fake.New("summary", provider.Response{
		Message: model.AssistantMessage("## Goal\nAuxiliary summary."),
		Usage:   model.Usage{InputTokens: 40, OutputTokens: 10},
	})
	summaryInfo := provider.ModelInfo{
		ID:              "summary-model",
		Provider:        "aux",
		ContextWindow:   4096,
		MaxOutputTokens: 512,
		Known:           true,
		Pricing: &provider.Pricing{
			InputPerMillion:  1,
			OutputPerMillion: 2,
		},
	}
	runner := newContextRunner(t, store, primary, testModelInfo(), agent.Options{
		ProtectLastN: 2,
		SummaryTarget: &provider.Target{
			Provider:     summary,
			ProviderName: "aux",
			Model:        "summary-model",
			Info:         summaryInfo,
		},
	})

	compacted, err := runner.Compact(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	if !compacted.Compressed {
		t.Fatal("Compact() did not compact")
	}
	if primary.Calls() != 0 {
		t.Errorf("primary calls = %d, want 0", primary.Calls())
	}
	if summary.Calls() != 1 {
		t.Fatalf("summary calls = %d, want 1", summary.Calls())
	}
	requests := summary.Requests()
	if len(requests) != 1 || requests[0].Model != "summary-model" {
		t.Errorf("summary request = %#v", requests)
	}

	usage, err := store.QueryUsage(ctx, model.UsageFilter{SessionID: testSessionID})
	if err != nil {
		t.Fatalf("QueryUsage() error = %v", err)
	}
	if usage.Calls != 1 || usage.Usage.InputTokens != 40 || usage.Usage.OutputTokens != 10 {
		t.Fatalf("usage = %#v", usage)
	}
	if usage.Usage.CostUSD != 0.00006 {
		t.Errorf("cost = %v, want 0.00006", usage.Usage.CostUSD)
	}
	if len(usage.ByModel) != 1 || usage.ByModel[0].Key != "summary-model" {
		t.Errorf("by model = %#v", usage.ByModel)
	}
}
