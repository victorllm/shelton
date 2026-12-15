package hub

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"shelton/internal/skill"
	"shelton/internal/skill/importer"
)

const (
	maxURLBytes        = 1 << 20
	maxArchiveBytes    = 32 << 20
	maxExtractedBytes  = 16 << 20
	maxGitHubEntries   = 5000
	maxInstallFiles    = 200
	maxSupportFileSize = 1 << 20
)

func (i *Installer) fetch(ctx context.Context, spec sourceSpec, dir string) error {
	switch spec.Kind {
	case sourceURL:
		return i.fetchURL(ctx, spec, dir)
	case sourceGitHub:
		return i.fetchGitHub(ctx, spec, dir)
	case sourceOfficial:
		return i.fetchOfficial(ctx, spec, dir)
	default:
		return &Error{Code: CodeInvalidInput, Message: "unsupported install source"}
	}
}

func (i *Installer) fetchURL(ctx context.Context, spec sourceSpec, dir string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.URL, nil)
	if err != nil {
		return &Error{Code: CodeInvalidInput, Message: "build download request", Err: err}
	}
	request.Header.Set("Accept", "text/markdown, text/plain;q=0.9, application/octet-stream;q=0.5")
	request.Header.Set("User-Agent", "shelton-skills-hub")
	response, err := i.httpClient.Do(request)
	if err != nil {
		return &Error{Code: CodeUnavailable, Message: "download failed", Err: err}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return &Error{Code: CodeUnavailable, Message: fmt.Sprintf("download returned HTTP %d", response.StatusCode)}
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/html") {
		return &Error{Code: CodeInvalidInput, Message: "download returned an HTML page, not a SKILL.md document"}
	}
	data, err := readLimited(response.Body, maxURLBytes)
	if err != nil {
		return err
	}
	return writeQuarantineFile(dir, "SKILL.md", data)
}

func (i *Installer) fetchGitHub(ctx context.Context, spec sourceSpec, dir string) error {
	downloadURL := i.githubBase + "/" + url.PathEscape(spec.Owner) + "/" + url.PathEscape(spec.Repo) +
		"/tar.gz/" + escapeRef(spec.Ref)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return &Error{Code: CodeInvalidInput, Message: "build GitHub download request", Err: err}
	}
	request.Header.Set("User-Agent", "shelton-skills-hub")
	response, err := i.httpClient.Do(request)
	if err != nil {
		return &Error{Code: CodeUnavailable, Message: "GitHub download failed", Err: err}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return &Error{Code: CodeUnavailable, Message: fmt.Sprintf("GitHub download returned HTTP %d", response.StatusCode)}
	}
	limited := &io.LimitedReader{R: response.Body, N: maxArchiveBytes + 1}
	archive, err := gzip.NewReader(limited)
	if err != nil {
		return &Error{Code: CodeInvalidInput, Message: "GitHub archive is not gzip", Err: err}
	}
	defer func() { _ = archive.Close() }()
	if err := extractTarSkill(archive, spec.Path, dir); err != nil {
		if limited.N <= 0 && CodeOf(err) == skill.CodeIO {
			return &Error{Code: skill.CodeLimitExceeded, Message: "GitHub archive is too large"}
		}
		return err
	}
	if limited.N <= 0 {
		return &Error{Code: skill.CodeLimitExceeded, Message: "GitHub archive is too large"}
	}
	return nil
}

