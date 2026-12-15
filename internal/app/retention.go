package app

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"shelton/internal/observability"
	"shelton/internal/store/sqlite"
)

const (
	// Default retention windows. A configured value of 0 selects these; only
	// context.artifact_ttl_days treats 0 as "disabled".
	defaultAuditRetentionDays   = 30
	defaultCronRunRetentionDays = 90

	retentionArtifactInterval = 6 * time.Hour
	retentionDailyInterval    = 24 * time.Hour
	retentionPassTimeout      = 2 * time.Minute
	retentionBatchSize        = 1000
)

// retentionJanitor removes expired artifacts, daily audit files and terminal
// cron runs. Every pass is best-effort: failures are logged and audited but
// never block turns or stop the runtime. It never touches messages, usage,
// sessions, memories or gateway queues.
type retentionJanitor struct {
	runtime *Runtime
	store   *sqlite.Store
	audit   *auditSink
	logger  *slog.Logger

	artifactsDir     string
	artifactTTL      time.Duration
	auditFile        string
	auditKeepDays    int
	cronRunKeepDays  int
	now              func() time.Time
	artifactInterval time.Duration
	dailyInterval    time.Duration

	stopCh chan struct{}
	doneCh chan struct{}

	mu      sync.Mutex
	started bool
	stopped bool
}

type retentionJanitorOptions struct {
	Runtime *Runtime
	Store   *sqlite.Store
	Audit   *auditSink
	Logger  *slog.Logger

	ArtifactsDir     string
	ArtifactTTLDays  int
	AuditFile        string
	AuditKeepDays    int
	CronRunKeepDays  int
	Now              func() time.Time
	ArtifactInterval time.Duration
	DailyInterval    time.Duration
}

func newRetentionJanitor(options retentionJanitorOptions) *retentionJanitor {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	artifactInterval := options.ArtifactInterval
	if artifactInterval <= 0 {
		artifactInterval = retentionArtifactInterval
	}
	dailyInterval := options.DailyInterval
	if dailyInterval <= 0 {
		dailyInterval = retentionDailyInterval
	}
	auditKeepDays := options.AuditKeepDays
	if auditKeepDays <= 0 {
		auditKeepDays = defaultAuditRetentionDays
	}
	cronRunKeepDays := options.CronRunKeepDays
	if cronRunKeepDays <= 0 {
		cronRunKeepDays = defaultCronRunRetentionDays
	}
	var artifactTTL time.Duration
	if options.ArtifactTTLDays > 0 {
		artifactTTL = time.Duration(options.ArtifactTTLDays) * 24 * time.Hour
	}
	return &retentionJanitor{
		runtime:          options.Runtime,
		store:            options.Store,
		audit:            options.Audit,
		logger:           logger,
		artifactsDir:     options.ArtifactsDir,
		artifactTTL:      artifactTTL,
		auditFile:        options.AuditFile,
		auditKeepDays:    auditKeepDays,
		cronRunKeepDays:  cronRunKeepDays,
		now:              now,
		artifactInterval: artifactInterval,
		dailyInterval:    dailyInterval,
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
	}
}

// newRuntimeRetentionJanitor builds a janitor from the resident Runtime.
func newRuntimeRetentionJanitor(runtime *Runtime) *retentionJanitor {
	if runtime == nil {
		return nil
	}
	return newRetentionJanitor(retentionJanitorOptions{
		Runtime:         runtime,
		Store:           runtime.store,
		Audit:           runtime.audit,
		Logger:          runtime.logger,
		ArtifactsDir:    runtime.paths.ArtifactsDir(),
		ArtifactTTLDays: runtime.cfg.Context.ArtifactTTLDays,
		AuditFile:       runtime.cfg.Logging.AuditFile,
		AuditKeepDays:   runtime.cfg.Logging.AuditRetentionDays,
		CronRunKeepDays: runtime.cfg.Cron.RunRetentionDays,
	})
}

// start runs the initial cleanup asynchronously, then repeats artifact
// cleanup every 6 hours and audit/cron cleanup daily.
func (j *retentionJanitor) start() {
	if j == nil {
		return
	}
	j.mu.Lock()
	if j.started || j.stopped {
		j.mu.Unlock()
		return
	}
	j.started = true
	j.mu.Unlock()
	go j.loop()
}

// stop is idempotent and waits for an in-flight pass to finish.
func (j *retentionJanitor) stop() {
	if j == nil {
		return
	}
	j.mu.Lock()
	if j.stopped {
		j.mu.Unlock()
		return
	}
	j.stopped = true
	started := j.started
	j.mu.Unlock()
	close(j.stopCh)
	if started {
		<-j.doneCh
	}
}

func (j *retentionJanitor) loop() {
	defer close(j.doneCh)
	artifactTicker := time.NewTicker(j.artifactInterval)
	defer artifactTicker.Stop()
	dailyTicker := time.NewTicker(j.dailyInterval)
	defer dailyTicker.Stop()

	j.runPasses(context.Background())
	for {
		select {
		case <-j.stopCh:
			return
		case <-artifactTicker.C:
			j.runTimed(j.runArtifacts)
		case <-dailyTicker.C:
			j.runTimed(j.runDaily)
		}
	}
}

func (j *retentionJanitor) runTimed(pass func(context.Context, time.Time)) {
	ctx, cancel := context.WithTimeout(context.Background(), retentionPassTimeout)
	defer cancel()
	pass(ctx, j.now())
}

func (j *retentionJanitor) runPasses(ctx context.Context) {
	if j == nil {
		return
	}
	artifactCtx, cancel := context.WithTimeout(ctx, retentionPassTimeout)
	j.runArtifacts(artifactCtx, j.now())
	cancel()
	dailyCtx, cancel := context.WithTimeout(ctx, retentionPassTimeout)
	j.runDaily(dailyCtx, j.now())
	cancel()
}

