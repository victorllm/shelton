// Package attachment stores user-provided images and text files in a
// content-addressed profile directory. It intentionally owns no database
// rows: messages keep only an opaque att_<sha256> reference.
package attachment

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/security"
)

const (
	// MaxImageDimension bounds one decoded image's width and height.
	MaxImageDimension = 8192
	refPrefix         = "att_"
	metaSuffix        = ".json"
	tempPrefix        = ".import-"
)

// Limits controls what one store accepts. Zero values disable the
// corresponding limit; callers should pass config-derived values.
type Limits struct {
	MaxImageBytes      int64
	MaxFileBytes       int64
	MaxTotalBytes      int64
	AllowedImageTypes  []string
	StripImageMetadata bool
}

// Store is a content-addressed attachment directory. It is safe for
// concurrent use; imports are atomic and duplicate content is de-duplicated.
type Store struct {
	dir    string
	limits Limits
	now    func() time.Time
}

// Metadata is the sidecar description for one stored attachment. It never
// contains file contents or absolute paths.
type Metadata struct {
	Ref          string            `json:"ref"`
	Name         string            `json:"name,omitempty"`
	MIMEType     string            `json:"mime_type"`
	Size         int64             `json:"size"`
	Kind         model.ContentType `json:"kind"`
	Source       string            `json:"source,omitempty"`
	SHA256       string            `json:"sha256"`
	CreatedAt    time.Time         `json:"created_at"`
	ScanFindings []string          `json:"scan_findings,omitempty"`
}

// Resolved is one attachment read back from disk.
type Resolved struct {
	Metadata
	Data []byte
}

// Stats summarizes the store without reading attachment payloads.
type Stats struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

// NewStore creates or opens a store directory. It creates the directory with
// 0700 permissions when missing.
func NewStore(dir string, limits Limits) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, model.NewError(model.CodeInvalidInput, "attachment.store", "directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, model.WrapError(model.CodeInternal, "attachment.store", err)
	}
	if info, err := os.Stat(dir); err != nil {
		return nil, model.WrapError(model.CodeInternal, "attachment.store", err)
	} else if !info.IsDir() {
		return nil, model.NewError(model.CodeInvalidInput, "attachment.store", "store path is not a directory")
	}
	return &Store{dir: filepath.Clean(dir), limits: limits, now: time.Now}, nil
}

// Dir returns the store directory.
func (s *Store) Dir() string { return s.dir }

// Limits returns the effective limits.
func (s *Store) Limits() Limits { return s.limits }

