package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/security"
)

func writeMediaFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func newMediaGuard(t *testing.T, root string) *security.PathGuard {
	t.Helper()
	guard, err := security.NewPathGuard(root, []string{})
	if err != nil {
		t.Fatalf("NewPathGuard: %v", err)
	}
	return guard
}

func TestParseOutboundMedia(t *testing.T) {
	root := t.TempDir()
	writeMediaFile(t, filepath.Join(root, "note.txt"), []byte("hello"))
	writeMediaFile(t, filepath.Join(root, "image.png"), []byte("png"))
	writeMediaFile(t, filepath.Join(root, ".env"), []byte("SECRET=1"))
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "outside.txt")
	writeMediaFile(t, outsideFile, []byte("outside"))
	guard := newMediaGuard(t, root)

	text := "Here is the file:\n`" + filepath.Join(root, "note.txt") + "`\nand an image:\n" +
		filepath.Join(root, "image.png") + "\noutside:\n" + outsideFile + "\nsecret:\n" +
		filepath.Join(root, ".env") + "\nDone"
	cleaned, attachments := parseOutboundMedia(text, []*security.PathGuard{guard}, 10, 100)
	if len(attachments) != 2 {
		t.Fatalf("attachments = %+v, want 2", attachments)
	}
	if attachments[0].FileName != "note.txt" || !attachments[0].Document {
		t.Errorf("text attachment = %+v, want a forced document", attachments[0])
	}
	if attachments[1].FileName != "image.png" || attachments[1].Document {
		t.Errorf("image attachment = %+v", attachments[1])
	}
	if strings.Contains(cleaned, filepath.Join(root, "note.txt")) ||
		strings.Contains(cleaned, filepath.Join(root, "image.png")) {
		t.Errorf("cleaned text still contains attached media paths:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, outsideFile) {
		t.Errorf("outside path was removed from text:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, filepath.Join(root, ".env")) {
		t.Errorf("sensitive path was removed from text:\n%s", cleaned)
	}
}

func TestParseOutboundMediaMarkersAndLimits(t *testing.T) {
	root := t.TempDir()
	image := filepath.Join(root, "big.png")
	writeMediaFile(t, image, []byte("0123456789"))
	tooBig := filepath.Join(root, "huge.bin")
	writeMediaFile(t, tooBig, []byte("0123456789X"))
	guard := newMediaGuard(t, root)

	cleaned, attachments := parseOutboundMedia("[[as_document]]\n"+image, []*security.PathGuard{guard}, 5, 100)
	if strings.Contains(cleaned, "[[as_document]]") {
		t.Errorf("marker leaked into text: %q", cleaned)
	}
	if len(attachments) != 1 || !attachments[0].Document {
		t.Fatalf("attachments = %+v, want one document", attachments)
	}

	_, attachments = parseOutboundMedia(image, []*security.PathGuard{guard}, 5, 100)
	if len(attachments) != 1 || !attachments[0].Document {
		t.Fatalf("large image should be demoted to a document: %+v", attachments)
	}

	cleaned, attachments = parseOutboundMedia(tooBig, []*security.PathGuard{guard}, 5, 10)
	if len(attachments) != 0 || !strings.Contains(cleaned, tooBig) {
		t.Fatalf("oversized file was attached: %+v, %q", attachments, cleaned)
	}
}

func TestParseOutboundMediaAttachmentCap(t *testing.T) {
	root := t.TempDir()
	guard := newMediaGuard(t, root)
	var lines []string
	for i := 0; i < maxOutboundAttachments+2; i++ {
		path := filepath.Join(root, "file-"+string(rune('a'+i))+".txt")
		writeMediaFile(t, path, []byte("x"))
		lines = append(lines, path)
	}
	cleaned, attachments := parseOutboundMedia(strings.Join(lines, "\n"), []*security.PathGuard{guard}, 10, 10)
	if len(attachments) != maxOutboundAttachments {
		t.Fatalf("attachments = %d, want %d", len(attachments), maxOutboundAttachments)
	}
	for _, path := range lines[maxOutboundAttachments:] {
		if !strings.Contains(cleaned, path) {
			t.Errorf("overflow path %q was removed from text", path)
		}
	}
}

func TestParseOutboundMediaIgnoresRelativeAndProsePaths(t *testing.T) {
	root := t.TempDir()
	writeMediaFile(t, filepath.Join(root, "note.txt"), []byte("x"))
	guard := newMediaGuard(t, root)

	cleaned, attachments := parseOutboundMedia("note.txt\nSee /not/a/real/file.txt here", []*security.PathGuard{guard}, 10, 10)
	if len(attachments) != 0 {
		t.Fatalf("attachments = %+v", attachments)
	}
	if cleaned != "note.txt\nSee /not/a/real/file.txt here" {
		t.Errorf("cleaned = %q", cleaned)
	}
}

type fakeFetcher struct {
	data   []byte
	err    error
	limit  int64
	writes int
}

func (f *fakeFetcher) FetchAttachment(ctx context.Context, attachment Attachment, w io.Writer, limit int64) (int64, error) {
	f.writes++
	f.limit = limit
	if f.err != nil {
		return 0, f.err
	}
	n, err := w.Write(f.data)
	return int64(n), err
}

func testRouter(inbox string, fetcher AttachmentFetcher) *Router {
	return &Router{
		inboxDir:        inbox,
		fetcher:         fetcher,
		imageBytes:      20,
		documentBytes:   100,
		downloadTimeout: time.Second,
		logger:          slog.New(slog.NewTextHandler(discardWriter{}, nil)),
	}
}

func TestPrepareInboundDownloads(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "inbox")
	fetcher := &fakeFetcher{data: []byte("payload")}
	router := testRouter(inbox, fetcher)
	event := MessageEvent{
		MessageID: "123",
		Attachments: []Attachment{{
			Kind: AttachmentDocument, FileID: "f1", FileName: "../../evil.txt", Size: 7,
		}},
	}
	text, err := router.prepareInbound(context.Background(), event, "please read")
	if err != nil {
		t.Fatalf("prepareInbound: %v", err)
	}
	if fetcher.writes != 1 || fetcher.limit != 100 {
		t.Errorf("fetch = %d writes, limit %d; want 1,100", fetcher.writes, fetcher.limit)
	}
	if !strings.Contains(text, "saved to") || !strings.Contains(text, "please read") {
		t.Errorf("text = %q", text)
	}
	entries, err := os.ReadDir(inbox)
	if err != nil {
		t.Fatalf("read inbox: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("inbox entries = %d, want 1", len(entries))
	}
	name := entries[0].Name()
	if strings.Contains(name, "..") || strings.Contains(name, string(filepath.Separator)) {
		t.Errorf("inbox name = %q", name)
	}
	info, err := entries[0].Info()
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("inbox file mode = %o, want 600", info.Mode().Perm())
	}
	path := filepath.Join(inbox, name)
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "payload" {
		t.Fatalf("download = %q, %v", data, err)
	}
	if !strings.Contains(text, path) {
		t.Errorf("annotation does not name the saved path: %q", text)
	}
}

