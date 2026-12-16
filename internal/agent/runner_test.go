package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/prompt"
	"shelton/internal/provider"
	"shelton/internal/provider/fake"
	"shelton/internal/store/sqlite"
)

const (
	testConversationID = "conv-1"
	testSessionID      = "sess-1"
	testModelID        = "test-model"
)

var _ agent.Store = (*sqlite.Store)(nil)

func testModelInfo() provider.ModelInfo {
	return provider.ModelInfo{
		ID:              testModelID,
		Provider:        "test",
		ContextWindow:   8192,
		MaxOutputTokens: 1024,
		SupportsTools:   true,
		Known:           true,
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestStore(t *testing.T) *sqlite.Store {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if err := store.CreateConversation(ctx, model.Conversation{
		ID:        testConversationID,
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID:             testSessionID,
		ConversationID: testConversationID,
		Source:         model.SourceCLI,
		Model:          testModelID,
		Status:         model.SessionActive,
		StartedAt:      now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	return store
}

func newTestRunner(t *testing.T, store *sqlite.Store, p provider.Provider, options agent.Options) *agent.Runner {
	t.Helper()
	options.Logger = discardLogger()
	runner, err := agent.NewRunner(store, provider.Target{
		Provider:     p,
		ProviderName: "test",
		Model:        testModelID,
		Info:         testModelInfo(),
	}, options)
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}
	return runner
}

func TestRunnerContextEstimateAndThreshold(t *testing.T) {
	store := newTestStore(t)
	runner := newTestRunner(t, store, fake.New("fake"), agent.Options{})
	estimate, err := runner.ContextEstimate(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("ContextEstimate() error = %v", err)
	}
	if estimate.ContextWindow != testModelInfo().ContextWindow ||
		estimate.MaxOutputTokens != testModelInfo().MaxOutputTokens {
		t.Fatalf("estimate = %+v", estimate)
	}
	if estimate.EstimatedTokens <= 0 || estimate.Fraction <= 0 {
		t.Fatalf("estimate = %+v", estimate)
	}
	should, _, err := runner.ShouldCompactAt(context.Background(), testSessionID, 0.01)
	if err != nil || !should {
		t.Fatalf("ShouldCompactAt(0.01) = %v, %v", should, err)
	}
	should, _, err = runner.ShouldCompactAt(context.Background(), testSessionID, 0)
	if err != nil || should {
		t.Fatalf("ShouldCompactAt(0) = %v, %v (0 must disable)", should, err)
	}
}

func TestRunnerFreezesAndPersistsPromptSnapshot(t *testing.T) {
	workspace := t.TempDir()
	home := t.TempDir()
	writeAgentTestFile(t, filepath.Join(workspace, ".git", "keep"), "")
	writeAgentTestFile(t, filepath.Join(workspace, "AGENTS.md"), "project context version one")
	writeAgentTestFile(t, filepath.Join(home, "SOUL.md"), "soul identity version one")

	store := newTestStore(t)
	ctx := context.Background()
	firstProvider := fake.New("fake",
		provider.Response{Message: model.AssistantMessage("one")},
		provider.Response{Message: model.AssistantMessage("two")},
	)
	options := agent.Options{Workspace: workspace, Home: home}
	runner := newTestRunner(t, store, firstProvider, options)

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "first"}); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	session, err := store.GetSession(ctx, testSessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if len(session.PromptSnapshot) == 0 {
		t.Fatal("prompt snapshot was not persisted")
	}
	frozen, err := prompt.DecodeSnapshot(session.PromptSnapshot)
	if err != nil {
		t.Fatalf("decode persisted snapshot: %v", err)
	}
	if !strings.Contains(frozen.SystemText(), "project context version one") ||
		!strings.Contains(frozen.SystemText(), "soul identity version one") {
		t.Fatalf("snapshot is missing context layers: %q", frozen.SystemText())
	}

	writeAgentTestFile(t, filepath.Join(workspace, "AGENTS.md"), "project context version two")
	writeAgentTestFile(t, filepath.Join(home, "SOUL.md"), "soul identity version two")
	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "second"}); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	requests := firstProvider.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	if !reflect.DeepEqual(requests[0].System, requests[1].System) {
		t.Error("system prompt changed within the same runner")
	}

	// A new runner in the same process must reuse the persisted snapshot even
	// after the files changed, preserving the session's frozen prefix.
	resumedProvider := fake.New("fake", provider.Response{Message: model.AssistantMessage("three")})
	resumed := newTestRunner(t, store, resumedProvider, options)
	if _, err := resumed.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "third"}); err != nil {
		t.Fatalf("resumed turn: %v", err)
	}
	resumedRequests := resumedProvider.Requests()
	if len(resumedRequests) != 1 {
		t.Fatalf("resumed provider requests = %d, want 1", len(resumedRequests))
	}
	if !reflect.DeepEqual(resumedRequests[0].System, requests[0].System) {
		t.Error("resumed runner did not reuse the frozen prompt snapshot")
	}
	loaded, err := store.GetSession(ctx, testSessionID)
	if err != nil {
		t.Fatalf("load session after resume: %v", err)
	}
	if string(loaded.PromptSnapshot) != string(session.PromptSnapshot) {
		t.Error("resume rewrote the frozen prompt snapshot")
	}

	// Changing the model at a session boundary rebuilds and persists a new
	// snapshot instead of reusing an incompatible one.
	otherInfo := testModelInfo()
	otherInfo.ID = "other-model"
	otherProvider := fake.New("fake", provider.Response{Message: model.AssistantMessage("four")})
	other, err := agent.NewRunner(store, provider.Target{
		Provider:     otherProvider,
		ProviderName: "test",
		Model:        "other-model",
		Info:         otherInfo,
	}, agent.Options{
		Logger:    discardLogger(),
		Workspace: workspace,
		Home:      home,
	})
	if err != nil {
		t.Fatalf("new runner for other model: %v", err)
	}
	if _, err := other.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "fourth"}); err != nil {
		t.Fatalf("other model turn: %v", err)
	}
	otherRequests := otherProvider.Requests()
	if len(otherRequests) != 1 || !strings.Contains(otherRequests[0].System[len(otherRequests[0].System)-1].Text, "other-model") {
		t.Fatalf("other model prompt does not mention the new model: %+v", otherRequests)
	}
	rebuilt, err := store.GetSession(ctx, testSessionID)
	if err != nil {
		t.Fatalf("load session after model change: %v", err)
	}
	rebuiltSnapshot, err := prompt.DecodeSnapshot(rebuilt.PromptSnapshot)
	if err != nil {
		t.Fatalf("decode rebuilt snapshot: %v", err)
	}
	if rebuiltSnapshot.Model != "other-model" {
		t.Errorf("rebuilt snapshot model = %q, want other-model", rebuiltSnapshot.Model)
	}
}

func writeAgentTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestNewRunnerValidation(t *testing.T) {
	store := newTestStore(t)
	baseTarget := provider.Target{
		Provider:     fake.New("fake"),
		ProviderName: "test",
		Model:        testModelID,
		Info:         testModelInfo(),
	}
	nilProvider := baseTarget
	nilProvider.Provider = nil
	emptyModel := baseTarget
	emptyModel.Model = " "
	badInfo := baseTarget
	badInfo.Info = testModelInfo()
	badInfo.Info.ContextWindow = 0
	hot := 2.1
	cold := -0.1

	tests := []struct {
		name     string
		store    agent.Store
		target   provider.Target
		options  agent.Options
		wantCode model.ErrorCode
	}{
		{name: "nil store", store: nil, target: baseTarget, wantCode: model.CodeInvalidInput},
		{name: "nil provider", store: store, target: nilProvider, wantCode: model.CodeInvalidInput},
		{name: "empty model", store: store, target: emptyModel, wantCode: model.CodeInvalidInput},
		{name: "invalid model info", store: store, target: badInfo, wantCode: model.CodeInvalidInput},
		{name: "negative max iterations", store: store, target: baseTarget,
			options: agent.Options{MaxIterations: -1}, wantCode: model.CodeInvalidInput},
		{name: "negative max tokens", store: store, target: baseTarget,
			options: agent.Options{MaxTokens: -1}, wantCode: model.CodeInvalidInput},
		{name: "max tokens above model limit", store: store, target: baseTarget,
			options: agent.Options{MaxTokens: 1025}, wantCode: model.CodeInvalidInput},
		{name: "temperature above range", store: store, target: baseTarget,
			options: agent.Options{Temperature: &hot}, wantCode: model.CodeInvalidInput},
		{name: "temperature below range", store: store, target: baseTarget,
			options: agent.Options{Temperature: &cold}, wantCode: model.CodeInvalidInput},
		{name: "defaults", store: store, target: baseTarget},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner, err := agent.NewRunner(test.store, test.target, test.options)
			if test.wantCode == "" {
				if err != nil {
					t.Fatalf("NewRunner() error = %v", err)
				}
				if runner == nil {
					t.Fatal("NewRunner() returned nil runner")
				}
				return
			}
			if !model.IsCode(err, test.wantCode) {
				t.Fatalf("NewRunner() = %v, want code %s", err, test.wantCode)
			}
			if runner != nil {
				t.Fatal("NewRunner() returned a runner for invalid options")
			}
		})
	}
}

