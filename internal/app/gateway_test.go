package app

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func TestStartGatewayDisabled(t *testing.T) {
	runner, err := startGateway(context.Background(), &Runtime{cfg: &config.Config{}})
	if err != nil || runner != nil {
		t.Fatalf("startGateway = %v, %v; want nil, nil", runner, err)
	}

	cfg := &config.Config{}
	cfg.Gateway.Enabled = true
	runner, err = startGateway(context.Background(), &Runtime{cfg: cfg})
	if err != nil || runner != nil {
		t.Fatalf("startGateway with telegram disabled = %v, %v; want nil, nil", runner, err)
	}
}

func TestStartGatewayRequiresRuntime(t *testing.T) {
	if _, err := startGateway(context.Background(), nil); err == nil {
		t.Fatal("nil runtime was accepted")
	}
}

func TestStartGatewayMissingTokenNamesEnvOnly(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.Enabled = true
	cfg.Gateway.Telegram.Enabled = true
	cfg.Gateway.Telegram.TokenEnv = "SHELTON_TEST_TELEGRAM_TOKEN"
	runtime := &Runtime{cfg: cfg, env: map[string]string{
		"SHELTON_TEST_TELEGRAM_TOKEN": "   ",
		"UNRELATED_VALUE":             "do-not-print-me",
	}}
	_, err := startGateway(context.Background(), runtime)
	if err == nil {
		t.Fatal("missing token was accepted")
	}
	if !strings.Contains(err.Error(), cfg.Gateway.Telegram.TokenEnv) {
		t.Errorf("error does not name the env variable: %v", err)
	}
	if strings.Contains(err.Error(), "do-not-print-me") {
		t.Errorf("error leaked an unrelated value: %v", err)
	}
}

func TestStartGatewayMissingWebhookSecretNamesEnvOnly(t *testing.T) {
	for name, value := range map[string]string{
		"missing": "",
		"weak":    "too-short",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Gateway.Enabled = true
			cfg.Gateway.Webhook.Enabled = true
			cfg.Gateway.Webhook.SharedSecretEnv = "SHELTON_TEST_WEBHOOK_SECRET"
			cfg.Gateway.Webhook.Routes = []config.WebhookRouteConfig{{Path: "/hooks/build", ChatID: "ci"}}
			runtime := &Runtime{
				cfg:    cfg,
				env:    map[string]string{"SHELTON_TEST_WEBHOOK_SECRET": value},
				logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			_, err := startGateway(context.Background(), runtime)
			if err == nil {
				t.Fatal("invalid webhook secret was accepted")
			}
			if !strings.Contains(err.Error(), cfg.Gateway.Webhook.SharedSecretEnv) {
				t.Errorf("error does not name the env variable: %v", err)
			}
			if value != "" && strings.Contains(err.Error(), value) {
				t.Errorf("error leaked the secret value: %v", err)
			}
		})
	}
}

