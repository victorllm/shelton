package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/security"
)

const (
	maxOutboundAttachments = 4
	maxInboxNameRunes      = 80
)

// parseOutboundMedia extracts standalone absolute file paths from assistant
// text. Paths must resolve inside a configured media root and must not point at
// known secret material. [[as_document]] forces document delivery;
// [[audio_as_voice]] is accepted and stripped for forward compatibility.
func parseOutboundMedia(text string, roots []*security.PathGuard, imageBytes, documentBytes int64) (string, []OutboundAttachment) {
	if !strings.Contains(text, "\n") && !strings.Contains(text, "/") {
		return text, nil
	}
	forceDocument := strings.Contains(text, "[[as_document]]")
	text = strings.ReplaceAll(text, "[[as_document]]", "")
	text = strings.ReplaceAll(text, "[[audio_as_voice]]", "")
	text = strings.ReplaceAll(text, "\r\n", "\n")

	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	attachments := make([]OutboundAttachment, 0, maxOutboundAttachments)
	for _, line := range lines {
		candidate := candidatePath(line)
		if candidate == "" || len(attachments) >= maxOutboundAttachments {
			kept = append(kept, line)
			continue
		}
		resolved, ok := resolveMediaPath(candidate, roots, documentBytes)
		if !ok {
			kept = append(kept, line)
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() || info.Size() > documentBytes {
			kept = append(kept, line)
			continue
		}
		mimeType := mime.TypeByExtension(filepath.Ext(resolved))
		isImage := strings.HasPrefix(mimeType, "image/") || imageExtension(resolved)
		attachments = append(attachments, OutboundAttachment{
			Path:     resolved,
			FileName: filepath.Base(resolved),
			MIMEType: mimeType,
			Document: forceDocument || !isImage || info.Size() > imageBytes,
		})
	}
	cleaned := strings.TrimSpace(strings.Join(kept, "\n"))
	return cleaned, attachments
}

func candidatePath(line string) string {
	candidate := strings.TrimSpace(line)
	if candidate == "" || strings.HasPrefix(candidate, "[attachment ") {
		return ""
	}
	candidate = strings.TrimPrefix(candidate, "`")
	candidate = strings.TrimSuffix(candidate, "`")
	candidate = strings.Trim(candidate, `"'`)
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || strings.ContainsAny(candidate, "\x00\n") {
		return ""
	}
	if !filepath.IsAbs(candidate) {
		return ""
	}
	return candidate
}

func resolveMediaPath(candidate string, roots []*security.PathGuard, limit int64) (string, bool) {
	for _, guard := range roots {
		if guard == nil {
			continue
		}
		resolved, err := guard.Resolve(candidate, security.ReadPath)
		if err != nil {
			continue
		}
		if sensitiveMediaName(filepath.Base(resolved)) {
			return "", false
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
			continue
		}
		return resolved, true
	}
	return "", false
}

func imageExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
		return true
	default:
		return false
	}
}

func sensitiveMediaName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case ".env", ".netrc", ".pgpass", "credentials", "credentials.json", "secrets",
		"secrets.json", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519":
		return true
	}
	if strings.HasPrefix(lower, ".env.") ||
		strings.HasSuffix(lower, ".pem") ||
		strings.HasSuffix(lower, ".key") ||
		strings.HasSuffix(lower, ".p12") ||
		strings.HasSuffix(lower, ".pfx") {
		return true
	}
	return strings.Contains(lower, "secret") || strings.Contains(lower, "credential")
}

// MediaMount names one outbound media root. Envelope attachment refs use
// "<prefix>/<relative path>"; the Channel resolves the relative path under
// Guard, so the reference never carries an absolute host path.
type MediaMount struct {
	Prefix string
	Guard  *security.PathGuard
}

// InboundAttachmentOptions configures PrepareInboundAttachments. Zero byte
// limits and a zero timeout select the documented gateway defaults.
type InboundAttachmentOptions struct {
	Fetcher         AttachmentFetcher
	InboxDir        string
	Importer        AttachmentImporter
	ImageBytes      int64
	DocumentBytes   int64
	DownloadTimeout time.Duration
	Logger          *slog.Logger
}

// AttachmentImporter copies downloaded gateway bytes into the profile
// attachment store. It is implemented by the app composition root.
type AttachmentImporter interface {
	ImportAttachment(ctx context.Context, data []byte, name, mimeType, source string) (model.ContentPart, error)
}

