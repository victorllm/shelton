// Package web implements bounded text extraction for the web_extract tool.
// It deliberately uses only the standard library: the output is untrusted
// text, not a DOM, and the extractor never executes scripts or follows links.
package web

import (
	"errors"
	"html"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// ErrUnsupportedContent means the response content type is not text-like.
var ErrUnsupportedContent = errors.New("web: unsupported content type")

// Extraction is the readable text extracted from one response.
type Extraction struct {
	Title              string
	Text               string
	Charset            string
	CharsetUnsupported bool
	ContentType        string
}

var (
	titlePattern       = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title\s*>`)
	commentPattern     = regexp.MustCompile(`(?s)<!--.*?-->`)
	metaCharsetPattern = regexp.MustCompile(`(?is)<meta\b[^>]*charset\s*=\s*["']?\s*([a-zA-Z0-9._-]+)`)
	blankLinesPattern  = regexp.MustCompile(`\n{3,}`)
)

var droppedTags = []string{"script", "style", "noscript", "template", "title", "svg", "iframe", "object"}

var droppedTagPatterns = func() []*regexp.Regexp {
	patterns := make([]*regexp.Regexp, 0, len(droppedTags))
	for _, tag := range droppedTags {
		patterns = append(patterns, regexp.MustCompile(`(?is)<`+tag+`\b[^>]*>.*?</`+tag+`\s*>`))
	}
	return patterns
}()

var embedPattern = regexp.MustCompile(`(?is)<embed\b[^>]*>`)

var blockTags = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true,
	"br": true, "dd": true, "div": true, "dl": true, "dt": true,
	"fieldset": true, "figcaption": true, "figure": true, "footer": true,
	"form": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true,
	"h6": true, "header": true, "hr": true, "li": true, "main": true,
	"nav": true, "ol": true, "p": true, "pre": true, "section": true,
	"table": true, "tbody": true, "td": true, "tfoot": true, "th": true,
	"thead": true, "tr": true, "ul": true,
}

// Extract decodes a text-like response and, for HTML, strips markup to
// readable text. The caller is responsible for size limits and truncation.
func Extract(contentType string, body []byte) (Extraction, error) {
	mediaType, params := parseContentType(contentType, body)
	if !isTextLike(mediaType) {
		return Extraction{}, ErrUnsupportedContent
	}
	charset := strings.TrimSpace(params["charset"])
	text, actualCharset, unsupported := decodeText(body, charset)
	if actualCharset == "" {
		actualCharset = "utf-8"
	}
	result := Extraction{
		Charset:            actualCharset,
		CharsetUnsupported: unsupported,
		ContentType:        mediaType,
	}
	switch mediaType {
	case "text/html", "application/xhtml+xml":
		if meta := metaCharset(text); meta != "" && charset == "" {
			if decoded, decodedCharset, decodedUnsupported := decodeText(body, meta); decodedCharset != "" {
				text = decoded
				result.Charset = decodedCharset
				result.CharsetUnsupported = decodedUnsupported
			}
		}
		result.Title = extractTitle(text)
		result.Text = htmlToText(text)
	default:
		result.Text = normalizeLineEndings(text)
	}
	return result, nil
}

func parseContentType(contentType string, body []byte) (string, map[string]string) {
	raw := strings.TrimSpace(contentType)
	if raw == "" {
		raw = http.DetectContentType(body)
	}
	mediaType, params, err := mime.ParseMediaType(raw)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
		params = map[string]string{}
	}
	return strings.ToLower(strings.TrimSpace(mediaType)), params
}

func isTextLike(mediaType string) bool {
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json", "application/xml", "application/xhtml+xml",
		"application/javascript", "application/x-ndjson":
		return true
	default:
		return false
	}
}

func extractTitle(input string) string {
	match := titlePattern.FindStringSubmatch(input)
	if len(match) < 2 {
		return ""
	}
	title := html.UnescapeString(stripTags(commentPattern.ReplaceAllString(match[1], " ")))
	title = normalizeWhitespace(title)
	if utf8.RuneCountInString(title) > 300 {
		title = string([]rune(title)[:300])
	}
	return title
}

func htmlToText(input string) string {
	input = commentPattern.ReplaceAllString(input, " ")
	input = stripDroppedTags(input)
	input = stripTags(input)
	input = html.UnescapeString(input)
	return normalizeWhitespace(input)
}