func TestStartWebhookGatewayStartsAndStops(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.Enabled = true
	cfg.Gateway.Webhook.Enabled = true
	cfg.Gateway.Webhook.Listen = "127.0.0.1:0"
	cfg.Gateway.Webhook.SharedSecretEnv = "SHELTON_TEST_WEBHOOK_SECRET"
	cfg.Gateway.Webhook.Routes = []config.WebhookRouteConfig{
		{Path: "/hooks/build", ChatID: "ci", ChatType: "group"},
		{Path: "/hooks/deploy", ChatID: "deploy", ThreadID: "release"},
	}
	runtime := &Runtime{
		cfg:    cfg,
		env:    map[string]string{"SHELTON_TEST_WEBHOOK_SECRET": "0123456789abcdef"},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	runner, err := startGateway(context.Background(), runtime)
	if err != nil {
		t.Fatalf("startGateway: %v", err)
	}
	if runner == nil || len(runner.routers) != 1 {
		t.Fatalf("runner = %+v, want one router", runner)
	}
	if err := stopGateway(runner); err != nil {
		t.Fatalf("stopGateway: %v", err)
	}
}

func TestWebhookRoutesDefaultsChatType(t *testing.T) {
	routes, err := webhookRoutes([]config.WebhookRouteConfig{{Path: "/hooks/build", ChatID: "ci"}})
	if err != nil {
		t.Fatalf("webhookRoutes: %v", err)
	}
	if len(routes) != 1 || routes[0].ChatType != "private" || routes[0].ChatID != "ci" {
		t.Fatalf("routes = %+v", routes)
	}
	if _, err := webhookRoutes([]config.WebhookRouteConfig{{Path: "/hooks/build", ChatID: "ci", ChatType: "forum"}}); err == nil {
		t.Fatal("unsupported chat type was accepted")
	}
}

func TestSecureInboxDir(t *testing.T) {
	workspace := t.TempDir()
	inbox, err := secureInboxDir(workspace)
	if err != nil {
		t.Fatalf("secureInboxDir: %v", err)
	}
	resolvedWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatalf("eval workspace: %v", err)
	}
	want := filepath.Join(resolvedWorkspace, filepath.FromSlash(gatewayInboxDir))
	if inbox != want {
		t.Errorf("inbox = %q, want %q", inbox, want)
	}
	info, err := os.Stat(inbox)
	if err != nil || !info.IsDir() {
		t.Fatalf("inbox stat = %v, %v", info, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("inbox mode = %o, want 700", info.Mode().Perm())
	}
}

func TestSecureInboxDirRejectsSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires extra privileges on Windows")
	}
	workspace := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workspace, ".shelton")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := secureInboxDir(workspace); err == nil {
		t.Fatal("inbox symlink escape was accepted")
	}
}

func TestToGatewayMessages(t *testing.T) {
	page := toGatewayMessages(localapi.Messages{
		SessionID: "s1",
		Messages: []localapi.Message{
			{ID: "m1", Role: "user", Text: "hi"},
			{ID: "m2", Role: "assistant", Text: "hello", HasToolCalls: true},
		},
	})
	if page.SessionID != "s1" || len(page.Messages) != 2 {
		t.Fatalf("page = %+v", page)
	}
	if page.Messages[0].ID != "m1" || page.Messages[0].Role != "user" || page.Messages[0].Text != "hi" {
		t.Errorf("first message = %+v", page.Messages[0])
	}
	if !page.Messages[1].HasToolCalls {
		t.Errorf("tool-call flag was lost: %+v", page.Messages[1])
	}
}

func TestGatewayRuntimeMessagesForSession(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Now().UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "c1", Kind: model.ConversationGateway, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "s1", ConversationID: "c1", Source: model.SourceGateway,
		Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	for _, message := range []model.Message{
		model.UserMessage("q1"),
		model.AssistantMessage("a1"),
		model.UserMessage("q2"),
		model.AssistantMessage("a2"),
	} {
		if _, err := store.AppendMessage(ctx, "s1", message); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}

	adapter := gatewayRuntime{runtime: &Runtime{store: store}}
	page, err := adapter.MessagesForSession(ctx, "s1", 2)
	if err != nil {
		t.Fatalf("MessagesForSession: %v", err)
	}
	if page.SessionID != "s1" || len(page.Messages) != 2 {
		t.Fatalf("page = %+v", page)
	}
	if page.Messages[0].Text != "q2" || page.Messages[1].Text != "a2" {
		t.Errorf("page texts = %q, %q; want the last two messages", page.Messages[0].Text, page.Messages[1].Text)
	}

	page, err = adapter.MessagesForSession(ctx, "s1", 0)
	if err != nil || len(page.Messages) != 4 {
		t.Fatalf("default limit page = %+v, %v", page, err)
	}

	if _, err := adapter.MessagesForSession(ctx, "  ", 10); err == nil {
		t.Error("empty session id was accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := adapter.MessagesForSession(canceled, "s1", 10); err == nil {
		t.Error("canceled context was accepted")
	}
}
