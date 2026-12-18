package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/agent"
	"shelton/internal/app/agentops"
	"shelton/internal/app/kernel"
	"shelton/internal/app/localplane"
	"shelton/internal/app/ops"
	"shelton/internal/app/sessiontitles"
	"shelton/internal/app/toolruntime"
	"shelton/internal/approval"
	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/contract"
	"shelton/internal/cron"
	"shelton/internal/curator"
	"shelton/internal/localapi"
	mcpclient "shelton/internal/mcp"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider"
	"shelton/internal/provider/factory"
	"shelton/internal/session"
	skillstore "shelton/internal/skill"
	"shelton/internal/store/sqlite"
	"shelton/internal/subagent"
	"shelton/internal/tool"
)

const (
	// runtimeShutdownTimeout bounds actor and tool shutdown during Close.
	runtimeShutdownTimeout = 15 * time.Second
	// runtimeBindTimeout bounds a binding refresh after compression.
	runtimeBindTimeout = 5 * time.Second
	// runtimeSessionBuffer is the per-session event buffer. Slow attach
	// clients lose progress events rather than stalling a turn.
	runtimeSessionBuffer = 256
	// runtimeCuratorTimeout bounds one background review, including the
	// auxiliary model call.
	runtimeCuratorTimeout = 2 * time.Minute
	// sessionReapInterval is how often the idle reaper scans the cache.
	sessionReapInterval = kernel.SessionReapInterval
)

// Runtime is the resident Shelton runtime: one process per profile that owns
// SQLite, the agent runners, session actors, approvals and the local API's
// dependencies. Frontends must use the local API instead of opening the
// database directly (design.md §2.2).
type Runtime struct {
	core             *kernel.Runtime
	settingsStore    *kernel.SettingsStore
	sessionLifecycle *kernel.SessionLifecycleService
	paths            config.Paths
	logger           *slog.Logger
	store            *sqlite.Store
	sessionResolver  *kernel.SessionResolver
	router           *provider.Router
	// attachments stores user-provided images and text files behind opaque
	// att_<sha256> references; messages never contain binary payloads.
	attachments *attachment.Store
	// toolRuntime owns workspace tool stacks, snapshots and MCP reload.
	toolRuntime *toolruntime.Runtime
	readModel   *runtimeReadModel
	leveler     *observability.DynamicLeveler
	memories    *memorystore.Manager
	skills      *skillstore.Manager
	mcp         *mcpclient.Manager
	// workspaces enforces the per-session workspace allowlist. Sessions bound
	// to a non-default workspace get their own tool stack (environment,
	// checkpoints, process manager and registry) while sharing the
	// process-wide MCP manager.
	workspaces       *agentops.WorkspacePolicy
	defaultWorkspace string
	// audit persists tool/approval audit rows and the daily JSONL log.
	audit *auditSink
	// cronService backs the cronjob tool; cronApprovals is the headless broker
	// used by command tools inside cron runs.
	cronService   *cron.Service
	cronApprovals *approval.Service
	subagents     *subagent.Manager
	// budgetCounters aggregates budget warnings and terminations for health and
	// metrics. It is shared by session, cron and subagent runners.
	budgetCounters *agent.BudgetCounters
	// turnCounters counts terminal states of resident-session turns for
	// /local/metrics. Chat/cron/subagent runners have no scrape surface.
	turnCounters *kernel.TurnCounters
	// metrics holds low-cardinality duration histograms for /local/metrics.
	metrics *metricsHistograms
	// titles generates automatic conversation titles in the background.
	titles *sessiontitles.Generator
	// curator records skill usage and runs debounced idle reviews.
	curator            *curator.Service
	curatorReviewDelay time.Duration
	curatorWake        chan struct{}
	curatorDone        chan struct{}
	curatorCancel      context.CancelFunc
	curatorMu          sync.Mutex
	curatorSession     string

	// Background compaction is detached from an actor but must finish or be
	// cancelled before the store closes.
	backgroundMu     sync.Mutex
	backgroundWG     sync.WaitGroup
	backgroundClosed bool
	backgroundCtx    context.Context
	backgroundCancel context.CancelFunc
	supervisor       *kernel.BackgroundSupervisor
	lock             *profileLock
	logClose         io.Closer
	version          string

	approvals      *approval.Service
	approvalEvents *kernel.ApprovalEventRouter

	contractMu    sync.Mutex
	contractPlane *localCommandPlane

	deprecatedMu    sync.Mutex
	deprecatedPaths map[string]uint64

	configReloadOK       atomic.Uint64
	configReloadRejected atomic.Uint64
	configReloadError    atomic.Uint64

	// createMu serializes session creation so concurrent requests for the same
	// key cannot create duplicate conversations.
	createMu sync.Mutex

	closeOnce sync.Once
}

