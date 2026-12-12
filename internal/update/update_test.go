package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testArchive(t *testing.T, payload string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gzipWriter := gzip.NewWriter(&buffer)
	tarWriter := tar.NewWriter(gzipWriter)
	if err := tarWriter.WriteHeader(&tar.Header{
		Name: "shelton", Mode: 0o755, Typeflag: tar.TypeReg, Size: int64(len(payload)),
	}); err != nil {
		t.Fatalf("write header: %v", err)
	}
	if _, err := tarWriter.Write([]byte(payload)); err != nil {
		t.Fatalf("write payload: %v", err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buffer.Bytes()
}

func checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestResolveDownloadAndInstall(t *testing.T) {
	const tag = "v1.2.3"
	const asset = "shelton_v1.2.3_linux_amd64.tar.gz"
	payload := "#!/bin/sh\necho new\n"
	archive := testArchive(t, payload)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + tag + "/" + asset:
			_, _ = w.Write(archive)
		case "/" + tag + "/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n", checksum(archive), asset)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	release, err := Resolve(context.Background(), Options{
		Version: tag, BaseURL: server.URL, GOOS: "linux", GOARCH: "amd64",
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if release.ArchiveName != asset || !strings.HasSuffix(release.ArchiveURL, "/"+asset) {
		t.Fatalf("release = %+v", release)
	}
	artifact, err := Download(context.Background(), release, Options{})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	defer os.RemoveAll(artifact.Dir)
	data, err := os.ReadFile(artifact.BinaryPath)
	if err != nil || string(data) != payload {
		t.Fatalf("binary = %q err=%v", data, err)
	}
	target := filepath.Join(t.TempDir(), "shelton")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatalf("write old: %v", err)
	}
	result, err := Install(artifact, target)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	installed, err := os.ReadFile(target)
	if err != nil || string(installed) != payload {
		t.Fatalf("installed = %q err=%v", installed, err)
	}
	previous, err := os.ReadFile(result.Previous)
	if err != nil || string(previous) != "old" {
		t.Fatalf("previous = %q err=%v", previous, err)
	}
	if err := Restore(result.Previous, target); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored, _ := os.ReadFile(target)
	if string(restored) != "old" {
		t.Fatalf("restored = %q", restored)
	}
}

func TestDownloadRejectsChecksumMismatch(t *testing.T) {
	const asset = "shelton_v1.2.3_linux_amd64.tar.gz"
	archive := testArchive(t, "payload")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.2.3/" + asset:
			_, _ = w.Write(archive)
		case "/v1.2.3/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n", strings.Repeat("0", 64), asset)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	release, err := Resolve(context.Background(), Options{
		Version: "v1.2.3", BaseURL: server.URL, GOOS: "linux", GOARCH: "amd64",
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, err := Download(context.Background(), release, Options{}); err == nil ||
		!strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("Download error = %v", err)
	}
}