// ImportBytes validates and stores one attachment.
func (s *Store) ImportBytes(ctx context.Context, data []byte, name, mimeType, source string) (model.ContentPart, error) {
	if ctx == nil {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "attachment.import", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return model.ContentPart{}, model.WrapError(model.CodeCanceled, "attachment.import", err)
	}
	if len(data) == 0 {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "attachment.import", "attachment is empty")
	}
	name = sanitizeName(name)
	mimeType = strings.TrimSpace(strings.ToLower(mimeType))
	detected := strings.TrimSpace(strings.ToLower(http.DetectContentType(data)))
	if mimeType == "" {
		mimeType = detected
	}
	if isPDFAttachment(name, mimeType, data) {
		text, err := extractPDFText(ctx, data, s.limits.MaxFileBytes)
		if err != nil {
			return model.ContentPart{}, err
		}
		data = []byte(text)
		name = strings.TrimSuffix(name, filepath.Ext(name)) + ".pdf.txt"
		mimeType = "text/plain"
		detected = "text/plain"
	}
	kind, err := s.classify(name, mimeType, detected, data)
	if err != nil {
		return model.ContentPart{}, err
	}
	limit := s.limits.MaxFileBytes
	if kind == model.ContentImage {
		limit = s.limits.MaxImageBytes
	}
	if kind == model.ContentImage && s.limits.StripImageMetadata {
		stripped, stripErr := stripImageMetadata(data, mimeType)
		if stripErr != nil {
			return model.ContentPart{}, stripErr
		}
		data = stripped
	}
	if limit > 0 && int64(len(data)) > limit {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "attachment.import",
			fmt.Sprintf("attachment exceeds the %d-byte limit", limit))
	}
	var scanFindings []string
	if kind == model.ContentFile {
		scan := security.ScanMemory(string(data))
		for _, finding := range scan.Findings {
			scanFindings = append(scanFindings, string(finding.Kind))
		}
		scanFindings = uniqueStrings(scanFindings)
	}
	sum := sha256.Sum256(data)
	ref := refPrefix + hex.EncodeToString(sum[:])
	blob := filepath.Join(s.dir, ref)
	if _, err := os.Stat(blob); errors.Is(err, os.ErrNotExist) {
		if err := s.checkCapacity(int64(len(data))); err != nil {
			return model.ContentPart{}, err
		}
		if err := s.writeAtomic(blob, data); err != nil {
			return model.ContentPart{}, err
		}
	} else if err != nil {
		return model.ContentPart{}, model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	meta := Metadata{
		Ref: ref, Name: name, MIMEType: mimeType, Size: int64(len(data)),
		Kind: kind, Source: sanitizeSource(source), SHA256: hex.EncodeToString(sum[:]),
		CreatedAt: s.now().UTC(), ScanFindings: scanFindings,
	}
	if err := s.writeMetadata(meta); err != nil {
		return model.ContentPart{}, err
	}
	return model.ContentPart{
		Type: kind, Ref: ref, Name: name, MIMEType: mimeType,
	}, nil
}

// ImportReader reads a bounded attachment and imports it.
func (s *Store) ImportReader(ctx context.Context, r io.Reader, name, mimeType, source string, maxBytes int64) (model.ContentPart, error) {
	if r == nil {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "attachment.import", "reader is nil")
	}
	if maxBytes <= 0 {
		maxBytes = s.limits.MaxImageBytes
		if maxBytes <= 0 {
			maxBytes = s.limits.MaxFileBytes
		}
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return model.ContentPart{}, model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	if int64(len(data)) > maxBytes {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "attachment.import",
			fmt.Sprintf("attachment exceeds the %d-byte limit", maxBytes))
	}
	return s.ImportBytes(ctx, data, name, mimeType, source)
}

// ImportFile imports a regular, non-symlink file. The caller is responsible
// for making the path available before this call; only the bytes are copied.
func (s *Store) ImportFile(ctx context.Context, path, source string) (model.ContentPart, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return model.ContentPart{}, model.NewError(model.CodeNotFound, "attachment.import", "attachment file does not exist")
		}
		return model.ContentPart{}, model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	if !info.Mode().IsRegular() {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "attachment.import", "attachment is not a regular file")
	}
	limit := s.limits.MaxFileBytes
	if s.limits.MaxImageBytes > limit {
		limit = s.limits.MaxImageBytes
	}
	if limit <= 0 {
		limit = 16 << 20
	}
	if info.Size() > limit {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "attachment.import",
			fmt.Sprintf("attachment exceeds the %d-byte limit", limit))
	}
	file, err := os.Open(path)
	if err != nil {
		return model.ContentPart{}, model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	defer func() { _ = file.Close() }()
	return s.ImportReader(ctx, file, filepath.Base(path), "", source, limit)
}

