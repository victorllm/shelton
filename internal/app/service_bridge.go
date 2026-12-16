package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"shelton/internal/agent"
	"shelton/internal/app/agentops"
	"shelton/internal/app/cronrt"
	"shelton/internal/app/curatorrt"
	"shelton/internal/app/localplane"
	"shelton/internal/app/ops"
	"shelton/internal/app/ops/backup"
	"shelton/internal/app/ops/telemetry"
	"shelton/internal/app/sessionadmin"
	"shelton/internal/approval"
	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/cron"
	"shelton/internal/curator"
	"shelton/internal/localapi"
	mcpclient "shelton/internal/mcp"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider"
	skillstore "shelton/internal/skill"
	"shelton/internal/store/sqlite"
	"shelton/internal/subagent"
	"shelton/internal/tool"
)

func setupSubagentDelegation(cfg *config.Config, paths config.Paths, store *sqlite.Store,
	router *provider.Router, memories *memorystore.Manager, skills *skillstore.Manager,
	logger *slog.Logger, registry *tool.Registry, mcpManager *mcpclient.Manager,
	audit *auditSink, budgetCounters *agent.BudgetCounters, metrics *metricsHistograms) (*subagent.Manager, error) {
	return agentops.SetupSubagentDelegation(cfg, paths, store, router, memories, skills, logger,
		registry, mcpManager, audit, budgetCounters, metrics)
}

type subagentNoticeDeliverer = agentops.NoticeDeliverer

func newSubagentNoticeDeliverer(store *sqlite.Store, logger *slog.Logger) (*subagentNoticeDeliverer, error) {
	return agentops.NewNoticeDeliverer(store, logger)
}

const (
	subagentToolCleanupTimeout = 5 * time.Second
	subagentInternalChannel    = "subagent"
	subagentInternalExternalID = "subagent"
)

type subagentExecutor = agentops.SubagentExecutor

func inheritedSubagentTools(inherited []string) []string {
	return agentops.InheritedSubagentTools(inherited)
}

func childPrompt(request subagent.ExecutorRequest) string { return agentops.ChildPrompt(request) }

type cronExecutor = cronrt.Executor

func newCronService(store *sqlite.Store) (*cron.Service, error) {
	return cronrt.NewService(store)
}

func newCronApprovalBroker(cfg *config.Config, logger *slog.Logger, audit approval.AuditSink) (*approval.Broker, error) {
	return agentops.NewCronApprovalBroker(cfg, logger, audit)
}

func startCron(ctx context.Context, runtime *Runtime, deliverer cron.Deliverer) (*cron.Engine, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.cron", "runtime is nil")
	}
	cfg := runtime.Config()
	if cfg == nil || !cfg.Cron.Enabled {
		return nil, nil
	}
	executor := &cronrt.Executor{
		Cfg: cfg, Paths: runtime.Paths(), Store: runtime.store, Router: runtime.router,
		Skills: runtime.skills, Approvals: runtime.cronApprovals, MCP: runtime.mcp,
		Logger: runtime.Logger(), Audit: runtime.audit,
		BudgetCounters: runtime.budgetCounters, Metrics: runtime.metrics,
		ProfileEnv: runtime.settings().Env(),
	}
	engine, err := cron.NewEngine(cron.EngineOptions{
		Store: runtime.store, Executor: executor, Deliverer: deliverer,
		Logger: runtime.Logger(), MaxParallel: cfg.Cron.MaxParallelJobs,
		Timeout: time.Duration(cfg.Cron.DefaultTimeoutSeconds) * time.Second,
		Grace:   time.Duration(cfg.Cron.CatchUpGraceSeconds) * time.Second,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.cron", err)
	}
	if err := engine.Start(ctx); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.cron.start", err)
	}
	return engine, nil
}

func stopCron(engine *cron.Engine) error {
	if engine == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return engine.Stop(ctx)
}

