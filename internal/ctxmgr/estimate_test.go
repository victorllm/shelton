package ctxmgr

import "testing"

func TestEstimateTokens(t *testing.T) {
	tests := []struct {
		name string
		text string
		want int
	}{
		{name: "empty", text: "", want: 0},
		{name: "one ascii", text: "a", want: 1},
		{name: "four ascii", text: "abcd", want: 1},
		{name: "five ascii", text: "abcde", want: 2},
		{name: "ascii words", text: "hello world", want: 3},
		{name: "ascii long", text: "0123456789", want: 3},
		{name: "cjk", text: "你好", want: 2},
		{name: "mixed", text: "hello 世界", want: 4},
		{name: "emoji", text: "🙂", want: 1},
		{name: "newlines", text: "\n\n", want: 1},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := EstimateTokens(test.text); got != test.want {
				t.Fatalf("EstimateTokens(%q) = %d, want %d", test.text, got, test.want)
			}
		})
	}
}

func TestEstimateTokensDeterministic(t *testing.T) {
	text := "Shelton estimates tokens without a tokenizer. 中文也会被计入。"
	first := EstimateTokens(text)
	for i := 0; i < 100; i++ {
		if got := EstimateTokens(text); got != first {
			t.Fatalf("EstimateTokens() = %d on iteration %d, want %d", got, i, first)
		}
	}
}