// Resolve reads one attachment by its opaque reference.
func (s *Store) Resolve(ctx context.Context, ref string) (Resolved, error) {
	if ctx == nil {
		return Resolved{}, model.NewError(model.CodeInvalidInput, "attachment.resolve", "context is nil")
	}
	if err := validateRef(ref); err != nil {
		return Resolved{}, err
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, ref+metaSuffix))
	if err != nil {
		if os.IsNotExist(err) {
			return Resolved{}, model.NewError(model.CodeNotFound, "attachment.resolve", "attachment does not exist")
		}
		return Resolved{}, model.WrapError(model.CodeInternal, "attachment.resolve", err)
	}
	var meta Metadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return Resolved{}, model.WrapError(model.CodeInternal, "attachment.resolve", err)
	}
	if meta.Ref != ref {
		return Resolved{}, model.NewError(model.CodeSecurity, "attachment.resolve", "attachment metadata reference mismatch")
	}
	data, err := os.ReadFile(filepath.Join(s.dir, ref))
	if err != nil {
		if os.IsNotExist(err) {
			return Resolved{}, model.NewError(model.CodeNotFound, "attachment.resolve", "attachment bytes are missing")
		}
		return Resolved{}, model.WrapError(model.CodeInternal, "attachment.resolve", err)
	}
	return Resolved{Metadata: meta, Data: data}, nil
}

// Findings returns the sanitized finding kinds recorded for one attachment.
func (s *Store) Findings(ctx context.Context, ref string) ([]string, error) {
	resolved, err := s.Resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	return append([]string(nil), resolved.ScanFindings...), nil
}

// Stats counts stored blobs and their bytes.
func (s *Store) Stats() (Stats, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return Stats{}, model.WrapError(model.CodeInternal, "attachment.stats", err)
	}
	var stats Stats
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), refPrefix) ||
			strings.HasSuffix(entry.Name(), metaSuffix) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		stats.Count++
		stats.Bytes += info.Size()
	}
	return stats, nil
}

func (s *Store) classify(name, mimeType, detected string, data []byte) (model.ContentType, error) {
	if strings.HasPrefix(detected, "image/") || strings.HasPrefix(mimeType, "image/") {
		mimeType = detected
		if !s.imageAllowed(mimeType) {
			return "", model.NewError(model.CodeInvalidInput, "attachment.import",
				fmt.Sprintf("image type %q is not allowed", mimeType))
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return "", model.WrapError(model.CodeInvalidInput, "attachment.import", err)
		}
		if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxImageDimension || cfg.Height > MaxImageDimension {
			return "", model.NewError(model.CodeInvalidInput, "attachment.import",
				fmt.Sprintf("image dimensions %dx%d are not allowed", cfg.Width, cfg.Height))
		}
		return model.ContentImage, nil
	}
	if isTextMIME(mimeType, name) {
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			return "", model.NewError(model.CodeInvalidInput, "attachment.import", "text attachment is not valid UTF-8")
		}
		return model.ContentFile, nil
	}
	return "", model.NewError(model.CodeInvalidInput, "attachment.import",
		fmt.Sprintf("attachment type %q is not supported", mimeType))
}

func (s *Store) imageAllowed(mimeType string) bool {
	allowed := s.limits.AllowedImageTypes
	if len(allowed) == 0 {
		allowed = []string{"image/png", "image/jpeg", "image/gif"}
	}
	for _, item := range allowed {
		if strings.EqualFold(strings.TrimSpace(item), mimeType) {
			return true
		}
	}
	return false
}

func (s *Store) checkCapacity(incoming int64) error {
	if s.limits.MaxTotalBytes <= 0 {
		return nil
	}
	stats, err := s.Stats()
	if err != nil {
		return err
	}
	if stats.Bytes+incoming > s.limits.MaxTotalBytes {
		return model.NewError(model.CodeInvalidInput, "attachment.import", "attachment store is full")
	}
	return nil
}

