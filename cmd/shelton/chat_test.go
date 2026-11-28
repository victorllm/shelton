package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestRunChatRejectsResidentMode(t *testing.T) {
	var errOut bytes.Buffer
	code := runChat([]string{"--standalone=false"}, strings.NewReader(""), io.Discard, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "resident mode is not available") {
		t.Errorf("stderr = %q, want resident-mode error", errOut.String())
	}
}

func TestRunChatRejectsExtraArguments(t *testing.T) {
	var errOut bytes.Buffer
	code := runChat([]string{"unexpected"}, strings.NewReader(""), io.Discard, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "unexpected arguments") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestRunChatRejectsUnknownFlag(t *testing.T) {
	var errOut bytes.Buffer
	code := runChat([]string{"--not-a-flag"}, strings.NewReader(""), io.Discard, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

func TestRunChatHelp(t *testing.T) {
	var out bytes.Buffer
	code := runChat([]string{"help"}, strings.NewReader(""), &out, io.Discard)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "shelton chat") || !strings.Contains(out.String(), "/exit") {
		t.Errorf("help = %q", out.String())
	}
}
