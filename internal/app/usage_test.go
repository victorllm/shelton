package app

import (
	"context"
	"math"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func TestUsageCLIReadsWhileWriterIsOpen(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	ctx := context.Background()
	writer, err := sqlite.Open(ctx, paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = writer.Close() }()

	now := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	if err := writer.CreateConversation(ctx, model.Conversation{
		ID: "conv-usage", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := writer.CreateSession(ctx, model.Session{
		ID: "sess-usage", ConversationID: "conv-usage", Source: model.SourceCLI,
		Model: "model-a", Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := writer.RecordUsage(ctx, model.UsageRecord{
		SessionID: "sess-usage",
		Provider:  "provider-a",
		Model:     "model-a",
		Usage:     model.Usage{InputTokens: 100, OutputTokens: 10, CostUSD: 0.5},
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}

	var summary model.UsageSummary
	err = UsageCLI(ctx, UsageCLIOptions{Home: home}, func(ctx context.Context, service *UsageService) error {
		var queryErr error
		summary, queryErr = service.Summary(ctx, model.UsageFilter{SessionID: "sess-usage"})
		return queryErr
	})
	if err != nil {
		t.Fatalf("UsageCLI() error = %v", err)
	}
	if summary.Calls != 1 || summary.Usage.InputTokens != 100 || summary.Usage.OutputTokens != 10 {
		t.Errorf("summary = %+v", summary)
	}
	if math.Abs(summary.Usage.CostUSD-0.5) > 1e-9 {
		t.Errorf("cost = %f, want 0.5", summary.Usage.CostUSD)
	}
	if len(summary.ByModel) != 1 || summary.ByModel[0].Key != "model-a" {
		t.Errorf("by model = %+v", summary.ByModel)
	}
}
