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
	"shelton/internal/app/ops/backup"
	"shelton/internal/app/ops/telemetry"
)

type BackupManifest = backup.BackupManifest
type BackupOptions = backup.BackupOptions
type BackupResult = backup.BackupResult
type RestoreOptions = backup.RestoreOptions
type RestoreResult = backup.RestoreResult
type ProfileExportOptions = backup.ProfileExportOptions
type ProfileExportResult = backup.ProfileExportResult
type ProfileEraseOptions = backup.ProfileEraseOptions
type ProfileEraseResult = backup.ProfileEraseResult
type AttachmentStatsOptions = backup.AttachmentStatsOptions
type AttachmentPruneOptions = backup.AttachmentPruneOptions
type AttachmentPruneResult = backup.AttachmentPruneResult
type profileLock = backup.ProfileLock
type lockInfo = backup.LockInfo

const backupFormatVersion = backup.BackupFormatVersion

func BackupCLI(ctx context.Context, options BackupOptions) (BackupResult, error) {
	return backup.BackupCLI(ctx, options)
}
func RestoreCLI(ctx context.Context, options RestoreOptions) (RestoreResult, error) {
	return backup.RestoreCLI(ctx, options)
}
func GenerateAgeIdentity(path string) (string, error) { return backup.GenerateAgeIdentity(path) }
func ProfileExportCLI(ctx context.Context, options ProfileExportOptions) (ProfileExportResult, error) {
	return backup.ProfileExportCLI(ctx, options)
}
func ProfileEraseCLI(ctx context.Context, options ProfileEraseOptions) (ProfileEraseResult, error) {
	return backup.ProfileEraseCLI(ctx, options)
}
func AttachmentStats(ctx context.Context, options AttachmentStatsOptions) (attachment.Stats, error) {
	return backup.AttachmentStats(ctx, options)
}
func AttachmentPrune(ctx context.Context, options AttachmentPruneOptions) (AttachmentPruneResult, error) {
	return backup.AttachmentPrune(ctx, options)
}
func acquireProfileLock(paths config.Paths, version string) (*profileLock, error) {
	return backup.AcquireProfileLock(paths, version)
}
func diskFreeBytes(path string) (int64, error) { return backup.DiskFreeBytes(path) }
func isAgeEncrypted(path string) (bool, error) { return backup.IsAgeEncrypted(path) }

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

type UsageCLIOptions = telemetry.UsageCLIOptions
type UsageService = telemetry.UsageService

func UsageCLI(ctx context.Context, options UsageCLIOptions, fn func(context.Context, *UsageService) error) error {
	return telemetry.UsageCLI(ctx, options, fn)
}

type auditSink = telemetry.AuditSink

func newAuditSink(auditFile string, paths config.Paths, store *sqlite.Store, logger *slog.Logger) (*auditSink, error) {
	return telemetry.NewAuditSink(auditFile, paths, store, logger)
}

type metricsHistograms = telemetry.Histograms

func newMetricsHistograms() *metricsHistograms { return telemetry.NewHistograms() }

func readLogTail(path string, limit int) ([]string, error) { return telemetry.ReadLogTail(path, limit) }
func runtimeLogPath(home, configured string) string {
	return telemetry.RuntimeLogPath(home, configured)
}
