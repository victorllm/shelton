package cron

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	defaultTickInterval = time.Second
	defaultMaxParallel  = 2
	defaultJobTimeout   = 30 * time.Minute

	dueBatchLimit = 200
	// maxRunOutputRunes bounds what a cron run stores and delivers.
	maxRunOutputRunes = 20000
	// runErrorRunes bounds the persisted error summary.
	runErrorRunes = 2000
	// persistTimeout bounds run-state writes after a job finishes.
	persistTimeout = 10 * time.Second
	// deliveryTimeout bounds gateway delivery for one run.
	deliveryTimeout = 30 * time.Second
)

// Execution is the executor's outcome for one claimed run.
type Execution struct {
	SessionID string
	Output    string
}

// Executor runs a claimed job. The scheduler owns claim, timeout and status.
type Executor interface {
	Execute(ctx context.Context, job model.CronJob, runID string) (Execution, error)
}

// Deliverer sends a finished run to a gateway destination.
type Deliverer interface {
	Deliver(ctx context.Context, platform, chatID, threadID, text string) error
}

// EngineOptions configures the scheduler. Zero values select a 1s tick, 2
// parallel jobs, a 30m job timeout and no catch-up grace; the composition root
// passes the configured grace explicitly (default 1h).
type EngineOptions struct {
	Store    EngineStore
	Executor Executor
	// Deliverer is optional; jobs with a delivery target log and fail
	// delivery when no gateway adapter is running.
	Deliverer Deliverer
	Logger    *slog.Logger

	MaxParallel int
	Timeout     time.Duration
	Grace       time.Duration
	Tick        time.Duration
	Now         func() time.Time
}

// Engine claims due jobs, applies overlap and concurrency limits, and records
// every terminal state in cron_runs.
type Engine struct {
	store     EngineStore
	executor  Executor
	deliverer Deliverer
	logger    *slog.Logger

	maxParallel int
	timeout     time.Duration
	grace       time.Duration
	interval    time.Duration
	now         func() time.Time

	mu       sync.Mutex
	running  map[string]int
	started  bool
	stopped  bool
	cancel   context.CancelFunc
	done     chan struct{}
	inflight sync.WaitGroup
}

// NewEngine validates options and returns an idle engine.
func NewEngine(options EngineOptions) (*Engine, error) {
	if options.Store == nil {
		return nil, model.NewError(model.CodeInvalidInput, "cron.engine", "store is nil")
	}
	if options.Executor == nil {
		return nil, model.NewError(model.CodeInvalidInput, "cron.engine", "executor is nil")
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	maxParallel := options.MaxParallel
	if maxParallel <= 0 {
		maxParallel = defaultMaxParallel
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = defaultJobTimeout
	}
	grace := options.Grace
	if grace < 0 {
		grace = 0
	}
	tick := options.Tick
	if tick <= 0 {
		tick = defaultTickInterval
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &Engine{
		store:       options.Store,
		executor:    options.Executor,
		deliverer:   options.Deliverer,
		logger:      logger,
		maxParallel: maxParallel,
		timeout:     timeout,
		grace:       grace,
		interval:    tick,
		now:         now,
		running:     make(map[string]int),
		done:        make(chan struct{}),
	}, nil
}

// Start recovers missing schedule state and launches the scheduler loop. It
// returns once recovery is complete; the loop runs until Stop or ctx is
// canceled.
func (e *Engine) Start(ctx context.Context) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "cron.engine", "context is nil")
	}
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return model.NewError(model.CodeConflict, "cron.engine", "engine is already started")
	}
	e.started = true
	engineCtx, cancel := context.WithCancel(ctx)
	e.cancel = cancel
	e.mu.Unlock()

	if err := e.recoverSchedules(engineCtx); err != nil {
		cancel()
		e.mu.Lock()
		e.stopped = true
		e.mu.Unlock()
		close(e.done)
		return err
	}
	go e.loop(engineCtx)
	return nil
}

// Stop cancels running jobs and waits for them to persist their terminal
// state, bounded by ctx.
func (e *Engine) Stop(ctx context.Context) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "cron.engine", "context is nil")
	}
	e.mu.Lock()
	if !e.started || e.stopped {
		e.mu.Unlock()
		return nil
	}
	e.stopped = true
	cancel := e.cancel
	done := e.done
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	<-done

	waitDone := make(chan struct{})
	go func() {
		e.inflight.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
		return nil
	case <-ctx.Done():
		return model.WrapError(model.CodeTimeout, "cron.engine", ctx.Err())
	}
}

func (e *Engine) loop(ctx context.Context) {
	defer close(e.done)
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()
	e.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.tick(ctx)
		}
	}
}

