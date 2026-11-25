package observability

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestRedactingHandler(t *testing.T) {
	var buf bytes.Buffer
	base := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	logger := slog.New(NewRedactingHandler(base)).
		With(SessionID("sess-123"), slog.String("api_key", "with-secret"))

	logger.Info(
		"request token=message-secret",
		TurnID("turn-456"),
		ToolCallID("call-789"),
		slog.String("password", "field-secret"),
		slog.String("request.api_key", "dotted-secret"),
		slog.Group("request",
			slog.String("authorization", "Bearer group-secret"),
			slog.Int("attempt", 2),
		),
		slog.Any("err", errors.New("token=error-secret")),
	)

	out := buf.String()
	for _, secret := range []string{"with-secret", "message-secret", "field-secret", "dotted-secret", "group-secret", "error-secret"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log output leaked %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, Redacted) {
		t.Fatalf("log output has no redaction marker:\n%s", out)
	}
	for _, want := range []string{"sess-123", "turn-456", "call-789", "attempt=2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log output missing %q:\n%s", want, out)
		}
	}
}

func TestRedactingHandlerJSONStaysValid(t *testing.T) {
	var buf bytes.Buffer
	base := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	logger := slog.New(NewRedactingHandler(base))

	logger.Info(
		"json message",
		slog.Group("nested",
			slog.String("api_key", "json-secret"),
			slog.String("model", "test/model"),
		),
	)

	if !json.Valid(buf.Bytes()) {
		t.Fatalf("invalid JSON log: %s", buf.String())
	}
	if strings.Contains(buf.String(), "json-secret") {
		t.Fatalf("JSON log leaked secret: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "test/model") {
		t.Fatalf("JSON log lost non-secret field: %s", buf.String())
	}
}

func TestRedactingHandlerResolvesLogValuerAndStringer(t *testing.T) {
	var buf bytes.Buffer
	base := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	logger := slog.New(NewRedactingHandler(base))

	logger.Info("values",
		slog.Any("valuer", secretValuer{}),
		slog.Any("stringer", secretStringer{}),
	)

	out := buf.String()
	if strings.Contains(out, "valuer-secret") || strings.Contains(out, "stringer-secret") {
		t.Fatalf("log output leaked a resolved value:\n%s", out)
	}
	if !strings.Contains(out, Redacted) {
		t.Fatalf("log output has no redaction marker:\n%s", out)
	}
}

type secretValuer struct{}

func (secretValuer) LogValue() slog.Value {
	return slog.StringValue("token=valuer-secret")
}

type secretStringer struct{}

func (secretStringer) String() string {
	return "password=stringer-secret"
}
