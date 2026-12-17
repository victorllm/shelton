package file_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/tool/builtin/file"
)

type readPayload struct {
	Path       string `json:"path"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	TotalLines int    `json:"total_lines"`
	SizeBytes  int64  `json:"size_bytes"`
	Content    string `json:"content"`
	Truncated  bool   `json:"truncated"`
	HasMore    bool   `json:"has_more"`
	NextOffset int    `json:"next_offset"`
}

func TestReadFileNumbersLinesAndPaginates(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "notes.txt", "alpha\nbeta\ngamma\n")

	payload := decode[readPayload](t, h.call(t, "read_file", map[string]any{"path": "notes.txt"}))
	if payload.Path != "notes.txt" || payload.StartLine != 1 || payload.EndLine != 3 || payload.TotalLines != 3 {
		t.Fatalf("payload = %+v", payload)
	}
	if payload.SizeBytes != 17 {
		t.Fatalf("size_bytes = %d, want 17", payload.SizeBytes)
	}
	want := "     1\talpha\n     2\tbeta\n     3\tgamma"
	if payload.Content != want {
		t.Fatalf("content = %q, want %q", payload.Content, want)
	}
	if payload.Truncated || payload.HasMore || payload.NextOffset != 0 {
		t.Fatalf("unexpected pagination flags: %+v", payload)
	}

	payload = decode[readPayload](t, h.call(t, "read_file", map[string]any{
		"path": "notes.txt", "offset": 2, "limit": 1,
	}))
	if payload.StartLine != 2 || payload.EndLine != 2 || payload.Content != "     2\tbeta" {
		t.Fatalf("paged payload = %+v", payload)
	}
	if !payload.HasMore || payload.NextOffset != 3 {
		t.Fatalf("pagination flags = %+v", payload)
	}

	payload = decode[readPayload](t, h.call(t, "read_file", map[string]any{
		"path": "notes.txt", "offset": 10,
	}))
	if payload.StartLine != 10 || payload.EndLine != 9 || payload.Content != "" || payload.HasMore {
		t.Fatalf("past-end payload = %+v", payload)
	}
}

func TestReadFileRejectsBinaryLargeMissingAndDirectories(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "binary.bin", "text\x00more")
	requireCode(t, h.call(t, "read_file", map[string]any{"path": "binary.bin"}), string(file.CodeBinaryFile))
	h.write(t, "invalid-utf8.bin", string([]byte{0xff, 0xfe, 'a'}))
	requireCode(t, h.call(t, "read_file", map[string]any{"path": "invalid-utf8.bin"}), string(file.CodeBinaryFile))
	requireCode(t, h.call(t, "read_file", map[string]any{"path": "missing.txt"}), string(file.CodeFileNotFound))
	requireCode(t, h.call(t, "read_file", map[string]any{"path": "."}), string(file.CodeInvalidPath))

	small := newHarness(t, func(options *file.Options) { options.MaxReadBytes = 8 })
	small.write(t, "large.txt", "0123456789ABCDEF")
	requireCode(t, small.call(t, "read_file", map[string]any{"path": "large.txt"}), string(file.CodeFileTooLarge))
}

func TestReadFileSecurity(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "protected.txt", "secret")
	h.write(t, "inside.txt", "inside")
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	requireCode(t, h.call(t, "read_file", map[string]any{"path": "protected.txt"}), string(file.CodeSecurityViolation))
	requireCode(t, h.call(t, "read_file", map[string]any{"path": "../outside.txt"}), string(file.CodeSecurityViolation))
	requireCode(t, h.call(t, "read_file", map[string]any{"path": outsideFile}), string(file.CodeSecurityViolation))

	link := filepath.Join(h.workspace, "link.txt")
	symlinkOrSkip(t, outsideFile, link)
	requireCode(t, h.call(t, "read_file", map[string]any{"path": "link.txt"}), string(file.CodeSecurityViolation))
}

func TestReadFileOutputBudget(t *testing.T) {
	h := newHarness(t, func(options *file.Options) { options.MaxOutputChars = 100 })
	var builder strings.Builder
	for index := 0; index < 30; index++ {
		builder.WriteString("0123456789abcdefghij\n")
	}
	h.write(t, "many.txt", builder.String())

	payload := decode[readPayload](t, h.call(t, "read_file", map[string]any{
		"path": "many.txt", "limit": 30,
	}))
	if !payload.Truncated || !payload.HasMore {
		t.Fatalf("budget flags = %+v", payload)
	}
	if payload.EndLine < 1 || payload.EndLine >= 30 {
		t.Fatalf("end_line = %d", payload.EndLine)
	}
	if payload.NextOffset != payload.EndLine+1 {
		t.Fatalf("next_offset = %d, end_line = %d", payload.NextOffset, payload.EndLine)
	}
	if runes := len([]rune(payload.Content)); runes > 100 || runes == 0 {
		t.Fatalf("content has %d runes", runes)
	}

	h.write(t, "long.txt", strings.Repeat("x", 3_000)+"\n")
	payload = decode[readPayload](t, h.call(t, "read_file", map[string]any{"path": "long.txt"}))
	if !payload.Truncated {
		t.Fatalf("long line was not truncated: %+v", payload)
	}
	if runes := len([]rune(payload.Content)); runes > 100 || runes == 0 {
		t.Fatalf("long-line content has %d runes", runes)
	}

	tiny := newHarness(t, func(options *file.Options) { options.MaxOutputChars = 1 })
	tiny.write(t, "tiny.txt", "alpha\n")
	payload = decode[readPayload](t, tiny.call(t, "read_file", map[string]any{"path": "tiny.txt"}))
	if payload.Content != "" || payload.EndLine != 0 || !payload.Truncated || !payload.HasMore || payload.NextOffset != 1 {
		t.Fatalf("tiny-budget payload = %+v", payload)
	}
}

func TestReadFileSchemaValidation(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "notes.txt", "alpha\n")
	for name, arguments := range map[string]string{
		"zero offset":       `{"path":"notes.txt","offset":0}`,
		"limit too big":     `{"path":"notes.txt","limit":5001}`,
		"unknown field":     `{"path":"notes.txt","unknown":true}`,
		"missing path":      `{}`,
		"fractional offset": `{"path":"notes.txt","offset":1.5}`,
	} {
		t.Run(name, func(t *testing.T) {
			requireCode(t, h.call(t, "read_file", arguments), "INVALID_ARGUMENTS")
		})
	}
}
