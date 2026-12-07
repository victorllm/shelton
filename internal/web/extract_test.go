package web

import (
	"errors"
	"strings"
	"testing"
)

func TestExtractHTML(t *testing.T) {
	body := []byte(`<!doctype html>
<html><head>
<title> My &amp; Title </title>
<style>body { color: red; }</style>
<script>alert("bad")</script>
</head><body>
<!-- hidden -->
<h1>Hello</h1>
<p>World&nbsp;now</p><br>line
<iframe src="https://example.com">frame</iframe>
</body></html>`)
	result, err := Extract("text/html; charset=utf-8", body)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Title != "My & Title" {
		t.Fatalf("title = %q, want My & Title", result.Title)
	}
	for _, want := range []string{"Hello", "World now", "line"} {
		if !strings.Contains(result.Text, want) {
			t.Errorf("text %q does not contain %q", result.Text, want)
		}
	}
	for _, unwanted := range []string{"alert", "color: red", "hidden", "frame"} {
		if strings.Contains(result.Text, unwanted) {
			t.Errorf("text %q contains removed content %q", result.Text, unwanted)
		}
	}
	if result.Charset != "utf-8" {
		t.Fatalf("charset = %q, want utf-8", result.Charset)
	}
}

func TestExtractPlainText(t *testing.T) {
	result, err := Extract("text/plain", []byte(" hello\r\nworld \r"))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "hello\nworld" {
		t.Fatalf("text = %q, want hello\\nworld", result.Text)
	}
}

func TestExtractJSONPreservesLayout(t *testing.T) {
	input := "{\n  \"a\": 1,\n  \"b\": 2\n}"
	result, err := Extract("application/json", []byte(input))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != input {
		t.Fatalf("text = %q, want %q", result.Text, input)
	}
}

func TestExtractLatin1(t *testing.T) {
	result, err := Extract("text/plain; charset=iso-8859-1", []byte{'c', 'a', 'f', 0xE9})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "café" || result.Charset != "iso-8859-1" {
		t.Fatalf("result = %q %q, want café iso-8859-1", result.Text, result.Charset)
	}
}

func TestExtractWindows1252(t *testing.T) {
	result, err := Extract("text/plain; charset=windows-1252", []byte{0x80})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "€" || result.Charset != "windows-1252" {
		t.Fatalf("result = %q %q, want € windows-1252", result.Text, result.Charset)
	}
}

func TestExtractUTF8BOM(t *testing.T) {
	result, err := Extract("text/plain", []byte{0xEF, 0xBB, 0xBF, 'h', 'i'})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "hi" || result.Charset != "utf-8" {
		t.Fatalf("result = %q %q, want hi utf-8", result.Text, result.Charset)
	}
}

func TestExtractUTF16(t *testing.T) {
	result, err := Extract("text/plain", []byte{0xFF, 0xFE, 'h', 0, 'i', 0})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "hi" || result.Charset != "utf-16le" {
		t.Fatalf("result = %q %q, want hi utf-16le", result.Text, result.Charset)
	}
	result, err = Extract("text/plain", []byte{0xFE, 0xFF, 0, 'h', 0, 'i'})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "hi" || result.Charset != "utf-16be" {
		t.Fatalf("result = %q %q, want hi utf-16be", result.Text, result.Charset)
	}
}

func TestExtractMetaCharset(t *testing.T) {
	body := []byte(`<html><head><meta charset="iso-8859-1"></head><body><p>caf` + "\xE9" + `</p></body></html>`)
	result, err := Extract("text/html", body)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "café" || result.Charset != "iso-8859-1" {
		t.Fatalf("result = %q %q, want café iso-8859-1", result.Text, result.Charset)
	}
}

func TestExtractUnsupportedContent(t *testing.T) {
	for _, contentType := range []string{"image/png", "application/octet-stream", "application/pdf"} {
		if _, err := Extract(contentType, []byte("data")); !errors.Is(err, ErrUnsupportedContent) {
			t.Fatalf("Extract(%q) error = %v, want ErrUnsupportedContent", contentType, err)
		}
	}
}

func TestExtractDetectsContentType(t *testing.T) {
	result, err := Extract("", []byte("<html><body>hello</body></html>"))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.ContentType != "text/html" || result.Text != "hello" {
		t.Fatalf("result = %q %q, want text/html hello", result.ContentType, result.Text)
	}
}

func TestExtractMalformedHTMLDoesNotPanic(t *testing.T) {
	result, err := Extract("text/html", []byte("<p>hello<div"))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "hello" {
		t.Fatalf("text = %q, want hello", result.Text)
	}
}

func TestExtractEmptyBody(t *testing.T) {
	result, err := Extract("text/html", nil)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != "" || result.Title != "" {
		t.Fatalf("result = %#v, want empty", result)
	}
}

func TestExtractEntities(t *testing.T) {
	result, err := Extract("text/html", []byte("<p>&lt;b&gt; &amp; &quot;x&quot;</p>"))
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if result.Text != `<b> & "x"` {
		t.Fatalf("text = %q, want %q", result.Text, `<b> & "x"`)
	}
}
