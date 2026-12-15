package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"shelton/internal/agent"
	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/session"
	"shelton/internal/store/sqlite"
)

const defaultAttachmentMaxPerMessage = 4

func newAttachmentStore(cfg *config.Config, paths config.Paths) (*attachment.Store, error) {
	limits := attachment.Limits{}
	if cfg != nil {
		limits = attachment.Limits{
			MaxImageBytes:      cfg.Attachments.MaxImageBytes,
			MaxFileBytes:       cfg.Attachments.MaxFileBytes,
			MaxTotalBytes:      cfg.Attachments.MaxTotalBytes,
			AllowedImageTypes:  append([]string(nil), cfg.Attachments.AllowedImageTypes...),
			StripImageMetadata: cfg.Attachments.StripImageMetadata,
		}
	}
	return attachment.NewStore(paths.AttachmentsDir(), limits)
}

func effectiveAttachmentMaxPerMessage(cfg *config.Config) int {
	if cfg != nil && cfg.Attachments.MaxPerMessage > 0 {
		return cfg.Attachments.MaxPerMessage
	}
	return defaultAttachmentMaxPerMessage
}

type gatewayAttachmentImporter struct {
	runtime *Runtime
}

func (i gatewayAttachmentImporter) ImportAttachment(ctx context.Context, data []byte, name, mimeType, source string) (model.ContentPart, error) {
	if i.runtime == nil || i.runtime.attachments == nil {
		return model.ContentPart{}, model.NewError(model.CodeUnavailable, "app.attachment", "attachments are not available")
	}
	if i.runtime.config() != nil && !i.runtime.config().Attachments.Enabled {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "app.attachment", "attachments are disabled")
	}
	part, err := i.runtime.attachments.ImportBytes(ctx, data, name, mimeType, source)
	if i.runtime.audit != nil {
		if err != nil {
			i.runtime.audit.RecordAttachment(ctx, "attachment.rejected", "", mimeType, source, int64(len(data)), string(model.CodeOf(err)), nil)
		} else {
			findings, _ := i.runtime.attachments.Findings(ctx, part.Ref)
			i.runtime.audit.RecordAttachment(ctx, "attachment.imported", part.Ref, part.MIMEType, source, int64(len(data)), "", findings)
		}
	}
	return part, err
}

type attachmentResolver struct {
	store *attachment.Store
}

func (r attachmentResolver) ResolveAttachment(ctx context.Context, ref string) (agent.ResolvedAttachment, error) {
	resolved, err := r.store.Resolve(ctx, ref)
	if err != nil {
		return agent.ResolvedAttachment{}, err
	}
	return agent.ResolvedAttachment{
		Ref: resolved.Ref, Name: resolved.Name, MIMEType: resolved.MIMEType,
		Type: resolved.Kind, Data: resolved.Data,
	}, nil
}

func attachmentRefs(parts []model.ContentPart) []string {
	refs := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part.Ref) != "" {
			refs = append(refs, part.Ref)
		}
	}
	return refs
}

// ImportAttachment validates one uploaded attachment and stores it in the
// profile attachment library. The session key only scopes authorization; the
// upload does not create an actor or turn.
func (r *Runtime) ImportAttachment(ctx context.Context, key, name, mimeType string, data []byte,
	source string,
) (model.ContentPart, error) {
	if r.attachments == nil {
		return model.ContentPart{}, model.NewError(model.CodeUnavailable, "app.attachment", "attachments are not available")
	}
	if r.config() != nil && !r.config().Attachments.Enabled {
		return model.ContentPart{}, model.NewError(model.CodeInvalidInput, "app.attachment", "attachments are disabled")
	}
	if err := session.ValidateKey(key); err != nil {
		return model.ContentPart{}, model.WrapError(model.CodeInvalidInput, "app.attachment", err)
	}
	part, err := r.attachments.ImportBytes(ctx, data, name, mimeType, source)
	if err != nil {
		if r.audit != nil {
			r.audit.RecordAttachment(ctx, "attachment.rejected", "", mimeType, source, int64(len(data)), string(model.CodeOf(err)), nil)
		}
		return model.ContentPart{}, err
	}
	if r.audit != nil {
		findings, _ := r.attachments.Findings(ctx, part.Ref)
		r.audit.RecordAttachment(ctx, "attachment.imported", part.Ref, part.MIMEType, source, int64(len(data)), "", findings)
	}
	return part, nil
}

func (c *chatRuntime) importAttachmentPaths(ctx context.Context, images, files []string) error {
	for _, path := range images {
		if err := c.importAttachmentPath(ctx, path, true); err != nil {
			return err
		}
	}
	for _, path := range files {
		if err := c.importAttachmentPath(ctx, path, false); err != nil {
			return err
		}
	}
	return nil
}

func (c *chatRuntime) importAttachmentPath(ctx context.Context, path string, wantImage bool) error {
	if c.attachmentStore == nil {
		return model.NewError(model.CodeUnavailable, "app.chat.attachment", "attachments are not available")
	}
	if !c.attachmentsOn {
		return model.NewError(model.CodeInvalidInput, "app.chat.attachment", "attachments are disabled")
	}
	if len(c.pending) >= c.attachmentMax {
		return model.NewError(model.CodeInvalidInput, "app.chat.attachment", "too many attachments")
	}
	part, err := c.attachmentStore.ImportFile(ctx, strings.TrimSpace(path), "cli")
	if err != nil {
		if c.audit != nil {
			c.audit.RecordAttachment(ctx, "attachment.rejected", "", "", "cli", 0, string(model.CodeOf(err)), nil)
		}
		return err
	}
	if c.audit != nil {
		findings, _ := c.attachmentStore.Findings(ctx, part.Ref)
		c.audit.RecordAttachment(ctx, "attachment.imported", part.Ref, part.MIMEType, "cli", 0, "", findings)
	}
	if wantImage && part.Type != model.ContentImage {
		return model.NewError(model.CodeInvalidInput, "app.chat.attachment",
			"the --image attachment is not a supported image")
	}
	c.pending = append(c.pending, part)
	return nil
}

func (c *chatRuntime) takePendingAttachments() []model.ContentPart {
	if len(c.pending) == 0 {
		return nil
	}
	parts := c.pending
	c.pending = nil
	return parts
}

func (c *chatRuntime) commandAttach(ctx context.Context, line string) (commandResult, error) {
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/attach"))
	if rest == "" {
		fmt.Fprintln(c.errOut, "usage: /attach <path>")
		return commandResult{action: commandHandled}, nil
	}
	if err := c.importAttachmentPath(ctx, rest, false); err != nil {
		fmt.Fprintf(c.errOut, "error: %v\n", err)
		return commandResult{action: commandHandled}, nil
	}
	part := c.pending[len(c.pending)-1]
	fmt.Fprintf(c.out, "attached %s (%s)\n", part.Name, part.MIMEType)
	return commandResult{action: commandHandled}, nil
}

func pruneAttachmentRetention(ctx context.Context, cfg *config.Config, db *sqlite.Store,
	store *attachment.Store,
) (attachment.PruneResult, error) {
	if cfg == nil || cfg.Attachments.RetentionDays <= 0 || db == nil || store == nil {
		return attachment.PruneResult{}, nil
	}
	refs, err := db.AttachmentRefs(ctx)
	if err != nil {
		return attachment.PruneResult{}, err
	}
	before := time.Now().UTC().AddDate(0, 0, -cfg.Attachments.RetentionDays)
	return store.PruneOlderThan(ctx, refs, before)
}