func newCronInternalDeliverer(runtime *Runtime) (*cronrt.InternalDeliverer, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInternal, "app.cron_control_plane", "runtime is nil")
	}
	return cronrt.NewInternalDeliverer(runtime.store, runtime.Logger())
}

func recoverCronDeliveries(ctx context.Context, runtime *Runtime, deliverer cron.RunDeliverer) error {
	if runtime == nil {
		return model.NewError(model.CodeInternal, "app.cron_recovery", "runtime is nil")
	}
	return cronrt.RecoverCronDeliveries(ctx, runtime.store, runtime.Logger(), deliverer)
}

// CronCLIOptions configures offline cron management.
type CronCLIOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
}

// CronCLI opens the profile for offline cron management and calls fn with a
// service. It holds the profile lock and never starts the scheduler.
func CronCLI(ctx context.Context, options CronCLIOptions, fn func(context.Context, *cron.Service) error) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.cron.cli", "context is nil")
	}
	if fn == nil {
		return model.NewError(model.CodeInvalidInput, "app.cron.cli", "callback is nil")
	}
	res, err := config.LoadAndValidate(config.Options{Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile})
	if err != nil {
		return err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return model.WrapError(model.CodeInternal, "app.cron.cli", err)
	}
	lock, err := backup.AcquireProfileLock(res.Paths, options.Version)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	store, err := sqlite.Open(ctx, res.Paths.StateDB())
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	service, err := cron.NewService(cron.ServiceOptions{Store: store})
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.cron.cli", err)
	}
	return fn(ctx, service)
}

type EventSink = agentops.EventSink
type auditEventSink = agentops.AuditEventSink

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

// UsageCLI opens the profile read-only and delegates aggregation to telemetry.
func UsageCLI(ctx context.Context, options UsageCLIOptions, fn func(context.Context, *UsageService) error) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.usage.cli", "context is nil")
	}
	if fn == nil {
		return model.NewError(model.CodeInvalidInput, "app.usage.cli", "callback is nil")
	}
	res, err := config.Load(config.Options{Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile})
	if err != nil {
		return err
	}
	store, err := sqlite.OpenReadOnly(ctx, res.Paths.StateDB())
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return fn(ctx, telemetry.NewUsageService(store))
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

func newFileAlwaysGrantStore(runDir string) *localplane.FileAlwaysGrantStore {
	return localplane.NewFileAlwaysGrantStore(runDir)
}
func alwaysGrantStoreFor(cfg *config.Config, runDir string) approval.AlwaysGrantStore {
	return localplane.AlwaysGrantStoreFor(cfg, runDir)
}
func alwaysGrantTTL(cfg *config.Config) time.Duration { return localplane.AlwaysGrantTTL(cfg) }
func approvalPolicyRules(cfg *config.Config) []approval.PolicyRule {
	return localplane.ApprovalPolicyRules(cfg)
}
func RevokeAlwaysGrantCLI(ctx context.Context, options SessionCLIOptions, command string) error {
	return localplane.RevokeAlwaysGrantCLI(ctx, localplane.RevokeOptions{Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile}, command)
}

type lazyTranscript struct {
	path  string
	mu    sync.Mutex
	store *sqlite.Store
}

func (l *lazyTranscript) RecentMessages(ctx context.Context, sessionID string, limit int) ([]model.Message, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.store == nil {
		store, err := sqlite.OpenReadOnly(ctx, l.path)
		if err != nil {
			return nil, err
		}
		l.store = store
	}
	return l.store.RecentMessages(ctx, sessionID, limit)
}
func (l *lazyTranscript) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.store == nil {
		return nil
	}
	err := l.store.Close()
	l.store = nil
	return err
}

type CuratorCLIOptions = curatorrt.CuratorCLIOptions
type CuratorCLIService struct {
	Paths      config.Paths
	Service    *curator.Service
	inner      *curatorrt.CuratorCLIService
	transcript *lazyTranscript
}

