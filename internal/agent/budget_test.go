package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/store/sqlite"
	"shelton/internal/tool"
)

// newBudgetRunner builds a runner for budget tests. A non-nil pricing table is
// attached to the target so cost estimates are deterministic.
func newBudgetRunner(t *testing.T, store *sqlite.Store, p provider.Provider,
	options agent.Options, pricing *provider.Pricing) *agent.Runner {
	t.Helper()
	options.Logger = discardLogger()
	info := testModelInfo()
	info.Pricing = pricing
	runner, err := agent.NewRunner(store, provider.Target{
		Provider:     p,
		ProviderName: "test",
		Model:        testModelID,
		Info:         info,
	}, options)
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}
	return runner
}

func responseEvents(response provider.Response) func(context.Context, int, provider.Request) (<-chan provider.Event, error) {
	events := staticEvents(response)
	return func(context.Context, int, provider.Request) (<-chan provider.Event, error) {
		return events, nil
	}
}

func budgetEvents(sink *captureSink, eventType model.EventType) []model.Event {
	out := make([]model.Event, 0, 2)
	for _, event := range sink.events {
		if event.Type == eventType {
			out = append(out, event)
		}
	}
	return out
}

func countToolsCalls(calls *atomic.Int32) *testTool {
	return &testTool{
		name:    "lookup",
		toolset: "test",
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			calls.Add(1)
			return tool.Result{Content: `{"value":"found"}`}, nil
		},
	}
}

func TestBudgetTokenLimitStopsBeforeToolsAndNextCall(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	sink := &captureSink{}
	var executed atomic.Int32
	set := newToolSet(t, "", 0, countToolsCalls(&executed))
	call := toolCall(t, "call-1", "lookup", map[string]string{"value": "secret"})
	p := &scriptedProvider{stream: responseEvents(provider.Response{
		Message: assistantToolCalls(t, call),
		Usage:   model.Usage{InputTokens: 10},
	})}
	counters := &agent.BudgetCounters{}
	runner := newBudgetRunner(t, store, p, agent.Options{
		MaxTokensPerTurn: 10,
		Tools:            set,
		EventSink:        sink,
		BudgetCounters:   counters,
	}, nil)

	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "do work"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusBudgetExceeded {
		t.Fatalf("status = %q, want budget_exceeded", result.Status)
	}
	if p.Calls() != 1 {
		t.Errorf("model calls = %d, want 1", p.Calls())
	}
	if executed.Load() != 0 {
		t.Errorf("tools executed = %d, want 0", executed.Load())
	}
	if result.Message.Text() == "" || !strings.Contains(result.Message.Text(), "token budget") {
		t.Errorf("summary = %q, want a deterministic token budget message", result.Message.Text())
	}
	if snapshot := counters.Snapshot(); snapshot.Exceeded != 1 {
		t.Errorf("exceeded counter = %d, want 1", snapshot.Exceeded)
	}

	history, err := store.Messages(ctx, testSessionID)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("history is invalid after budget termination: %v", err)
	}
	var sawToolResult bool
	for _, message := range history {
		if message.Role != model.RoleTool {
			continue
		}
		sawToolResult = true
		if !strings.Contains(message.Text(), "CANCELED") {
			t.Errorf("tool result = %q, want CANCELED", message.Text())
		}
	}
	if !sawToolResult {
		t.Error("history has no canceled tool result for the aborted call")
	}

	exceeded := budgetEvents(sink, model.EventBudgetExceeded)
	if len(exceeded) != 1 {
		t.Fatalf("budget.exceeded events = %d, want 1", len(exceeded))
	}
	var payload struct {
		Dimension string  `json:"dimension"`
		Used      float64 `json:"used"`
		Limit     float64 `json:"limit"`
	}
	if err := json.Unmarshal(exceeded[0].Data, &payload); err != nil {
		t.Fatalf("decode budget.exceeded: %v", err)
	}
	if payload.Dimension != "tokens" || payload.Used != 10 || payload.Limit != 10 {
		t.Errorf("budget.exceeded payload = %+v", payload)
	}
	raw := string(exceeded[0].Data)
	if strings.Contains(raw, "do work") || strings.Contains(raw, "secret") {
		t.Errorf("budget event leaked prompt or tool arguments: %s", raw)
	}
}

