package chatrt

import (
	"context"
	"fmt"
	"strings"

	"shelton/internal/model"
)

func (c *Runtime) ImportAttachmentPaths(ctx context.Context, images, files []string) error {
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

func (c *Runtime) importAttachmentPath(ctx context.Context, path string, wantImage bool) error {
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

func (c *Runtime) takePendingAttachments() []model.ContentPart {
	if len(c.pending) == 0 {
		return nil
	}
	parts := c.pending
	c.pending = nil
	return parts
}

func (c *Runtime) commandAttach(ctx context.Context, line string) (commandResult, error) {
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