func OpenCuratorCLI(options CuratorCLIOptions) (*CuratorCLIService, error) {
	res, err := config.LoadAndValidate(config.Options{Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile})
	if err != nil {
		return nil, err
	}
	tr := &lazyTranscript{path: res.Paths.StateDB()}
	svc, err := curatorrt.OpenCuratorCLI(options, tr)
	if err != nil {
		tr.Close()
		return nil, err
	}
	return &CuratorCLIService{Paths: svc.Paths, Service: svc.Service, inner: svc, transcript: tr}, nil
}
func (s *CuratorCLIService) ModelWarning() string {
	if s == nil || s.inner == nil {
		return ""
	}
	return s.inner.ModelWarning()
}
func (s *CuratorCLIService) Close() error {
	if s == nil || s.transcript == nil {
		return nil
	}
	return s.transcript.Close()
}

type SessionCLIOptions = sessionadmin.SessionCLIOptions
type SessionSearchService = sessionadmin.SessionSearchService
type SessionDeleteOptions = sessionadmin.SessionDeleteOptions
type SessionDeleteOnlineOptions = sessionadmin.SessionDeleteOnlineOptions
type SessionExportOptions = sessionadmin.SessionExportOptions
type SessionExportResult = sessionadmin.SessionExportResult
type fileSessionGrantStore = sessionadmin.FileSessionGrantStore

func SessionSearchCLI(ctx context.Context, options SessionCLIOptions, fn func(context.Context, *SessionSearchService) error) error {
	return sessionadmin.SessionSearchCLI(ctx, options, fn)
}
func SessionListCLI(ctx context.Context, options SessionCLIOptions, query model.SessionListQuery) (model.SessionListResult, error) {
	return sessionadmin.SessionListCLI(ctx, options, query)
}
func SessionShowCLI(ctx context.Context, options SessionCLIOptions, identifier string) (model.SessionDetail, error) {
	return sessionadmin.SessionShowCLI(ctx, options, identifier)
}
func fillSessionContext(ctx context.Context, store *sqlite.Store, detail *model.SessionDetail) error {
	return sessionadmin.FillSessionContext(ctx, store, detail)
}
func SessionDeleteCLI(ctx context.Context, options SessionDeleteOptions) (model.SessionDeletePlan, error) {
	return sessionadmin.SessionDeleteCLI(ctx, options)
}
func writeSessionDeletedAudit(auditFile string, plan model.SessionDeletePlan) {
	sessionadmin.WriteSessionDeletedAudit(auditFile, plan)
}
func SessionQueueCLI(ctx context.Context, options SessionCLIOptions, key string, limit int) (localapi.QueueStatus, error) {
	status, err := sessionadmin.SessionQueueCLI(ctx, options, key, limit)
	if err != nil {
		return localapi.QueueStatus{}, err
	}
	out := localapi.QueueStatus{Key: status.Key, Queued: status.Queued}
	for _, item := range status.Items {
		out.Items = append(out.Items, localapi.QueueItem{
			ID: item.ID, Source: item.Source, CreatedAt: item.CreatedAt,
			AttachmentCount: item.AttachmentCount, TextBytes: item.TextBytes,
		})
	}
	return out, nil
}
func CancelSessionQueueCLI(ctx context.Context, options SessionCLIOptions, key string, confirm bool) (int, error) {
	return sessionadmin.CancelSessionQueueCLI(ctx, options, key, confirm)
}
func SessionExportCLI(ctx context.Context, options SessionExportOptions, identifier string) (SessionExportResult, error) {
	return sessionadmin.SessionExportCLI(ctx, options, identifier)
}
func newFileSessionGrantStore(runDir string) *fileSessionGrantStore {
	return sessionadmin.NewFileSessionGrantStore(runDir)
}
func WithReadOnlySessionStore(ctx context.Context, options SessionCLIOptions, fn func(context.Context, *sqlite.Store) error) error {
	return sessionadmin.WithReadOnlySessionStore(ctx, options, fn)
}

var _ = config.Paths{}