func TestPrepareInboundWithoutInbox(t *testing.T) {
	router := testRouter("", &fakeFetcher{})
	text, err := router.prepareInbound(context.Background(), MessageEvent{
		MessageID:   "1",
		Attachments: []Attachment{{Kind: AttachmentImage, FileID: "f", FileName: "a.png"}},
	}, "")
	if err != nil {
		t.Fatalf("prepareInbound: %v", err)
	}
	if !strings.Contains(text, "not downloaded") {
		t.Errorf("text = %q", text)
	}
	if !strings.Contains(text, "No caption") {
		t.Errorf("empty caption was not noted: %q", text)
	}
}

func TestPrepareInboundFetchFailureRemovesPartialFile(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "inbox")
	fetcher := &fakeFetcher{err: errors.New("network down")}
	router := testRouter(inbox, fetcher)
	text, err := router.prepareInbound(context.Background(), MessageEvent{
		MessageID:   "1",
		Attachments: []Attachment{{Kind: AttachmentDocument, FileID: "f", FileName: "a.txt"}},
	}, "caption")
	if err != nil {
		t.Fatalf("prepareInbound: %v", err)
	}
	if !strings.Contains(text, "download failed") {
		t.Errorf("text = %q", text)
	}
	entries, err := os.ReadDir(inbox)
	if err != nil {
		t.Fatalf("read inbox: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("partial download was left behind: %v", entries)
	}
}

func TestSensitiveMediaName(t *testing.T) {
	for _, name := range []string{".env", ".env.local", "server.pem", "tls.key", "secrets.json", "credentials"} {
		if !sensitiveMediaName(name) {
			t.Errorf("sensitiveMediaName(%q) = false", name)
		}
	}
	for _, name := range []string{"report.pdf", "image.png", "notes.txt"} {
		if sensitiveMediaName(name) {
			t.Errorf("sensitiveMediaName(%q) = true", name)
		}
	}
}

type fakeImporter struct {
	parts []model.ContentPart
	data  []byte
}

func (f *fakeImporter) ImportAttachment(_ context.Context, data []byte, name, mimeType, _ string) (model.ContentPart, error) {
	f.data = append([]byte(nil), data...)
	part := model.ContentPart{Type: model.ContentImage, Ref: "att_" + strings.Repeat("a", 64), Name: name, MIMEType: mimeType}
	f.parts = append(f.parts, part)
	return part, nil
}

func TestPrepareInboundContentImportsAndRemovesInbox(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "inbox")
	importer := &fakeImporter{}
	router := testRouter(inbox, &fakeFetcher{data: []byte("image")})
	router.importer = importer
	event := MessageEvent{
		MessageID: "img-1",
		Attachments: []Attachment{{
			Kind: AttachmentImage, FileID: "f1", FileName: "shot.png", MIMEType: "image/png",
		}},
	}
	text, parts, err := router.prepareInboundContent(context.Background(), event, "look")
	if err != nil {
		t.Fatalf("prepareInboundContent: %v", err)
	}
	if text != "look" || len(parts) != 1 || parts[0].Type != model.ContentImage {
		t.Fatalf("text=%q parts=%+v", text, parts)
	}
	if string(importer.data) != "image" || len(importer.parts) != 1 {
		t.Fatalf("imported data=%q parts=%+v", importer.data, importer.parts)
	}
	entries, err := os.ReadDir(inbox)
	if err != nil {
		t.Fatalf("read inbox: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("inbox not cleaned: %v", entries)
	}
}