func escapeRef(ref string) string {
	parts := strings.Split(ref, "/")
	for index, part := range parts {
		parts[index] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// extractTarSkill extracts only regular files under prefix from a GitHub
// tarball. The archive root component is dropped, symlinks and special files
// are ignored, and traversal outside the target directory is rejected.
func extractTarSkill(reader io.Reader, prefix, dir string) error {
	prefixParts := splitCleanPath(prefix)
	archive := tar.NewReader(reader)
	entries := 0
	var extracted int64
	var files int
	found := false
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return &Error{Code: CodeInvalidInput, Message: "read GitHub archive", Err: err}
		}
		entries++
		if entries > maxGitHubEntries {
			return &Error{Code: skill.CodeLimitExceeded, Message: "GitHub archive has too many entries"}
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
			continue
		}
		parts, ok := safeArchivePath(header.Name)
		if !ok || len(parts) < 2 {
			continue
		}
		parts = parts[1:] // drop the repository-ref root
		if len(prefixParts) > 0 {
			if len(parts) <= len(prefixParts) || !equalParts(parts[:len(prefixParts)], prefixParts) {
				continue
			}
			parts = parts[len(prefixParts):]
		}
		if len(parts) == 0 || !validRelativeParts(parts) {
			continue
		}
		relative := path.Join(parts...)
		if header.Size > maxSupportFileSize {
			if strings.EqualFold(relative, "SKILL.md") {
				return &Error{Code: skill.CodeLimitExceeded, Message: "SKILL.md is too large"}
			}
			continue
		}
		extracted += header.Size
		if extracted > maxExtractedBytes {
			return &Error{Code: skill.CodeLimitExceeded, Message: "GitHub skill is too large"}
		}
		files++
		if files > maxInstallFiles {
			return &Error{Code: skill.CodeLimitExceeded, Message: "GitHub skill has too many files"}
		}
		data, err := io.ReadAll(io.LimitReader(archive, maxSupportFileSize+1))
		if err != nil {
			return &Error{Code: skill.CodeIO, Message: "read GitHub archive entry", Err: err}
		}
		if len(data) > maxSupportFileSize {
			if strings.EqualFold(relative, "SKILL.md") {
				return &Error{Code: skill.CodeLimitExceeded, Message: "SKILL.md is too large"}
			}
			continue
		}
		if err := writeQuarantineFile(dir, relative, data); err != nil {
			return err
		}
		if strings.EqualFold(relative, "SKILL.md") {
			found = true
		}
	}
	if !found {
		return &Error{Code: skill.CodeNotFound, Message: "GitHub source does not contain SKILL.md at the requested path"}
	}
	return nil
}

func (i *Installer) fetchOfficial(ctx context.Context, spec sourceSpec, dir string) error {
	resolved, err := i.resolveOfficial(spec)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return &Error{Code: CodeCanceled, Message: "install canceled", Err: err}
	}
	walkErr := fs.WalkDir(i.officialFS, resolved, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if current == resolved {
			return nil
		}
		relative, err := filepath.Rel(resolved, current)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(dir, filepath.FromSlash(relative)), 0o700)
		}
		if !entry.Type().IsRegular() {
			return &Error{Code: skill.CodeInvalidPath, Message: "official skill contains a non-regular file"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		file, err := i.officialFS.Open(current)
		if err != nil {
			return err
		}
		data, readErr := readLimitCloser(file, maxSupportFileSize)
		if readErr != nil {
			return readErr
		}
		return writeQuarantineFile(dir, relative, data)
	})
	if walkErr != nil {
		return &Error{Code: skill.CodeIO, Message: "copy official skill", Err: walkErr}
	}
	if _, err := os.Lstat(filepath.Join(dir, "SKILL.md")); err != nil {
		return &Error{Code: skill.CodeNotFound, Message: "official skill is missing SKILL.md", Err: err}
	}
	return nil
}

func (i *Installer) resolveOfficial(spec sourceSpec) (string, error) {
	if i.officialFS == nil {
		return "", &Error{Code: CodeUnavailable, Message: "official skill catalog is unavailable"}
	}
	direct := spec.OfficialPath
	if info, err := fs.Stat(i.officialFS, direct+"/SKILL.md"); err == nil && info.Mode().IsRegular() {
		return direct, nil
	}
	matches := make([]string, 0, 1)
	walkErr := fs.WalkDir(i.officialFS, "official", func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			if current == "official" {
				return err
			}
			return nil
		}
		if entry.IsDir() || entry.Name() != "SKILL.md" {
			return nil
		}
		data, err := fs.ReadFile(i.officialFS, current)
		if err != nil {
			return nil
		}
		normalized, normErr := importer.Normalize(data)
		if normErr != nil {
			return normErr
		}
		document, err := skill.ParseDocument(string(normalized.CanonicalRaw))
		if err != nil {
			return nil
		}
		if document.Metadata.Name == spec.OfficialName {
			matches = append(matches, path.Dir(current))
		}
		return nil
	})
	if walkErr != nil {
		return "", &Error{Code: CodeUnavailable, Message: "scan official skill catalog", Err: walkErr}
	}
	sort.Strings(matches)
	switch len(matches) {
	case 0:
		return "", &Error{Code: skill.CodeNotFound, Message: fmt.Sprintf("official skill %q was not found", spec.OfficialName)}
	case 1:
		return matches[0], nil
	default:
		return "", &Error{Code: skill.CodeAmbiguousMatch, Message: fmt.Sprintf("official skill %q is ambiguous", spec.OfficialName)}
	}
}