// OpenRuntime loads the profile configuration, takes the profile lock and
// assembles the resident components. The caller must Close the runtime.
func OpenRuntime(ctx context.Context, options kernel.Options) (*Runtime, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.runtime", "context is nil")
	}
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return nil, err
	}
	cfg := res.Config
	if strings.TrimSpace(cfg.Model.Default) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.runtime",
			fmt.Sprintf("model.default is not configured in %s; see config.example.yaml", res.ConfigPath))
	}
	if len(cfg.Providers) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "app.runtime",
			fmt.Sprintf("no providers are configured in %s; see config.example.yaml", res.ConfigPath))
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime", err)
	}
	attachmentStore, err := newAttachmentStore(cfg, res.Paths)
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime", err)
	}

	lock, err := acquireProfileLock(res.Paths, options.Version)
	if err != nil {
		return nil, err
	}
	// Every error path below must release the lock; a successful return hands
	// it to Runtime.Close.
	ok := false
	defer func() {
		if !ok {
			_ = lock.Close()
		}
	}()

	initialLevel, err := observability.ParseLevel(cfg.Logging.Level)
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime", err)
	}
	leveler := observability.NewDynamicLeveler(initialLevel)
	logger, logClose, err := observability.NewLogger(observability.LoggerOptions{
		Level:   cfg.Logging.Level,
		Leveler: leveler,
		Format:  cfg.Logging.Format,
		File:    cfg.Logging.File,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime", err)
	}
	if logClose != nil {
		defer func() {
			if ok {
				return
			}
			_ = logClose.Close()
		}()
	}

	store, err := sqlite.Open(ctx, res.Paths.StateDB())
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok {
			_ = store.Close()
		}
	}()

	if pruned, pruneErr := pruneAttachmentRetention(ctx, cfg, store, attachmentStore); pruneErr != nil {
		logger.Warn("attachment retention cleanup failed",
			observability.Component("app.runtime"),
			observability.Err(pruneErr))
	} else if pruned.Removed > 0 {
		logger.Info("attachment retention cleanup",
			observability.Component("app.runtime"),
			slog.Int("removed", pruned.Removed),
			slog.Int64("bytes", pruned.Bytes))
	}

	recovery, err := store.Recover(ctx, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if len(recovery.InterruptedSessions) > 0 {
		logger.Warn("marked sessions interrupted after an unclean shutdown",
			observability.Component("app.runtime"),
			slog.Int("count", len(recovery.InterruptedSessions)),
			slog.String("sessions", strings.Join(recovery.InterruptedSessions, ",")))
	}
	if len(recovery.InterruptedCronRuns) > 0 {
		logger.Warn("marked cron runs interrupted after an unclean shutdown",
			observability.Component("app.runtime"),
			slog.Int("count", len(recovery.InterruptedCronRuns)),
			slog.String("runs", strings.Join(recovery.InterruptedCronRuns, ",")))
	}

	router, err := factory.NewRouter(cfg, func(key string) string {
		return res.Env[key]
	})
	if err != nil {
		return nil, err
	}

	audit, err := newAuditSink(cfg.Logging.AuditFile, res.Paths, store, logger)
	if err != nil {
		return nil, err
	}
	audit.SetAsync(true)

	approvalRouter := kernel.NewApprovalEventRouter(logger)
	approvals, err := approval.New(approval.Options{
		Timeout:           time.Duration(cfg.Approvals.TimeoutSeconds) * time.Second,
		SessionGrantStore: newFileSessionGrantStore(res.Paths.RunDir()),
		AlwaysGrantStore:  localplane.AlwaysGrantStoreFor(cfg, res.Paths.RunDir()),
		AlwaysGrantTTL:    localplane.AlwaysGrantTTL(cfg),
		EventSink:         &agentops.AuditEventSink{Next: approvalRouter, Audit: audit},
		Audit:             audit,
		Logger:            logger,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.runtime.approval", err)
	}

	memories, err := memorystore.New(memorystore.Options{
		Dir:         res.Paths.MemoriesDir(),
		MemoryLimit: cfg.Memory.MemoryLimitChars,
		UserLimit:   cfg.Memory.UserLimitChars,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime", err)
	}

	curatorTarget, err := factory.AuxiliaryTarget(router, cfg.Auxiliary["curator"])
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.runtime.auxiliary", err)
	}
	titleTarget, err := factory.AuxiliaryTarget(router, cfg.Auxiliary["title"])
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.runtime.auxiliary", err)
	}
	// The skills manager is created below; the curator closure only reads it
	// when a review runs, so the pointer can be assigned afterwards.
	var skillsManager *skillstore.Manager
	curatorService, err := curator.New(curator.Options{
		Dir:        res.Paths.CuratorDir(),
		Memories:   memories,
		Transcript: store,
		Target:     curatorTarget,
		AutoCurate: cfg.Memory.AutoCurate,
		Logger:     logger,
		Skills: func() ([]curator.SkillInfo, error) {
			if skillsManager == nil {
				return nil, nil
			}
			entries, err := skillsManager.ListAll()
			if err != nil {
				return nil, err
			}
			infos := make([]curator.SkillInfo, 0, len(entries))
			for _, entry := range entries {
				infos = append(infos, curator.SkillInfo{
					Name:     entry.Name,
					Source:   string(entry.Source),
					ReadOnly: entry.ReadOnly,
				})
			}
			return infos, nil
		},
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime.curator", err)
	}

	cronService, err := newCronService(store)
	if err != nil {
		return nil, err
	}
	cronApprovals, err := newCronApprovalBroker(cfg, logger, audit)
	if err != nil {
		return nil, err
	}

	workspaces, err := agentops.NewWorkspacePolicy(cfg)
	if err != nil {
		return nil, err
	}
	startupFactory := &agentops.ExecutionStackFactory{
		Cfg: cfg, Paths: res.Paths, Router: router, Store: store, ConversationUsage: store,
		Memories: memories, Approvals: approvals, ProfileEnv: res.Env, Version: options.Version,
		Searcher: store, Logger: logger, Audit: audit, ConfigRevision: 1,
	}
	composed, err := startupFactory.NewChatTools(ctx, agentops.StackProfile{Workspace: workspaces.Default(), CronManager: cronService})
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok {
			composed.Close()
		}
	}()

	skills, err := skillstore.New(skillstore.Options{
		Dir:              res.Paths.SkillsDir(),
		ExternalDirs:     cfg.Skills.ExternalDirs,
		BundleDir:        res.Paths.SkillBundlesDir(),
		IndexTokenBudget: cfg.Skills.IndexTokenBudget,
		AllowAgentCreate: cfg.Skills.AllowAgentCreate,
		Availability:     composed.Availability(),
		Usage:            curatorService,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime", err)
	}
	skillsManager = skills
	if err := composed.RegisterSkills(skills); err != nil {
		return nil, err
	}
	// One counter set per process: chat, cron and subagent runners share it so
	// metrics report every budget crossing.
	budgetCounters := &agent.BudgetCounters{}
	subagents, err := setupSubagentDelegation(cfg, res.Paths, store, router, memories, skills,
		logger, composed.Registry(), composed.MCP(), audit, budgetCounters, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if ok || subagents == nil {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), subagentToolCleanupTimeout)
		defer cancel()
		_ = subagents.Close(closeCtx)
	}()
	availableTools, err := composed.Freeze(ctx)
	if err != nil {
		return nil, err
	}
	snapshots := agentops.NewSnapshotService(8)

	backgroundCtx, backgroundCancel := context.WithCancel(context.Background())
	runtime := &Runtime{
		attachments:        attachmentStore,
		backgroundCtx:      backgroundCtx,
		backgroundCancel:   backgroundCancel,
		supervisor:         kernel.NewBackgroundSupervisor(),
		paths:              res.Paths,
		logger:             logger,
		store:              store,
		sessionResolver:    kernel.NewSessionResolver(kernelStoreAdapter{Store: store}),
		sessionLifecycle:   nil,
		router:             router,
		leveler:            leveler,
		memories:           memories,
		skills:             skills,
		mcp:                composed.MCP(),
		audit:              audit,
		cronService:        cronService,
		cronApprovals:      cronApprovals,
		subagents:          subagents,
		budgetCounters:     budgetCounters,
		turnCounters:       &kernel.TurnCounters{},
		metrics:            newMetricsHistograms(),
		workspaces:         workspaces,
		defaultWorkspace:   workspaces.Default(),
		lock:               lock,
		logClose:           logClose,
		version:            options.Version,
		approvals:          approvals,
		approvalEvents:     approvalRouter,
		curator:            curatorService,
		curatorReviewDelay: options.CuratorReviewDelay,
		curatorWake:        make(chan struct{}, 1),
		curatorDone:        make(chan struct{}),
	}
	now := time.Now().UTC()
	runtime.settingsStore = kernel.NewSettingsStore(kernel.NewSettings(cfg, res.Env, 1, now, now))
	runtime.core = kernel.NewRuntime(kernel.RuntimeDeps{
		Settings: runtime.settingsStore, Paths: res.Paths, Logger: logger,
		Store: kernelStoreAdapter{Store: store},
	})
	runtime.core.InitSessionCache(kernel.EffectiveSessionCacheSize(cfg.Server.SessionCacheSize), kernel.EffectiveSessionIdleTimeout(cfg.Server.SessionIdleTimeoutSeconds))
	if err := snapshots.ConfigureMeta(ctx, store, 1, now); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime.snapshot_meta", err)
	}
	runtime.toolRuntime, err = toolruntime.New(toolruntime.Options{
		DefaultWorkspace: runtime.defaultWorkspace,
		DefaultTools:     composed,
		DefaultSet:       availableTools,
		Build:            runtime.buildWorkspaceTools,
		Snapshots:        snapshots,
		MCP:              composed.MCP(),
		Approvals:        approvals,
		OnStale:          runtime.markSessionToolsStale,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime.toolruntime", err)
	}
	runtime.sessionLifecycle = kernel.NewSessionLifecycle(runtime.sessionResolver)
	runtime.readModel = &runtimeReadModel{
		store: store, config: runtime.config, paths: res.Paths,
		memories: memories, skills: skills, cronService: runtime.cronService, audit: audit,
	}
	runtime.titles = sessiontitles.New(sessiontitles.Options{
		Store:      store,
		Target:     titleTarget,
		Logger:     logger,
		Budgets:    budgetCounters,
		CostCapUSD: cfg.Agent.MaxCostPerSessionUSD,
	})
	if err := runtime.recoverSessionQueue(ctx); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime.queue", err)
	}
	if err := runtime.recoverTurnDeliveries(ctx); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime.delivery", err)
	}
	// Publish the default snapshot before any background goroutine starts so a
	// failure here follows the normal deferred cleanup path and releases the
	// lock, store and tool stacks.
	if _, err := runtime.publishToolSnapshot(runtime.defaultWorkspace, composed, availableTools); err != nil {
		return nil, err
	}
	runtime.startCuratorReviewer()
	runtime.startSessionReaper()
	if runtime.audit != nil {
		runtime.supervisor.Go(runtime.backgroundCtx, "audit-export", func(ctx context.Context) error {
			runtime.audit.RunExporter(ctx)
			return nil
		})
	}
	ok = true
	return runtime, nil
}

