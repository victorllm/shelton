package observability

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewLoggerWriterAndLevel(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := NewLogger(LoggerOptions{
		Level:  "warn",
		Format: "text",
		Writer: &buf,
	})
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	if closer != nil {
		t.Fatal("closer is non-nil for writer output")
	}

	logger.Debug("debug should be filtered", slog.String("api_key", "debug-secret"))
	logger.Warn("warning with api_key=warn-secret", slog.String("password", "field-secret"))

	out := buf.String()
	if strings.Contains(out, "debug should be filtered") {
		t.Fatalf("debug log was not filtered: %s", out)
	}
	if strings.Contains(out, "warn-secret") || strings.Contains(out, "field-secret") {
		t.Fatalf("logger leaked secret: %s", out)
	}
	if !strings.Contains(out, "warning with api_key=") || !strings.Contains(out, Redacted) {
		t.Fatalf("logger output = %q", out)
	}
}

func TestNewLoggerJSON(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := NewLogger(LoggerOptions{Format: "json", Writer: &buf})
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	if closer != nil {
		t.Fatal("closer is non-nil for writer output")
	}
	logger.Info("json", slog.String("token", "json-secret"))
	if strings.Contains(buf.String(), "json-secret") {
		t.Fatalf("JSON logger leaked secret: %s", buf.String())
	}
	if !strings.Contains(buf.String(), Redacted) {
		t.Fatalf("JSON logger has no redaction marker: %s", buf.String())
	}
}

func TestNewLoggerFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "shelton.log")
	logger, closer, err := NewLogger(LoggerOptions{Level: "info", File: path})
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	if closer == nil {
		t.Fatal("closer is nil for file output")
	}
	logger.Info("file", slog.String("api_key", "file-secret"))
	if err := closer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if strings.Contains(string(data), "file-secret") {
		t.Fatalf("file log leaked secret: %s", data)
	}
	if !strings.Contains(string(data), Redacted) {
		t.Fatalf("file log has no redaction marker: %s", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("log file mode = %04o, want 0600", got)
		}
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Fatalf("log dir mode = %04o, want 0700", got)
		}
	}
}

func TestNewLoggerInvalidOptions(t *testing.T) {
	if _, _, err := NewLogger(LoggerOptions{Level: "verbose"}); err == nil {
		t.Fatal("NewLogger accepted invalid level")
	}
	if _, _, err := NewLogger(LoggerOptions{Format: "xml"}); err == nil {
		t.Fatal("NewLogger accepted invalid format")
	}
}

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"":        slog.LevelInfo,
		"debug":   slog.LevelDebug,
		"INFO":    slog.LevelInfo,
		"warn":    slog.LevelWarn,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
	}
	for input, want := range cases {
		got, err := parseLevel(input)
		if err != nil {
			t.Errorf("parseLevel(%q): %v", input, err)
			continue
		}
		if got != want {
			t.Errorf("parseLevel(%q) = %v, want %v", input, got, want)
		}
	}
}