func TestRunTurnMultiTurnHistory(t *testing.T) {
	store := newTestStore(t)
	fakeProvider := fake.New("fake",
		provider.Response{
			Message: model.AssistantMessage("first reply"),
			Usage:   model.Usage{InputTokens: 10, OutputTokens: 2},
		},
		provider.Response{
			Message: model.AssistantMessage("second reply"),
			Usage:   model.Usage{InputTokens: 5, OutputTokens: 3},
		},
	)
	temperature := 0.4
	runner := newTestRunner(t, store, fakeProvider, agent.Options{
		MaxTokens:   256,
		Temperature: &temperature,
	})
	ctx := context.Background()

	first, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "hello"})
	if err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if first.Status != agent.TurnStatusCompleted {
		t.Errorf("first status = %q, want completed", first.Status)
	}
	if first.Message.ID == "" || first.Message.Text() != "first reply" {
		t.Errorf("first message = %#v", first.Message)
	}
	if first.Iterations != 1 {
		t.Errorf("first iterations = %d, want 1", first.Iterations)
	}
	if first.Usage.InputTokens != 10 || first.Usage.OutputTokens != 2 {
		t.Errorf("first usage = %#v", first.Usage)
	}

	second, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "again"})
	if err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if second.Status != agent.TurnStatusCompleted || second.Message.Text() != "second reply" {
		t.Errorf("second result = %#v", second)
	}
	if second.Usage.InputTokens != 5 || second.Usage.OutputTokens != 3 {
		t.Errorf("second usage = %#v", second.Usage)
	}

	requests := fakeProvider.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(requests))
	}
	wantRoles := [][]model.Role{
		{model.RoleUser},
		{model.RoleUser, model.RoleAssistant, model.RoleUser},
	}
	wantTexts := [][]string{
		{"hello"},
		{"hello", "first reply", "again"},
	}
	for i, request := range requests {
		if request.Model != testModelID {
			t.Errorf("request %d model = %q", i, request.Model)
		}
		if request.MaxTokens != 256 {
			t.Errorf("request %d max tokens = %d, want 256", i, request.MaxTokens)
		}
		if request.Temperature == nil || *request.Temperature != 0.4 {
			t.Errorf("request %d temperature = %v", i, request.Temperature)
		}
		if len(request.Tools) != 0 {
			t.Errorf("request %d has tools in M0", i)
		}
		if len(request.CacheKey) != 64 {
			t.Errorf("request %d cache key = %q, want content hash", i, request.CacheKey)
		}
		if got := messageRoles(request.Messages); !reflect.DeepEqual(got, wantRoles[i]) {
			t.Errorf("request %d roles = %v, want %v", i, got, wantRoles[i])
		}
		if got := messageTexts(request.Messages); !reflect.DeepEqual(got, wantTexts[i]) {
			t.Errorf("request %d texts = %v, want %v", i, got, wantTexts[i])
		}
	}
	if len(requests[0].System) == 0 || !reflect.DeepEqual(requests[0].System, requests[1].System) {
		t.Error("system prompt is empty or changed between turns")
	}
	if !strings.Contains(requests[0].System[0].Text, "Shelton") {
		t.Errorf("system prompt does not identify Shelton: %q", requests[0].System[0].Text)
	}

	history, err := store.Messages(ctx, testSessionID)
	if err != nil {
		t.Fatalf("load history: %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("stored history is invalid: %v", err)
	}
	wantHistoryRoles := []model.Role{model.RoleUser, model.RoleAssistant, model.RoleUser, model.RoleAssistant}
	if got := messageRoles(history); !reflect.DeepEqual(got, wantHistoryRoles) {
		t.Errorf("history roles = %v, want %v", got, wantHistoryRoles)
	}
	if got := messageTexts(history); !reflect.DeepEqual(got, []string{"hello", "first reply", "again", "second reply"}) {
		t.Errorf("history texts = %v", got)
	}

	session, err := store.GetSession(ctx, testSessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if session.Usage.InputTokens != 15 || session.Usage.OutputTokens != 5 {
		t.Errorf("session usage = %#v, want 15/5", session.Usage)
	}
	if session.MessageCount != 4 {
		t.Errorf("session message count = %d, want 4", session.MessageCount)
	}
}

func TestRunTurnCancellationRecovery(t *testing.T) {
	store := newTestStore(t)
	started := make(chan struct{}, 1)
	providerStub := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		if call == 1 {
			started <- struct{}{}
			return blockingEvents(ctx), nil
		}
		return staticEvents(provider.Response{
			Message: model.AssistantMessage("after cancel"),
			Usage:   model.Usage{InputTokens: 4, OutputTokens: 1},
		}), nil
	}}
	runner := newTestRunner(t, store, providerStub, agent.Options{})

	ctx, cancel := context.WithCancel(context.Background())
	outcome := make(chan turnOutcome, 1)
	go func() {
		result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "cancel me"})
		outcome <- turnOutcome{result: result, err: err}
	}()
	<-started
	cancel()

	first := <-outcome
	if !model.IsCode(first.err, model.CodeCanceled) {
		t.Fatalf("canceled turn error = %v, want canceled", first.err)
	}
	if first.result.Status != agent.TurnStatusCanceled {
		t.Errorf("canceled turn status = %q, want canceled", first.result.Status)
	}
	if first.result.Message.ID != "" {
		t.Errorf("canceled turn persisted a message: %#v", first.result.Message)
	}

	history, err := store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load history after cancel: %v", err)
	}
	if got := messageRoles(history); !reflect.DeepEqual(got, []model.Role{model.RoleUser}) {
		t.Fatalf("history after cancel roles = %v, want [user]", got)
	}

	second, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "continue"})
	if err != nil {
		t.Fatalf("turn after cancel: %v", err)
	}
	if second.Status != agent.TurnStatusCompleted || second.Message.Text() != "after cancel" {
		t.Errorf("turn after cancel = %#v", second)
	}
	if providerStub.Calls() != 2 {
		t.Errorf("provider calls = %d, want 2", providerStub.Calls())
	}

	history, err = store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load recovered history: %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("recovered history is invalid: %v", err)
	}
	wantRoles := []model.Role{model.RoleUser, model.RoleAssistant, model.RoleUser, model.RoleAssistant}
	if got := messageRoles(history); !reflect.DeepEqual(got, wantRoles) {
		t.Errorf("recovered history roles = %v, want %v", got, wantRoles)
	}
	if !strings.Contains(history[1].Text(), "interrupted") {
		t.Errorf("recovery notice = %q, want interruption notice", history[1].Text())
	}

	session, err := store.GetSession(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if session.Usage.InputTokens != 4 || session.Usage.OutputTokens != 1 {
		t.Errorf("session usage = %#v, want 4/1", session.Usage)
	}
}

