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