func TestBudgetTokenBoundaryBelowLimitContinues(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	var executed atomic.Int32
	set := newToolSet(t, "", 0, countToolsCalls(&executed))
	first := toolCall(t, "call-1", "lookup", map[string]string{"value": "one"})
	second := toolCall(t, "call-2", "lookup", map[string]string{"value": "two"})
	p := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		switch call {
		case 1:
			return staticEvents(provider.Response{
				Message: assistantToolCalls(t, first),
				Usage:   model.Usage{InputTokens: 9},
			}), nil
		default:
			return staticEvents(provider.Response{
				Message: assistantToolCalls(t, second),
				Usage:   model.Usage{InputTokens: 1},
			}), nil
		}
	}}
	runner := newBudgetRunner(t, store, p, agent.Options{
		MaxTokensPerTurn: 10,
		Tools:            set,
	}, nil)

	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "work"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusBudgetExceeded {
		t.Fatalf("status = %q, want budget_exceeded", result.Status)
	}
	if p.Calls() != 2 {
		t.Errorf("model calls = %d, want 2", p.Calls())
	}
	if executed.Load() != 1 {
		t.Errorf("tools executed = %d, want only the first batch", executed.Load())
	}
}

func TestBudgetCostCoversTurnsAndCompactedSegments(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	pricing := &provider.Pricing{InputPerMillion: 1000}
	// Earlier work in the same conversation: a compacted segment spent $0.10.
	seedSession := model.Session{
		ID:             "sess-old-segment",
		ConversationID: testConversationID,
		Source:         model.SourceCLI,
		Model:          testModelID,
		Status:         model.SessionEnded,
		StartedAt:      time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
	}
	if err := store.CreateSession(ctx, seedSession); err != nil {
		t.Fatalf("create earlier segment: %v", err)
	}
	if err := store.RecordUsage(ctx, model.UsageRecord{
		SessionID: seedSession.ID,
		Usage:     model.Usage{InputTokens: 100, CostUSD: 0.10},
	}); err != nil {
		t.Fatalf("seed usage: %v", err)
	}

	call := toolCall(t, "call-1", "lookup", map[string]string{"value": "x"})
	firstProvider := &scriptedProvider{stream: responseEvents(provider.Response{
		Message: model.AssistantMessage("turn one"),
		Usage:   model.Usage{InputTokens: 200}, // $0.20
	})}
	runner := newBudgetRunner(t, store, firstProvider, agent.Options{
		MaxConversationCostUSD: 0.50,
		ConversationUsage:      store,
	}, pricing)
	if result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "one"}); err != nil {
		t.Fatalf("first turn: %v", err)
	} else if result.Status != agent.TurnStatusCompleted {
		t.Fatalf("first turn status = %q, want completed", result.Status)
	}

	var executed atomic.Int32
	set := newToolSet(t, "", 0, countToolsCalls(&executed))
	secondProvider := &scriptedProvider{stream: responseEvents(provider.Response{
		Message: assistantToolCalls(t, call),
		Usage:   model.Usage{InputTokens: 200}, // conversation total reaches $0.50
	})}
	second := newBudgetRunner(t, store, secondProvider, agent.Options{
		MaxConversationCostUSD: 0.50,
		ConversationUsage:      store,
		Tools:                  set,
	}, pricing)
	result, err := second.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "two"})
	if err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if result.Status != agent.TurnStatusBudgetExceeded {
		t.Fatalf("second turn status = %q, want budget_exceeded", result.Status)
	}
	if secondProvider.Calls() != 1 || executed.Load() != 0 {
		t.Errorf("second turn calls = %d, tools = %d; want 1 and 0",
			secondProvider.Calls(), executed.Load())
	}
	if !strings.Contains(result.Message.Text(), "cost budget") {
		t.Errorf("summary = %q, want a cost budget message", result.Message.Text())
	}
}

func TestBudgetCostZeroDisablesCap(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	seedSession := model.Session{
		ID:             "sess-old",
		ConversationID: testConversationID,
		Source:         model.SourceCLI,
		Model:          testModelID,
		Status:         model.SessionEnded,
		StartedAt:      time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
	}
	if err := store.CreateSession(ctx, seedSession); err != nil {
		t.Fatalf("create earlier session: %v", err)
	}
	if err := store.RecordUsage(ctx, model.UsageRecord{
		SessionID: seedSession.ID,
		Usage:     model.Usage{InputTokens: 100, CostUSD: 100},
	}); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	p := fakeProviderWithResponse(model.AssistantMessage("ok"))
	runner := newBudgetRunner(t, store, p, agent.Options{
		MaxConversationCostUSD: 0,
	}, &provider.Pricing{InputPerMillion: 1000})
	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "hi"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusCompleted {
		t.Fatalf("status = %q, want completed with the cost cap disabled", result.Status)
	}
}