func TestRunTurnRejectsConcurrentTurn(t *testing.T) {
	store := newTestStore(t)
	started := make(chan struct{}, 1)
	providerStub := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		if call == 1 {
			started <- struct{}{}
			return blockingEvents(ctx), nil
		}
		return staticEvents(provider.Response{Message: model.AssistantMessage("second turn")}), nil
	}}
	runner := newTestRunner(t, store, providerStub, agent.Options{})

	ctx, cancel := context.WithCancel(context.Background())
	outcome := make(chan turnOutcome, 1)
	go func() {
		result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "first"})
		outcome <- turnOutcome{result: result, err: err}
	}()
	<-started

	conflict, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "second"})
	if !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("concurrent turn error = %v, want conflict", err)
	}
	if conflict.TurnID != "" {
		t.Errorf("conflict result has turn id %q", conflict.TurnID)
	}
	if providerStub.Calls() != 1 {
		t.Errorf("provider calls while first runs = %d, want 1", providerStub.Calls())
	}

	cancel()
	first := <-outcome
	if !model.IsCode(first.err, model.CodeCanceled) {
		t.Fatalf("first turn error = %v, want canceled", first.err)
	}

	// The active-turn guard must release after cancellation.
	third, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "third"})
	if err != nil {
		t.Fatalf("turn after release: %v", err)
	}
	if third.Status != agent.TurnStatusCompleted || third.Message.Text() != "second turn" {
		t.Errorf("turn after release = %#v", third)
	}
}

func TestRunTurnPanicRecovery(t *testing.T) {
	store := newTestStore(t)
	providerStub := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		if call == 1 {
			panic("provider exploded")
		}
		return staticEvents(provider.Response{Message: model.AssistantMessage("after panic")}), nil
	}}
	runner := newTestRunner(t, store, providerStub, agent.Options{})

	first, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "panic"})
	if !model.IsCode(err, model.CodeInternal) {
		t.Fatalf("panic turn error = %v, want internal", err)
	}
	var panicErr *observability.PanicError
	if !errors.As(err, &panicErr) {
		t.Fatalf("panic turn error = %v, want PanicError in chain", err)
	}
	if first.Status != agent.TurnStatusFailed {
		t.Errorf("panic turn status = %q, want failed", first.Status)
	}
	if first.Message.ID != "" {
		t.Errorf("panic turn persisted a message: %#v", first.Message)
	}

	history, err := store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load history after panic: %v", err)
	}
	if got := messageRoles(history); !reflect.DeepEqual(got, []model.Role{model.RoleUser}) {
		t.Fatalf("history after panic roles = %v, want [user]", got)
	}

	second, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "continue"})
	if err != nil {
		t.Fatalf("turn after panic: %v", err)
	}
	if second.Status != agent.TurnStatusCompleted || second.Message.Text() != "after panic" {
		t.Errorf("turn after panic = %#v", second)
	}

	history, err = store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load recovered history: %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("history after panic recovery is invalid: %v", err)
	}
	if got := messageRoles(history); !reflect.DeepEqual(got, []model.Role{
		model.RoleUser, model.RoleAssistant, model.RoleUser, model.RoleAssistant,
	}) {
		t.Errorf("history roles = %v", got)
	}
}

