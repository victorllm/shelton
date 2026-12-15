package backup

import (
	"context"

	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// AttachmentStatsOptions selects the profile being inspected.
type AttachmentStatsOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
}

// AttachmentStats reports the attachment library size.
func AttachmentStats(ctx context.Context, options AttachmentStatsOptions) (attachment.Stats, error) {
	if ctx == nil {
		return attachment.Stats{}, model.NewError(model.CodeInvalidInput, "app.attachments", "context is nil")
	}
	res, err := config.Load(config.Options{
		Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return attachment.Stats{}, err
	}
	store, err := attachment.NewStore(res.Paths.AttachmentsDir(), attachment.Limits{
		MaxImageBytes: res.Config.Attachments.MaxImageBytes, MaxFileBytes: res.Config.Attachments.MaxFileBytes,
		MaxTotalBytes:     res.Config.Attachments.MaxTotalBytes,
		AllowedImageTypes: res.Config.Attachments.AllowedImageTypes,
	})
	if err != nil {
		return attachment.Stats{}, err
	}
	return store.Stats()
}

// AttachmentPruneOptions configures unreferenced attachment cleanup.
type AttachmentPruneOptions struct {
	AttachmentStatsOptions
	DryRun  bool
	Confirm bool
}

// AttachmentPruneResult reports one cleanup pass.
type AttachmentPruneResult struct {
	attachment.PruneResult
	DryRun bool `json:"dry_run"`
}

// AttachmentPrune removes attachment blobs that no persisted message
// references. It holds the profile lock so a live turn cannot be reading the
// same blob.
func AttachmentPrune(ctx context.Context, options AttachmentPruneOptions) (AttachmentPruneResult, error) {
	if ctx == nil {
		return AttachmentPruneResult{}, model.NewError(model.CodeInvalidInput, "app.attachments", "context is nil")
	}
	if !options.DryRun && !options.Confirm {
		return AttachmentPruneResult{}, model.NewError(model.CodeInvalidInput, "app.attachments",
			"confirm is required to prune attachments")
	}
	res, err := config.LoadAndValidate(config.Options{
		Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return AttachmentPruneResult{}, err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return AttachmentPruneResult{}, err
	}
	lock, err := AcquireProfileLock(res.Paths, options.Version)
	if err != nil {
		return AttachmentPruneResult{}, err
	}
	defer func() { _ = lock.Close() }()
	store, err := attachment.NewStore(res.Paths.AttachmentsDir(), attachment.Limits{
		MaxImageBytes: res.Config.Attachments.MaxImageBytes, MaxFileBytes: res.Config.Attachments.MaxFileBytes,
		MaxTotalBytes:     res.Config.Attachments.MaxTotalBytes,
		AllowedImageTypes: res.Config.Attachments.AllowedImageTypes,
	})
	if err != nil {
		return AttachmentPruneResult{}, err
	}
	db, err := sqlite.OpenReadOnly(ctx, res.Paths.StateDB())
	if err != nil {
		return AttachmentPruneResult{}, err
	}
	refs, err := db.AttachmentRefs(ctx)
	_ = db.Close()
	if err != nil {
		return AttachmentPruneResult{}, err
	}
	if options.DryRun {
		preview, err := store.PrunePreview(ctx, refs)
		if err != nil {
			return AttachmentPruneResult{}, err
		}
		return AttachmentPruneResult{PruneResult: preview, DryRun: true}, nil
	}
	pruned, err := store.Prune(ctx, refs)
	if err != nil {
		return AttachmentPruneResult{}, err
	}
	return AttachmentPruneResult{PruneResult: pruned}, nil
}