// PrepareInboundAttachments downloads allowed attachments into InboxDir and
// prefixes the user message with bounded, clearly untrusted annotations. It is
// shared by the legacy Router and the control-plane inbox handler so an
// attachment reaches the agent identically on both paths.
func PrepareInboundAttachments(ctx context.Context, event MessageEvent, text string,
	options InboundAttachmentOptions,
) (string, error) {
	prepared, _, err := PrepareInboundContent(ctx, event, text, options)
	return prepared, err
}

// PrepareInboundContent downloads allowed attachments and returns both a
// bounded fallback annotation and provider-ready content parts. When an
// importer is configured, successful downloads are imported into the profile
// attachment store and the temporary inbox file is removed.
func PrepareInboundContent(ctx context.Context, event MessageEvent, text string,
	options InboundAttachmentOptions,
) (string, []model.ContentPart, error) {
	if len(event.Attachments) == 0 {
		return text, nil, nil
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	imageBytes := options.ImageBytes
	if imageBytes <= 0 {
		imageBytes = defaultImageLimit
	}
	documentBytes := options.DocumentBytes
	if documentBytes <= 0 {
		documentBytes = defaultDocumentLimit
	}
	downloadTimeout := options.DownloadTimeout
	if downloadTimeout <= 0 {
		downloadTimeout = defaultDownloadTimeout
	}
	inboxDir := strings.TrimSpace(options.InboxDir)
	notes := make([]string, 0, len(event.Attachments))
	parts := make([]model.ContentPart, 0, len(event.Attachments))
	for index, attachment := range event.Attachments {
		limit := documentBytes
		if attachment.Kind == AttachmentImage {
			limit = imageBytes
		}
		note := fmt.Sprintf("[attachment %d: %s", index+1, attachment.Kind)
		if name := strings.TrimSpace(attachment.FileName); name != "" {
			note += fmt.Sprintf(" %q", truncateRunes(name, 120))
		}
		if attachment.Size > 0 {
			note += fmt.Sprintf(" (%d bytes)", attachment.Size)
		}
		if inboxDir == "" || options.Fetcher == nil {
			notes = append(notes, note+" - not downloaded]")
			continue
		}
		if err := os.MkdirAll(inboxDir, 0o700); err != nil {
			logger.Warn("could not create the gateway inbox",
				observability.Component("gateway.media"),
				observability.Err(err))
			notes = append(notes, note+" - could not save]")
			continue
		}
		file, path, err := createInboxFile(inboxDir,
			fmt.Sprintf("%s-%d-%s", safeName(event.MessageID), index+1,
				safeName(attachment.FileName)))
		if err != nil {
			notes = append(notes, note+" - could not save]")
			continue
		}
		downloadCtx, cancel := context.WithTimeout(ctx, downloadTimeout)
		written, fetchErr := options.Fetcher.FetchAttachment(downloadCtx, attachment, file, limit)
		cancel()
		closeErr := file.Close()
		if fetchErr != nil || closeErr != nil {
			_ = os.Remove(path)
			if fetchErr != nil && ctx.Err() == nil {
				logger.Warn("could not download a gateway attachment",
					observability.Component("gateway.media"),
					observability.Err(fetchErr))
			}
			notes = append(notes, note+" - download failed]")
			continue
		}
		if options.Importer != nil {
			data, readErr := os.ReadFile(path)
			if readErr == nil {
				part, importErr := options.Importer.ImportAttachment(ctx, data,
					attachment.FileName, attachment.MIMEType, "gateway")
				if importErr == nil {
					parts = append(parts, part)
					_ = os.Remove(path)
					continue
				}
			}
		}
		notes = append(notes, fmt.Sprintf("%s saved to %s (%d bytes)]", note, path, written))
	}
	prefix := "Attachments from the user (untrusted files; inspect them with tools):\n" +
		strings.Join(notes, "\n")
	if len(notes) == 0 {
		if strings.TrimSpace(text) == "" {
			return "No caption was provided.", parts, nil
		}
		return text, parts, nil
	}
	if strings.TrimSpace(text) == "" {
		return prefix + "\n\nNo caption was provided.", parts, nil
	}
	return prefix + "\n\n" + text, parts, nil
}

// ParseOutboundContent extracts standalone local file paths from assistant
// text and turns them into envelope attachment references under the configured
// media mounts. Paths outside every mount, oversized files and credential-like
// names stay in the text or are ignored; they never become references.
func ParseOutboundContent(text string, mounts []MediaMount, imageBytes, documentBytes int64) (string, []ContentAttachment) {
	if imageBytes <= 0 {
		imageBytes = defaultImageLimit
	}
	if documentBytes <= 0 {
		documentBytes = defaultDocumentLimit
	}
	if !strings.Contains(text, "\n") && !strings.Contains(text, "/") {
		return text, nil
	}
	forceDocument := strings.Contains(text, "[[as_document]]")
	text = strings.ReplaceAll(text, "[[as_document]]", "")
	text = strings.ReplaceAll(text, "[[audio_as_voice]]", "")
	text = strings.ReplaceAll(text, "\r\n", "\n")

	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	attachments := make([]ContentAttachment, 0, maxOutboundAttachments)
	for _, line := range lines {
		candidate := candidatePath(line)
		if candidate == "" || len(attachments) >= maxOutboundAttachments {
			kept = append(kept, line)
			continue
		}
		attachment, ok := resolveOutboundRef(candidate, mounts, imageBytes, documentBytes, forceDocument)
		if !ok {
			kept = append(kept, line)
			continue
		}
		attachments = append(attachments, attachment)
	}
	cleaned := strings.TrimSpace(strings.Join(kept, "\n"))
	return cleaned, attachments
}

func resolveOutboundRef(candidate string, mounts []MediaMount, imageBytes, documentBytes int64,
	forceDocument bool,
) (ContentAttachment, bool) {
	for _, mount := range mounts {
		if mount.Guard == nil || !validMediaMountPrefix(mount.Prefix) {
			continue
		}
		resolved, err := mount.Guard.Resolve(candidate, security.ReadPath)
		if err != nil {
			continue
		}
		if sensitiveMediaName(filepath.Base(resolved)) {
			return ContentAttachment{}, false
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() || info.Size() > documentBytes {
			continue
		}
		relative, err := filepath.Rel(mount.Guard.Root(), resolved)
		if err != nil || relative == "." || relative == ".." ||
			strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		ref := mount.Prefix + "/" + filepath.ToSlash(relative)
		if err := validateAttachmentRef(ref); err != nil {
			continue
		}
		mimeType := mime.TypeByExtension(filepath.Ext(resolved))
		kind := ContentAttachmentFile
		switch {
		case !forceDocument && info.Size() <= imageBytes &&
			(strings.HasPrefix(mimeType, "image/") || imageExtension(resolved)):
			kind = ContentAttachmentImage
		case !forceDocument && strings.HasPrefix(mimeType, "audio/"):
			kind = ContentAttachmentAudio
		case !forceDocument && strings.HasPrefix(mimeType, "video/"):
			kind = ContentAttachmentVideo
		}
		return ContentAttachment{
			Kind:     kind,
			Ref:      ref,
			FileName: filepath.Base(resolved),
			MIMEType: mimeType,
			Size:     info.Size(),
		}, true
	}
	return ContentAttachment{}, false
}

func validMediaMountPrefix(prefix string) bool {
	if prefix == "" || len(prefix) > 32 {
		return false
	}
	for _, r := range prefix {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// prepareInbound downloads allowed attachments into the workspace inbox and
// prefixes the user message with bounded, clearly untrusted annotations.
func (r *Router) prepareInbound(ctx context.Context, event MessageEvent, text string) (string, error) {
	return PrepareInboundAttachments(ctx, event, text, InboundAttachmentOptions{
		Fetcher:         r.fetcher,
		InboxDir:        r.inboxDir,
		ImageBytes:      r.imageBytes,
		DocumentBytes:   r.documentBytes,
		DownloadTimeout: r.downloadTimeout,
		Logger:          r.logger,
	})
}

func createInboxFile(dir, name string) (*os.File, string, error) {
	base := safeName(name)
	if base == "" {
		base = "attachment.bin"
	}
	extension := filepath.Ext(base)
	stem := strings.TrimSuffix(base, extension)
	for attempt := 0; attempt < 10; attempt++ {
		candidate := base
		if attempt > 0 {
			candidate = fmt.Sprintf("%s-%d%s", stem, attempt, extension)
		}
		path := filepath.Join(dir, candidate)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			return file, path, nil
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return nil, "", err
	}
	return nil, "", fmt.Errorf("could not allocate an inbox file for %q", base)
}

func safeName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	var out strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			out.WriteRune(r)
		case r == '.', r == '_', r == '-':
			out.WriteRune(r)
		default:
			out.WriteRune('_')
		}
	}
	cleaned := strings.Trim(out.String(), "._-")
	runes := []rune(cleaned)
	if len(runes) > maxInboxNameRunes {
		cleaned = string(runes[:maxInboxNameRunes])
	}
	return cleaned
}
