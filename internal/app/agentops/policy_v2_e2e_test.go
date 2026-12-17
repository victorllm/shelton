package agentops

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/config"
	"shelton/internal/policy"
	"shelton/internal/tool"
)

type e2eDecisionSink struct{ records []policy.DecisionRecord }

func (s *e2eDecisionSink) RecordPolicyDecision(_ context.Context, record policy.DecisionRecord) {
	s.records = append(s.records, record)
}

func TestChatToolsPolicyV2EndToEndLocal(t *testing.T) {
	workspace := t.TempDir()
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	cfg := config.Defaults(paths)
	cfg.Agent.Workspace = workspace
	cfg.Terminal.Backend = "local"
	cfg.Checkpoint.Enabled = false
	cfg.Web.Enabled = false
	sink := &e2eDecisionSink{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tools, err := NewChatTools(context.Background(), &cfg, paths, nil, nil, nil, nil, nil, "test", logger, ChatToolsConfig{
		Workspace: workspace, ConfigRevision: 7, PolicyAudit: sink,
	})
	if err != nil {
		t.Fatalf("NewChatTools: %v", err)
	}
	t.Cleanup(tools.Close)
	set, err := tools.Freeze(context.Background())
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	ctx := tool.WithSession(context.Background(), "session-policy-e2e")

	result, err := set.Invoke(ctx, tool.Call{
		ID: "call-safe", Name: "terminal",
		Arguments: []byte(`{"command":"printf policy-ok"}`),
	})
	if err != nil || result.IsError || !strings.Contains(result.Content, "policy-ok") {
		t.Fatalf("safe terminal result=%+v err=%v", result, err)
	}
	blocked, err := set.Invoke(ctx, tool.Call{
		ID: "call-blocked", Name: "terminal",
		Arguments: []byte(`{"command":"rm -rf /"}`),
	})
	if err != nil || !blocked.IsError || !strings.Contains(blocked.Content, string(tool.CodeCommandBlocked)) {
		t.Fatalf("blocked terminal result=%+v err=%v", blocked, err)
	}
	escape, err := set.Invoke(ctx, tool.Call{
		ID: "call-escape", Name: "write_file",
		Arguments: []byte(`{"path":"../escape.txt","content":"x"}`),
	})
	if err != nil || !escape.IsError || !strings.Contains(escape.Content, "INVALID_PATH") {
		t.Fatalf("escape write result=%+v err=%v", escape, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(workspace), "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("escape file was created: %v", err)
	}
	if len(sink.records) != 3 {
		t.Fatalf("policy decisions = %d, want 3: %+v", len(sink.records), sink.records)
	}
	for index, want := range []policy.DecisionKind{policy.DecisionAllow, policy.DecisionBlocked, policy.DecisionBlocked} {
		record := sink.records[index]
		if record.Decision != want || record.ConfigRevision != 7 ||
			record.BackendKind != policy.BackendHost || record.RequestHash == "" {
			t.Fatalf("decision[%d] = %+v, want %s", index, record, want)
		}
	}
	if sink.records[1].ToolCallID != "call-blocked" || sink.records[1].ToolName != "terminal" {
		t.Fatalf("blocked decision metadata = %+v", sink.records[1])
	}
	if sink.records[2].ToolName != "write_file" {
		t.Fatalf("path decision metadata = %+v", sink.records[2])
	}
}

func TestPolicyBackendMapping(t *testing.T) {
	cfg := &config.Config{Terminal: config.TerminalConfig{Backend: "ssh"}}
	if got := PolicyBackend(cfg, false); got.Kind != policy.BackendSSH || got.SuppressesHostApproval {
		t.Fatalf("ssh backend = %+v", got)
	}
	if got := PolicyBackend(cfg, true); got.Kind != policy.BackendContainer || !got.Isolated || !got.SuppressesHostApproval {
		t.Fatalf("container backend = %+v", got)
	}
	if got := PolicyBackend(&config.Config{}, false); got.Kind != policy.BackendHost {
		t.Fatalf("host backend = %+v", got)
	}
}