// recoverSchedules fills a missing next_run_at. Due and stale jobs are left for
// the first tick, which applies catch-up grace and records missed runs.
func (e *Engine) recoverSchedules(ctx context.Context) error {
	jobs, err := e.store.ListCronJobs(ctx)
	if err != nil {
		return err
	}
	now := e.now().UTC()
	for _, job := range jobs {
		if ctx.Err() != nil {
			return model.WrapError(model.CodeCanceled, "cron.engine.recover", ctx.Err())
		}
		if job.Paused {
			if !job.NextRunAt.IsZero() {
				if _, err := e.store.SetCronJobNextRun(ctx, job.ID, time.Time{}, now); err != nil {
					return err
				}
			}
			continue
		}
		if !job.NextRunAt.IsZero() {
			continue
		}
		schedule, err := ParseSchedule(job.ScheduleKind, job.ScheduleExpr, job.Timezone)
		if err != nil {
			e.logger.Error("cron job has an invalid schedule",
				observability.Component("cron"),
				slog.String("job_id", job.ID),
				observability.Err(err))
			continue
		}
		next := schedule.Next(now)
		if next.IsZero() {
			// A zero next for an active job is normally a claimed one-shot: the
			// claim consumed its only slot and the run was marked interrupted at
			// startup. Re-arming it would silently retry a job that may have had
			// side effects, so leave it without a next run.
			continue
		}
		if _, err := e.store.SetCronJobNextRun(ctx, job.ID, next, now); err != nil {
			return err
		}
		e.logger.Info("recomputed cron next run",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			slog.Time("next_run_at", next))
	}
	return nil
}

func (e *Engine) tick(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := e.now().UTC()
	due, err := e.store.ListDueCronJobs(ctx, now, dueBatchLimit)
	if err != nil {
		e.logger.Error("list due cron jobs",
			observability.Component("cron"),
			observability.Err(err))
		return
	}
	for _, job := range due {
		if ctx.Err() != nil {
			return
		}
		schedule, err := ParseSchedule(job.ScheduleKind, job.ScheduleExpr, job.Timezone)
		if err != nil {
			e.logger.Error("cron job has an invalid schedule; disabling next run",
				observability.Component("cron"),
				slog.String("job_id", job.ID),
				observability.Err(err))
			if _, setErr := e.store.SetCronJobNextRun(ctx, job.ID, time.Time{}, now); setErr != nil {
				e.logger.Warn("clear invalid cron next run",
					observability.Component("cron"),
					slog.String("job_id", job.ID),
					observability.Err(setErr))
			}
			continue
		}

		if !DueWithinGrace(job.NextRunAt, now, e.effectiveGrace()) {
			e.recordMissed(ctx, job, schedule, now)
			continue
		}

		if e.runningCount(job.ID) > 0 {
			e.recordOverlap(ctx, job, schedule, now)
			continue
		}
		if e.totalRunning() >= e.maxParallel {
			// Leave the remaining due jobs for the next tick; claiming them now
			// would consume a run slot that is about to free up.
			break
		}
		e.startRun(ctx, job, schedule, now)
	}
}

func (e *Engine) recordMissed(ctx context.Context, job model.CronJob, schedule Schedule, now time.Time) {
	runID, err := randomID("run")
	if err != nil {
		e.logger.Error("generate cron run id", observability.Component("cron"), observability.Err(err))
		return
	}
	next := schedule.Next(now)
	run := model.CronRun{
		ID:        runID,
		JobID:     job.ID,
		StartedAt: job.NextRunAt,
		Status:    model.CronRunMissed,
		Error: fmt.Sprintf("missed scheduled run by %s, outside the %s catch-up grace",
			now.Sub(job.NextRunAt).Round(time.Second), e.effectiveGrace()),
	}
	claimed, err := e.store.ClaimCronRun(ctx, job.ID, job.NextRunAt, next, run)
	if err != nil {
		e.logger.Error("record missed cron run",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			observability.Err(err))
		return
	}
	if claimed {
		e.logger.Warn("cron run missed",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			slog.String("run_id", runID),
			slog.Time("scheduled_at", job.NextRunAt))
	}
}

func (e *Engine) recordOverlap(ctx context.Context, job model.CronJob, schedule Schedule, now time.Time) {
	runID, err := randomID("run")
	if err != nil {
		e.logger.Error("generate cron run id", observability.Component("cron"), observability.Err(err))
		return
	}
	next := schedule.Next(now)
	ended := now
	run := model.CronRun{
		ID:        runID,
		JobID:     job.ID,
		StartedAt: now,
		EndedAt:   &ended,
		Status:    model.CronRunSkippedOverlap,
		Error:     "previous run is still active",
	}
	claimed, err := e.store.ClaimCronRun(ctx, job.ID, job.NextRunAt, next, run)
	if err != nil {
		e.logger.Error("record overlapping cron run",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			observability.Err(err))
		return
	}
	if claimed {
		e.logger.Warn("cron run skipped because the previous run is still active",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			slog.String("run_id", runID))
	}
}

