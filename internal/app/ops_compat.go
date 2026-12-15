package app

import (
	"context"

	"shelton/internal/attachment"
	"shelton/internal/config"

	"shelton/internal/app/ops"
)

type BackupManifest = ops.BackupManifest
type BackupOptions = ops.BackupOptions
type BackupResult = ops.BackupResult
type RestoreOptions = ops.RestoreOptions
type RestoreResult = ops.RestoreResult
type ProfileExportOptions = ops.ProfileExportOptions
type ProfileExportResult = ops.ProfileExportResult
type ProfileEraseOptions = ops.ProfileEraseOptions
type ProfileEraseResult = ops.ProfileEraseResult
type AttachmentStatsOptions = ops.AttachmentStatsOptions
type AttachmentPruneOptions = ops.AttachmentPruneOptions
type AttachmentPruneResult = ops.AttachmentPruneResult
type profileLock = ops.ProfileLock
type lockInfo = ops.LockInfo

const backupFormatVersion = ops.BackupFormatVersion

func BackupCLI(ctx context.Context, options BackupOptions) (BackupResult, error) {
	return ops.BackupCLI(ctx, options)
}
func RestoreCLI(ctx context.Context, options RestoreOptions) (RestoreResult, error) {
	return ops.RestoreCLI(ctx, options)
}
func GenerateAgeIdentity(path string) (string, error) { return ops.GenerateAgeIdentity(path) }
func ProfileExportCLI(ctx context.Context, options ProfileExportOptions) (ProfileExportResult, error) {
	return ops.ProfileExportCLI(ctx, options)
}
func ProfileEraseCLI(ctx context.Context, options ProfileEraseOptions) (ProfileEraseResult, error) {
	return ops.ProfileEraseCLI(ctx, options)
}
func AttachmentStats(ctx context.Context, options AttachmentStatsOptions) (attachment.Stats, error) {
	return ops.AttachmentStats(ctx, options)
}
func AttachmentPrune(ctx context.Context, options AttachmentPruneOptions) (AttachmentPruneResult, error) {
	return ops.AttachmentPrune(ctx, options)
}
func acquireProfileLock(paths config.Paths, version string) (*profileLock, error) {
	return ops.AcquireProfileLock(paths, version)
}
func diskFreeBytes(path string) (int64, error) { return ops.DiskFreeBytes(path) }
func isAgeEncrypted(path string) (bool, error) { return ops.IsAgeEncrypted(path) }