func TestRunTurnIterationLimit(t *testing.T) {
	store := newTestStore(t)
	providerStub := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		return staticEvents(provider.Response{
			Message: model.Message{
				Role: model.RoleAssistant,
				ToolCalls: []model.ToolCall{{
					ID:        fmt.Sprintf("call-%d", call),
					Name:      "missing_tool",
					Arguments: json.RawMessage(`{}`),
				}},
			},
			Usage: model.Usage{InputTokens: 1, OutputTokens: 1},
		}), nil
	}}
	runner := newTestRunner(t, store, providerStub, agent.Options{
		MaxIterations: 3,
		MaxTokens:     128,
	})

	result, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "loop"})
	if err != nil {
		t.Fatalf("iteration-limited turn: %v", err)
	}
	if result.Status != agent.TurnStatusBudgetExceeded {
		t.Errorf("status = %q, want budget exceeded", result.Status)
	}
	if result.Iterations != 3 {
		t.Errorf("iterations = %d, want 3", result.Iterations)
	}
	if !strings.Contains(result.Message.Text(), "iteration limit") {
		t.Errorf("summary = %q, want iteration limit notice", result.Message.Text())
	}
	if result.Usage.InputTokens != 3 || result.Usage.OutputTokens != 3 {
		t.Errorf("usage = %#v, want 3/3", result.Usage)
	}
	if providerStub.Calls() != 3 {
		t.Errorf("provider calls = %d, want 3", providerStub.Calls())
	}

	history, err := store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load history: %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("stored iteration history is invalid: %v", err)
	}
	wantRoles := []model.Role{
		model.RoleUser,
		model.RoleAssistant, model.RoleTool,
		model.RoleAssistant, model.RoleTool,
		model.RoleAssistant, model.RoleTool,
		model.RoleAssistant,
	}
	if got := messageRoles(history); !reflect.DeepEqual(got, wantRoles) {
		t.Fatalf("history roles = %v, want %v", got, wantRoles)
	}
	for i, call := range []int{1, 2, 3} {
		toolMessage := history[2+i*2]
		if toolMessage.ToolCallID != fmt.Sprintf("call-%d", call) {
			t.Errorf("tool result %d call id = %q", i, toolMessage.ToolCallID)
		}
		if toolMessage.Extras["is_error"] == nil || string(toolMessage.Extras["is_error"]) != "true" {
			t.Errorf("tool result %d is not marked as an error", i)
		}
	}
	if !strings.Contains(history[len(history)-1].Text(), "iteration limit") {
		t.Errorf("last history message = %q, want budget summary", history[len(history)-1].Text())
	}

	session, err := store.GetSession(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if session.ToolCallCount != 3 {
		t.Errorf("session tool call count = %d, want 3", session.ToolCallCount)
	}
	if session.MessageCount != 8 {
		t.Errorf("session message count = %d, want 8", session.MessageCount)
	}
	if session.Usage.InputTokens != 3 || session.Usage.OutputTokens != 3 {
		t.Errorf("session usage = %#v, want 3/3", session.Usage)
	}
}

func TestRunTurnContextOverflow(t *testing.T) {
	store := newTestStore(t)
	fakeProvider := fake.New("fake")
	fakeProvider.SetError(model.NewError(model.CodeContextOverflow, "test.overflow", "context too long"))
	runner := newTestRunner(t, store, fakeProvider, agent.Options{})

	first, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "too big"})
	if !model.IsCode(err, model.CodeContextOverflow) {
		t.Fatalf("overflow turn error = %v, want context overflow", err)
	}
	if first.Status != agent.TurnStatusFailed {
		t.Errorf("overflow status = %q, want failed", first.Status)
	}
	if first.Message.ID != "" {
		t.Errorf("overflow turn persisted a message")
	}
	history, err := store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load history after overflow: %v", err)
	}
	if got := messageRoles(history); !reflect.DeepEqual(got, []model.Role{model.RoleUser}) {
		t.Fatalf("history after overflow roles = %v, want [user]", got)
	}

	fakeProvider.SetError(nil)
	fakeProvider.Enqueue(provider.Response{Message: model.AssistantMessage("recovered")})
	second, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "retry"})
	if err != nil {
		t.Fatalf("turn after overflow: %v", err)
	}
	if second.Status != agent.TurnStatusCompleted || second.Message.Text() != "recovered" {
		t.Errorf("turn after overflow = %#v", second)
	}
	history, err = store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load recovered history: %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("history after overflow recovery is invalid: %v", err)
	}
	if got := messageRoles(history); !reflect.DeepEqual(got, []model.Role{
		model.RoleUser, model.RoleAssistant, model.RoleUser, model.RoleAssistant,
	}) {
		t.Errorf("history roles = %v", got)
	}
}

func TestRunTurnInputValidation(t *testing.T) {
	store := newTestStore(t)
	fakeProvider := fake.New("fake")
	runner := newTestRunner(t, store, fakeProvider, agent.Options{})

	if _, err := runner.RunTurn(context.Background(), agent.TurnInput{Text: "hello"}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty session error = %v, want invalid input", err)
	}
	if _, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: " "}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty text error = %v, want invalid input", err)
	}
	if _, err := runner.RunTurn(nil, agent.TurnInput{SessionID: testSessionID, Text: "hello"}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("nil context error = %v, want invalid input", err)
	}
	if fakeProvider.Calls() != 0 {
		t.Errorf("provider calls = %d, want 0", fakeProvider.Calls())
	}
	messages, err := store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("load history: %v", err)
	}
	if len(messages) != 0 {
		t.Errorf("messages after invalid turns = %d, want 0", len(messages))
	}

	result, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "valid"})
	if err != nil {
		t.Fatalf("valid turn after validation errors: %v", err)
	}
	if result.Status != agent.TurnStatusCompleted {
		t.Errorf("status = %q, want completed", result.Status)
	}
}

