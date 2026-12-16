package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"shelton/internal/app/agentops"
	"testing"

	"shelton/internal/config"
	"shelton/internal/mcp/mcptest"
)

// TestMCPAppHelperProcess serves as the fake stdio MCP server for the app-level
// wiring test. The test binary re-executes itself with -test.run set to this
// function.
func TestMCPAppHelperProcess(t *testing.T) {
	if os.Getenv("MCP_APP_HELPER_MODE") != "echo" {
		t.Skip("helper process only")
	}
	server := &mcptest.Server{
		Tools: []mcptest.Tool{
			{Name: "echo", Description: "Echo.", InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"text": map[string]any{"type": "string"}},
			}},
			{Name: "write", Description: "Write.", InputSchema: map[string]any{"type": "object"}},
		},
		Call: func(name string, arguments json.RawMessage) (mcptest.Result, error) {
			return mcptest.Result{Content: []mcptest.Content{{Type: "text", Text: "helper:" + name}}}, nil
		},
	}
	if err := mcptest.Serve(server); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestSetupMCPImportsConfiguredTools(t *testing.T) {
	cfg := config.Defaults(config.Paths{})
	cfg.Agent.Workspace = t.TempDir()
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"demo": {
			Enabled: true,
			Command: os.Args[0],
			Args:    []string{"-test.run=TestMCPAppHelperProcess"},
			Env:     map[string]string{"MCP_APP_HELPER_MODE": "echo"},
			Tools:   config.MCPToolFilter{Include: []string{"echo", "write"}, Exclude: []string{"write"}},
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager, err := agentops.SetupMCP(context.Background(), &cfg, map[string]string{}, "test", logger)
	if err != nil {
		t.Fatalf("agentops.SetupMCP() error = %v", err)
	}
	if manager == nil {
		t.Fatal("manager is nil")
	}
	defer manager.Close()
	names := manager.ToolNames()
	if len(names) != 1 || names[0] != "mcp__demo__echo" {
		t.Fatalf("ToolNames() = %v, want [mcp__demo__echo]", names)
	}
}

func TestSetupMCPWithoutServersReturnsNil(t *testing.T) {
	cfg := config.Defaults(config.Paths{})
	cfg.Agent.Workspace = t.TempDir()
	manager, err := agentops.SetupMCP(context.Background(), &cfg, map[string]string{}, "test",
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("agentops.SetupMCP() error = %v", err)
	}
	if manager != nil {
		manager.Close()
		t.Fatal("manager is non-nil without enabled servers")
	}
}
