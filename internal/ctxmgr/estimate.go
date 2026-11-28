// Package ctxmgr owns context-window accounting: token estimation, compaction
// triggers, summaries, micro-compaction, and session segmentation. It avoids
// the name "context" so it cannot be confused with the standard library.
package ctxmgr

import "unicode/utf8"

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