// Config returns the effective configuration. Callers must not mutate it.
func (r *Runtime) Config() *config.Config {
	if r != nil && r.core != nil {
		return r.core.Config()
	}
	cfg := r.config()
	if cfg == nil {
		return nil
	}
	return cfg.Clone()
}

func (r *Runtime) settings() *kernel.Settings {
	if r == nil {
		return nil
	}
	if r.core != nil {
		return r.core.Settings()
	}
	if r.settingsStore == nil {
		return nil
	}
	return r.settingsStore.Current()
}

func (r *Runtime) publishSettings(settings *kernel.Settings) {
	if r == nil {
		return
	}
	if r.core != nil {
		r.core.PublishSettings(settings)
		return
	}
	if r.settingsStore == nil {
		return
	}
	r.settingsStore.Publish(settings)
}

func (r *Runtime) config() *config.Config {
	if settings := r.settings(); settings != nil {
		return settings.ReadConfig()
	}
	return nil
}

// Paths returns the resolved profile paths.
func (r *Runtime) Paths() config.Paths {
	if r != nil && r.core != nil {
		return r.core.Paths()
	}
	if r == nil {
		return config.Paths{}
	}
	return r.paths
}

// Logger returns the runtime logger.
func (r *Runtime) Logger() *slog.Logger {
	if r != nil && r.core != nil {
		return r.core.Logger()
	}
	if r == nil {
		return slog.Default()
	}
	return r.logger
}

