package app

import (
	"shelton/internal/app/localplane"
	"context"
	"fmt"
	"io"
	"log/slog"
	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/app/agentops"
	"shelton/internal/app/kernel"
	"shelton/internal/app/sessiontitles"
	"shelton/internal/approval"
	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/cron"
	"shelton/internal/curator"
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
	"strings"
	"sync"
	"sync/atomic"
	"time"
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
	sessionReapInterval = time.Minute
)

// Runtime is the resident Shelton runtime: one process per profile that owns
// SQLite, the agent runners, session actors, approvals and the local API's
// dependencies. Frontends must use the local API instead of opening the
// database directly (design.md §2.2).
type Runtime struct {
	settingsStore   *kernel.SettingsStore
	paths           config.Paths
	logger          *slog.Logger
	store           *sqlite.Store
	sessionResolver *kernel.SessionResolver
	eventStableIDs  sync.Map
	router          *provider.Router
	// attachments stores user-provided images and text files behind opaque
	// att_<sha256> references; messages never contain binary payloads.
	attachments *attachment.Store
	// toolSet is the frozen tool snapshot shared by every session runner that
	// uses the default workspace.
	toolSet   *tool.Set
	snapshots *agentops.SnapshotService
	leveler   *observability.DynamicLeveler
	memories  *memorystore.Manager
	skills    *skillstore.Manager
	tools     *agentops.ChatTools
	mcp       *mcpclient.Manager
	// workspaces enforces the per-session workspace allowlist. Sessions bound
	// to a non-default workspace get their own tool stack (environment,
	// checkpoints, process manager and registry) while sharing the
	// process-wide MCP manager.
	workspaces       *agentops.WorkspacePolicy
	defaultWorkspace string
	workspaceMu      sync.Mutex
	workspaceStacks  map[string]*workspaceStack
	// audit persists tool/approval audit rows and the daily JSONL log.
	audit *auditSink
	// cronService backs the cronjob tool; cronApprovals is the headless broker
	// used by command tools inside cron runs.
	cronService   *cron.Service
	cronApprovals *approval.Broker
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
	lock             *profileLock
	logClose         io.Closer
	version          string

	approvals      *approval.Broker
	approvalEvents *approvalEventRouter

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

	mu       sync.Mutex
	sessions map[string]*runtimeSession
	// deleting marks keys whose conversation cascade is in flight. It blocks
	// actor creation/submission and turns other operations into
	// SESSION_DELETING until the delete commits or rolls back.
	deleting map[string]struct{}
	closed   bool
	// Session LRU cache. lastUsed is protected by mu; the counters are
	// observability only and contain no session keys.
	sessionCacheSize     int
	sessionIdleTimeout   time.Duration
	sessionEvictions     uint64
	sessionOverCapWarned bool
	reaperStop           chan struct{}
	reaperDone           chan struct{}
	reaperOnce           sync.Once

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

	approvalRouter := newApprovalEventRouter(logger)
	mode := approval.Mode(strings.ToLower(strings.TrimSpace(cfg.Approvals.Mode)))
	if mode == "" {
		mode = approval.ModeManual
	}
	approvals, err := approval.New(approval.Options{
		Mode:              mode,
		Timeout:           time.Duration(cfg.Approvals.TimeoutSeconds) * time.Second,
		Allowlist:         cfg.Approvals.CommandAllowlist,
		Policy:            localplane.ApprovalPolicyRules(cfg),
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
	composed, err := agentops.NewChatTools(ctx, cfg, res.Paths, memories, approvals, cronService, store,
		res.Env, options.Version, logger, agentops.ChatToolsConfig{Workspace: workspaces.Default()})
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

	backgroundCtx, backgroundCancel := context.WithCancel(context.Background())
	runtime := &Runtime{
		attachments:        attachmentStore,
		backgroundCtx:      backgroundCtx,
		backgroundCancel:   backgroundCancel,
		paths:              res.Paths,
		logger:             logger,
		store:              store,
		sessionResolver:    kernel.NewSessionResolver(kernelStoreAdapter{Store: store}),
		router:             router,
		toolSet:            availableTools,
		leveler:            leveler,
		snapshots:          agentops.NewSnapshotService(8),
		memories:           memories,
		skills:             skills,
		tools:              composed,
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
		workspaceStacks:    make(map[string]*workspaceStack),
		lock:               lock,
		logClose:           logClose,
		version:            options.Version,
		approvals:          approvals,
		approvalEvents:     approvalRouter,
		curator:            curatorService,
		curatorReviewDelay: options.CuratorReviewDelay,
		curatorWake:        make(chan struct{}, 1),
		curatorDone:        make(chan struct{}),
		sessions:           make(map[string]*runtimeSession),
		deleting:           make(map[string]struct{}),
		sessionCacheSize:   kernel.EffectiveSessionCacheSize(cfg.Server.SessionCacheSize),
		sessionIdleTimeout: kernel.EffectiveSessionIdleTimeout(cfg.Server.SessionIdleTimeoutSeconds),
	}
	now := time.Now().UTC()
	runtime.settingsStore = kernel.NewSettingsStore(&kernel.Settings{Config: cfg, Env: res.Env, Revision: 1, StartedAt: now, LoadedAt: now})
	if err := runtime.snapshots.ConfigureMeta(ctx, store, 1, now); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime.snapshot_meta", err)
	}
	runtime.titles = sessiontitles.New(sessiontitles.Options{
		Store:      store,
		Target:     titleTarget,
		Logger:     logger,
		Budgets:    budgetCounters,
		CostCapUSD: cfg.Agent.MaxCostPerSessionUSD,
	})
	runtime.startCuratorReviewer()
	runtime.startSessionReaper()
	if err := runtime.recoverSessionQueue(ctx); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime.queue", err)
	}
	ok = true
	if _, err := runtime.publishToolSnapshot(runtime.defaultWorkspace, composed, availableTools); err != nil {
		return nil, err
	}
	return runtime, nil
}

