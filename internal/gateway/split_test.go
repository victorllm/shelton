package gateway

import (
	"strings"
	"testing"
)

func TestSplitText(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		limit int
		want  []string
	}{
		{name: "empty", text: "", limit: 10, want: nil},
		{name: "short", text: "hello", limit: 10, want: []string{"hello"}},
		{name: "zero limit", text: "hello", limit: 0, want: nil},
		{name: "negative limit", text: "hello", limit: -1, want: nil},
		{name: "paragraph boundary", text: "alpha beta\n\ngamma delta", limit: 12, want: []string{"alpha beta", "gamma delta"}},
		{name: "line boundary", text: "alpha beta\ngamma delta", limit: 12, want: []string{"alpha beta", "gamma delta"}},
		{name: "word boundary", text: "alpha beta gamma", limit: 12, want: []string{"alpha beta", "gamma"}},
		{name: "crlf", text: "alpha\r\n\r\nbeta", limit: 8, want: []string{"alpha", "beta"}},
		{name: "runs", text: "abcdefghij", limit: 4, want: []string{"abcd", "efgh", "ij"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := SplitText(test.text, test.limit)
			if len(got) != len(test.want) {
				t.Fatalf("SplitText = %q, want %q", got, test.want)
			}
			for i := range got {
				if got[i] != test.want[i] {
					t.Fatalf("SplitText = %q, want %q", got, test.want)
				}
			}
			if test.limit > 0 {
				for _, chunk := range got {
					if count := len([]rune(chunk)); count > test.limit {
						t.Errorf("chunk %q has %d runes, limit %d", chunk, count, test.limit)
					}
				}
			}
		})
	}
}

func TestSplitTextStaysUnderLimitForLongInput(t *testing.T) {
	text := strings.Repeat("word ", 200)
	parts := SplitText(text, 37)
	if len(parts) < 2 {
		t.Fatalf("expected multiple parts, got %d", len(parts))
	}
	for _, part := range parts {
		if count := len([]rune(part)); count > 37 {
			t.Fatalf("part has %d runes > 37: %q", count, part)
		}
	}
}

func TestInsideCodeFence(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{text: "", want: false},
		{text: "```go\nx", want: true},
		{text: "```go\nx\n```", want: false},
		{text: "a ``` b ``` c", want: false},
		{text: "```\n```\n```", want: true},
	}
	for _, test := range tests {
		if got := insideCodeFence(test.text); got != test.want {
			t.Errorf("insideCodeFence(%q) = %v, want %v", test.text, got, test.want)
		}
	}
}

func TestChooseCutAvoidsOpenFence(t *testing.T) {
	window := strings.Repeat("a", 16) + "\n```\ncode\n\nmore"
	cut := chooseCut(window, len(window))
	if insideCodeFence(window[:cut]) {
		t.Fatalf("cut %d left an open code fence in %q", cut, window[:cut])
	}
}