type turnOutcome struct {
	result agent.TurnResult
	err    error
}

type scriptedProvider struct {
	mu       sync.Mutex
	calls    int
	requests []provider.Request
	stream   func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error)
}

func (p *scriptedProvider) Name() string { return "scripted" }

func (p *scriptedProvider) Stream(ctx context.Context, request provider.Request) (<-chan provider.Event, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.requests = append(p.requests, cloneTestRequest(request))
	p.mu.Unlock()
	return p.stream(ctx, call, request)
}

func (p *scriptedProvider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *scriptedProvider) Requests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.requests...)
}

func cloneTestRequest(request provider.Request) provider.Request {
	cloned := request
	cloned.System = append([]provider.Block(nil), request.System...)
	cloned.Messages = append([]model.Message(nil), request.Messages...)
	cloned.Tools = append([]provider.ToolDefinition(nil), request.Tools...)
	if request.Temperature != nil {
		value := *request.Temperature
		cloned.Temperature = &value
	}
	return cloned
}

func staticEvents(response provider.Response) <-chan provider.Event {
	events := make(chan provider.Event, 2)
	usage := response.Usage
	events <- provider.Event{Type: provider.EventUsage, Usage: &usage}
	message := response.Message
	events <- provider.Event{Type: provider.EventCompleted, Message: &message, FinishReason: message.FinishReason}
	close(events)
	return events
}

func blockingEvents(ctx context.Context) <-chan provider.Event {
	events := make(chan provider.Event)
	go func() {
		<-ctx.Done()
		close(events)
	}()
	return events
}

func messageRoles(messages []model.Message) []model.Role {
	roles := make([]model.Role, len(messages))
	for i, message := range messages {
		roles[i] = message.Role
	}
	return roles
}

func messageTexts(messages []model.Message) []string {
	texts := make([]string, len(messages))
	for i, message := range messages {
		texts[i] = message.Text()
	}
	return texts
}

type memoryProviderStub struct {
	mu       sync.Mutex
	snapshot string
	err      error
	calls    int
}

func (m *memoryProviderStub) MemorySnapshot() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	return m.snapshot, m.err
}

func (m *memoryProviderStub) setSnapshot(snapshot string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshot = snapshot
}

func (m *memoryProviderStub) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func systemContains(request provider.Request, needle string) bool {
	for _, block := range request.System {
		if strings.Contains(block.Text, needle) {
			return true
		}
	}
	return false
}

func TestRunnerFreezesMemorySnapshotPerSession(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	firstProvider := fake.New("fake",
		provider.Response{Message: model.AssistantMessage("one")},
		provider.Response{Message: model.AssistantMessage("two")},
	)
	memory := &memoryProviderStub{snapshot: "remembered fact version one"}
	options := agent.Options{Memory: memory}
	runner := newTestRunner(t, store, firstProvider, options)

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "first"}); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if memory.callCount() != 1 {
		t.Fatalf("memory calls = %d, want 1", memory.callCount())
	}
	requests := firstProvider.Requests()
	if len(requests) != 1 || !systemContains(requests[0], "remembered fact version one") {
		t.Fatalf("first request does not contain memory: %+v", requests)
	}

	memory.setSnapshot("remembered fact version two")
	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "second"}); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if memory.callCount() != 1 {
		t.Fatalf("memory calls after same-session turn = %d, want 1", memory.callCount())
	}
	requests = firstProvider.Requests()
	if !reflect.DeepEqual(requests[0].System, requests[1].System) {
		t.Fatal("system prompt changed within a session")
	}
	if systemContains(requests[1], "remembered fact version two") {
		t.Fatal("same-session prompt picked up a new memory snapshot")
	}

	// A new runner resuming the persisted session must not read memory at all.
	resumedProvider := fake.New("fake",
		provider.Response{Message: model.AssistantMessage("three")},
		provider.Response{Message: model.AssistantMessage("four")},
	)
	resumedMemory := &memoryProviderStub{snapshot: "remembered fact version three"}
	resumed := newTestRunner(t, store, resumedProvider, agent.Options{Memory: resumedMemory})
	if _, err := resumed.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "third"}); err != nil {
		t.Fatalf("resumed turn: %v", err)
	}
	if resumedMemory.callCount() != 0 {
		t.Fatalf("resume read memory %d times, want 0", resumedMemory.callCount())
	}
	requests = resumedProvider.Requests()
	if len(requests) != 1 || !systemContains(requests[0], "remembered fact version one") {
		t.Fatalf("resumed request did not reuse frozen memory: %+v", requests)
	}

	// A genuinely new session does read memory and gets a fresh snapshot.
	const secondSessionID = "sess-memory-2"
	if err := store.CreateSession(ctx, model.Session{
		ID:             secondSessionID,
		ConversationID: testConversationID,
		Source:         model.SourceCLI,
		Model:          testModelID,
		Status:         model.SessionActive,
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create second session: %v", err)
	}
	if _, err := resumed.RunTurn(ctx, agent.TurnInput{SessionID: secondSessionID, Text: "new session"}); err != nil {
		t.Fatalf("new session turn: %v", err)
	}
	if resumedMemory.callCount() != 1 {
		t.Fatalf("new session memory calls = %d, want 1", resumedMemory.callCount())
	}
	requests = resumedProvider.Requests()
	if len(requests) != 2 || !systemContains(requests[1], "remembered fact version three") {
		t.Fatalf("new session request did not contain fresh memory: %+v", requests)
	}
}