// Close stops every session actor, closes tools and the store, and releases
// the profile lock. It is idempotent.
func (r *Runtime) Close() error {
	var closeErr error
	r.closeOnce.Do(func() {
		// Stop the LRU reaper before marking the runtime closed so it cannot
		// evict a session concurrently with shutdown.
		r.stopSessionReaper()
		sessions := r.sessionCache().Close()

		ctx, cancel := context.WithTimeout(context.Background(), runtimeShutdownTimeout)
		defer cancel()
		r.backgroundMu.Lock()
		r.backgroundClosed = true
		if r.backgroundCancel != nil {
			r.backgroundCancel()
		}
		r.backgroundMu.Unlock()
		backgroundDone := make(chan struct{})
		go func() {
			r.backgroundWG.Wait()
			close(backgroundDone)
		}()
		select {
		case <-backgroundDone:
		case <-ctx.Done():
		}
		if r.supervisor != nil {
			if err := r.supervisor.Wait(ctx); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		for _, managed := range sessions {
			if err := r.closeManagedSession(ctx, managed); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		if r.subagents != nil {
			if err := r.subagents.Close(ctx); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		if r.toolRuntime != nil {
			r.toolRuntime.Close()
		}
		if r.curatorCancel != nil {
			r.curatorCancel()
		}
		if r.curatorDone != nil {
			select {
			case <-r.curatorDone:
			case <-ctx.Done():
			}
		}
		if r.curator != nil {
			if err := r.curator.FlushUsage(ctx); err != nil {
				r.logger.Warn("flush curator usage",
					observability.Component("app.runtime"),
					observability.Err(err))
			}
		}
		// Title workers only need the store; stop them before it closes.
		if r.titles != nil {
			r.titles.Close()
		}

		if r.store != nil {
			if err := r.store.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		if r.logClose != nil {
			_ = r.logClose.Close()
		}
		if r.lock != nil {
			if err := r.lock.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
	})
	return closeErr
}

// runtimeSession owns one session key's actor, runner and event bus.
type runtimeSession = kernel.SessionRuntimeState

const backgroundCompactionTimeout = 5 * time.Minute

// startCuratorReviewer starts the debounced idle-review loop. It is a no-op
// when no curator service was assembled.
func (r *Runtime) startCuratorReviewer() {
	if r.curator == nil || r.curatorWake == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.curatorCancel = cancel
	go r.curatorLoop(ctx)
}

// noteCuratorActivity remembers the latest active session and resets the idle
// review timer. It never blocks the session watch loop.
func (r *Runtime) noteCuratorActivity(sessionID string) {
	if r.curator == nil || r.curatorWake == nil {
		return
	}
	if sessionID != "" {
		r.curatorMu.Lock()
		r.curatorSession = sessionID
		r.curatorMu.Unlock()
	}
	select {
	case r.curatorWake <- struct{}{}:
	default:
	}
}

func (r *Runtime) curatorLoop(ctx context.Context) {
	defer close(r.curatorDone)
	delay := r.curatorReviewDelay
	if delay <= 0 {
		delay = curator.DefaultReviewDelay
	}
	var timer *time.Timer
	var fire <-chan time.Time
	reset := func() {
		if timer == nil {
			timer = time.NewTimer(delay)
			fire = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(delay)
	}
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-r.curatorWake:
			reset()
		case <-fire:
			timer = nil
			fire = nil
			r.runCuratorReview(ctx)
		}
	}
}

func (r *Runtime) runCuratorReview(parent context.Context) {
	if r.curator == nil {
		return
	}
	r.curatorMu.Lock()
	sessionID := r.curatorSession
	r.curatorMu.Unlock()

	ctx, cancel := context.WithTimeout(parent, runtimeCuratorTimeout)
	defer cancel()
	result, err := r.curator.Review(ctx, sessionID)
	if err != nil {
		if parent.Err() == nil && !model.IsCode(err, model.CodeCanceled) {
			r.logger.Warn("curator review failed",
				observability.Component("app.runtime"),
				observability.Err(err))
		}
		return
	}
	if len(result.Suggestions) == 0 {
		return
	}
	r.logger.Info("curator review added suggestions",
		observability.Component("app.runtime"),
		slog.Int("suggestions", len(result.Suggestions)),
		slog.Int("auto_applied", result.AutoApplied),
		slog.Bool("model_used", result.ModelUsed))
}

// scheduleBackgroundCompact starts at most one detached post-turn compaction
// for a gateway session. It never blocks the actor outcome loop.
func (r *Runtime) scheduleBackgroundCompact(managed *runtimeSession) {
	if managed == nil || r.config() == nil || r.config().Context.GatewayThreshold <= 0 ||
		r.config().Context.GatewayThreshold >= 1 {
		return
	}
	if !managed.TryBeginBackgroundCompaction() {
		return
	}
	r.backgroundMu.Lock()
	if r.backgroundClosed || r.backgroundCtx == nil {
		r.backgroundMu.Unlock()
		managed.EndBackgroundCompaction()
		return
	}
	r.backgroundWG.Add(1)
	r.backgroundMu.Unlock()
	go func() {
		defer managed.EndBackgroundCompaction()
		defer r.backgroundWG.Done()
		ctx, cancel := context.WithTimeout(r.backgroundCtx, backgroundCompactionTimeout)
		defer cancel()
		r.backgroundCompact(ctx, managed)
	}()
}

// backgroundCompact compacts a gateway session after a completed turn when
// the estimate reaches context.gateway_threshold and the actor is still idle.
// It is best-effort: a new turn wins, and failures are logged but not surfaced
// to the conversation.
func (r *Runtime) backgroundCompact(ctx context.Context, managed *runtimeSession) {
	if managed.IsClosed() || r.lookupSession(managed.Key()) != managed {
		return
	}
	sessionID := managed.CurrentSessionID()
	if sessionID == "" {
		return
	}
	if managed.IsSwitching() {
		return
	}
	managed.RLock()
	defer managed.RUnlock()
	if managed.IsClosed() || r.lookupSession(managed.Key()) != managed {
		return
	}
	// The actor publishes the turn outcome just before its run loop flips back
	// to idle. Give that hand-off a short bounded window; a new turn keeps the
	// actor busy and wins.
	idleDeadline := time.Now().Add(time.Second)
	for managed.Actor().State() != session.StateIdle || managed.Actor().Pending() > 0 {
		if time.Now().After(idleDeadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	should, estimate, err := managed.Runner().ShouldCompactAt(ctx, sessionID, r.config().Context.GatewayThreshold)
	if err != nil {
		r.logger.Warn("background compaction estimate failed",
			observability.Component("app.runtime"),
			observability.SessionID(sessionID),
			observability.Err(err))
		return
	}
	if !should {
		return
	}
	result, err := managed.Actor().CompactWithReason(ctx, "background")
	if err != nil {
		if !model.IsCode(err, model.CodeConflict) && !model.IsCode(err, model.CodeCanceled) {
			r.logger.Warn("background compaction failed",
				observability.Component("app.runtime"),
				observability.SessionID(sessionID),
				observability.Err(err))
		}
		return
	}
	if result.PreviousSessionID != "" && result.PreviousSessionID != result.SessionID {
		r.approvals.ClearSession(result.PreviousSessionID)
	}
	if result.Compressed && result.SessionID != "" {
		r.adoptManagedSession(managed, result.SessionID, true)
	}
	r.logger.Info("background compaction completed",
		observability.Component("app.runtime"),
		observability.SessionID(result.SessionID),
		slog.Int("estimated_tokens", estimate.EstimatedTokens),
		slog.Bool("compressed", result.Compressed))
}

func (r *Runtime) stackFactory() *agentops.ExecutionStackFactory {
	return &agentops.ExecutionStackFactory{
		Cfg: r.config(), Paths: r.paths, Router: r.router, Store: r.store,
		ConversationUsage: r.store, Memories: r.memories, SkillsManager: r.skills,
		Approvals: r.approvals, ProfileEnv: r.settings().Env(), Version: r.version,
		Searcher: r.store, Logger: r.logger, Audit: r.audit,
		BudgetCounters: r.budgetCounters, Metrics: r.metrics,
		ConfigRevision: kernel.SettingsRevision(r.settings()),
	}
}

func (r *Runtime) buildRunner(modelSpec string, sink agent.EventSink, workspace string, tools *tool.Set) (*agent.Runner, error) {
	profile := agentops.DefaultProfile("runtime", workspace, r.paths.Home())
	profile.Memory = r.memories
	profile.Skills = r.skills
	profile.Notices = r.subagents
	profile.Attachments = attachmentResolver{store: r.attachments}
	profile.EventSink = &agentops.AuditEventSink{Next: sink, Audit: r.audit}
	profile.ToolAudit = r.audit
	profile.Tools = tools
	profile.MaxIterations = r.config().Agent.MaxIterations
	runner, _, err := r.stackFactory().BuildRunner(context.Background(), modelSpec, profile)
	return runner, err
}

// ResolveApproval implements localapi.Runtime.
func (r *Runtime) ResolveApproval(ctx context.Context, id, decision string) (localapi.ApprovalResult, error) {
	id = strings.TrimSpace(id)
	decision = strings.ToLower(strings.TrimSpace(decision))
	r.touchApprovalSession(id)
	result := localapi.ApprovalResult{ApprovalID: id}
	switch decision {
	case "confirm":
		err := r.approvals.ConfirmAlways(ctx, id)
		if err != nil {
			return result, mapApprovalError(err)
		}
		result.Decision = string(approval.DecisionAlways)
		return result, nil
	case "once", "session", "deny":
		if err := r.approvals.Resolve(id, approval.Decision(decision)); err != nil {
			return result, mapApprovalError(err)
		}
		result.Decision = decision
		return result, nil
	case "always":
		err := r.approvals.Resolve(id, approval.DecisionAlways)
		if err != nil {
			if errors.Is(err, approval.ErrConfirmationRequired) {
				result.Decision = decision
				result.ConfirmationRequired = true
				return result, nil
			}
			return result, mapApprovalError(err)
		}
		result.Decision = decision
		return result, nil
	default:
		return result, model.NewError(model.CodeInvalidInput, "app.runtime.approval",
			fmt.Sprintf("unsupported approval decision %q", decision))
	}
}

func mapApprovalError(err error) error { return kernel.MapApprovalError(err) }

// ReloadSkills rebuilds and persists the frozen prompt snapshot for the
// session's active segment. The actor must be idle; submissions during the
// reload are rejected just like during a model switch.
func (r *Runtime) ReloadSkills(ctx context.Context, key string) (string, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return "", err
	}
	managed.Lock()
	defer managed.Unlock()
	managed.SetSwitching(true)
	defer managed.SetSwitching(false)

	if r.lookupSession(key) != managed {
		return "", model.NewError(model.CodeConflict, "app.runtime.skills",
			"session was replaced; retry")
	}
	if managed.Actor().State() != session.StateIdle || managed.Actor().Pending() > 0 {
		return "", model.NewError(model.CodeConflict, "app.runtime.skills",
			"cannot reload skills while a turn is running or queued")
	}
	sessionID := managed.Actor().SessionID()
	if err := managed.Runner().ReloadPrompt(ctx, sessionID); err != nil {
		return "", err
	}
	return sessionID, nil
}

// publishToolSnapshot records a new immutable snapshot for a workspace.
func (r *Runtime) publishToolSnapshot(workspace string, tools *agentops.ChatTools, set *tool.Set) (*tool.ToolSnapshot, error) {
	if r == nil || r.toolRuntime == nil {
		return nil, nil
	}
	return r.toolRuntime.PublishSnapshot(context.Background(), workspace, tools, set)
}

// ToolSnapshot returns the current snapshot for workspace.
func (r *Runtime) ToolSnapshot(workspace string) *tool.ToolSnapshot {
	if r == nil || r.toolRuntime == nil {
		return nil
	}
	return r.toolRuntime.CurrentSnapshot(workspace)
}

func (r *Runtime) markSessionToolsStale(workspace string) {
	if r == nil {
		return
	}
	sessions := make([]*runtimeSession, 0)
	for _, managed := range r.sessionCache().Values() {
		if agentops.SameWorkspace(managed.Workspace(), workspace) {
			sessions = append(sessions, managed)
		}
	}
	for _, managed := range sessions {
		managed.SetToolsStale(true)
	}
}

func (r *Runtime) sessionToolsStale(managed *runtimeSession) bool {
	if managed == nil {
		return false
	}
	return managed.ToolsStale()
}

func (r *Runtime) refreshSessionToolsForTurn(ctx context.Context, managed *runtimeSession) error {
	if managed == nil || !r.sessionToolsStale(managed) {
		return nil
	}
	managed.Lock()
	defer managed.Unlock()
	if managed.Actor().State() != "idle" || managed.Actor().Pending() > 0 {
		return nil
	}
	if managed.IsSwitching() {
		return nil
	}
	snapshot := r.ToolSnapshot(managed.Workspace())
	if snapshot == nil || snapshot.Set == nil {
		return nil
	}
	managed.SetSwitching(true)
	defer managed.SetSwitching(false)
	if stack := managed.Stack(); stack != nil {
		stack.SetToolSet(snapshot.Set)
	}
	runner, err := r.newManagedSessionRunner(managed, managed.CurrentModel())
	if err != nil {
		return err
	}
	if err := managed.Actor().SwapRunner(runner); err != nil {
		return err
	}
	managed.SetRunner(runner)
	managed.SetToolVersion(snapshot.Version)
	managed.SetToolsStale(false)
	_ = ctx
	return nil
}

// buildWorkspaceTools is the ToolRuntime callback for non-default workspaces.
func (r *Runtime) buildWorkspaceTools(ctx context.Context, workspace string) (*agentops.ChatTools, *tool.Set, error) {
	built, err := r.stackFactory().NewChatTools(ctx, agentops.StackProfile{
		Workspace: workspace, SharedMCP: true, MCP: r.mcp, CronManager: r.cronService,
	})
	if err != nil {
		return nil, nil, err
	}
	if err := built.RegisterSkills(r.skills); err != nil {
		built.Close()
		return nil, nil, err
	}
	set, err := built.Freeze(ctx)
	if err != nil {
		built.Close()
		return nil, nil, err
	}
	return built, set, nil
}

// acquireWorkspaceStack delegates to the ToolRuntime.
func (r *Runtime) acquireWorkspaceStack(ctx context.Context, workspace string) (*toolruntime.Stack, error) {
	if r == nil || r.toolRuntime == nil {
		return nil, model.NewError(model.CodeConflict, "app.runtime.workspace", "runtime is shutting down")
	}
	return r.toolRuntime.Acquire(ctx, workspace)
}

// releaseWorkspaceStack delegates reference counting to the ToolRuntime.
func (r *Runtime) releaseWorkspaceStack(stack *toolruntime.Stack) {
	if r != nil && r.toolRuntime != nil {
		r.toolRuntime.Release(stack)
	}
}

// ReloadMCP re-discovers MCP tools and publishes new immutable snapshots.
func (r *Runtime) ReloadMCP(ctx context.Context) ([]string, error) {
	result, err := r.ReloadMCPDetailed(ctx)
	if err != nil {
		return nil, err
	}
	return result.Tools, nil
}

// ReloadMCPDetailed delegates MCP reload to ToolRuntime and maps the result to
// the public API response.
func (r *Runtime) ReloadMCPDetailed(ctx context.Context) (localapi.MCPReloadResponse, error) {
	if r == nil || r.toolRuntime == nil {
		return localapi.MCPReloadResponse{}, model.NewError(model.CodeUnavailable, "app.runtime.mcp", "MCP is not configured")
	}
	if ctx == nil {
		return localapi.MCPReloadResponse{}, model.NewError(model.CodeInvalidInput, "app.runtime.mcp", "context is nil")
	}
	r.createMu.Lock()
	defer r.createMu.Unlock()
	result, err := r.toolRuntime.ReloadMCP(ctx)
	response := localapi.MCPReloadResponse{
		Version: result.Version, Tools: result.Tools,
		Servers: serverStates(result.Servers), Warnings: result.Warnings,
	}
	if err != nil {
		return response, model.WrapError(model.CodeUnavailable, "app.runtime.mcp", err)
	}
	return response, nil
}

func serverStates(servers []mcpclient.ServerReloadResult) []localapi.MCPServerState {
	out := make([]localapi.MCPServerState, 0, len(servers))
	for _, server := range servers {
		out = append(out, localapi.MCPServerState{Name: server.Name, Status: server.Status,
			ToolCount: server.ToolCount, ErrorSummary: server.ErrorSummary})
	}
	return out
}

type BudgetStatus struct {
	Key string `json:"key"`
	// SessionID is the stable public session id.
	SessionID         string                    `json:"session_id"`
	LastTurnStatus    string                    `json:"last_turn_status,omitempty"`
	LastTurnAt        time.Time                 `json:"last_turn_at,omitempty"`
	LastTurnUsage     model.Usage               `json:"last_turn_usage"`
	ConversationUsage model.Usage               `json:"conversation_usage"`
	MaxTokensPerTurn  int                       `json:"max_tokens_per_turn"`
	MaxCostPerSession float64                   `json:"max_cost_per_session_usd"`
	TokensDisabled    bool                      `json:"tokens_disabled"`
	CostDisabled      bool                      `json:"cost_disabled"`
	Context           *model.SessionContextInfo `json:"context,omitempty"`
}

// BudgetStatus returns the current session's budget and context view.
func (r *Runtime) BudgetStatus(ctx context.Context, key string) (BudgetStatus, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return BudgetStatus{}, err
	}
	status := BudgetStatus{Key: managed.Key()}
	conversationID := managed.ConversationID()
	activeSessionID := ""
	activeSessionID, status.LastTurnStatus, status.LastTurnAt, status.LastTurnUsage = managed.BudgetSnapshot()
	if activeSessionID == "" {
		activeSessionID = managed.Actor().SessionID()
	}
	status.SessionID, err = r.store.StableSessionID(ctx, conversationID)
	if err != nil {
		return BudgetStatus{}, err
	}
	status.ConversationUsage, err = r.store.ConversationUsage(ctx, conversationID)
	if err != nil {
		return BudgetStatus{}, err
	}
	if r.config() != nil {
		status.MaxTokensPerTurn = r.config().Agent.MaxTokensPerTurn
		status.MaxCostPerSession = r.config().Agent.MaxCostPerSessionUSD
	}
	status.TokensDisabled = status.MaxTokensPerTurn == 0
	status.CostDisabled = status.MaxCostPerSession == 0
	if detail, showErr := r.store.ShowSession(ctx, activeSessionID); showErr == nil {
		if fillErr := fillSessionContext(ctx, r.store, &detail); fillErr == nil {
			status.Context = detail.Context
		}
	}
	return status, nil
}

// Deprecated path labels are a fixed enum so metrics never gain user-controlled
// high-cardinality labels.
const (
	DeprecatedLegacyGatewayRouter = "legacy_gateway_router"
	DeprecatedAttachFallback      = "attach_legacy_fallback"
	DeprecatedChatLegacyHandler   = "chat_legacy_handler"
	DeprecatedACPAdapter          = "acp_legacy_adapter"
)

var deprecatedPathOrder = []string{
	DeprecatedLegacyGatewayRouter,
	DeprecatedAttachFallback,
	DeprecatedChatLegacyHandler,
	DeprecatedACPAdapter,
}

var deprecatedPathSet = map[string]bool{
	DeprecatedLegacyGatewayRouter: true,
	DeprecatedAttachFallback:      true,
	DeprecatedChatLegacyHandler:   true,
	DeprecatedACPAdapter:          true,
}

// RecordDeprecatedPath increments one deprecated-path counter. Unknown labels
// are ignored to keep the metric set fixed.
func (r *Runtime) RecordDeprecatedPath(path string) {
	if r == nil || !deprecatedPathSet[path] {
		return
	}
	r.deprecatedMu.Lock()
	if r.deprecatedPaths == nil {
		r.deprecatedPaths = make(map[string]uint64)
	}
	r.deprecatedPaths[path]++
	r.deprecatedMu.Unlock()
}

func (r *Runtime) deprecatedPathSnapshot() map[string]uint64 {
	out := make(map[string]uint64, len(deprecatedPathOrder))
	if r == nil {
		return out
	}
	r.deprecatedMu.Lock()
	defer r.deprecatedMu.Unlock()
	for _, path := range deprecatedPathOrder {
		out[path] = r.deprecatedPaths[path]
	}
	return out
}

type controlPlaneLimits = ops.ControlPlaneLimits

func controlPlaneLimitsFrom(cfg config.ControlPlaneLimits) controlPlaneLimits {
	return ops.LimitsFrom(cfg)
}

func (r *Runtime) controlPlaneLimits() controlPlaneLimits {
	if r == nil {
		return ops.LimitsFrom(config.ControlPlaneLimits{})
	}
	settings := r.settings()
	if settings == nil {
		return ops.LimitsFrom(config.ControlPlaneLimits{})
	}
	cfg := settings.Config()
	if cfg == nil {
		return ops.LimitsFrom(config.ControlPlaneLimits{})
	}
	return ops.LimitsFrom(cfg.Gateway.ControlPlane.Limits)
}

// AuditCLI queries redacted tool/approval records over a read-only store.
func AuditCLI(ctx context.Context, options SessionCLIOptions, query model.AuditQuery) (model.AuditResult, error) {
	var result model.AuditResult
	err := WithReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
		queried, err := store.QueryAudit(ctx, query)
		if err != nil {
			return err
		}
		result = queried
		return nil
	})
	return result, err
}

// AuditQuery exposes the read-only redacted audit view to the local API.
func (r *Runtime) AuditQuery(ctx context.Context, query model.AuditQuery) (model.AuditResult, error) {
	return r.store.QueryAudit(ctx, query)
}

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

const (
	// dashboardMessageRunes bounds one transcript entry shown in the browser.
	dashboardMessageRunes = 4000
	// dashboardTextRunes bounds free-form dashboard labels such as titles.
	dashboardTextRunes = 500
	// dashboardAuditReadBytes bounds how much of the newest audit file is read.
	dashboardAuditReadBytes = 1 << 20
)

func sameModelSpec(info localapi.ModelInfo, providerName, modelName string) bool {
	actual := strings.TrimSpace(modelName)
	if strings.TrimSpace(providerName) != "" && actual != "" {
		actual = providerName + "/" + actual
	}
	if actual == "" {
		return true
	}
	if info.Provider != "" && info.Model != "" {
		return actual == info.Provider+"/"+info.Model || actual == info.Model
	}
	return actual == info.ID
}

var _ = provider.Target{}

func convertModelState(state localapi.SessionModelResponse) contract.ModelState {
	out := contract.ModelState{Model: state.Model, SessionID: state.SessionID,
		Provider: state.Provider, Source: state.Source, Busy: state.Busy, Archived: state.Archived}
	if state.ModelInfo != nil {
		out.Info = &contract.ModelInfo{ID: state.ModelInfo.ID, Provider: state.ModelInfo.Provider,
			Model: state.ModelInfo.Model, DisplayName: state.ModelInfo.DisplayName,
			ContextWindow: state.ModelInfo.ContextWindow, MaxOutputTokens: state.ModelInfo.MaxOutputTokens,
			SupportsTools: state.ModelInfo.SupportsTools, SupportsVision: state.ModelInfo.SupportsVision,
			SupportsReasoning: state.ModelInfo.SupportsReasoning, Priced: state.ModelInfo.Priced,
			Available: state.ModelInfo.Available}
	}
	if state.LastTurn != nil {
		out.LastTurn = &contract.LastTurn{RequestedModel: state.LastTurn.RequestedModel,
			ActualProvider: state.LastTurn.ActualProvider, ActualModel: state.LastTurn.ActualModel,
			FallbackUsed: state.LastTurn.FallbackUsed, CompletedAt: state.LastTurn.CompletedAt}
	}
	return out
}

// sessionDeleteCloseTimeout bounds actor teardown while a delete holds the
// session lifecycle write lock.
const sessionDeleteCloseTimeout = kernel.SessionDeleteCloseTimeout

const sessionDeleteOnlineTimeout = 5 * time.Minute

// SessionDeleteOnline previews or deletes one conversation through a running
// `shelton serve`. A session id is resolved to its binding key with the
// read-only `session show` path before the request; an unknown identifier and
// an unreachable runtime are reported distinctly so the CLI can point at the
// offline mode.
func SessionDeleteOnline(ctx context.Context, options SessionDeleteOnlineOptions, identifier string,
	dryRun, confirm bool,
) (localapi.SessionDeleteResult, error) {
	if ctx == nil {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "context is nil")
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "session id or key is empty")
	}
	if !dryRun && !confirm {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "confirm is required to delete a session")
	}
	key, err := resolveOnlineDeleteKey(ctx, options, identifier)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	client, endpoint, err := attachClient(AttachOptions{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
		Version:    options.Version,
		Socket:     options.Socket,
		ServerURL:  options.ServerURL,
		Token:      options.Token,
		TokenFile:  options.TokenFile,
	}, res)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	defer client.CloseIdleConnections()

	healthCtx, cancelHealth := context.WithTimeout(ctx, attachHealthTimeout)
	_, healthErr := client.Health(healthCtx)
	cancelHealth()
	if healthErr != nil {
		return localapi.SessionDeleteResult{}, model.WrapErrorf(model.CodeUnavailable,
			"app.session.delete_online", healthErr,
			"no running Shelton runtime at %s; stop `shelton serve` and delete offline without --online, or start serve",
			endpoint)
	}

	requestCtx, cancel := context.WithTimeout(ctx, sessionDeleteOnlineTimeout)
	defer cancel()
	result, err := client.DeleteSession(requestCtx, key, localapi.SessionDeleteRequest{
		Confirm: confirm,
		DryRun:  dryRun,
	})
	if err != nil {
		code := model.CodeUnavailable
		var apiErr *localapi.APIError
		if errors.As(err, &apiErr) && apiErr.Code != "" {
			code = model.ErrorCode(apiErr.Code)
		}
		return localapi.SessionDeleteResult{}, model.WrapErrorf(code,
			"app.session.delete_online", err, "delete session %q through %s", key, endpoint)
	}
	return result, nil
}

