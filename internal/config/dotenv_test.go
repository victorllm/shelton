package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDotEnv(t *testing.T) {
	input := "\ufeff# comment\n" +
		"FOO=bar\n" +
		"export BAZ='qux'\n" +
		"QUOTED=\"hello\\nworld\"\n" +
		"INLINE=value # trailing comment\n" +
		"QUOTED_COMMENT=\"value\" # trailing comment\n" +
		"SINGLE_COMMENT='value' # trailing comment\n" +
		"HASH=a#b\n" +
		"EMPTY=\n" +
		"CRLF=ok\r\n"

	values, err := ParseDotEnv(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ParseDotEnv: %v", err)
	}
	want := map[string]string{
		"FOO":            "bar",
		"BAZ":            "qux",
		"QUOTED":         "hello\nworld",
		"INLINE":         "value",
		"QUOTED_COMMENT": "value",
		"SINGLE_COMMENT": "value",
		"HASH":           "a#b",
		"EMPTY":          "",
		"CRLF":           "ok",
	}
	if len(values) != len(want) {
		t.Fatalf("len(values) = %d, want %d: %#v", len(values), len(want), values)
	}
	for key, wantValue := range want {
		if got := values[key]; got != wantValue {
			t.Errorf("%s = %q, want %q", key, got, wantValue)
		}
	}
}

func TestParseDotEnvErrors(t *testing.T) {
	cases := []string{
		"NOEQUALS",
		"1BAD=x",
		"BAD-NAME=x",
		`DOUBLE="unterminated`,
		`SINGLE='unterminated`,
		`QUOTED="value" trailing`,
	}
	for _, input := range cases {
		t.Run(input, func(t *testing.T) {
			if _, err := ParseDotEnv(strings.NewReader(input)); err == nil {
				t.Fatalf("ParseDotEnv(%q) succeeded, want error", input)
			}
		})
	}
}

func TestLoadDotEnvMissingAndPresent(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, ".env")
	values, found, err := LoadDotEnv(missing)
	if err != nil {
		t.Fatalf("LoadDotEnv missing: %v", err)
	}
	if found || values != nil {
		t.Fatalf("missing .env = (%#v, %v), want (nil, false)", values, found)
	}

	path := filepath.Join(dir, "present.env")
	if err := os.WriteFile(path, []byte("TOKEN=value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values, found, err = LoadDotEnv(path)
	if err != nil {
		t.Fatalf("LoadDotEnv present: %v", err)
	}
	if !found || values["TOKEN"] != "value" {
		t.Fatalf("present .env = (%#v, %v)", values, found)
	}
}