func TestRunnerReloadPromptRebuildsFrozenSnapshot(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	p := fake.New("fake",
		provider.Response{Message: model.AssistantMessage("one")},
		provider.Response{Message: model.AssistantMessage("two")},
	)
	memory := &memoryProviderStub{snapshot: "reload version one"}
	runner := newTestRunner(t, store, p, agent.Options{Memory: memory})

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "first"}); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	before, err := store.GetSession(ctx, testSessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}

	memory.setSnapshot("reload version two")
	if err := runner.ReloadPrompt(ctx, testSessionID); err != nil {
		t.Fatalf("ReloadPrompt: %v", err)
	}
	if memory.callCount() != 2 {
		t.Fatalf("memory calls = %d, want 2", memory.callCount())
	}
	after, err := store.GetSession(ctx, testSessionID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if string(before.PromptSnapshot) == string(after.PromptSnapshot) {
		t.Fatal("ReloadPrompt did not persist a new snapshot")
	}

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "second"}); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	requests := p.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	if !systemContains(requests[1], "reload version two") {
		t.Fatal("reloaded snapshot was not used by the next turn")
	}
	if systemContains(requests[1], "reload version one") {
		t.Fatal("reloaded snapshot still contains stale memory")
	}
}

func TestRunnerMemorySnapshotFailureDoesNotPersistTurn(t *testing.T) {
	store := newTestStore(t)
	providerStub := fake.New("fake", provider.Response{Message: model.AssistantMessage("never")})
	memory := &memoryProviderStub{err: errors.New("memory unavailable")}
	runner := newTestRunner(t, store, providerStub, agent.Options{Memory: memory})

	_, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "hello"})
	if !model.IsCode(err, model.CodeInternal) {
		t.Fatalf("RunTurn error = %v, want internal", err)
	}
	if len(providerStub.Requests()) != 0 {
		t.Fatal("provider was called despite memory failure")
	}
	history, err := store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("memory failure persisted history: %+v", history)
	}
}

type skillsProviderStub struct {
	mu    sync.Mutex
	index string
	err   error
	calls int
}

func (s *skillsProviderStub) SkillsIndex() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.index, s.err
}

func (s *skillsProviderStub) setIndex(index string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index = index
}

func (s *skillsProviderStub) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestRunnerFreezesSkillsIndexPerSession(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	firstProvider := fake.New("fake",
		provider.Response{Message: model.AssistantMessage("one")},
		provider.Response{Message: model.AssistantMessage("two")},
	)
	skills := &skillsProviderStub{index: "alpha: first index"}
	runner := newTestRunner(t, store, firstProvider, agent.Options{Skills: skills})

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "first"}); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if skills.callCount() != 1 {
		t.Fatalf("skills calls = %d, want 1", skills.callCount())
	}
	requests := firstProvider.Requests()
	if len(requests) != 1 || !systemContains(requests[0], "alpha: first index") {
		t.Fatalf("first request does not contain skills index: %+v", requests)
	}

	skills.setIndex("beta: second index")
	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "second"}); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if skills.callCount() != 1 {
		t.Fatalf("skills calls after same-session turn = %d, want 1", skills.callCount())
	}
	requests = firstProvider.Requests()
	if !reflect.DeepEqual(requests[0].System, requests[1].System) {
		t.Fatal("system prompt changed within a session")
	}
	if systemContains(requests[1], "beta: second index") {
		t.Fatal("same-session prompt picked up a new skills index")
	}

	resumedProvider := fake.New("fake",
		provider.Response{Message: model.AssistantMessage("three")},
		provider.Response{Message: model.AssistantMessage("four")},
	)
	resumedSkills := &skillsProviderStub{index: "gamma: resumed index"}
	resumed := newTestRunner(t, store, resumedProvider, agent.Options{Skills: resumedSkills})
	if _, err := resumed.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "third"}); err != nil {
		t.Fatalf("resumed turn: %v", err)
	}
	if resumedSkills.callCount() != 0 {
		t.Fatalf("resume read skills %d times, want 0", resumedSkills.callCount())
	}
	requests = resumedProvider.Requests()
	if len(requests) != 1 || !systemContains(requests[0], "alpha: first index") {
		t.Fatalf("resumed request did not reuse frozen skills index: %+v", requests)
	}

	const secondSessionID = "sess-skills-2"
	if err := store.CreateSession(ctx, model.Session{
		ID:             secondSessionID,
		ConversationID: testConversationID,
		Source:         model.SourceCLI,
		Model:          testModelID,
		Status:         model.SessionActive,
		StartedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create second session: %v", err)
	}
	if _, err := resumed.RunTurn(ctx, agent.TurnInput{SessionID: secondSessionID, Text: "new session"}); err != nil {
		t.Fatalf("new session turn: %v", err)
	}
	if resumedSkills.callCount() != 1 {
		t.Fatalf("new session skills calls = %d, want 1", resumedSkills.callCount())
	}
	requests = resumedProvider.Requests()
	if len(requests) != 2 || !systemContains(requests[1], "gamma: resumed index") {
		t.Fatalf("new session request did not contain fresh skills index: %+v", requests)
	}
}