// resolveOnlineDeleteKey turns a session id or binding key into the key the
// runtime endpoint addresses. A valid key is used as-is; anything else is
// looked up read-only, which also works while serve is running.
func resolveOnlineDeleteKey(ctx context.Context, options SessionDeleteOnlineOptions,
	identifier string,
) (string, error) {
	if err := session.ValidateKey(identifier); err == nil {
		return identifier, nil
	}
	detail, err := SessionShowCLI(ctx, options.SessionCLIOptions, identifier)
	if err != nil {
		return "", err
	}
	keys := append([]string(nil), detail.Session.SessionKeys...)
	if len(keys) == 0 {
		for _, binding := range detail.Bindings {
			keys = append(keys, binding.SessionKey)
		}
	}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if err := session.ValidateKey(key); err != nil {
			continue
		}
		return key, nil
	}
	return "", model.NewError(model.CodeConflict, "app.session.delete_online",
		fmt.Sprintf("session %q has no usable binding key; stop `shelton serve` and delete offline with --conversation %s",
			identifier, detail.Conversation.ID))
}

// runtimeQueueStore binds one resident session's queue to the durable store.
type runtimeQueueStore struct {
	store          *sqlite.Store
	key            string
	conversationID string
	source         string
	metrics        *metricsHistograms
	mu             sync.Mutex
	enqueued       map[string]time.Time
}

