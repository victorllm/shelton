package app

import (
	"context"
	"log/slog"

	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/observability"
	"shelton/internal/provider"
	"shelton/internal/store/sqlite"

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

type DoctorOptions = ops.DoctorOptions
type DoctorCheck = ops.DoctorCheck
type DoctorReport = ops.DoctorReport

const (
	DoctorOK             = ops.DoctorOK
	DoctorWarn           = ops.DoctorWarn
	DoctorError          = ops.DoctorError
	DoctorSkip           = ops.DoctorSkip
	doctorDiskErrorBytes = ops.DoctorDiskErrorBytes
	doctorDiskWarnBytes  = ops.DoctorDiskWarnBytes
)

func probeProviderResponse(events <-chan provider.Event) error {
	return ops.ProbeProviderResponse(events)
}
func RunDoctor(ctx context.Context, options DoctorOptions) (DoctorReport, error) {
	if options.ReadGatewayEndpoint == nil {
		options.ReadGatewayEndpoint = readGatewayEndpoint
	}
	return ops.RunDoctor(ctx, options)
}
func doctorDiagnostic(check DoctorCheck) observability.DiagnosticCheck {
	return ops.DoctorDiagnostic(check)
}
func healthDiagnostic(check localapi.HealthCheck) observability.DiagnosticCheck {
	return observability.DiagnosticCheck{Name: check.Name, Scope: observability.ScopeRuntime,
		Status: observability.NormalizeHealthStatus(check.Status), Detail: check.Detail}
}

type UsageCLIOptions = ops.UsageCLIOptions
type UsageService = ops.UsageService

func UsageCLI(ctx context.Context, options UsageCLIOptions, fn func(context.Context, *UsageService) error) error {
	return ops.UsageCLI(ctx, options, fn)
}

type auditSink = ops.AuditSink

func newAuditSink(auditFile string, paths config.Paths, store *sqlite.Store, logger *slog.Logger) (*auditSink, error) {
	return ops.NewAuditSink(auditFile, paths, store, logger)
}

type metricsHistograms = ops.Histograms

func newMetricsHistograms() *metricsHistograms { return ops.NewHistograms() }

func readLogTail(path string, limit int) ([]string, error) { return ops.ReadLogTail(path, limit) }
func runtimeLogPath(home, configured string) string        { return ops.RuntimeLogPath(home, configured) }
