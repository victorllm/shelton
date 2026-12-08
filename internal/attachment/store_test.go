package attachment

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buffer.Bytes()
}

func TestStoreImportsDeduplicatesAndResolves(t *testing.T) {
	store, err := NewStore(t.TempDir(), Limits{MaxImageBytes: 1 << 20, MaxFileBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	data := tinyPNG(t)
	first, err := store.ImportBytes(context.Background(), data, "shot.png", "image/png", "cli")
	if err != nil {
		t.Fatalf("ImportBytes: %v", err)
	}
	if first.Type != model.ContentImage || first.Ref == "" || first.Name != "shot.png" {
		t.Fatalf("part = %+v", first)
	}
	second, err := store.ImportBytes(context.Background(), data, "copy.png", "image/png", "web")
	if err != nil {
		t.Fatalf("second ImportBytes: %v", err)
	}
	if second.Ref != first.Ref {
		t.Fatalf("refs differ: %s %s", first.Ref, second.Ref)
	}
	stats, err := store.Stats()
	if err != nil || stats.Count != 1 || stats.Bytes != int64(len(data)) {
		// One blob plus one metadata sidecar are counted? Stats excludes .json.
		t.Fatalf("stats = %+v err=%v", stats, err)
	}
	info, err := os.Stat(filepath.Join(store.Dir(), first.Ref))
	if err != nil {
		t.Fatalf("stat blob: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("blob mode = %o", info.Mode().Perm())
	}
	resolved, err := store.Resolve(context.Background(), first.Ref)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !bytes.Equal(resolved.Data, data) || resolved.MIMEType != "image/png" {
		t.Fatalf("resolved = %+v", resolved.Metadata)
	}
}

func TestStoreImportsTextAndRejectsUnsupported(t *testing.T) {
	store, err := NewStore(t.TempDir(), Limits{MaxImageBytes: 1 << 20, MaxFileBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	part, err := store.ImportBytes(context.Background(), []byte("hello\n"), "notes.md", "text/markdown", "cli")
	if err != nil {
		t.Fatalf("text ImportBytes: %v", err)
	}
	if part.Type != model.ContentFile {
		t.Fatalf("text part = %+v", part)
	}
	if _, err := store.ImportBytes(context.Background(), []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "x.svg", "image/svg+xml", "web"); err == nil {
		t.Fatal("SVG import succeeded, want rejection")
	}
	if _, err := store.ImportBytes(context.Background(), []byte("hello"), "x.bin", "application/octet-stream", "web"); err == nil {
		t.Fatal("binary import succeeded, want rejection")
	}
	if _, err := store.ImportBytes(context.Background(), []byte("<html>active</html>"), "x.html", "text/html", "web"); err == nil {
		t.Fatal("HTML import succeeded, want rejection")
	}
}

func TestStoreEnforcesImageLimit(t *testing.T) {
	store, err := NewStore(t.TempDir(), Limits{MaxImageBytes: 10, MaxFileBytes: 10})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, err := store.ImportBytes(context.Background(), tinyPNG(t), "shot.png", "image/png", "cli"); err == nil {
		t.Fatal("oversized image import succeeded")
	}
}

func TestStorePruneKeepsReferenced(t *testing.T) {
	store, err := NewStore(t.TempDir(), Limits{MaxImageBytes: 1 << 20, MaxFileBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	keep, err := store.ImportBytes(context.Background(), []byte("keep"), "keep.txt", "text/plain", "cli")
	if err != nil {
		t.Fatalf("import keep: %v", err)
	}
	drop, err := store.ImportBytes(context.Background(), []byte("drop"), "drop.txt", "text/plain", "cli")
	if err != nil {
		t.Fatalf("import drop: %v", err)
	}
	preview, err := store.PrunePreview(context.Background(), map[string]struct{}{keep.Ref: {}})
	if err != nil || preview.Removed != 1 {
		t.Fatalf("preview = %+v err=%v", preview, err)
	}
	result, err := store.Prune(context.Background(), map[string]struct{}{keep.Ref: {}})
	if err != nil || result.Removed != 1 {
		t.Fatalf("prune = %+v err=%v", result, err)
	}
	if _, err := store.Resolve(context.Background(), keep.Ref); err != nil {
		t.Fatalf("kept attachment missing: %v", err)
	}
	if _, err := store.Resolve(context.Background(), drop.Ref); err == nil {
		t.Fatal("dropped attachment still resolves")
	}
}

func TestStoreStripsImageMetadata(t *testing.T) {
	store, err := NewStore(t.TempDir(), Limits{
		MaxImageBytes: 1 << 20, MaxFileBytes: 1 << 20, StripImageMetadata: true,
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	payload := append([]byte("Exif\x00\x00"), []byte("fake-gps-data")...)
	segment := []byte{0xFF, 0xE1, byte((len(payload) + 2) >> 8), byte((len(payload) + 2) & 0xFF)}
	raw := buffer.Bytes()
	withEXIF := append([]byte{0xFF, 0xD8}, segment...)
	withEXIF = append(withEXIF, payload...)
	withEXIF = append(withEXIF, raw[2:]...)
	part, err := store.ImportBytes(context.Background(), withEXIF, "shot.jpg", "image/jpeg", "cli")
	if err != nil {
		t.Fatalf("ImportBytes: %v", err)
	}
	resolved, err := store.Resolve(context.Background(), part.Ref)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if bytes.Contains(resolved.Data, []byte("Exif")) || bytes.Contains(resolved.Data, []byte("fake-gps-data")) {
		t.Fatal("image metadata survived stripping")
	}
}

func TestStorePruneOlderThan(t *testing.T) {
	store, err := NewStore(t.TempDir(), Limits{MaxFileBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	keep, err := store.ImportBytes(context.Background(), []byte("keep"), "keep.txt", "text/plain", "cli")
	if err != nil {
		t.Fatalf("import keep: %v", err)
	}
	drop, err := store.ImportBytes(context.Background(), []byte("drop"), "drop.txt", "text/plain", "cli")
	if err != nil {
		t.Fatalf("import drop: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(store.Dir(), drop.Ref), old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	result, err := store.PruneOlderThan(context.Background(), map[string]struct{}{keep.Ref: {}}, time.Now().Add(-time.Hour))
	if err != nil || result.Removed != 1 {
		t.Fatalf("prune older = %+v err=%v", result, err)
	}
	if _, err := store.Resolve(context.Background(), keep.Ref); err != nil {
		t.Fatalf("kept attachment missing: %v", err)
	}
	if _, err := store.Resolve(context.Background(), drop.Ref); err == nil {
		t.Fatal("old attachment still resolves")
	}
}

func TestStoreRecordsScanFindingsWithoutContent(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir, Limits{MaxImageBytes: 1 << 20, MaxFileBytes: 1 << 20})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	secret := "api_key=sk-live-supersecret-123456"
	part, err := store.ImportBytes(context.Background(), []byte(secret+"\n"), "notes.txt", "text/plain", "cli")
	if err != nil {
		t.Fatalf("ImportBytes: %v", err)
	}
	findings, err := store.Findings(context.Background(), part.Ref)
	if err != nil {
		t.Fatalf("Findings: %v", err)
	}
	if len(findings) == 0 {
		t.Fatal("expected at least one sensitive-content finding")
	}
	raw, err := os.ReadFile(filepath.Join(dir, part.Ref+metaSuffix))
	if err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	if bytes.Contains(raw, []byte("supersecret")) {
		t.Fatal("attachment metadata contains the secret content")
	}
}