func stripDroppedTags(input string) string {
	for _, pattern := range droppedTagPatterns {
		input = pattern.ReplaceAllString(input, " ")
	}
	return embedPattern.ReplaceAllString(input, " ")
}

func stripTags(input string) string {
	var builder strings.Builder
	builder.Grow(len(input))
	for index := 0; index < len(input); {
		if input[index] != '<' {
			builder.WriteByte(input[index])
			index++
			continue
		}
		end := strings.IndexByte(input[index:], '>')
		if end < 0 {
			break
		}
		name := tagName(input[index+1 : index+end])
		if blockTags[name] {
			builder.WriteByte('\n')
		} else {
			builder.WriteByte(' ')
		}
		index += end + 1
	}
	return builder.String()
}

func tagName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw[0] == '!' || raw[0] == '?' {
		return ""
	}
	raw = strings.TrimPrefix(raw, "/")
	for index, r := range raw {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '/' {
			raw = raw[:index]
			break
		}
	}
	return strings.ToLower(raw)
}

func normalizeWhitespace(input string) string {
	lines := strings.Split(normalizeLineEndings(input), "\n")
	for index, line := range lines {
		lines[index] = strings.Join(strings.Fields(line), " ")
	}
	output := strings.Join(lines, "\n")
	output = blankLinesPattern.ReplaceAllString(output, "\n\n")
	return strings.TrimSpace(output)
}

func normalizeLineEndings(input string) string {
	input = strings.ReplaceAll(input, "\r\n", "\n")
	input = strings.ReplaceAll(input, "\r", "\n")
	return strings.TrimSpace(input)
}

func metaCharset(input string) string {
	prefix := input
	if len(prefix) > 4096 {
		prefix = prefix[:4096]
	}
	match := metaCharsetPattern.FindStringSubmatch(prefix)
	if len(match) < 2 {
		return ""
	}
	return strings.TrimSpace(match[1])
}

func decodeText(body []byte, charset string) (string, string, bool) {
	if len(body) >= 3 && body[0] == 0xEF && body[1] == 0xBB && body[2] == 0xBF {
		body = body[3:]
		charset = "utf-8"
	}
	if len(body) >= 2 {
		switch {
		case body[0] == 0xFF && body[1] == 0xFE:
			return decodeUTF16(body[2:], true), "utf-16le", false
		case body[0] == 0xFE && body[1] == 0xFF:
			return decodeUTF16(body[2:], false), "utf-16be", false
		}
	}
	normalized := strings.ToLower(strings.TrimSpace(charset))
	normalized = strings.Trim(normalized, `"'`)
	switch normalized {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
		if normalized == "" && !utf8.Valid(body) {
			return decodeLatin1(body), "iso-8859-1", false
		}
		return strings.ToValidUTF8(string(body), "�"), "utf-8", false
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1":
		return decodeLatin1(body), "iso-8859-1", false
	case "windows-1252", "cp1252":
		return decodeWindows1252(body), "windows-1252", false
	default:
		if utf8.Valid(body) {
			return string(body), normalized, false
		}
		return strings.ToValidUTF8(string(body), "�"), normalized, true
	}
}

func decodeLatin1(body []byte) string {
	runes := make([]rune, len(body))
	for index, value := range body {
		runes[index] = rune(value)
	}
	return string(runes)
}

func decodeUTF16(body []byte, littleEndian bool) string {
	if len(body)%2 != 0 {
		body = body[:len(body)-1]
	}
	units := make([]uint16, len(body)/2)
	for index := range units {
		if littleEndian {
			units[index] = uint16(body[index*2]) | uint16(body[index*2+1])<<8
		} else {
			units[index] = uint16(body[index*2])<<8 | uint16(body[index*2+1])
		}
	}
	return string(utf16.Decode(units))
}

func decodeWindows1252(body []byte) string {
	runes := make([]rune, len(body))
	for index, value := range body {
		if value >= 0x80 && value <= 0x9F {
			runes[index] = windows1252[value-0x80]
			continue
		}
		runes[index] = rune(value)
	}
	return string(runes)
}

var windows1252 = [32]rune{
	'€', '\u0081', '‚', 'ƒ', '„', '…', '†', '‡',
	'ˆ', '‰', 'Š', '‹', 'Œ', '\u008D', 'Ž', '\u008F',
	'\u0090', '‘', '’', '“', '”', '•', '–', '—',
	'˜', '™', 'š', '›', 'œ', '\u009D', 'ž', 'Ÿ',
}
