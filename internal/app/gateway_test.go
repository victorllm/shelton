package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"shelton/internal/config"
)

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
