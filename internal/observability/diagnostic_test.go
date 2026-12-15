package observability

import "testing"

func TestNormalizeHealthStatus(t *testing.T) {
	cases := map[string]DiagnosticStatus{"ok": DiagOK, "warn": DiagWarn, "degraded": DiagWarn, "error": DiagError, "disabled": DiagDisabled, "skip": DiagSkip, "unknown": DiagWarn}
	for input, want := range cases {
		if got := NormalizeHealthStatus(input); got != want {
			t.Errorf("%s => %s want %s", input, got, want)
		}
	}
}

func TestDiagnosticRegistry(t *testing.T) {
	r := DefaultDiagnosticRegistry()
	if list := r.List(ScopeRuntime); len(list) == 0 {
		t.Fatal("runtime checks missing")
	}
	if err := r.Register(DiagnosticDefinition{Name: "mcp"}); err == nil {
		t.Fatal("duplicate check accepted")
	}
}