func fakeProviderWithResponse(message model.Message) *scriptedProvider {
	return &scriptedProvider{stream: responseEvents(provider.Response{Message: message})}
}

func TestBudgetWarningsOncePerDimensionPerTurn(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	sink := &captureSink{}
	var executed atomic.Int32
	set := newToolSet(t, "", 0, countToolsCalls(&executed))
	first := toolCall(t, "call-1", "lookup", map[string]string{"value": "one"})
	p := &scriptedProvider{stream: func(ctx context.Context, call int, request provider.Request) (<-chan provider.Event, error) {
		switch call {
		case 1:
			return staticEvents(provider.Response{
				Message: assistantToolCalls(t, first),
				Usage:   model.Usage{InputTokens: 80}, // 80% of both caps
			}), nil
		default:
			return staticEvents(provider.Response{
				Message: model.AssistantMessage("done"),
				Usage:   model.Usage{InputTokens: 10},
			}), nil
		}
	}}
	counters := &agent.BudgetCounters{}
	runner := newBudgetRunner(t, store, p, agent.Options{
		MaxTokensPerTurn:       100,
		MaxConversationCostUSD: 0.10, // $0.08 is 80% of the cost cap
		ConversationUsage:      store,
		Tools:                  set,
		EventSink:              sink,
		BudgetCounters:         counters,
	}, &provider.Pricing{InputPerMillion: 1000})

	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "work"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusCompleted {
		t.Fatalf("status = %q, want completed", result.Status)
	}
	warnings := budgetEvents(sink, model.EventBudgetWarning)
	if len(warnings) != 2 {
		t.Fatalf("budget.warning events = %d, want one per dimension", len(warnings))
	}
	dimensions := map[string]int{}
	for _, event := range warnings {
		var payload struct {
			Dimension string `json:"dimension"`
			Percent   int    `json:"percent"`
		}
		if err := json.Unmarshal(event.Data, &payload); err != nil {
			t.Fatalf("decode warning: %v", err)
		}
		dimensions[payload.Dimension]++
		if payload.Dimension == "tokens" && payload.Percent != 80 {
			t.Errorf("token warning percent = %d, want 80", payload.Percent)
		}
		if payload.Dimension == "cost" && (payload.Percent < 79 || payload.Percent > 80) {
			t.Errorf("cost warning percent = %d, want about 80", payload.Percent)
		}
	}
	if dimensions["tokens"] != 1 || dimensions["cost"] != 1 {
		t.Errorf("warnings by dimension = %+v", dimensions)
	}
	if snapshot := counters.Snapshot(); snapshot.Warnings != 2 {
		t.Errorf("warning counter = %d, want 2", snapshot.Warnings)
	}
}

func TestBudgetUnknownPricingFallsBackToTokenCap(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	sink := &captureSink{}
	var executed atomic.Int32
	set := newToolSet(t, "", 0, countToolsCalls(&executed))
	call := toolCall(t, "call-1", "lookup", map[string]string{"value": "x"})
	p := &scriptedProvider{stream: responseEvents(provider.Response{
		Message: assistantToolCalls(t, call),
		Usage:   model.Usage{InputTokens: 60},
	})}
	counters := &agent.BudgetCounters{}
	runner := newBudgetRunner(t, store, p, agent.Options{
		MaxTokensPerTurn:       60,
		MaxConversationCostUSD: 1,
		ConversationUsage:      store,
		Tools:                  set,
		EventSink:              sink,
		BudgetCounters:         counters,
	}, nil) // no pricing: EstimateCost returns zero

	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "work"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusBudgetExceeded {
		t.Fatalf("status = %q, want token budget to still terminate", result.Status)
	}
	if executed.Load() != 0 || p.Calls() != 1 {
		t.Errorf("tools = %d, calls = %d; want 0 and 1", executed.Load(), p.Calls())
	}
	unknown := budgetEvents(sink, model.EventBudgetCostUnknown)
	if len(unknown) != 1 {
		t.Fatalf("budget.cost_unknown events = %d, want 1", len(unknown))
	}
	if snapshot := counters.Snapshot(); snapshot.CostUnknown != 1 {
		t.Errorf("cost unknown counter = %d, want 1", snapshot.CostUnknown)
	}
	if strings.Contains(string(unknown[0].Data), "work") {
		t.Error("budget.cost_unknown event leaked the prompt")
	}
}

type failingUsageReader struct {
	err error
}