func readLimited(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, &Error{Code: CodeUnavailable, Message: "read download", Err: err}
	}
	if int64(len(data)) > limit {
		return nil, &Error{Code: skill.CodeLimitExceeded, Message: "download exceeds the size limit"}
	}
	return data, nil
}

func readLimitCloser(reader io.ReadCloser, limit int64) ([]byte, error) {
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, &Error{Code: skill.CodeIO, Message: "read official skill file", Err: err}
	}
	if int64(len(data)) > limit {
		return nil, &Error{Code: skill.CodeLimitExceeded, Message: "official skill file is too large"}
	}
	return data, nil
}

// safeArchivePath splits an archive entry into clean path components and
// rejects absolute paths, traversal and non-portable separators.
func safeArchivePath(name string) ([]string, bool) {
	if name == "" || strings.ContainsRune(name, 0) || strings.Contains(name, `\`) {
		return nil, false
	}
	cleaned := path.Clean(name)
	if cleaned == "." || strings.HasPrefix(cleaned, "/") || cleaned == ".." ||
		strings.HasPrefix(cleaned, "../") {
		return nil, false
	}
	parts := strings.Split(cleaned, "/")
	if !validRelativeParts(parts) {
		return nil, false
	}
	return parts, true
}

func splitCleanPath(value string) []string {
	value = strings.Trim(value, "/")
	if value == "" {
		return nil
	}
	return strings.Split(value, "/")
}

func validRelativeParts(parts []string) bool {
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || !pathSegmentPattern.MatchString(part) {
			return false
		}
	}
	return true
}

func equalParts(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func writeQuarantineFile(dir, relative string, data []byte) error {
	if !validRelativeParts(strings.Split(relative, "/")) {
		return &Error{Code: skill.CodeInvalidPath, Message: "quarantine path is invalid"}
	}
	target := filepath.Join(dir, filepath.FromSlash(relative))
	if err := ensureRealDirs(dir, filepath.Dir(target)); err != nil {
		return err
	}
	if err := os.WriteFile(target, data, 0o600); err != nil {
		return &Error{Code: skill.CodeIO, Message: "write quarantine file", Err: err}
	}
	return nil
}

// ensureRealDirs creates root-relative directories one by one, refusing
// symlinks and non-directory components.
func ensureRealDirs(root, dir string) error {
	relative, err := filepath.Rel(root, dir)
	if err != nil {
		return &Error{Code: skill.CodeInvalidPath, Message: "resolve quarantine path", Err: err}
	}
	if relative == "." {
		return nil
	}
	if strings.HasPrefix(relative, "..") || filepath.IsAbs(relative) {
		return &Error{Code: skill.CodeInvalidPath, Message: "quarantine path escapes its root"}
	}
	current := root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "" || part == "." || part == ".." {
			return &Error{Code: skill.CodeInvalidPath, Message: "quarantine path contains an invalid component"}
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		switch {
		case err == nil:
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return &Error{Code: skill.CodeInvalidPath, Message: "quarantine directory component is not a real directory"}
			}
		case os.IsNotExist(err):
			if err := os.Mkdir(current, 0o700); err != nil {
				return &Error{Code: skill.CodeIO, Message: "create quarantine directory", Err: err}
			}
		default:
			return &Error{Code: skill.CodeIO, Message: "stat quarantine directory", Err: err}
		}
	}
	return nil
}
