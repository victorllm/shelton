package openaichat

import (
	"strings"
	"testing"
	"testing/iotest"
)

func collectSSE(t *testing.T, input string) []sseEvent {
	t.Helper()
	scanner := newSSEScanner(strings.NewReader(input))
	var events []sseEvent
	for {
		event, ok, err := scanner.Next()
		if err != nil {
			t.Fatalf("Next() error = %v", err)
		}
		if !ok {
			return events
		}
		events = append(events, event)
	}
}

func TestSSEScannerFieldsAndEvents(t *testing.T) {
	input := strings.Join([]string{
		": keepalive",
		"event: message",
		"id: 1",
		"retry: 1000",
		"unknown: ignored",
		"data: first",
		"data: second",
		"",
		"data:no-space",
		"",
		"event: custom",
		"data: payload",
		"",
		"data: eof-without-blank",
	}, "\n")

	events := collectSSE(t, input)
	if len(events) != 4 {
		t.Fatalf("events = %#v, want 4", events)
	}
	if events[0].Event != "message" || events[0].Data != "first\nsecond" {
		t.Errorf("event 0 = %#v, want message with joined data", events[0])
	}
	if events[1].Event != "" || events[1].Data != "no-space" {
		t.Errorf("event 1 = %#v, want no-space data", events[1])
	}
	if events[2].Event != "custom" || events[2].Data != "payload" {
		t.Errorf("event 2 = %#v", events[2])
	}
	if events[3].Data != "eof-without-blank" {
		t.Errorf("event 3 = %#v, want final event without blank line", events[3])
	}
}

func TestSSEScannerHandlesUTF8FragmentationAndCRLF(t *testing.T) {
	// OneByteReader forces the scanner to see individual bytes, including
	// bytes that make up a multi-byte UTF-8 rune.
	input := "data: héllo 🌍\r\n\r\n"
	scanner := newSSEScanner(iotest.OneByteReader(strings.NewReader(input)))
	event, ok, err := scanner.Next()
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if !ok {
		t.Fatal("Next() returned no event")
	}
	if event.Data != "héllo 🌍" {
		t.Errorf("data = %q, want UTF-8 text", event.Data)
	}
	if _, ok, err := scanner.Next(); err != nil || ok {
		t.Errorf("final Next() = ok=%v err=%v, want EOF", ok, err)
	}
}

func TestSSEScannerIgnoresEmptyDispatch(t *testing.T) {
	events := collectSSE(t, "\n\n: comment\n\n")
	if len(events) != 0 {
		t.Errorf("events = %#v, want none", events)
	}
}