func TestRunnerSkillsIndexFailureDoesNotPersistTurn(t *testing.T) {
	store := newTestStore(t)
	providerStub := fake.New("fake", provider.Response{Message: model.AssistantMessage("never")})
	skills := &skillsProviderStub{err: errors.New("skills unavailable")}
	runner := newTestRunner(t, store, providerStub, agent.Options{Skills: skills})

	_, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "hello"})
	if !model.IsCode(err, model.CodeInternal) {
		t.Fatalf("RunTurn error = %v, want internal", err)
	}
	if len(providerStub.Requests()) != 0 {
		t.Fatal("provider was called despite skills failure")
	}
	history, err := store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("skills failure persisted history: %+v", history)
	}
}

func TestRunnerCompletesTurnDeliveryWithFinalMessage(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	now := time.Now().UTC()
	delivery := model.TurnDelivery{
		ID: "gwd-runner", QueueMessageID: "q-runner", SessionKey: "gw:telegram:private:1",
		ConversationID: testConversationID, State: model.TurnDeliveryAccepted, CreatedAt: now,
	}
	if err := store.CreateTurnDelivery(ctx, delivery); err != nil {
		t.Fatalf("CreateTurnDelivery: %v", err)
	}
	if _, err := store.TransitionTurnDelivery(ctx, delivery.ID, model.TurnDeliveryAccepted,
		model.TurnDeliveryRunning, model.TurnDeliveryUpdate{}, now); err != nil {
		t.Fatalf("transition: %v", err)
	}
	providerStub := fake.New("fake", provider.Response{Message: model.AssistantMessage("delivered reply")})
	runner := newTestRunner(t, store, providerStub, agent.Options{})
	result, err := runner.RunTurn(ctx, agent.TurnInput{
		SessionID: testSessionID, QueueID: "q-runner", Text: "hello",
	})
	if err != nil || result.Status != agent.TurnStatusCompleted {
		t.Fatalf("RunTurn = %+v err=%v", result, err)
	}
	got, err := store.TurnDelivery(ctx, delivery.ID)
	if err != nil || got.State != model.TurnDeliveryResultReady || got.TerminalStatus != "completed" ||
		len(got.ResultMessageIDs) != 1 || got.ResultMessageIDs[0] != result.Message.ID {
		t.Fatalf("delivery = %+v err=%v", got, err)
	}
}

func TestRunnerRecordsFailedTurnDeliveryWithoutMessage(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	now := time.Now().UTC()
	delivery := model.TurnDelivery{
		ID: "gwd-fail", QueueMessageID: "q-fail", SessionKey: "gw:telegram:private:1",
		ConversationID: testConversationID, State: model.TurnDeliveryRunning, CreatedAt: now,
	}
	if err := store.CreateTurnDelivery(ctx, delivery); err != nil {
		t.Fatalf("CreateTurnDelivery: %v", err)
	}
	providerStub := &scriptedProvider{stream: func(context.Context, int, provider.Request) (<-chan provider.Event, error) {
		return nil, errors.New("provider offline")
	}}
	runner := newTestRunner(t, store, providerStub, agent.Options{})
	result, err := runner.RunTurn(ctx, agent.TurnInput{
		SessionID: testSessionID, QueueID: "q-fail", Text: "hello",
	})
	if err == nil || result.Status != agent.TurnStatusFailed {
		t.Fatalf("RunTurn = %+v err=%v", result, err)
	}
	got, err := store.TurnDelivery(ctx, delivery.ID)
	if err != nil || got.State != model.TurnDeliveryResultReady || got.TerminalStatus != "failed" ||
		got.ErrorCode == "" || len(got.ResultMessageIDs) != 0 {
		t.Fatalf("delivery = %+v err=%v", got, err)
	}
}
