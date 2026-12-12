// Package update implements the safe, user-invoked Shelton self updater.
package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	defaultReleaseBase = "https://github.com/victorllm/shelton/releases/download"
	defaultLatestAPI   = "https://api.github.com/repos/victorllm/shelton/releases/latest"
	maxDownloadBytes   = 128 << 20
)

// Options controls release resolution and download.
type Options struct {
	// CurrentVersion is the running binary version. It is used for comparison.
	CurrentVersion string
	// Version requests a specific tag. Empty means latest.
	Version string
	// BaseURL overrides the release download directory. It must be HTTPS,
	// except for loopback test servers.
	BaseURL string
	// LatestAPI overrides the GitHub latest-release API endpoint.
	LatestAPI string
	// GOOS and GOARCH override the target platform; empty uses runtime.
	GOOS   string
	GOARCH string
	// Client is optional; tests may inject a client.
	Client *http.Client
}

// Release describes the selected release and platform archive.
type Release struct {
	Tag         string
	ArchiveName string
	ArchiveURL  string
	SHA256URL   string
	GOOS        string
	GOARCH      string
}

// Artifact is a verified downloaded archive and extracted binary in a temp dir.
type Artifact struct {
	Dir        string
	BinaryPath string
	Release    Release
}

// Result summarizes an install.
type Result struct {
	Previous  string
	Installed string
	Release   Release
}

// Resolve selects the requested release, or the latest release, and computes
// the platform-specific asset URLs.
func Resolve(ctx context.Context, options Options) (Release, error) {
	if ctx == nil {
		return Release{}, errors.New("update: context is nil")
	}
	goos := strings.TrimSpace(options.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(options.GOARCH)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	tag := strings.TrimSpace(options.Version)
	if tag == "" {
		client := options.Client
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		latestURL := strings.TrimSpace(options.LatestAPI)
		if latestURL == "" {
			latestURL = defaultLatestAPI
		}
		if err := validateEndpoint(latestURL); err != nil {
			return Release{}, err
		}
		latest, err := latestTag(ctx, client, latestURL)
		if err != nil {
			return Release{}, err
		}
		tag = latest
	}
	if !validTag(tag) {
		return Release{}, fmt.Errorf("update: invalid release tag %q", tag)
	}
	archive, err := archiveName(tag, goos, goarch)
	if err != nil {
		return Release{}, err
	}
	base := strings.TrimSpace(options.BaseURL)
	if base == "" {
		base = defaultReleaseBase
	}
	base = strings.TrimRight(base, "/")
	if err := validateEndpoint(base); err != nil {
		return Release{}, err
	}
	return Release{
		Tag: tag, ArchiveName: archive,
		ArchiveURL: base + "/" + tag + "/" + archive,
		SHA256URL:  base + "/" + tag + "/SHA256SUMS",
		GOOS:       goos, GOARCH: goarch,
	}, nil
}

func latestTag(ctx context.Context, client *http.Client, endpoint string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "shelton-update")
	response, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("update: query latest release: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("update: latest release returned HTTP %d", response.StatusCode)
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err != nil {
		return "", fmt.Errorf("update: decode latest release: %w", err)
	}
	if strings.TrimSpace(payload.TagName) == "" {
		return "", errors.New("update: latest release has no tag_name")
	}
	return strings.TrimSpace(payload.TagName), nil
}

// Download verifies the archive checksum and extracts only the shelton binary.
// The caller must remove Artifact.Dir.
func Download(ctx context.Context, release Release, options Options) (Artifact, error) {
	client := options.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	if err := validateEndpoint(release.ArchiveURL); err != nil {
		return Artifact{}, err
	}
	dir, err := os.MkdirTemp("", "shelton-update-*")
	if err != nil {
		return Artifact{}, fmt.Errorf("update: create temp dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	archivePath := filepath.Join(dir, release.ArchiveName)
	if err := downloadFile(ctx, client, release.ArchiveURL, archivePath); err != nil {
		cleanup()
		return Artifact{}, err
	}
	if err := verifyChecksum(ctx, client, release.SHA256URL, release.ArchiveName, archivePath); err != nil {
		cleanup()
		return Artifact{}, err
	}
	binaryPath := filepath.Join(dir, "shelton")
	if err := extractBinary(archivePath, binaryPath); err != nil {
		cleanup()
		return Artifact{}, err
	}
	return Artifact{Dir: dir, BinaryPath: binaryPath, Release: release}, nil
}

func downloadFile(ctx context.Context, client *http.Client, endpoint, destination string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "shelton-update")
	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("update: download %s: %w", endpoint, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("update: download returned HTTP %d", response.StatusCode)
	}
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("update: create download: %w", err)
	}
	written, copyErr := io.Copy(file, io.LimitReader(response.Body, maxDownloadBytes+1))
	closeErr := file.Close()
	if copyErr != nil {
		return fmt.Errorf("update: write download: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("update: close download: %w", closeErr)
	}
	if written > maxDownloadBytes {
		return errors.New("update: archive is too large")
	}
	return nil
}

func verifyChecksum(ctx context.Context, client *http.Client, endpoint, archiveName, archivePath string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "shelton-update")
	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("update: download checksums: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("update: checksum download returned HTTP %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("update: read checksums: %w", err)
	}
	want := ""
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == archiveName {
			want = strings.ToLower(fields[0])
			break
		}
	}
	if want == "" {
		return fmt.Errorf("update: checksum for %s is missing", archiveName)
	}
	file, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("update: open archive: %w", err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return fmt.Errorf("update: hash archive: %w", err)
	}
	got := hex.EncodeToString(hash.Sum(nil))
	if got != want {
		return fmt.Errorf("update: checksum mismatch for %s", archiveName)
	}
	return nil
}

