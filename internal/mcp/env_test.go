package mcp

import (
	"strconv"
	"strings"
	"testing"
)

func lookupFrom(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func TestBuildEnvironmentBaselineAndExplicit(t *testing.T) {
	environment, err := buildEnvironment(
		map[string]string{"CUSTOM": "explicit", "PATH": "/explicit/bin"},
		lookupFrom(map[string]string{
			"PATH":           "/host/bin",
			"HOME":           "/host/home",
			"UNRELATED":      "secret",
			"AWS_SECRET_KEY": "secret",
			"LC_ALL":         "C",
		}),
		"/workspace",
	)
	if err != nil {
		t.Fatalf("buildEnvironment: %v", err)
	}
	joined := strings.Join(environment, "\n")
	for _, want := range []string{"PATH=/explicit/bin", "HOME=/host/home", "LC_ALL=C", "CUSTOM=explicit", "PWD=/workspace"} {
		if !strings.Contains(joined, want) {
			t.Errorf("environment missing %q:\n%s", want, joined)
		}
	}
	for _, leaked := range []string{"UNRELATED", "AWS_SECRET_KEY"} {
		if strings.Contains(joined, leaked) {
			t.Errorf("environment leaked %q:\n%s", leaked, joined)
		}
	}
	// PWD is appended last and PATH overridden in place, keeping output stable.
	if environment[len(environment)-1] != "PWD=/workspace" {
		t.Fatalf("last entry = %q, want PWD", environment[len(environment)-1])
	}
}

func TestBuildEnvironmentIsDeterministic(t *testing.T) {
	lookup := lookupFrom(map[string]string{"PATH": "/bin", "HOME": "/home"})
	explicit := map[string]string{"B": "2", "A": "1", "C": "3"}
	first, err := buildEnvironment(explicit, lookup, "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		next, err := buildEnvironment(explicit, lookup, "")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(first, "\x00") != strings.Join(next, "\x00") {
			t.Fatalf("environment order changed:\n%v\n%v", first, next)
		}
	}
}

func TestBuildEnvironmentRejectsUnsafeEntries(t *testing.T) {
	lookup := lookupFrom(nil)
	for _, explicit := range []map[string]string{
		{"BAD=NAME": "x"},
		{"1BAD": "x"},
		{"OK": "a\x00b"},
	} {
		if _, err := buildEnvironment(explicit, lookup, ""); err == nil {
			t.Errorf("buildEnvironment accepted %v", explicit)
		}
	}
	if _, err := buildEnvironment(nil, nil, ""); err == nil {
		t.Error("buildEnvironment accepted a nil lookup")
	}
}

func TestBuildEnvironmentCapsEntries(t *testing.T) {
	explicit := make(map[string]string, 257)
	for i := 0; i < 257; i++ {
		explicit["VAR_"+strconv.Itoa(i)] = "x"
	}
	if _, err := buildEnvironment(explicit, lookupFrom(nil), ""); err == nil {
		t.Fatal("buildEnvironment accepted 257 explicit entries")
	}
}
