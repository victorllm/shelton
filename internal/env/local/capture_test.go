package local

import (
	"strings"
	"sync"
	"testing"
)

func TestCaptureKeepsHeadAndTail(t *testing.T) {
	captured := newCapture(20)
	if _, err := captured.Write([]byte("0123456789")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := captured.Write([]byte("abcdefghij")); err != nil {
		t.Fatalf("write: %v", err)
	}
	text, truncated := captured.Snapshot()
	if truncated {
		t.Fatal("snapshot unexpectedly truncated at the limit")
	}
	if text != "0123456789abcdefghij" {
		t.Fatalf("snapshot = %q", text)
	}

	if _, err := captured.Write([]byte("KLMNOPQRST")); err != nil {
		t.Fatalf("write: %v", err)
	}
	text, truncated = captured.Snapshot()
	if !truncated {
		t.Fatal("snapshot should be truncated")
	}
	if !strings.HasPrefix(text, "0123456789") {
		t.Fatalf("snapshot lost head: %q", text)
	}
	if !strings.HasSuffix(text, "KLMNOPQRST") {
		t.Fatalf("snapshot lost tail: %q", text)
	}
	if !strings.Contains(text, truncationMarker) {
		t.Fatalf("snapshot is missing truncation marker: %q", text)
	}
	if len(text) > 20+len(truncationMarker) {
		t.Fatalf("snapshot grew beyond its budget: %d bytes", len(text))
	}
}

func TestCaptureLargeWrite(t *testing.T) {
	captured := newCapture(10)
	data := strings.Repeat("x", 99) + "Z"
	if _, err := captured.Write([]byte(data)); err != nil {
		t.Fatalf("write: %v", err)
	}
	text, truncated := captured.Snapshot()
	if !truncated {
		t.Fatal("snapshot should be truncated")
	}
	if !strings.HasSuffix(text, "xxxxZ") {
		t.Fatalf("snapshot lost tail: %q", text)
	}
	if len(text) > 10+len(truncationMarker) {
		t.Fatalf("snapshot grew beyond its budget: %d bytes", len(text))
	}
}

func TestCaptureTinyLimit(t *testing.T) {
	captured := newCapture(0)
	if captured.limit != 2 {
		t.Fatalf("limit = %d, want 2", captured.limit)
	}
	if _, err := captured.Write([]byte("abcdef")); err != nil {
		t.Fatalf("write: %v", err)
	}
	text, truncated := captured.Snapshot()
	if !truncated {
		t.Fatal("snapshot should be truncated")
	}
	if len(text) > 2+len(truncationMarker) {
		t.Fatalf("snapshot grew beyond its budget: %d bytes", len(text))
	}
}

func TestCaptureConcurrentWrites(t *testing.T) {
	captured := newCapture(128)
	var group sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			chunk := []byte(strings.Repeat("y", 64))
			for i := 0; i < 100; i++ {
				if _, err := captured.Write(chunk); err != nil {
					t.Errorf("write: %v", err)
					return
				}
				_, _ = captured.Snapshot()
			}
		}()
	}
	group.Wait()
	text, truncated := captured.Snapshot()
	if !truncated {
		t.Fatal("snapshot should be truncated")
	}
	if len(text) > 128+len(truncationMarker) {
		t.Fatalf("snapshot grew beyond its budget: %d bytes", len(text))
	}
}
