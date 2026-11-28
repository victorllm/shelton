package session

import (
	"strings"
	"testing"

	"shelton/internal/model"
)

func TestBuildKeyAndValidateKey(t *testing.T) {
	tests := []struct {
		name    string
		parts   []string
		want    string
		wantErr bool
	}{
		{name: "local cli", parts: []string{"cli", "local", "default"}, want: "cli:local:default"},
		{name: "two segments", parts: []string{"cron", "job-1"}, want: "cron:job-1"},
		{name: "trims", parts: []string{" cli ", " local "}, want: "cli:local"},
		{name: "too few", parts: []string{"cli"}, wantErr: true},
		{name: "empty segment", parts: []string{"cli", ""}, wantErr: true},
		{name: "space", parts: []string{"cli", "local", "a b"}, wantErr: true},
		{name: "slash", parts: []string{"cli", "local", "a/b"}, wantErr: true},
		{name: "newline", parts: []string{"cli", "local", "a\nb"}, wantErr: true},
		{name: "too long", parts: []string{"cli", strings.Repeat("a", 300)}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := BuildKey(test.parts...)
			if test.wantErr {
				if err == nil {
					t.Fatalf("BuildKey(%q) = %q, want an error", test.parts, got)
				}
				if !model.IsCode(err, model.CodeInvalidInput) {
					t.Errorf("BuildKey(%q) error code = %q, want invalid input", test.parts, model.CodeOf(err))
				}
				return
			}
			if err != nil {
				t.Fatalf("BuildKey(%q) error = %v", test.parts, err)
			}
			if got != test.want {
				t.Errorf("BuildKey(%q) = %q, want %q", test.parts, got, test.want)
			}
			if err := ValidateKey(got); err != nil {
				t.Errorf("ValidateKey(%q) error = %v", got, err)
			}
		})
	}
}

func TestLocalCLIKey(t *testing.T) {
	got, err := LocalCLIKey("")
	if err != nil {
		t.Fatalf("LocalCLIKey(\"\") error = %v", err)
	}
	if got != "cli:local:default" {
		t.Errorf("LocalCLIKey(\"\") = %q", got)
	}
	got, err = LocalCLIKey("alice")
	if err != nil {
		t.Fatalf("LocalCLIKey(alice) error = %v", err)
	}
	if got != "cli:local:alice" {
		t.Errorf("LocalCLIKey(alice) = %q", got)
	}
	if _, err := LocalCLIKey("bad user"); err == nil {
		t.Error("LocalCLIKey(bad user) succeeded, want an error")
	}
}

func TestValidateKeyRejectsMalformedKeys(t *testing.T) {
	for _, key := range []string{"", "cli", "cli:", ":local", "cli:local:bad key", strings.Repeat("a", 201) + ":b"} {
		if err := ValidateKey(key); err == nil {
			t.Errorf("ValidateKey(%q) succeeded, want an error", key)
		}
	}
	for _, key := range []string{"cli:local:default", "gw:telegram:123", "cron:job-1", "api:client_1"} {
		if err := ValidateKey(key); err != nil {
			t.Errorf("ValidateKey(%q) error = %v", key, err)
		}
	}
}