func newRuntimeQueueStore(store *sqlite.Store, key, conversationID string, metrics *metricsHistograms) *runtimeQueueStore {
	return &runtimeQueueStore{
		store: store, key: key, conversationID: conversationID, source: kernel.QueueSourceFor(key),
		metrics: metrics, enqueued: make(map[string]time.Time),
	}
}

func (q *runtimeQueueStore) Enqueue(ctx context.Context, text string, attachments []model.ContentPart) (string, error) {
	id, err := kernel.NewID("q")
	if err != nil {
		return "", err
	}
	message := model.SessionQueueMessage{
		ID: id, SessionKey: q.key, ConversationID: q.conversationID,
		Text: text, Attachments: append([]model.ContentPart(nil), attachments...),
		Source: q.source, State: model.SessionQueueQueued, Priority: 50,
		CreatedAt: time.Now().UTC(),
	}
	if err := q.store.EnqueueSessionMessageLimited(ctx, message, 16); err != nil {
		return "", err
	}
	q.mu.Lock()
	q.enqueued[id] = message.CreatedAt
	q.mu.Unlock()
	return id, nil
}

func (q *runtimeQueueStore) Claim(ctx context.Context, id string) error {
	if err := q.store.ClaimSessionMessage(ctx, id); err != nil {
		return err
	}
	q.mu.Lock()
	createdAt, ok := q.enqueued[id]
	delete(q.enqueued, id)
	q.mu.Unlock()
	if ok && q.metrics != nil {
		wait := time.Since(createdAt)
		if wait < 0 {
			wait = 0
		}
		q.metrics.ObserveQueueWait(q.source, wait)
	}
	return nil
}

func (q *runtimeQueueStore) Finish(ctx context.Context, id string, state model.SessionQueueState,
	errorCode, errorSummary string,
) error {
	return q.store.FinishSessionMessage(ctx, id, state, errorCode, errorSummary)
}
