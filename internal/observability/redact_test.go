package observability

import (
	"strings"
	"testing"
)

func TestRedactString(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		secrets []string
	}{
		{
			name:    "environment key",
			input:   "OPENROUTER_API_KEY=sk-or-v1-abcdefghijklmnopqrstuvwxyz0123456789",
			secrets: []string{"sk-or-v1-abcdefghijklmnopqrstuvwxyz0123456789"},
		},
		{
			name:    "json field",
			input:   `{"api_key":"super-secret-value","session_id":"sess-123"}`,
			secrets: []string{"super-secret-value"},
		},
		{
			name:    "yaml field with spaces",
			input:   `password: "correct horse battery staple"`,
			secrets: []string{"correct horse battery staple"},
		},
		{
			name:    "authorization header",
			input:   "Authorization: Bearer abc.def.ghi.jkl.mno",
			secrets: []string{"abc.def.ghi.jkl.mno"},
		},
		{
			name:    "url credentials",
			input:   "https://user:supersecret@example.com/path",
			secrets: []string{"supersecret"},
		},
		{
			name:    "known github token",
			input:   "token ghp_abcdefghijklmnopqrstuvwxyz0123456789",
			secrets: []string{"ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
		},
		{
			name: "private key",
			input: "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
				"b3BlbnNzaC1rZXktdjEAAAAA\n" +
				"-----END OPENSSH PRIVATE KEY-----",
			secrets: []string{"b3BlbnNzaC1rZXktdjEAAAAA"},
		},
		{
			name:    "telegram bot token",
			input:   "TELEGRAM_BOT_TOKEN=123456789:AAH-abcdefghijklmnopqrstuvwxyz012345",
			secrets: []string{"123456789:AAH-abcdefghijklmnopqrstuvwxyz012345"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactString(tc.input)
			for _, secret := range tc.secrets {
				if strings.Contains(got, secret) {
					t.Fatalf("redacted output still contains secret %q:\n%s", secret, got)
				}
			}
			if !strings.Contains(got, Redacted) && !strings.Contains(got, "[REDACTED PRIVATE KEY]") {
				t.Fatalf("redacted output has no marker:\n%s", got)
			}
		})
	}
}

func TestRedactStringPreservesNonSecrets(t *testing.T) {
	cases := []string{
		"session_id=sess-123 turn_id=turn-456",
		"token_count=42",
		"normal log message without secrets",
		"{\"model\":\"test/model\",\"status\":\"ok\"}",
	}
	for _, input := range cases {
		if got := RedactString(input); got != input {
			t.Errorf("RedactString(%q) = %q, want unchanged", input, got)
		}
	}
}

func TestRedactStringIsIdempotent(t *testing.T) {
	input := "OPENROUTER_API_KEY=sk-or-v1-abcdefghijklmnopqrstuvwxyz0123456789 " +
		`password="secret" Authorization: Bearer abc.def.ghi.jkl ` +
		"https://user:pass@example.com/path"
	once := RedactString(input)
	twice := RedactString(once)
	if once != twice {
		t.Fatalf("not idempotent:\nonce:  %s\ntwice: %s", once, twice)
	}
	for _, secret := range []string{"sk-or-v1-", "secret", "abc.def", "user:pass"} {
		if strings.Contains(once, secret) {
			t.Fatalf("first redaction leaked %q: %s", secret, once)
		}
	}
}

func TestRedactError(t *testing.T) {
	err := &testError{"token=super-secret"}
	got := RedactError(err)
	if strings.Contains(got, "super-secret") {
		t.Fatalf("RedactError leaked secret: %s", got)
	}
	if !strings.Contains(got, Redacted) {
		t.Fatalf("RedactError = %q, want redaction marker", got)
	}
}

func TestTrimForLog(t *testing.T) {
	if got := TrimForLog("短文本", 10); got != "短文本" {
		t.Fatalf("TrimForLog short = %q", got)
	}
	got := TrimForLog("abcdefghij", 4)
	if !strings.HasPrefix(got, "abcd") || !strings.Contains(got, "truncated") {
		t.Fatalf("TrimForLog = %q", got)
	}
	if got := TrimForLog("任意文本", 1); !strings.HasPrefix(got, "任") {
		t.Fatalf("TrimForLog rune = %q", got)
	}
}

type testError struct {
	message string
}

func (e *testError) Error() string { return e.message }
