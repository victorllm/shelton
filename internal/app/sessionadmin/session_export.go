package sessionadmin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// SessionExportOptions configures one conversation export.
type SessionExportOptions struct {
	SessionCLIOptions
	Out   string
	Force bool
}

// SessionExportResult summarizes a conversation export.
type SessionExportResult struct {
	Path        string `json:"path"`
	SessionID   string `json:"session_id"`
	Messages    int    `json:"messages"`
	Attachments int    `json:"attachments"`
}

// SessionExportCLI writes one conversation's metadata, messages and referenced
// attachments to a directory. It uses a read-only database connection.
func SessionExportCLI(ctx context.Context, options SessionExportOptions, identifier string) (SessionExportResult, error) {
	if strings.TrimSpace(options.Out) == "" {
		return SessionExportResult{}, model.NewError(model.CodeInvalidInput, "app.session.export", "--out is required")
	}
	res, err := config.Load(config.Options{
		Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return SessionExportResult{}, err
	}
	out, err := filepath.Abs(options.Out)
	if err != nil {
		return SessionExportResult{}, model.WrapError(model.CodeInvalidInput, "app.session.export", err)
	}
	if info, statErr := os.Stat(out); statErr == nil {
		if !options.Force {
			return SessionExportResult{}, model.NewError(model.CodeInvalidInput, "app.session.export",
				"output directory exists; use --force to replace")
		}
		if !info.IsDir() {
			return SessionExportResult{}, model.NewError(model.CodeInvalidInput, "app.session.export",
				"output path is not a directory")
		}
	} else if !os.IsNotExist(statErr) {
		return SessionExportResult{}, model.WrapError(model.CodeStore, "app.session.export", statErr)
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return SessionExportResult{}, model.WrapError(model.CodeStore, "app.session.export", err)
	}
	store, err := sqlite.OpenReadOnly(ctx, res.Paths.StateDB())
	if err != nil {
		return SessionExportResult{}, err
	}
	defer func() { _ = store.Close() }()
	detail, err := store.ShowSession(ctx, identifier)
	if err != nil {
		return SessionExportResult{}, err
	}
	activeSessionID := detail.ActiveSessionID
	if activeSessionID == "" {
		activeSessionID = detail.Session.ID
	}
	messages, err := store.Messages(ctx, activeSessionID)
	if err != nil {
		return SessionExportResult{}, err
	}
	attachments, err := attachment.NewStore(res.Paths.AttachmentsDir(), attachment.Limits{
		MaxImageBytes: res.Config.Attachments.MaxImageBytes, MaxFileBytes: res.Config.Attachments.MaxFileBytes,
		MaxTotalBytes: res.Config.Attachments.MaxTotalBytes,
	})
	if err != nil {
		return SessionExportResult{}, err
	}
	attachmentDir := filepath.Join(out, "attachments")
	written := 0
	for _, message := range messages {
		for _, part := range message.Content {
			if strings.TrimSpace(part.Ref) == "" {
				continue
			}
			resolved, err := attachments.Resolve(ctx, part.Ref)
			if err != nil {
				return SessionExportResult{}, err
			}
			if err := os.MkdirAll(attachmentDir, 0o700); err != nil {
				return SessionExportResult{}, model.WrapError(model.CodeStore, "app.session.export", err)
			}
			path := filepath.Join(attachmentDir, part.Ref)
			if err := os.WriteFile(path, resolved.Data, 0o600); err != nil {
				return SessionExportResult{}, model.WrapError(model.CodeStore, "app.session.export", err)
			}
			written++
		}
	}
	payload, err := json.MarshalIndent(map[string]any{
		"session": detail, "messages": messages,
	}, "", "  ")
	if err != nil {
		return SessionExportResult{}, model.WrapError(model.CodeInternal, "app.session.export", err)
	}
	if err := os.WriteFile(filepath.Join(out, "session.json"), append(payload, '\n'), 0o600); err != nil {
		return SessionExportResult{}, model.WrapError(model.CodeStore, "app.session.export", err)
	}
	return SessionExportResult{
		Path: out, SessionID: detail.Session.ID, Messages: len(messages), Attachments: written,
	}, nil
}
