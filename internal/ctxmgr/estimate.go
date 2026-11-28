// Package ctxmgr owns context-window accounting: token estimation, compaction
// triggers, summaries, micro-compaction, and session segmentation. It avoids
// the name "context" so it cannot be confused with the standard library.
package ctxmgr

import (
	"unicode/utf8"

	"shelton/internal/model"
)

// Per-message and per-tool-call accounting overhead. Chat formats vary, but a
// small fixed cost keeps estimates conservative without pretending to be a
// tokenizer.
const (
	messageOverheadTokens  = 4
	toolCallOverheadTokens = 4
	nonTextPartTokens      = 256
)

// EstimateTokens returns a deterministic, provider-independent token estimate.
//
// ASCII text is estimated at four characters per token, a common approximation
// for English and code. Every non-ASCII rune counts as one token, which is
// conservative for CJK text and accented Latin text where tokenizers vary
// widely. Provider-reported usage remains authoritative; this heuristic is for
// preflight budgeting and must not be presented as exact accounting.
func EstimateTokens(text string) int {
	var ascii, nonASCII int
	for _, r := range text {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			nonASCII++
		}
	}
	return (ascii+3)/4 + nonASCII
}

// EstimateMessage returns a deterministic estimate for one chat message,
// including role/format overhead and tool-call arguments.
func EstimateMessage(message model.Message) int {
	tokens := messageOverheadTokens
	for _, part := range message.Content {
		if part.Type == model.ContentText {
			tokens += EstimateTokens(part.Text)
			continue
		}
		tokens += nonTextPartTokens
	}
	for _, call := range message.ToolCalls {
		tokens += toolCallOverheadTokens
		tokens += EstimateTokens(call.Name)
		tokens += EstimateTokens(string(call.Arguments))
	}
	if message.ToolCallID != "" {
		tokens += EstimateTokens(message.ToolCallID)
	}
	if message.ToolName != "" {
		tokens += EstimateTokens(message.ToolName)
	}
	if message.Reasoning != nil {
		tokens += EstimateTokens(message.Reasoning.Text)
	}
	return tokens
}

// EstimateMessages sums message estimates. It is used for preflight budgeting;
// provider usage corrects it through Calibrator.
func EstimateMessages(messages []model.Message) int {
	total := 0
	for _, message := range messages {
		total += EstimateMessage(message)
	}
	return total
}