// runOnce executes both passes synchronously. Tests call it directly; the
// loop calls the same passes on its timers.
func (j *retentionJanitor) runOnce(ctx context.Context) {
	j.runPasses(ctx)
}

func (j *retentionJanitor) liveArtifactTTL() time.Duration {
	ttl := j.artifactTTL
	if j.runtime != nil {
		if settings := j.runtime.settings(); settings != nil && settings.Config != nil {
			ttl = time.Duration(settings.Config.Context.ArtifactTTLDays) * 24 * time.Hour
		}
	}
	return ttl
}

func (j *retentionJanitor) liveKeepDays() (int, int) {
	auditDays, cronDays := j.auditKeepDays, j.cronRunKeepDays
	if j.runtime != nil {
		if settings := j.runtime.settings(); settings != nil && settings.Config != nil {
			auditDays = settings.Config.Logging.AuditRetentionDays
			cronDays = settings.Config.Cron.RunRetentionDays
			if auditDays <= 0 {
				auditDays = defaultAuditRetentionDays
			}
			if cronDays <= 0 {
				cronDays = defaultCronRunRetentionDays
			}
		}
	}
	return auditDays, cronDays
}

func (j *retentionJanitor) runArtifacts(ctx context.Context, now time.Time) {
	ttl := j.liveArtifactTTL()
	if j == nil || ttl <= 0 || j.artifactsDir == "" {
		return
	}
	deleted, failed, err := pruneArtifacts(ctx, j.artifactsDir, now.Add(-ttl))
	if deleted == 0 && failed == 0 && err == nil {
		return
	}
	status := "ok"
	if failed > 0 || err != nil {
		status = "failed"
		j.logger.Warn("artifact retention cleanup incomplete",
			observability.Component("app.retention"),
			slog.Int("deleted", deleted),
			slog.Int("failed", failed),
			observability.Err(err))
	} else {
		j.logger.Info("artifact retention cleanup",
			observability.Component("app.retention"),
			slog.Int("deleted", deleted))
	}
	j.audit.RetentionEvent(status, fmt.Sprintf("artifacts deleted=%d failed=%d", deleted, failed))
}

func (j *retentionJanitor) runDaily(ctx context.Context, now time.Time) {
	if j == nil {
		return
	}
	auditDays, cronDays := j.liveKeepDays()
	auditDeleted, auditErr := observability.PruneAuditLogs(j.auditFile, auditDays, now)
	cronDeleted, cronErr := j.pruneCronRunsWithDays(ctx, now, cronDays)
	failed := auditErr != nil || cronErr != nil
	if auditDeleted == 0 && cronDeleted == 0 && !failed {
		return
	}
	status := "ok"
	if failed {
		status = "failed"
		j.logger.Warn("retention cleanup failed",
			observability.Component("app.retention"),
			slog.Int("audit_files", auditDeleted),
			slog.Int("cron_runs", cronDeleted),
			observability.Err(auditErr),
			slog.Any("cron_error", cronErr))
	} else {
		j.logger.Info("retention cleanup",
			observability.Component("app.retention"),
			slog.Int("audit_files", auditDeleted),
			slog.Int("cron_runs", cronDeleted))
	}
	j.audit.RetentionEvent(status, fmt.Sprintf(
		"audit_files deleted=%d cron_runs deleted=%d", auditDeleted, cronDeleted))
}

// pruneCronRuns deletes terminal runs in bounded batches, keeping each job's
// newest run. The loop stops at the first error so the next daily pass can
// retry from a consistent state.
func (j *retentionJanitor) pruneCronRuns(ctx context.Context, now time.Time) (int, error) {
	_, cronDays := j.liveKeepDays()
	return j.pruneCronRunsWithDays(ctx, now, cronDays)
}

func (j *retentionJanitor) pruneCronRunsWithDays(ctx context.Context, now time.Time, keepDays int) (int, error) {
	if j.store == nil || keepDays <= 0 {
		return 0, nil
	}
	cutoff := now.UTC().AddDate(0, 0, -keepDays)
	total := 0
	for {
		deleted, err := j.store.PruneCronRuns(ctx, cutoff, retentionBatchSize)
		total += deleted
		if err != nil {
			return total, err
		}
		if deleted < retentionBatchSize {
			return total, nil
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

// pruneArtifacts removes regular files under root whose mtime is older than
// cutoff. Directories and symbolic links are left untouched; an unreadable
// entry counts as a failure but does not stop the walk.
func pruneArtifacts(ctx context.Context, root string, cutoff time.Time) (deleted, failed int, err error) {
	info, statErr := os.Lstat(root)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return 0, 0, nil
		}
		return 0, 0, statErr
	}
	if !info.IsDir() {
		return 0, 0, fmt.Errorf("artifacts path is not a directory")
	}
	var firstErr error
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			failed++
			if firstErr == nil {
				firstErr = walkErr
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		entryInfo, err := entry.Info()
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if !entryInfo.Mode().IsRegular() {
			return nil
		}
		if !entryInfo.ModTime().Before(cutoff) {
			return nil
		}
		if err := os.Remove(path); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		deleted++
		return nil
	})
	if walkErr != nil {
		return deleted, failed, walkErr
	}
	if firstErr != nil {
		return deleted, failed, firstErr
	}
	return deleted, failed, nil
}

// RetentionEvent records one prune pass without paths or content.
func (a *auditSink) RetentionEvent(status, detail string) {
	if a == nil {
		return
	}
	a.write(observability.AuditEvent{
		Time:   time.Now().UTC(),
		Type:   "retention.prune",
		Status: status,
		Detail: detail,
	})
}