func (r failingUsageReader) ConversationUsage(context.Context, string) (model.Usage, error) {
	return model.Usage{}, r.err
}

func TestBudgetConversationUsageReadFailureFailsClosed(t *testing.T) {
	store := newTestStore(t)
	readErr := errors.New("usage database unavailable")
	p := fakeProviderWithResponse(model.AssistantMessage("should not run"))
	runner := newBudgetRunner(t, store, p, agent.Options{
		MaxConversationCostUSD: 1,
		ConversationUsage:      failingUsageReader{err: readErr},
	}, &provider.Pricing{InputPerMillion: 1000})
	result, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "hi"})
	if !errors.Is(err, readErr) {
		t.Fatalf("RunTurn() error = %v, want the reader error", err)
	}
	if result.Status != agent.TurnStatusFailed {
		t.Errorf("status = %q, want failed", result.Status)
	}
	if p.Calls() != 0 {
		t.Errorf("model calls = %d, want 0", p.Calls())
	}
}

func TestBudgetRunnerOptionsValidation(t *testing.T) {
	store := newTestStore(t)
	target := provider.Target{
		Provider:     fakeProviderWithResponse(model.AssistantMessage("ok")),
		ProviderName: "test",
		Model:        testModelID,
		Info:         testModelInfo(),
	}
	if _, err := agent.NewRunner(store, target, agent.Options{
		MaxTokensPerTurn: -1,
		Logger:           discardLogger(),
	}); err == nil {
		t.Error("negative MaxTokensPerTurn: want error")
	}
	if _, err := agent.NewRunner(store, target, agent.Options{
		MaxConversationCostUSD: -0.01,
		Logger:                 discardLogger(),
	}); err == nil {
		t.Error("negative MaxConversationCostUSD: want error")
	}
	if _, err := agent.NewRunner(store, target, agent.Options{
		MaxConversationCostUSD: 1,
		Logger:                 discardLogger(),
	}); err == nil || !strings.Contains(err.Error(), "conversation usage reader") {
		t.Errorf("cost cap without reader error = %v", err)
	}
}

func TestBudgetSummaryContainsNoConversationText(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	p := fakeProviderWithResponse(model.AssistantMessage("sensitive final reply"))
	runner := newBudgetRunner(t, store, p, agent.Options{
		MaxConversationCostUSD: 0.01,
		ConversationUsage:      fixedUsageReader{usage: model.Usage{CostUSD: 0.02}},
	}, &provider.Pricing{InputPerMillion: 1000})
	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "sensitive prompt"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusBudgetExceeded {
		t.Fatalf("status = %q, want budget_exceeded", result.Status)
	}
	summary := result.Message.Text()
	for _, unwanted := range []string{"sensitive prompt", "sensitive final reply"} {
		if strings.Contains(summary, unwanted) {
			t.Errorf("budget summary leaked %q: %s", unwanted, summary)
		}
	}
	if p.Calls() != 0 {
		t.Errorf("model calls = %d, want 0 when the conversation is already over budget", p.Calls())
	}
}

type fixedUsageReader struct {
	usage model.Usage
}

func (r fixedUsageReader) ConversationUsage(context.Context, string) (model.Usage, error) {
	return r.usage, nil
}

func TestBudgetTreeStopsTheTurnBeforeTools(t *testing.T) {
	store := newTestStore(t)
	sink := &captureSink{}
	var executed atomic.Int32
	set := newToolSet(t, "", 0, countToolsCalls(&executed))
	call := toolCall(t, "tree-call", "lookup", map[string]string{"value": "x"})
	p := &scriptedProvider{stream: responseEvents(provider.Response{
		Message: assistantToolCalls(t, call),
		Usage:   model.Usage{InputTokens: 10},
	})}
	tree := agent.NewBudgetTree(10, 0)
	runner := newBudgetRunner(t, store, p, agent.Options{
		MaxTokensPerTurn: 100,
		BudgetTree:       tree,
		Tools:            set,
		EventSink:        sink,
	}, nil)
	result, err := runner.RunTurn(context.Background(), agent.TurnInput{SessionID: testSessionID, Text: "tree work"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusBudgetExceeded {
		t.Fatalf("status = %q, want budget_exceeded", result.Status)
	}
	if executed.Load() != 0 {
		t.Fatalf("tools executed = %d, want 0", executed.Load())
	}
	if _, _, _, over := tree.Exceeded(); !over {
		t.Fatal("shared tree did not record the exceeded budget")
	}
}