// Config returns the effective configuration. Callers must not mutate it.
func (r *Runtime) Config() *config.Config {
	cfg := r.config()
	if cfg == nil {
		return nil
	}
	return cfg.Clone()
}

func (r *Runtime) settings() *kernel.Settings {
	if r == nil || r.settingsStore == nil {
		return nil
	}
	return r.settingsStore.Current()
}

func (r *Runtime) publishSettings(settings *kernel.Settings) {
	if r == nil || r.settingsStore == nil {
		return
	}
	r.settingsStore.Publish(settings)
}

func (r *Runtime) config() *config.Config {
	if settings := r.settings(); settings != nil {
		return settings.Config
	}
	return nil
}

// Paths returns the resolved profile paths.
func (r *Runtime) Paths() config.Paths { return r.paths }

// Logger returns the runtime logger.
func (r *Runtime) Logger() *slog.Logger { return r.logger }

// Close stops every session actor, closes tools and the store, and releases
// the profile lock. It is idempotent.
func (r *Runtime) Close() error {
	var closeErr error
	r.closeOnce.Do(func() {
		// Stop the LRU reaper before marking the runtime closed so it cannot
		// evict a session concurrently with shutdown.
		r.stopSessionReaper()
		r.mu.Lock()
		r.closed = true
		sessions := make([]*runtimeSession, 0, len(r.sessions))
		for _, managed := range r.sessions {
			sessions = append(sessions, managed)
		}
		r.sessions = make(map[string]*runtimeSession)
		r.mu.Unlock()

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
		for _, managed := range sessions {
			if err := managed.close(ctx); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		if r.subagents != nil {
			if err := r.subagents.Close(ctx); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		r.closeWorkspaceStacks()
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

		if r.tools != nil {
			r.tools.Close()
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
type runtimeSession struct {
	runtime        *Runtime
	key            string
	conversationID string
	modelSpec      string
	runner         *agent.Runner
	actor          *session.Actor
	events         *agentevent.Bus
	watchDone      chan struct{}
	// workspace is the canonical directory this session's tools run in.
	// stack is the matching tool stack and is released on close.
	workspace string
	stack     *workspaceStack

	mu         sync.Mutex
	sessionIDs map[string]struct{}
	current    string
	closed     bool
	// lifecycle serialises runner mutations (/model, /skills reload) against
	// turn submissions. switching is read by Submit without blocking so a
	// submission during a switch gets a conflict instead of queueing on the
	// old runner.
	lifecycle sync.RWMutex
	switching atomic.Bool
	// lastUsed is the LRU timestamp. It is protected by Runtime.mu, not s.mu.
	lastUsed time.Time
	// backgroundCompacting prevents overlapping post-turn compaction attempts
	// for the same session key.
	backgroundCompacting atomic.Bool
	// lastTurn* is the most recent terminal turn observed for /budget. It is
	// protected by s.mu and never contains message text.
	lastTurnStatus string
	lastTurnUsage  model.Usage
	lastTurnAt     time.Time
	toolVersion    uint64
	toolsStale     bool
}

const backgroundCompactionTimeout = 5 * time.Minute

func (s *sessionEventSink) Emit(ctx context.Context, event model.Event) {
	if s.runtime != nil {
		s.runtime.stampStableEventID(&event)
	}
	if s.observe != nil && event.SessionID != "" {
		s.observe(event.SessionID)
	}
	if s.onEvent != nil {
		s.onEvent(event)
	}
	s.bus.Emit(ctx, event)
}

func newApprovalEventRouter(logger *slog.Logger) *approvalEventRouter {
	return &approvalEventRouter{
		logger:     logger,
		bySession:  make(map[string]*agentevent.Bus),
		byApproval: make(map[string]*agentevent.Bus),
		all:        make(map[*agentevent.Bus]struct{}),
	}
}

func (r *approvalEventRouter) register(sessionID string, bus *agentevent.Bus) {
	if sessionID == "" || bus == nil {
		return
	}
	r.mu.Lock()
	r.bySession[sessionID] = bus
	r.all[bus] = struct{}{}
	r.mu.Unlock()
}

func (r *approvalEventRouter) unregister(sessionIDs map[string]struct{}, bus *agentevent.Bus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range sessionIDs {
		if r.bySession[id] == bus {
			delete(r.bySession, id)
		}
	}
	delete(r.all, bus)
	for id, target := range r.byApproval {
		if target == bus {
			delete(r.byApproval, id)
		}
	}
}

// Emit implements approval.EventSink.
func (r *approvalEventRouter) Emit(ctx context.Context, event model.Event) {
	approvalID := approvalIDFromEvent(event)
	switch event.Type {
	case model.EventApprovalRequested:
		r.mu.Lock()
		bus := r.bySession[event.SessionID]
		if approvalID != "" {
			if bus != nil {
				r.byApproval[approvalID] = bus
			} else {
				delete(r.byApproval, approvalID)
			}
		}
		buses := r.targetsLocked(bus)
		r.mu.Unlock()
		emitToAll(ctx, buses, event)
	case model.EventApprovalResolved:
		r.mu.Lock()
		bus := r.byApproval[approvalID]
		delete(r.byApproval, approvalID)
		buses := r.targetsLocked(bus)
		r.mu.Unlock()
		emitToAll(ctx, buses, event)
	default:
		r.mu.Lock()
		buses := r.targetsLocked(nil)
		r.mu.Unlock()
		emitToAll(ctx, buses, event)
	}
}

// targetsLocked returns the preferred bus when known, otherwise every
// registered bus. Approval events carry no secrets beyond the pending command;
// an unroutable event is delivered rather than dropped.
func (r *approvalEventRouter) targetsLocked(preferred *agentevent.Bus) []*agentevent.Bus {
	if preferred != nil {
		return []*agentevent.Bus{preferred}
	}
	buses := make([]*agentevent.Bus, 0, len(r.all))
	for bus := range r.all {
		buses = append(buses, bus)
	}
	return buses
}

type kernelStoreAdapter struct{ *sqlite.Store }

func (a kernelStoreAdapter) Binding(ctx context.Context, key string) (kernel.Binding, error) {
	binding, err := a.Store.Binding(ctx, key)
	if err != nil {
		return kernel.Binding{}, err
	}
	return kernel.Binding{SessionKey: binding.SessionKey, ConversationID: binding.ConversationID,
		ActiveSessionID: binding.ActiveSessionID, UserID: binding.UserID,
		UpdatedAt: binding.UpdatedAt}, nil
}