func (e *Engine) startRun(ctx context.Context, job model.CronJob, schedule Schedule, now time.Time) {
	runID, err := randomID("run")
	if err != nil {
		e.logger.Error("generate cron run id", observability.Component("cron"), observability.Err(err))
		return
	}
	next := schedule.Next(now)
	run := model.CronRun{
		ID:        runID,
		JobID:     job.ID,
		StartedAt: now,
		Status:    model.CronRunRunning,
	}
	claimed, err := e.store.ClaimCronRun(ctx, job.ID, job.NextRunAt, next, run)
	if err != nil {
		e.logger.Error("claim cron run",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			observability.Err(err))
		return
	}
	if !claimed {
		return
	}

	e.mu.Lock()
	e.running[job.ID]++
	e.inflight.Add(1)
	e.mu.Unlock()
	e.logger.Info("cron run started",
		observability.Component("cron"),
		slog.String("job_id", job.ID),
		slog.String("run_id", runID),
		slog.String("name", job.Name))
	go e.execute(ctx, job, run)
}

func (e *Engine) execute(ctx context.Context, job model.CronJob, run model.CronRun) {
	defer func() {
		e.mu.Lock()
		if count := e.running[job.ID]; count <= 1 {
			delete(e.running, job.ID)
		} else {
			e.running[job.ID] = count - 1
		}
		e.mu.Unlock()
		e.inflight.Done()
	}()

	runCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	execution, runErr := e.executor.Execute(runCtx, job, run.ID)
	ended := e.now().UTC()
	status := model.CronRunSuccess
	errText := ""
	if runErr != nil {
		errText = truncateRunes(runErr.Error(), runErrorRunes)
		status = model.CronRunError
		if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			status = model.CronRunTimeout
			errText = fmt.Sprintf("run timed out after %s", e.timeout)
		} else if errors.Is(runErr, context.Canceled) {
			errText = "run canceled"
		}
	}
	output := truncateRunes(execution.Output, maxRunOutputRunes)

	persistCtx, persistCancel := context.WithTimeout(context.Background(), persistTimeout)
	defer persistCancel()
	if _, err := e.store.FinishCronRun(persistCtx, run.ID, status, output, errText, execution.SessionID, ended); err != nil {
		e.logger.Error("finish cron run",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			slog.String("run_id", run.ID),
			observability.Err(err))
	}
	if _, err := e.store.SetCronJobResult(persistCtx, job.ID, run.StartedAt, string(status), errText, ended); err != nil {
		e.logger.Warn("update cron job result",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			observability.Err(err))
	}

	level := slog.LevelInfo
	if status != model.CronRunSuccess {
		level = slog.LevelWarn
	}
	e.logger.Log(persistCtx, level, "cron run finished",
		observability.Component("cron"),
		slog.String("job_id", job.ID),
		slog.String("run_id", run.ID),
		observability.SessionID(execution.SessionID),
		slog.String("status", string(status)))

	finished := run
	finished.Status = status
	finished.Output = output
	finished.Error = errText
	finished.SessionID = execution.SessionID
	finished.EndedAt = &ended
	e.deliver(job, finished)
}

func (e *Engine) deliver(job model.CronJob, run model.CronRun) {
	if job.Delivery == nil {
		return
	}
	if e.deliverer == nil {
		e.logger.Warn("cron delivery skipped: gateway is not running",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			slog.String("platform", job.Delivery.Platform))
		return
	}
	text := DeliveryText(job, run.Status, run.Output, run.Error)
	ctx, cancel := context.WithTimeout(context.Background(), deliveryTimeout)
	defer cancel()
	var err error
	if runDeliverer, ok := e.deliverer.(RunDeliverer); ok {
		err = runDeliverer.DeliverRun(ctx, job, run, text)
	} else {
		err = e.deliverer.Deliver(ctx, job.Delivery.Platform, job.Delivery.ChatID, job.Delivery.ThreadID, text)
	}
	if err != nil {
		e.logger.Warn("cron delivery failed",
			observability.Component("cron"),
			slog.String("job_id", job.ID),
			slog.String("platform", job.Delivery.Platform),
			observability.Err(err))
	}
}

// effectiveGrace adds enough tolerance for normal tick jitter. Without it a
// configured grace of zero would classify every on-time run as missed because
// the scheduler observes a scheduled second slightly after it starts.
func (e *Engine) effectiveGrace() time.Duration {
	grace := e.grace
	if jitter := 2 * e.interval; jitter > grace {
		grace = jitter
	}
	return grace
}

func (e *Engine) runningCount(jobID string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running[jobID]
}

func (e *Engine) totalRunning() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	total := 0
	for _, count := range e.running {
		total += count
	}
	return total
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit]) + "\n...[truncated]..."
}
