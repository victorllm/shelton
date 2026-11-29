package agent_test

import (
	"context"
	"math"
	"strings"
	"sync"
	"testing"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/provider/fake"
	"shelton/internal/tool"
)

type recordingToolAudit struct {
	mu      sync.Mutex
	records []model.ToolAuditRecord
}

func (r *recordingToolAudit) RecordTool(_ context.Context, record model.ToolAuditRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record)
}

func (r *recordingToolAudit) Records() []model.ToolAuditRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]model.ToolAuditRecord, len(r.records))
	copy(out, r.records)
	return out
}

func TestRunnerRecordsUsageAndToolAudit(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	echo := &testTool{
		name:    "lookup",
		toolset: "test",
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			return tool.Result{Content: `{"value":"found"}`}, nil
		},
	}
	set := newToolSet(t, "", 0, echo)
	call := toolCall(t, "call-1", "lookup", map[string]string{"value": "key"})

	usage := model.Usage{
		InputTokens:      1000,
		OutputTokens:     100,
		CacheReadTokens:  200,
		CacheWriteTokens: 100,
	}
	fakeProvider := fake.New("fake",
		provider.Response{Message: assistantToolCalls(t, call), Usage: usage},
		provider.Response{Message: model.AssistantMessage("done"), Usage: usage},
	)
	info := testModelInfo()
	info.Pricing = &provider.Pricing{
		InputPerMillion:      3,
		OutputPerMillion:     15,
		CacheReadPerMillion:  0.3,
		CacheWritePerMillion: 3.75,
	}
	audit := &recordingToolAudit{}
	runner, err := agent.NewRunner(store, provider.Target{
		Provider:     fakeProvider,
		ProviderName: "test",
		Model:        testModelID,
		Info:         info,
	}, agent.Options{
		Logger:    discardLogger(),
		Tools:     set,
		ToolAudit: audit,
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}

	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "use the tool"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusCompleted {
		t.Fatalf("turn status = %q", result.Status)
	}

	// Each model call is recorded with pricing; the cost per call is
	// (700*3 + 200*0.3 + 100*3.75 + 100*15)/1e6 = 0.004035.
	const wantCostPerCall = 0.004035
	summary, err := store.QueryUsage(ctx, model.UsageFilter{})
	if err != nil {
		t.Fatalf("query usage: %v", err)
	}
	if summary.Calls != 2 {
		t.Fatalf("usage calls = %d, want 2", summary.Calls)
	}
	if summary.Usage.InputTokens != 2000 || summary.Usage.OutputTokens != 200 ||
		summary.Usage.CacheReadTokens != 400 || summary.Usage.CacheWriteTokens != 200 {
		t.Errorf("usage totals = %+v", summary.Usage)
	}
	if math.Abs(summary.Usage.CostUSD-2*wantCostPerCall) > 1e-9 {
		t.Errorf("usage cost = %f, want %f", summary.Usage.CostUSD, 2*wantCostPerCall)
	}
	if len(summary.ByModel) != 1 || summary.ByModel[0].Key != testModelID {
		t.Errorf("usage by model = %+v", summary.ByModel)
	}
	session, err := store.GetSession(ctx, testSessionID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if math.Abs(session.Usage.CostUSD-2*wantCostPerCall) > 1e-9 {
		t.Errorf("session cost = %f, want %f", session.Usage.CostUSD, 2*wantCostPerCall)
	}

	records := audit.Records()
	if len(records) != 1 {
		t.Fatalf("tool audit records = %d, want 1", len(records))
	}
	record := records[0]
	if record.ToolCallID != "call-1" || record.ToolName != "lookup" || record.Status != "ok" {
		t.Errorf("tool audit = %+v", record)
	}
	if record.SessionID != testSessionID || record.TurnID == "" || record.DurationMS < 0 {
		t.Errorf("tool audit identity = %+v", record)
	}
	if !strings.Contains(record.ArgsRedacted, `"value":"key"`) {
		t.Errorf("tool audit args = %q", record.ArgsRedacted)
	}
	if !strings.Contains(record.ResultSummary, "found") {
		t.Errorf("tool audit result = %q", record.ResultSummary)
	}
}
