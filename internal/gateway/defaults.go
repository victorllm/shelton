package gateway

import (
	"strings"
	"unicode/utf8"
)

// Inbound bounds shared by the legacy Router and the control-plane inbox
// handler. Both entry paths must accept and refuse the same messages, so the
// values live here instead of being duplicated in the app package.
const (
	// DefaultMaxInboundRunes is the maximum user text length in runes.
	DefaultMaxInboundRunes = defaultMaxInboundRunes
	// DefaultMaxInboundAttachments is the maximum attachments per message.
	DefaultMaxInboundAttachments = defaultMaxAttachments
	// DefaultImageBytes is the maximum inbound image download size.
	DefaultImageBytes = defaultImageLimit
	// DefaultDocumentBytes is the maximum inbound document download size.
	DefaultDocumentBytes = defaultDocumentLimit
	// DefaultDownloadTimeout bounds one attachment download.
	DefaultDownloadTimeout = defaultDownloadTimeout
)

const outboundTruncationSuffix = "\n...[truncated]"

// SanitizeOutboundText prepares model output for an outbound Envelope. It
// replaces invalid UTF-8, drops control characters platforms reject (keeping
// newlines and tabs), trims trailing newlines and truncates oversized text on
// a rune boundary so Content.Validate accepts it. The text is data, not an
// instruction: no redaction or rewriting is attempted here.
func SanitizeOutboundText(text string) string {
	if text == "" {
		return ""
	}
	cleaned := strings.ToValidUTF8(text, "�")
	var out strings.Builder
	out.Grow(len(cleaned))
	for _, r := range cleaned {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			out.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			// Platforms reject raw control characters; drop them rather than
			// failing the whole reply.
		default:
			out.WriteRune(r)
		}
	}
	sanitized := strings.TrimRight(out.String(), "\n")
	if len(sanitized) <= maxTextBytes {
		return sanitized
	}
	limit := maxTextBytes - len(outboundTruncationSuffix)
	for limit > 0 && !utf8.RuneStart(sanitized[limit]) {
		limit--
	}
	return strings.TrimRight(sanitized[:limit], "\n") + outboundTruncationSuffix
}
