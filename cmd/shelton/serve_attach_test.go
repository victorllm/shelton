package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestRunServeRejectsConflictingEndpoints(t *testing.T) {
	var errOut bytes.Buffer
	code := runServe([]string{"--socket", "/tmp/a.sock", "--listen", "tcp://127.0.0.1:1"}, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "mutually exclusive") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestRunServeRejectsExtraArguments(t *testing.T) {
	var errOut bytes.Buffer
	code := runServe([]string{"unexpected"}, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

func TestRunServeHelp(t *testing.T) {
	var errOut bytes.Buffer
	code := runServe([]string{"help"}, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	for _, want := range []string{"shelton serve", "--listen", "--socket"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("help is missing %q: %q", want, errOut.String())
		}
	}
}

func TestRunAttachRejectsConflictingEndpoints(t *testing.T) {
	var errOut bytes.Buffer
	code := runAttach([]string{"--socket", "/tmp/a.sock", "--server", "http://127.0.0.1:1"},
		strings.NewReader(""), io.Discard, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "mutually exclusive") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestRunAttachRejectsSessionAndResume(t *testing.T) {
	var errOut bytes.Buffer
	code := runAttach([]string{"--session", "cli:local:test", "--resume", "sess-1"},
		strings.NewReader(""), io.Discard, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "mutually exclusive") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestRunAttachRejectsExtraArguments(t *testing.T) {
	var errOut bytes.Buffer
	code := runAttach([]string{"unexpected"}, strings.NewReader(""), io.Discard, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

func TestRunAttachHelp(t *testing.T) {
	var out bytes.Buffer
	code := runAttach([]string{"help"}, strings.NewReader(""), &out, io.Discard)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	for _, want := range []string{"shelton attach", "/approve", "/exit"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help is missing %q: %q", want, out.String())
		}
	}
}