func (s *Store) writeAtomic(path string, data []byte) error {
	file, err := os.CreateTemp(s.dir, tempPrefix)
	if err != nil {
		return model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	temp := file.Name()
	defer func() { _ = os.Remove(temp) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	if err := file.Close(); err != nil {
		return model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	if err := os.Rename(temp, path); err != nil {
		return model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	return nil
}

func (s *Store) writeMetadata(meta Metadata) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return model.WrapError(model.CodeInternal, "attachment.import", err)
	}
	return s.writeAtomic(filepath.Join(s.dir, meta.Ref+metaSuffix), append(raw, '\n'))
}

var refPattern = regexp.MustCompile(`^att_[a-f0-9]{64}$`)

func validateRef(ref string) error {
	if !refPattern.MatchString(strings.TrimSpace(ref)) {
		return model.NewError(model.CodeInvalidInput, "attachment.ref", "attachment reference is invalid")
	}
	return nil
}

func isPDFAttachment(name, mimeType string, data []byte) bool {
	return mimeType == "application/pdf" || strings.EqualFold(filepath.Ext(name), ".pdf") ||
		bytes.HasPrefix(data, []byte("%PDF-"))
}

func isTextMIME(mimeType, name string) bool {
	if mimeType == "text/html" || mimeType == "application/xhtml+xml" {
		return false
	}
	if strings.HasPrefix(mimeType, "text/") ||
		mimeType == "application/json" || mimeType == "application/xml" ||
		mimeType == "application/yaml" || mimeType == "application/x-yaml" {
		return true
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt", ".md", ".markdown", ".json", ".yaml", ".yml", ".toml", ".ini",
		".csv", ".log", ".go", ".py", ".js", ".ts", ".tsx", ".jsx", ".sh",
		".sql", ".css", ".xml", ".rst":
		return true
	default:
		return false
	}
}

func sanitizeName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == string(filepath.Separator) {
		return "attachment"
	}
	if len(name) > 120 {
		name = name[:120]
	}
	return name
}

func sanitizeSource(source string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "cli", "web", "telegram", "acp", "gateway":
		return strings.ToLower(strings.TrimSpace(source))
	default:
		return ""
	}
}

// PruneResult summarizes one unreferenced-blob cleanup.
type PruneResult struct {
	Removed int   `json:"removed"`
	Bytes   int64 `json:"bytes"`
}

// Prune removes blobs and sidecars not present in keep. It never removes a
// referenced attachment and is a no-op for an empty keep set.
func (s *Store) Prune(ctx context.Context, keep map[string]struct{}) (PruneResult, error) {
	return s.prune(ctx, keep, false, time.Time{})
}

// PrunePreview reports what Prune would remove without deleting anything.
func (s *Store) PrunePreview(ctx context.Context, keep map[string]struct{}) (PruneResult, error) {
	return s.prune(ctx, keep, true, time.Time{})
}

// PruneOlderThan removes unreferenced blobs whose modification time is before
// the cutoff. It is used by the optional retention policy.
func (s *Store) PruneOlderThan(ctx context.Context, keep map[string]struct{}, before time.Time) (PruneResult, error) {
	return s.prune(ctx, keep, false, before)
}

func (s *Store) prune(ctx context.Context, keep map[string]struct{}, dryRun bool, before time.Time) (PruneResult, error) {
	if ctx == nil {
		return PruneResult{}, model.NewError(model.CodeInvalidInput, "attachment.prune", "context is nil")
	}
	if len(keep) == 0 {
		return PruneResult{}, nil
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return PruneResult{}, model.WrapError(model.CodeInternal, "attachment.prune", err)
	}
	var result PruneResult
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return result, model.WrapError(model.CodeCanceled, "attachment.prune", err)
		}
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, refPrefix) || strings.HasSuffix(name, metaSuffix) {
			continue
		}
		if _, ok := keep[name]; ok {
			continue
		}
		info, err := entry.Info()
		if err == nil {
			if !before.IsZero() && !info.ModTime().Before(before) {
				continue
			}
			result.Bytes += info.Size()
		}
		if !dryRun {
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !os.IsNotExist(err) {
				return result, model.WrapError(model.CodeInternal, "attachment.prune", err)
			}
			_ = os.Remove(filepath.Join(s.dir, name+metaSuffix))
		}
		result.Removed++
	}
	return result, nil
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
