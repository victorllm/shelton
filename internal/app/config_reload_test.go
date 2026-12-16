package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeReloadConfigHotAndRejected(t *testing.T) {
	home := t.TempDir()
	baseURL := newFakeChatServer(t).URL
	writeChatConfig(t, home, baseURL)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	configPath := filepath.Join(home, "config.yaml")
	write := func(extra string) {
		body := fmt.Sprintf("config_version: 1\nmodel:\n  default: local/test-model\nproviders:\n  local:\n    type: openai_chat\n    base_url: %q\n%s", baseURL, extra)
		if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
	}
	write("logging:\n  level: debug\n")
	result, err := runtime.ReloadConfig(ctx)
	if err != nil || len(result.Applied) != 1 || result.Applied[0] != "Logging.Level" {
		t.Fatalf("reload result=%+v err=%v", result, err)
	}
	if runtime.settings().Config().Logging.Level != "debug" {
		t.Fatalf("level=%q", runtime.Config().Logging.Level)
	}
	write("logging:\n  level: debug\nserver:\n  session_cache_size: 64\n")
	result, err = runtime.ReloadConfig(ctx)
	if err == nil || len(result.RestartRequired) != 1 || result.RestartRequired[0] != "Server.SessionCacheSize" {
		t.Fatalf("restart result=%+v err=%v", result, err)
	}
	if runtime.settings().Config().Server.SessionCacheSize == 64 {
		t.Fatal("restart-required change was applied")
	}
}