func extractBinary(archivePath, destination string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("update: open archive: %w", err)
	}
	defer file.Close()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("update: read gzip: %w", err)
	}
	defer gzipReader.Close()
	reader := tar.NewReader(gzipReader)
	found := false
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("update: read archive: %w", err)
		}
		name := filepath.ToSlash(header.Name)
		if name != "shelton" {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > maxDownloadBytes {
			return errors.New("update: archive has an invalid shelton entry")
		}
		found = true
		out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return fmt.Errorf("update: create binary: %w", err)
		}
		if _, err := io.Copy(out, io.LimitReader(reader, maxDownloadBytes)); err != nil {
			_ = out.Close()
			return fmt.Errorf("update: extract binary: %w", err)
		}
		if err := out.Close(); err != nil {
			return fmt.Errorf("update: close binary: %w", err)
		}
		break
	}
	if !found {
		return errors.New("update: archive does not contain shelton")
	}
	return nil
}

// Install atomically replaces binaryPath, after saving the current executable
// as binaryPath+".prev". It never follows a symlink at the target.
func Install(artifact Artifact, binaryPath string) (Result, error) {
	if strings.TrimSpace(binaryPath) == "" {
		return Result{}, errors.New("update: binary path is empty")
	}
	target, err := filepath.EvalSymlinks(binaryPath)
	if err != nil {
		return Result{}, fmt.Errorf("update: resolve binary: %w", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return Result{}, fmt.Errorf("update: stat binary: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Result{}, errors.New("update: binary path is not a regular file")
	}
	previous := target + ".prev"
	if err := copyFile(target, previous, info.Mode().Perm()); err != nil {
		return Result{}, fmt.Errorf("update: save previous binary: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(target), ".shelton-update-*")
	if err != nil {
		return Result{}, fmt.Errorf("update: create install temp: %w", err)
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(0o755); err != nil {
		_ = temp.Close()
		return Result{}, fmt.Errorf("update: chmod install temp: %w", err)
	}
	source, err := os.Open(artifact.BinaryPath)
	if err != nil {
		_ = temp.Close()
		return Result{}, fmt.Errorf("update: open downloaded binary: %w", err)
	}
	if _, err := io.Copy(temp, source); err != nil {
		_ = source.Close()
		_ = temp.Close()
		return Result{}, fmt.Errorf("update: copy downloaded binary: %w", err)
	}
	_ = source.Close()
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return Result{}, fmt.Errorf("update: sync install temp: %w", err)
	}
	if err := temp.Close(); err != nil {
		return Result{}, fmt.Errorf("update: close install temp: %w", err)
	}
	if err := os.Rename(tempPath, target); err != nil {
		return Result{}, fmt.Errorf("update: replace binary: %w", err)
	}
	return Result{Previous: previous, Installed: target, Release: artifact.Release}, nil
}

// Restore restores the previous binary after a failed update.
func Restore(previous, binaryPath string) error {
	target, err := filepath.EvalSymlinks(binaryPath)
	if err != nil {
		target = binaryPath
	}
	if err := copyFile(previous, target, 0o755); err != nil {
		return fmt.Errorf("update: restore previous binary: %w", err)
	}
	return nil
}

func copyFile(source, destination string, mode os.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func archiveName(tag, goos, goarch string) (string, error) {
	switch goos {
	case "linux", "darwin":
	case "windows":
		return "", errors.New("update: Windows self-update is not supported; use the zip release and stop the service first")
	default:
		return "", fmt.Errorf("update: unsupported platform %s/%s", goos, goarch)
	}
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", fmt.Errorf("update: unsupported architecture %s", goarch)
	}
	return fmt.Sprintf("shelton_%s_%s_%s.tar.gz", tag, goos, goarch), nil
}

func validTag(tag string) bool {
	if tag == "" || len(tag) > 128 || tag[0] == '-' {
		return false
	}
	for _, r := range tag {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._+-", r) {
			continue
		}
		return false
	}
	return true
}

func validateEndpoint(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("update: invalid URL %q", raw)
	}
	if parsed.Scheme == "https" {
		return nil
	}
	if parsed.Scheme == "http" && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost" || parsed.Hostname() == "::1") {
		return nil
	}
	return fmt.Errorf("update: refusing non-HTTPS URL %q", raw)
}
