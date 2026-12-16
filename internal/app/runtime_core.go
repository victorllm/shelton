package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/app/agentops"
	"shelton/internal/app/kernel"
	"shelton/internal/app/localplane"
	"shelton/internal/app/ops"
	"shelton/internal/app/sessiontitles"
	"shelton/internal/approval"
	"shelton/internal/attachment"
	"shelton/internal/config"
	"shelton/internal/contract"
	"shelton/internal/cron"
	"shelton/internal/curator"
	"shelton/internal/dashboard"
	"shelton/internal/gateway"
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
	if err := runtime.recoverTurnDeliveries(ctx); err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.runtime.delivery", err)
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

func (r *Runtime) sessionLimitLocked() int {
	if r.sessionCacheSize <= 0 {
		return kernel.DefaultSessionCacheSize
	}
	return r.sessionCacheSize
}
func (r *Runtime) sessionIdleLocked() time.Duration {
	if r.sessionIdleTimeout <= 0 {
		return kernel.DefaultSessionIdleTimeout
	}
	return r.sessionIdleTimeout
}

// startSessionReaper runs the idle scan once a minute. Capacity enforcement is
// synchronous in session(); the reaper only handles time-based eviction.
func (r *Runtime) startSessionReaper() {
	if r.sessionIdleTimeout <= 0 {
		return
	}
	r.reaperStop = make(chan struct{})
	r.reaperDone = make(chan struct{})
	go func() {
		defer close(r.reaperDone)
		ticker := time.NewTicker(sessionReapInterval)
		defer ticker.Stop()
		for {
			select {
			case <-r.reaperStop:
				return
			case now := <-ticker.C:
				r.evictIdleSessions(now.UTC())
			}
		}
	}()
}

func (r *Runtime) stopSessionReaper() {
	if r.reaperStop == nil {
		return
	}
	r.reaperOnce.Do(func() {
		close(r.reaperStop)
		if r.reaperDone != nil {
			<-r.reaperDone
		}
	})
}

// sessionStats returns cache counters for /healthz. It never exposes keys.
func (r *Runtime) sessionStats() kernel.SessionCacheStats {
	if r == nil {
		return kernel.SessionCacheStats{Limit: kernel.DefaultSessionCacheSize}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	limit := r.sessionLimitLocked()
	active := len(r.sessions)
	return kernel.SessionCacheStats{
		Active:    active,
		Limit:     limit,
		Evictions: r.sessionEvictions,
		OverCap:   active > limit,
	}
}

// touchLocked refreshes a resident session's LRU position. Caller holds r.mu.
func (r *Runtime) touchLocked(managed *runtimeSession) {
	if managed != nil {
		managed.lastUsed = time.Now()
	}
}

// enforceSessionCap evicts the oldest unprotected idle sessions until the
// cache is at or below its soft cap. It never blocks a new session: if every
// older session is protected the excess is retained and reported.
func (r *Runtime) enforceSessionCap() {
	r.enforceSessionCapExcept("")
}

// enforceSessionCapExcept is enforceSessionCap for a caller that is about to
// use one session. That session is never evicted by its own acquire: otherwise
// a create at capacity could close the actor before handing it to the caller.
func (r *Runtime) enforceSessionCapExcept(key string) {
	r.mu.Lock()
	limit := r.sessionLimitLocked()
	if r.closed || r.sessions == nil || len(r.sessions) <= limit {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.evictSessions(time.Now().UTC(), false, key)
}

func (r *Runtime) evictIdleSessions(now time.Time) int {
	return r.evictSessions(now, true, "")
}

type sessionCandidate struct {
	key      string
	managed  *runtimeSession
	lastUsed time.Time
}

// evictSessions scans candidates, removes eligible entries and begins closing
// them under r.mu, then performs the actual close outside the lock. A session
// is eligible only when it is idle, has no queued messages, no live event
// subscriber, no pending approval and no unfinished subagent batch.
func (r *Runtime) evictSessions(now time.Time, idleOnly bool, excludeKey string) int {
	var closing []*runtimeSession
	var warn bool
	var active, limit int
	var evictions uint64

	r.mu.Lock()
	if r.closed || r.sessions == nil {
		r.mu.Unlock()
		return 0
	}
	limit = r.sessionLimitLocked()
	timeout := r.sessionIdleLocked()
	candidates := make([]sessionCandidate, 0, len(r.sessions))
	for key, managed := range r.sessions {
		candidates = append(candidates, sessionCandidate{key: key, managed: managed, lastUsed: managed.lastUsed})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].lastUsed.Equal(candidates[j].lastUsed) {
			return candidates[i].key < candidates[j].key
		}
		return candidates[i].lastUsed.Before(candidates[j].lastUsed)
	})
	pending := r.pendingApprovalSessionIDsLocked()
	for _, candidate := range candidates {
		if candidate.key == excludeKey {
			continue
		}
		if idleOnly && now.Sub(candidate.lastUsed) < timeout {
			continue
		}
		if !r.evictableLocked(candidate.managed, pending) {
			continue
		}
		if r.sessions[candidate.key] != candidate.managed {
			continue
		}
		delete(r.sessions, candidate.key)
		candidate.managed.beginClose()
		r.sessionEvictions++
		closing = append(closing, candidate.managed)
		if !idleOnly && len(r.sessions) <= limit {
			break
		}
	}
	active = len(r.sessions)
	evictions = r.sessionEvictions
	over := active > limit
	if over && !r.sessionOverCapWarned {
		warn = true
		r.sessionOverCapWarned = true
	}
	if !over {
		r.sessionOverCapWarned = false
	}
	r.mu.Unlock()

	if len(closing) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), runtimeShutdownTimeout)
		defer cancel()
		for _, managed := range closing {
			if err := managed.close(ctx); err != nil {
				r.logger.Warn("close evicted session",
					observability.Component("app.runtime"),
					observability.SessionID(managed.currentSessionID()),
					observability.Err(err))
			}
		}
	}
	if warn {
		r.logger.Warn("session cache is over its soft cap",
			observability.Component("app.runtime"),
			slog.Int("active_sessions", active),
			slog.Int("session_cache_size", limit),
			slog.Uint64("evictions", evictions))
	}
	return len(closing)
}

// pendingApprovalSessionIDsLocked snapshots the session segments with an
// unresolved approval. Caller holds r.mu.
func (r *Runtime) pendingApprovalSessionIDsLocked() map[string]struct{} {
	if r.approvals == nil {
		return nil
	}
	pending := r.approvals.Pending()
	if len(pending) == 0 {
		return nil
	}
	ids := make(map[string]struct{}, len(pending))
	for _, request := range pending {
		if request.SessionID != "" {
			ids[request.SessionID] = struct{}{}
		}
	}
	return ids
}

// evictableLocked applies the protection rules from design.md §27.6. Caller
// holds r.mu.
func (r *Runtime) evictableLocked(managed *runtimeSession, pending map[string]struct{}) bool {
	if managed == nil || managed.actor == nil {
		return false
	}
	if managed.actor.State() != session.StateIdle || managed.actor.Pending() != 0 {
		return false
	}
	if managed.events != nil && managed.events.SubscriberCount() != 0 {
		return false
	}
	if managed.hasAnySessionID(pending) {
		return false
	}
	if r.subagents != nil && r.subagents.HasUnfinishedForParent(managed.conversationID) {
		return false
	}
	return true
}

// touchApprovalSession keeps the owner of a pending approval resident while a
// frontend resolves it. ResolveApproval only receives the approval id, so the
// session segment is recovered from the broker's pending snapshot.
func (r *Runtime) touchApprovalSession(id string) {
	if r == nil || r.approvals == nil || id == "" {
		return
	}
	var sessionID string
	for _, request := range r.approvals.Pending() {
		if request.ID == id {
			sessionID = request.SessionID
			break
		}
	}
	if sessionID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, managed := range r.sessions {
		if managed.hasSessionID(sessionID) {
			r.touchLocked(managed)
			return
		}
	}
}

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
	if !managed.backgroundCompacting.CompareAndSwap(false, true) {
		return
	}
	r.backgroundMu.Lock()
	if r.backgroundClosed || r.backgroundCtx == nil {
		r.backgroundMu.Unlock()
		managed.backgroundCompacting.Store(false)
		return
	}
	r.backgroundWG.Add(1)
	r.backgroundMu.Unlock()
	go func() {
		defer managed.backgroundCompacting.Store(false)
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
	if managed.isClosed() || r.lookupSession(managed.key) != managed {
		return
	}
	sessionID := managed.currentSessionID()
	if sessionID == "" {
		return
	}
	if managed.switching.Load() {
		return
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if managed.isClosed() || r.lookupSession(managed.key) != managed {
		return
	}
	// The actor publishes the turn outcome just before its run loop flips back
	// to idle. Give that hand-off a short bounded window; a new turn keeps the
	// actor busy and wins.
	idleDeadline := time.Now().Add(time.Second)
	for managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 {
		if time.Now().After(idleDeadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	should, estimate, err := managed.runner.ShouldCompactAt(ctx, sessionID, r.config().Context.GatewayThreshold)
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
	result, err := managed.actor.CompactWithReason(ctx, "background")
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
		managed.adopt(result.SessionID, true)
	}
	r.logger.Info("background compaction completed",
		observability.Component("app.runtime"),
		observability.SessionID(result.SessionID),
		slog.Int("estimated_tokens", estimate.EstimatedTokens),
		slog.Bool("compressed", result.Compressed))
}

// sessionEventSink forwards runner events to the session bus and records any
// new segment ids for approval routing.
type sessionEventSink struct {
	bus     *agentevent.Bus
	runtime *Runtime
	observe func(string)
	onEvent func(model.Event)
}

// approvalEventRouter routes process-wide approval events to the event bus of
// the session that owns them. Bucket events are emitted without a session id,
// so the router remembers which bus saw the matching request.
type approvalEventRouter struct {
	logger *slog.Logger

	mu         sync.Mutex
	bySession  map[string]*agentevent.Bus
	byApproval map[string]*agentevent.Bus
	all        map[*agentevent.Bus]struct{}
}

func (r *Runtime) stampStableEventID(event *model.Event) {
	if r == nil || event == nil || (event.SessionID == "" && event.ConversationID == "") || event.StableSessionID != "" {
		return
	}
	key := event.SessionID + "\x00" + event.ConversationID
	if value, ok := r.eventStableIDs.Load(key); ok {
		event.StableSessionID, _ = value.(string)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	id, err := r.sessionStableEventID(ctx, event.SessionID, event.ConversationID)
	if err != nil || id == "" {
		return
	}
	r.eventStableIDs.Store(key, id)
	event.StableSessionID = id
}

func emitToAll(ctx context.Context, buses []*agentevent.Bus, event model.Event) {
	for _, bus := range buses {
		bus.Emit(ctx, event)
	}
}

func approvalIDFromEvent(event model.Event) string {
	if len(event.Data) == 0 {
		return ""
	}
	var payload struct {
		ApprovalID string `json:"approval_id"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return ""
	}
	return payload.ApprovalID
}

// OpenSession implements localapi.Runtime. It creates or reopens key with the
// requested workspace and returns the resulting status. A session's workspace
// is fixed once its conversation exists; reopening with a different workspace
// returns a conflict instead of silently moving the session.
func (r *Runtime) OpenSession(ctx context.Context, key, workspace string) (localapi.SessionStatus, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return localapi.SessionStatus{}, err
	}
	// An empty request means "use the workspace saved with the session". Only
	// an explicit request is resolved and compared; resolving empty to the
	// default here would conflict with persisted non-default workspaces.
	requested := strings.TrimSpace(workspace)
	resolved := ""
	if requested != "" {
		var err error
		resolved, err = r.workspaces.Resolve(requested)
		if err != nil {
			return localapi.SessionStatus{}, err
		}
	}

	r.createMu.Lock()
	if r.sessionDeleting(key) {
		r.createMu.Unlock()
		return localapi.SessionStatus{}, sessionDeletingError()
	}
	if managed := r.lookupSession(key); managed != nil {
		if resolved != "" && !agentops.SameWorkspace(managed.workspace, resolved) {
			r.createMu.Unlock()
			return localapi.SessionStatus{}, model.NewError(model.CodeConflict,
				"app.runtime.workspace", "the session is already bound to a different workspace")
		}
		r.createMu.Unlock()
		return r.SessionStatus(ctx, key)
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		r.createMu.Unlock()
		return localapi.SessionStatus{}, model.NewError(model.CodeConflict,
			"app.runtime.open_session", "runtime is shutting down")
	}

	managed, err := r.openManagedSessionFor(ctx, key, resolved)
	if err != nil {
		r.createMu.Unlock()
		return localapi.SessionStatus{}, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.createMu.Unlock()
		_ = managed.close(context.Background())
		return localapi.SessionStatus{}, model.NewError(model.CodeConflict,
			"app.runtime.open_session", "runtime is shutting down")
	}
	managed.lastUsed = time.Now()
	r.sessions[key] = managed
	r.mu.Unlock()
	r.createMu.Unlock()
	r.enforceSessionCapExcept(key)
	return r.SessionStatus(ctx, key)
}

// SessionExists implements localapi.Runtime. It only reads the persisted
// binding: an unknown key returns false and no conversation is created.
func (r *Runtime) SessionExists(ctx context.Context, key string) (bool, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return false, err
	}
	if _, err := r.store.Binding(ctx, key); err != nil {
		if model.IsCode(err, model.CodeNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ResolveSession implements localapi.Runtime. It follows compression to the
// conversation's active segment and never creates a session, actor or binding.
func (r *Runtime) ResolveSession(ctx context.Context, identifier string) (localapi.SessionResolve, error) {
	if err := ctx.Err(); err != nil {
		return localapi.SessionResolve{}, model.WrapError(model.CodeCanceled,
			"app.runtime.resolve_session", err)
	}
	resolved, err := r.store.ResolveActiveSession(ctx, identifier)
	if err != nil {
		return localapi.SessionResolve{}, err
	}
	return localapi.SessionResolve{
		SessionID:  resolved.StableSessionID,
		SessionKey: resolved.SessionKey,
		Source:     string(resolved.Source),
		Status:     string(resolved.Status),
		Active:     resolved.Active,
	}, nil
}

// publicSessionID resolves the stable session id bound to key. It is read-only
// and returns "" when the key has no persisted binding yet.
func (r *Runtime) publicSessionID(ctx context.Context, key string) string {
	publicID, err := r.store.PublicSessionID(ctx, key)
	if err != nil {
		return ""
	}
	return publicID
}

// Interrupt implements localapi.Runtime.
func (r *Runtime) Interrupt(ctx context.Context, key string) (bool, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return false, err
	}
	interrupted := managed.actor.Interrupt()
	if interrupted && r.subagents != nil {
		r.subagents.CancelParent(managed.conversationID)
	}
	return interrupted, nil
}

// NewSession implements localapi.Runtime. Any running turn for the key is
// canceled and the key is rebound to a fresh conversation.
func (r *Runtime) NewSession(ctx context.Context, key string) (string, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return "", err
	}

	r.createMu.Lock()
	defer r.createMu.Unlock()

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return "", model.NewError(model.CodeConflict, "app.runtime.new_session", "runtime is shutting down")
	}
	if _, deleting := r.deleting[key]; deleting {
		r.mu.Unlock()
		return "", sessionDeletingError()
	}
	old := r.sessions[key]
	delete(r.sessions, key)
	r.mu.Unlock()
	if _, err := r.store.CancelQueuedSessionMessages(ctx, key, "session_new"); err != nil {
		r.logger.Warn("cancel queued messages for /new failed",
			observability.Component("app.runtime"),
			observability.Err(err))
	}
	if old != nil {
		old.beginClose()
		if r.subagents != nil {
			r.subagents.CancelParent(old.conversationID)
		}
	}

	// A new conversation stays in the workspace the key was already using.
	// Without this, `/new` (and ACP session/new on an existing key) would
	// silently move the session back to the default directory.
	workspace := r.defaultWorkspace
	if old != nil {
		workspace = old.workspace
	} else if binding, bindingErr := r.store.Binding(ctx, key); bindingErr == nil {
		resolved, resolveErr := r.workspaceForConversation(ctx, binding.ConversationID)
		if resolveErr != nil {
			return "", resolveErr
		}
		workspace = resolved
	} else if !model.IsCode(bindingErr, model.CodeNotFound) {
		return "", bindingErr
	}

	now := time.Now().UTC()
	conversationID, sessionID, err := r.createConversation(ctx, r.config().Model.Default, now, "", workspace)
	if err != nil {
		return "", err
	}
	if err := r.store.BindSession(ctx, sqlite.Binding{
		SessionKey:      key,
		ConversationID:  conversationID,
		ActiveSessionID: sessionID,
		UpdatedAt:       now,
	}); err != nil {
		return "", err
	}
	managed, err := r.newRuntimeSession(ctx, key, conversationID, sessionID, r.config().Model.Default, workspace)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.sessions[key] = managed
	r.mu.Unlock()

	if old != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), runtimeShutdownTimeout)
		defer cancel()
		if err := old.close(closeCtx); err != nil {
			r.logger.Warn("close previous session",
				observability.Component("app.runtime"),
				observability.SessionID(old.currentSessionID()),
				observability.Err(err))
		}
	}
	r.enforceSessionCapExcept(key)
	return sessionID, nil
}

// Messages implements localapi.Runtime.
func (r *Runtime) Messages(ctx context.Context, key string, limit int) (localapi.Messages, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return localapi.Messages{}, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	sessionID := managed.actor.SessionID()
	history, err := r.store.Messages(ctx, sessionID)
	if err != nil {
		return localapi.Messages{}, err
	}
	displayable := make([]model.Message, 0, len(history))
	for _, message := range history {
		if message.Role == model.RoleUser || message.Role == model.RoleAssistant {
			displayable = append(displayable, message)
		}
	}
	if len(displayable) > limit {
		displayable = displayable[len(displayable)-limit:]
	}
	messages := make([]localapi.Message, 0, len(displayable))
	for _, message := range displayable {
		messages = append(messages, localapi.Message{
			ID:           message.ID,
			Role:         string(message.Role),
			Text:         message.Text(),
			HasToolCalls: message.HasToolCalls(),
			CreatedAt:    message.CreatedAt,
		})
	}
	publicID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return localapi.Messages{}, err
	}
	return localapi.Messages{Key: managed.key, SessionID: publicID, Messages: messages}, nil
}

// lookupSession returns the already-open managed session for key without
// creating one. It is used for read-only policy checks, where creating a
// session as a side effect would be wrong. A successful lookup refreshes the
// LRU position because command and approval gates use this path.
func (r *Runtime) lookupSession(key string) *runtimeSession {
	key = strings.TrimSpace(key)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		return nil
	}
	managed := r.sessions[key]
	r.touchLocked(managed)
	return managed
}

// session returns the managed session for key, creating it on first use.
func (r *Runtime) session(ctx context.Context, key string) (*runtimeSession, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.session", "runtime is shutting down")
	}
	if _, deleting := r.deleting[key]; deleting {
		r.mu.Unlock()
		return nil, sessionDeletingError()
	}
	if managed := r.sessions[key]; managed != nil {
		r.touchLocked(managed)
		r.mu.Unlock()
		r.enforceSessionCapExcept(key)
		return managed, nil
	}
	r.mu.Unlock()

	r.createMu.Lock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.createMu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.session", "runtime is shutting down")
	}
	if _, deleting := r.deleting[key]; deleting {
		r.mu.Unlock()
		r.createMu.Unlock()
		return nil, sessionDeletingError()
	}
	if managed := r.sessions[key]; managed != nil {
		r.touchLocked(managed)
		r.mu.Unlock()
		r.createMu.Unlock()
		r.enforceSessionCapExcept(key)
		return managed, nil
	}
	r.mu.Unlock()

	managed, err := r.openManagedSession(ctx, key)
	if err != nil {
		r.createMu.Unlock()
		return nil, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.createMu.Unlock()
		_ = managed.close(context.Background())
		return nil, model.NewError(model.CodeConflict, "app.runtime.session", "runtime is shutting down")
	}
	managed.lastUsed = time.Now()
	r.sessions[key] = managed
	r.mu.Unlock()
	r.createMu.Unlock()
	r.enforceSessionCapExcept(key)
	return managed, nil
}

// openManagedSession resolves the key's persisted binding or creates a new
// conversation in the default workspace. Caller must hold createMu.
func (r *Runtime) openManagedSession(ctx context.Context, key string) (*runtimeSession, error) {
	return r.openManagedSessionFor(ctx, key, "")
}

// openManagedSessionFor resolves the key's persisted binding or creates a new
// conversation. requestedWorkspace only applies when a new conversation is
// created; an existing conversation always reopens in its persisted workspace,
// and an explicit request for a different one is a conflict. Caller must hold
// createMu.
func (r *Runtime) openManagedSessionFor(ctx context.Context, key, requestedWorkspace string) (*runtimeSession, error) {
	binding, err := r.store.Binding(ctx, key)
	if err != nil {
		if !model.IsCode(err, model.CodeNotFound) {
			return nil, err
		}
		workspace := strings.TrimSpace(requestedWorkspace)
		if workspace == "" {
			workspace = r.defaultWorkspace
		}
		now := time.Now().UTC()
		conversationID, sessionID, err := r.createConversation(ctx, r.config().Model.Default, now, "", workspace)
		if err != nil {
			return nil, err
		}
		if err := r.store.BindSession(ctx, sqlite.Binding{
			SessionKey:      key,
			ConversationID:  conversationID,
			ActiveSessionID: sessionID,
			UpdatedAt:       now,
		}); err != nil {
			return nil, err
		}
		return r.newRuntimeSession(ctx, key, conversationID, sessionID, r.config().Model.Default, workspace)
	}

	conversation, err := r.store.GetConversation(ctx, binding.ConversationID)
	if err != nil {
		return nil, err
	}
	if conversation.ArchivedAt != nil {
		return nil, model.NewError(model.CodeConflict, "app.runtime.archived_session",
			"conversation is archived; unarchive it before chatting")
	}
	active, err := r.resolveActiveSegment(ctx, binding)
	if err != nil {
		return nil, err
	}
	workspace, err := r.workspaceForConversation(ctx, binding.ConversationID)
	if err != nil {
		return nil, err
	}
	if requested := strings.TrimSpace(requestedWorkspace); requested != "" && !agentops.SameWorkspace(requested, workspace) {
		return nil, model.NewError(model.CodeConflict, "app.runtime.workspace",
			"the session is already bound to a different workspace")
	}
	modelSpec := strings.TrimSpace(active.Model)
	if modelSpec == "" {
		modelSpec = r.config().Model.Default
	}
	return r.newRuntimeSession(ctx, key, binding.ConversationID, active.ID, modelSpec, workspace)
}

// workspaceForConversation returns the canonical workspace persisted with a
// conversation. Legacy conversations without metadata use the default
// workspace. A persisted workspace that no longer resolves (removed directory
// or no longer allowed) fails closed instead of silently falling back.
func (r *Runtime) workspaceForConversation(ctx context.Context, conversationID string) (string, error) {
	conversation, err := r.store.GetConversation(ctx, conversationID)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(conversation.Metadata[model.ConversationMetadataWorkspace])
	if raw == "" {
		return r.defaultWorkspace, nil
	}
	resolved, err := r.workspaces.Resolve(raw)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "app.runtime.workspace", err,
			"persisted workspace %q", raw)
	}
	return resolved, nil
}

// resolveActiveSegment follows a binding whose segment was ended by
// compression, rebinding the key to the conversation's current active child.
func (r *Runtime) resolveActiveSegment(ctx context.Context, binding sqlite.Binding) (model.Session, error) {
	stored, err := r.store.GetSession(ctx, binding.ActiveSessionID)
	if err == nil {
		switch stored.Status {
		case model.SessionActive:
			return stored, nil
		case model.SessionInterrupted:
			// Startup recovery marks crashed turns; reopening keeps the
			// original segment so attach and --resume see its history.
			reactivated, reactivateErr := r.store.ReactivateSession(ctx, stored.ID)
			if reactivateErr != nil {
				return model.Session{}, reactivateErr
			}
			r.logger.Info("reopened interrupted session",
				observability.Component("app.runtime"),
				observability.SessionID(reactivated.ID))
			return reactivated, nil
		}
	}
	if err != nil && !model.IsCode(err, model.CodeNotFound) {
		return model.Session{}, err
	}

	active, activeErr := r.store.ActiveSession(ctx, binding.ConversationID)
	if activeErr == nil {
		if active.ID == binding.ActiveSessionID {
			return active, nil
		}
		if err := r.store.BindSession(ctx, sqlite.Binding{
			SessionKey:      binding.SessionKey,
			ConversationID:  binding.ConversationID,
			ActiveSessionID: active.ID,
			UserID:          binding.UserID,
			UpdatedAt:       time.Now().UTC(),
		}); err != nil {
			return model.Session{}, err
		}
		return active, nil
	}
	if !model.IsCode(activeErr, model.CodeNotFound) {
		return model.Session{}, activeErr
	}

	// The whole conversation is closed but its binding survives. Start a new
	// active segment under the same conversation so history remains linked.
	parentID := binding.ActiveSessionID
	now := time.Now().UTC()
	sessionID, err := newID("sess")
	if err != nil {
		return model.Session{}, err
	}
	created := model.Session{
		ID:              sessionID,
		ConversationID:  binding.ConversationID,
		ParentSessionID: parentID,
		Source:          model.SourceCLI,
		Model:           r.config().Model.Default,
		Status:          model.SessionActive,
		StartedAt:       now,
	}
	if err := r.store.CreateSession(ctx, created); err != nil {
		return model.Session{}, err
	}
	r.audit.SessionStarted(created)
	if err := r.store.BindSession(ctx, sqlite.Binding{
		SessionKey:      binding.SessionKey,
		ConversationID:  binding.ConversationID,
		ActiveSessionID: created.ID,
		UserID:          binding.UserID,
		UpdatedAt:       now,
	}); err != nil {
		return model.Session{}, err
	}
	return created, nil
}

// createConversation creates a CLI conversation and its first active session.
// The resolved workspace is persisted in conversation metadata so a later
// process can reopen the session in the same directory without a migration.
func (r *Runtime) createConversation(ctx context.Context, modelSpec string, now time.Time, parentSessionID, workspace string) (string, string, error) {
	conversationID, err := newID("conv")
	if err != nil {
		return "", "", err
	}
	conversation := model.Conversation{
		ID:        conversationID,
		Kind:      model.ConversationCLI,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if workspace = strings.TrimSpace(workspace); workspace != "" {
		conversation.Metadata = map[string]string{model.ConversationMetadataWorkspace: workspace}
	}
	if err := r.store.CreateConversation(ctx, conversation); err != nil {
		return "", "", err
	}
	sessionID, err := newID("sess")
	if err != nil {
		return "", "", err
	}
	created := model.Session{
		ID:              sessionID,
		ConversationID:  conversationID,
		ParentSessionID: parentSessionID,
		Source:          model.SourceCLI,
		Model:           modelSpec,
		Status:          model.SessionActive,
		StartedAt:       now,
	}
	if err := r.store.CreateSession(ctx, created); err != nil {
		return "", "", err
	}
	r.audit.SessionStarted(created)
	return conversationID, sessionID, nil
}

// newRuntimeSession builds the per-session runner, event bus and actor. The
// session's tools are rooted at workspace; the workspace stack is acquired for
// the lifetime of the session and released by close.
func (r *Runtime) newRuntimeSession(ctx context.Context, key, conversationID, sessionID, modelSpec, workspace string) (*runtimeSession, error) {
	stack, err := r.acquireWorkspaceStack(ctx, workspace)
	if err != nil {
		return nil, err
	}
	events := agentevent.NewBus(agentevent.Options{Buffer: runtimeSessionBuffer})
	toolVersion := uint64(0)
	if snapshot := r.ToolSnapshot(stack.workspace); snapshot != nil {
		toolVersion = snapshot.Version
	}
	managed := &runtimeSession{
		runtime:        r,
		key:            key,
		conversationID: conversationID,
		modelSpec:      modelSpec,
		workspace:      stack.workspace,
		stack:          stack,
		sessionIDs:     map[string]struct{}{sessionID: {}},
		current:        sessionID,
		events:         events,
		watchDone:      make(chan struct{}),
		lastUsed:       time.Now(),
		toolVersion:    toolVersion,
	}
	sink := &sessionEventSink{runtime: r, bus: events, observe: managed.observeEventSession, onEvent: managed.observeTurnEvent}
	runner, err := r.buildRunner(modelSpec, &turnStateSink{
		next:   sink,
		store:  r.store,
		logger: r.logger,
		turns:  r.turnCounters,
	}, stack.workspace, stack.set)
	if err != nil {
		events.Close()
		r.releaseWorkspaceStack(stack)
		return nil, err
	}
	managed.runner = runner
	durableQueue := newRuntimeQueueStore(r.store, key, conversationID, r.metrics)
	queueStore := session.QueueStore(durableQueue)
	actor, err := session.New(session.Options{
		SessionID:        sessionID,
		Key:              key,
		Runner:           runner,
		QueueWhenRunning: r.config().Agent.InterruptBehavior == "queue",
		Logger:           r.logger,
		QueueStore:       queueStore,
	})
	if err != nil {
		events.Close()
		r.releaseWorkspaceStack(stack)
		return nil, model.WrapError(model.CodeInternal, "app.runtime.actor", err)
	}
	if durableQueue != nil {
		queued, listErr := r.store.ListQueuedSessionMessages(ctx, key, 16)
		if listErr != nil {
			_ = actor.Close(context.Background())
			events.Close()
			r.releaseWorkspaceStack(stack)
			return nil, listErr
		}
		restored := make([]session.QueuedSubmission, 0, len(queued))
		for _, message := range queued {
			restored = append(restored, session.QueuedSubmission{
				ID: message.ID, Text: message.Text, Attachments: message.Attachments,
			})
		}
		if err := actor.RestoreQueued(restored); err != nil {
			_ = actor.Close(context.Background())
			events.Close()
			r.releaseWorkspaceStack(stack)
			return nil, model.WrapError(model.CodeInternal, "app.runtime.queue", err)
		}
	}
	managed.actor = actor
	r.approvalEvents.register(sessionID, events)
	go managed.watch()
	return managed, nil
}

func (r *Runtime) buildRunner(modelSpec string, sink agent.EventSink, workspace string, tools *tool.Set) (*agent.Runner, error) {
	target, err := r.router.Resolve(modelSpec)
	if err != nil {
		return nil, err
	}
	summaryTarget, err := factory.AuxiliaryTarget(r.router, r.config().Auxiliary["compression"])
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.runtime.auxiliary", err)
	}
	temperature := r.config().Model.Temperature
	return agent.NewRunner(r.store, target, agent.Options{
		MaxIterations: r.config().Agent.MaxIterations,
		MaxTokens:     r.config().Model.MaxOutputTokens,
		Temperature:   &temperature,
		Logger:        r.logger,
		EventSink:     &agentops.AuditEventSink{Next: sink, Audit: r.audit},
		Workspace:     workspace,
		Home:          r.paths.Home(),
		Memory:        r.memories,
		Skills:        r.skills,
		Notices:       r.subagents,
		Attachments:   attachmentResolver{store: r.attachments},

		ProtectLastN:           r.config().Context.ProtectLastN,
		PreflightThreshold:     r.config().Context.PreflightThreshold,
		MicroCompactChars:      r.config().Context.MicroCompactChars,
		ArtifactsDir:           r.paths.ArtifactsDir(),
		Tools:                  tools,
		ToolAudit:              r.audit,
		SummaryTarget:          summaryTarget,
		MaxTokensPerTurn:       r.config().Agent.MaxTokensPerTurn,
		MaxConversationCostUSD: r.config().Agent.MaxCostPerSessionUSD,
		ConversationUsage:      r.store,
		BudgetCounters:         r.budgetCounters,
		Metrics:                r.metrics,
		MetricsSource:          "runtime",
	})
}

// currentModel returns the model the session's runner is configured with.
func (s *runtimeSession) currentModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modelSpec
}

func (s *runtimeSession) setModel(modelSpec string) {
	s.mu.Lock()
	s.modelSpec = modelSpec
	s.mu.Unlock()
}

// newRunner builds a replacement runner with the given model, same event
// wiring, tools and workspace as the current one. The caller holds the
// lifecycle write lock.
func (s *runtimeSession) newRunner(modelSpec string) (*agent.Runner, error) {
	if s.stack == nil {
		return nil, model.NewError(model.CodeConflict, "app.runtime.model",
			"session tools are no longer available")
	}
	sink := &sessionEventSink{runtime: s.runtime, bus: s.events, observe: s.observeEventSession, onEvent: s.observeTurnEvent}
	return s.runtime.buildRunner(modelSpec, &turnStateSink{
		next:   sink,
		store:  s.runtime.store,
		logger: s.runtime.logger,
		turns:  s.runtime.turnCounters,
	}, s.workspace, s.stack.set)
}

func (s *runtimeSession) watch() {
	defer close(s.watchDone)
	for outcome := range s.actor.Outcomes() {
		if outcome.Turn.SessionID != "" {
			s.adopt(outcome.Turn.SessionID, true)
		}
		if outcome.Err != nil {
			if !model.IsCode(outcome.Err, model.CodeCanceled) {
				s.runtime.logger.Warn("session turn failed",
					observability.Component("app.runtime"),
					observability.SessionID(outcome.Turn.SessionID),
					observability.Err(outcome.Err))
			}
			continue
		}
		s.runtime.noteCuratorActivity(outcome.Turn.SessionID)
		if s.runtime.titles != nil &&
			outcome.Turn.Status == agent.TurnStatusCompleted &&
			strings.TrimSpace(outcome.Turn.Message.Text()) != "" {
			sessionID := outcome.Turn.SessionID
			if sessionID == "" {
				sessionID = s.currentSessionID()
			}
			s.runtime.titles.Schedule(s.conversationID, sessionID, outcome.Turn.TurnID, s.emitTitleEvent)
		}
		if outcome.Turn.Status == agent.TurnStatusCompleted {
			s.runtime.scheduleBackgroundCompact(s)
		}
	}
}

// emitTitleEvent forwards title-generated budget events through the same
// session bus and audit pipeline as turn events.
func (s *runtimeSession) emitTitleEvent(event model.Event) {
	sink := &agentops.AuditEventSink{
		Next:  &sessionEventSink{runtime: s.runtime, bus: s.events, observe: s.observeEventSession},
		Audit: s.runtime.audit,
	}
	sink.Emit(context.Background(), event)
}

// observeTurnEvent retains the latest terminal turn usage and status for
// /budget. It only copies numeric fields and the fixed status enum.
func (s *runtimeSession) observeTurnEvent(event model.Event) {
	if event.Type != model.EventTurnFinished {
		return
	}
	s.mu.Lock()
	s.lastTurnStatus = event.Status
	s.lastTurnAt = event.At
	if event.Usage != nil {
		s.lastTurnUsage = *event.Usage
	}
	s.mu.Unlock()
}

// observeEventSession registers a segment id seen in an event. Compression can
// switch the segment mid-turn; approval events must already be routable before
// the turn outcome arrives.
func (s *runtimeSession) observeEventSession(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if _, known := s.sessionIDs[sessionID]; known {
		s.mu.Unlock()
		return
	}
	s.sessionIDs[sessionID] = struct{}{}
	s.current = sessionID
	s.mu.Unlock()
	s.runtime.approvalEvents.register(sessionID, s.events)
}

// adopt records a completed turn's active segment and rebinds the key when the
// conversation moved to a compressed child.
func (s *runtimeSession) adopt(sessionID string, rebind bool) {
	if sessionID == "" {
		return
	}
	s.observeEventSession(sessionID)
	if !rebind {
		return
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed || !s.isCurrent() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeBindTimeout)
	defer cancel()
	if err := s.runtime.store.BindSession(ctx, sqlite.Binding{
		SessionKey:      s.key,
		ConversationID:  s.conversationID,
		ActiveSessionID: sessionID,
		UpdatedAt:       time.Now().UTC(),
	}); err != nil {
		s.runtime.logger.Warn("refresh session binding",
			observability.Component("app.runtime"),
			observability.SessionID(sessionID),
			observability.Err(err))
	}
}

func (s *runtimeSession) isCurrent() bool {
	s.runtime.mu.Lock()
	defer s.runtime.mu.Unlock()
	return !s.runtime.closed && s.runtime.sessions[s.key] == s
}

func (s *runtimeSession) currentSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// knownSessionIDs returns every segment observed for this session key.
func (s *runtimeSession) knownSessionIDs() map[string]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	known := make(map[string]struct{}, len(s.sessionIDs))
	for id := range s.sessionIDs {
		known[id] = struct{}{}
	}
	return known
}

func (s *runtimeSession) hasSessionID(id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.sessionIDs[id]
	return ok
}

// hasAnySessionID reports whether any of ids belongs to this session key.
func (s *runtimeSession) hasAnySessionID(ids map[string]struct{}) bool {
	if len(ids) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range ids {
		if _, ok := s.sessionIDs[id]; ok {
			return true
		}
	}
	return false
}

func (s *runtimeSession) pendingApprovals(all []approval.Request) []localapi.PendingApproval {
	known := s.knownSessionIDs()
	pending := make([]localapi.PendingApproval, 0, len(all))
	for _, request := range all {
		if _, ok := known[request.SessionID]; !ok {
			continue
		}
		pending = append(pending, localapi.PendingApproval{
			ID:       request.ID,
			ToolName: request.ToolName,
			Command:  request.Command,
		})
	}
	return pending
}

// beginClose prevents binding refreshes from a session being replaced.
func (s *runtimeSession) beginClose() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// isClosed reports whether the session has started closing. Operations that
// already hold a pointer must re-check after taking the lifecycle lock: a
// delete or /new may have replaced the session while they waited.
func (s *runtimeSession) isClosed() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// close stops the actor, then tears down the event bus and approval routes and
// releases the session's workspace stack.
func (s *runtimeSession) close(ctx context.Context) error {
	s.beginClose()
	var closeErr error
	if s.actor != nil {
		if err := s.actor.Close(ctx); err != nil {
			closeErr = err
		}
	}
	s.runtime.approvalEvents.unregister(s.knownSessionIDs(), s.events)
	if s.events != nil {
		s.events.Close()
	}
	select {
	case <-s.watchDone:
	case <-ctx.Done():
	}
	if s.stack != nil && s.stack.tools != nil {
		ids := make([]string, 0)
		for id := range s.knownSessionIDs() {
			ids = append(ids, id)
		}
		if err := s.stack.tools.CloseSessionProcesses(ctx, ids); err != nil {
			s.runtime.logger.Warn("close session background processes",
				observability.Component("app.runtime.session"),
				observability.SessionID(s.key),
				observability.Err(err))
		}
	}
	s.runtime.releaseWorkspaceStack(s.stack)
	s.stack = nil
	return closeErr
}

// Submit implements localapi.Runtime.
func (r *Runtime) Submit(ctx context.Context, key, text string, queue bool) (localapi.Submitted, error) {
	return r.SubmitContent(ctx, key, text, nil, queue)
}

// SubmitContent submits text plus attachment references. Attachments must
// already exist in this profile's attachment store; raw bytes are rejected.
func (r *Runtime) SubmitContent(ctx context.Context, key, text string,
	attachments []model.ContentPart, queue bool,
) (localapi.Submitted, error) {
	submitted, _, err := r.submitContent(ctx, key, text, attachments, queue, "", nil)
	return submitted, err
}

// submitContent is the shared accept path for local and external messages. When
// delivery is non-nil, the durable queue row and TurnDelivery are inserted in
// one transaction before the message is handed to the session actor.
func (r *Runtime) submitContent(ctx context.Context, key, text string,
	attachments []model.ContentPart, queue bool, queueID string, delivery *model.TurnDelivery,
) (localapi.Submitted, string, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return localapi.Submitted{}, "", err
	}
	text = strings.TrimSpace(text)
	if text == "" && len(attachments) == 0 {
		return localapi.Submitted{}, "", model.NewError(model.CodeInvalidInput, "app.runtime.submit",
			"message text is empty")
	}
	if len(attachments) > 0 {
		if r.config() != nil && !r.config().Attachments.Enabled {
			return localapi.Submitted{}, "", model.NewError(model.CodeInvalidInput, "app.runtime.submit",
				"attachments are disabled")
		}
		if len(attachments) > effectiveAttachmentMaxPerMessage(r.config()) {
			return localapi.Submitted{}, "", model.NewError(model.CodeInvalidInput, "app.runtime.submit",
				"too many attachments")
		}
		for index := range attachments {
			part := &attachments[index]
			if strings.TrimSpace(part.Ref) == "" {
				return localapi.Submitted{}, "", model.NewError(model.CodeInvalidInput, "app.runtime.submit",
					"attachments must use a stored attachment reference")
			}
			if err := part.Validate(); err != nil {
				return localapi.Submitted{}, "", model.WrapErrorf(model.CodeInvalidInput,
					"app.runtime.submit", err, "attachment %d", index+1)
			}
		}
	}
	text, err = r.expandSkillCommand(ctx, text)
	if err != nil {
		return localapi.Submitted{}, "", err
	}
	// A model switch or skills reload mutates the runner. Submissions that
	// arrive during the switch are rejected instead of queueing onto the old
	// runner; the reader lock keeps the window race-free.
	if managed.switching.Load() {
		return localapi.Submitted{}, "", model.NewError(model.CodeConflict, "app.runtime.submit",
			"session is switching model or reloading skills; retry")
	}
	if err := r.refreshSessionToolsForTurn(ctx, managed); err != nil {
		return localapi.Submitted{}, "", err
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if err := r.checkSessionOperation("app.runtime.submit", key, managed); err != nil {
		return localapi.Submitted{}, "", err
	}
	if managed.switching.Load() {
		return localapi.Submitted{}, "", model.NewError(model.CodeConflict, "app.runtime.submit",
			"session is switching model or reloading skills; retry")
	}
	publicID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return localapi.Submitted{}, "", err
	}
	settings := r.settings()
	versions := agent.AuditVersions{ConfigRevision: settings.Revision,
		ToolSnapshotVersion: managed.toolVersion, RuntimeStartedAt: settings.StartedAt}
	actorCtx := agent.WithAuditVersions(ctx, versions)

	var submitErr error
	if delivery != nil {
		if delivery.ID == "" {
			delivery.ID, err = newID("gwd")
			if err != nil {
				return localapi.Submitted{}, "", err
			}
		}
		if queueID == "" {
			queueID, err = newID("q")
			if err != nil {
				return localapi.Submitted{}, "", err
			}
		}
		now := time.Now().UTC()
		if delivery.CreatedAt.IsZero() {
			delivery.CreatedAt = now
		}
		delivery.UpdatedAt = now
		delivery.State = model.TurnDeliveryAccepted
		delivery.QueueMessageID = queueID
		delivery.SessionKey = managed.key
		delivery.ConversationID = managed.conversationID
		queueMessage := model.SessionQueueMessage{
			ID: queueID, SessionKey: managed.key, ConversationID: managed.conversationID,
			Text: text, Attachments: append([]model.ContentPart(nil), attachments...),
			Source: queueSourceFor(managed.key), State: model.SessionQueueQueued,
			Priority: 50, CreatedAt: now,
		}
		if err := r.store.AcceptSessionMessageWithDelivery(ctx, queueMessage, *delivery, 16); err != nil {
			return localapi.Submitted{}, "", err
		}
		submitErr = managed.actor.SubmitPreparedContent(actorCtx, queueID, text, attachments)
		if submitErr != nil {
			failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			code := string(model.CodeOf(submitErr))
			summary := submitErr.Error()
			if len([]rune(summary)) > 500 {
				summary = string([]rune(summary)[:500])
			}
			_, _ = r.store.TransitionTurnDelivery(failCtx, delivery.ID, model.TurnDeliveryAccepted,
				model.TurnDeliveryFailed, model.TurnDeliveryUpdate{
					TerminalStatus: "failed", ErrorCode: code, ErrorSummary: summary,
				}, time.Now().UTC())
			cancel()
		}
	} else if queue {
		submitErr = managed.actor.SubmitQueuedContent(actorCtx, text, attachments)
	} else {
		submitErr = managed.actor.SubmitContent(actorCtx, text, attachments)
	}
	if submitErr != nil {
		return localapi.Submitted{}, "", submitErr
	}
	return localapi.Submitted{
		Key:       managed.key,
		SessionID: publicID,
		Queued:    queue,
	}, queueID, nil
}

// expandSkillCommand turns a /<skill> [args] line into the user message that
// carries the skill body. Unknown slash text is submitted unchanged, matching
// the standalone one-shot behavior.
func (r *Runtime) expandSkillCommand(ctx context.Context, text string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "app.runtime.skill", err)
	}
	name, args, ok := splitSlashCommand(text)
	if !ok || r.skills == nil {
		return text, nil
	}
	expanded, found, err := r.skills.Command(name, args)
	if err != nil {
		return "", model.WrapError(model.CodeInternal, "app.runtime.skill", err)
	}
	if !found {
		return text, nil
	}
	return expanded, nil
}

// Subscribe implements localapi.Runtime. A delete in flight rejects the
// subscription; an existing subscriber keeps the delete from starting, so a
// stream never outlives the conversation it is watching.
func (r *Runtime) Subscribe(ctx context.Context, key string) (contract.ModelEventStream, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return nil, err
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if err := r.checkSessionOperation("app.runtime.subscribe", key, managed); err != nil {
		return nil, err
	}
	return managed.events.Subscribe(), nil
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

func mapApprovalError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, approval.ErrUnknownRequest):
		return model.WrapError(model.CodeNotFound, "app.runtime.approval", err)
	case errors.Is(err, approval.ErrAlreadyResolved),
		errors.Is(err, approval.ErrConfirmationPending),
		errors.Is(err, approval.ErrDuplicateRequest):
		return model.WrapError(model.CodeConflict, "app.runtime.approval", err)
	case errors.Is(err, approval.ErrSessionRequired),
		errors.Is(err, approval.ErrInvalidDecision),
		errors.Is(err, approval.ErrInvalidRequest):
		return model.WrapError(model.CodeInvalidInput, "app.runtime.approval", err)
	default:
		return model.WrapError(model.CodeInternal, "app.runtime.approval", err)
	}
}

// SessionStatus implements localapi.Runtime.
func (r *Runtime) SessionStatus(ctx context.Context, key string) (localapi.SessionStatus, error) {
	state, err := r.activeSessionState(ctx, key)
	if err != nil {
		return localapi.SessionStatus{}, err
	}
	return localapi.SessionStatus{
		Key:              state.Key,
		SessionID:        state.ID,
		State:            state.State,
		QueueMode:        state.QueueMode,
		Queued:           state.Queued,
		Model:            state.Model,
		Workspace:        state.Workspace,
		Status:           state.Status,
		Messages:         state.MessageCount,
		PendingApprovals: pendingLocalFromContract(state.PendingApprovals),
	}, nil
}

// SwitchModel rebuilds the session runner with modelSpec while the actor is
// idle. The active segment records the new model so a restarted runtime reuses
// it. Submissions during the switch are rejected (see Submit); the lifecycle
// write lock serialises against compact, queue and skills reload.
func (r *Runtime) SwitchModel(ctx context.Context, key, modelSpec string) (string, error) {
	modelSpec = strings.TrimSpace(modelSpec)
	if modelSpec == "" {
		return "", model.NewError(model.CodeInvalidInput, "app.runtime.model", "model is empty")
	}
	managed, err := r.session(ctx, key)
	if err != nil {
		return "", err
	}
	managed.lifecycle.Lock()
	defer managed.lifecycle.Unlock()
	managed.switching.Store(true)
	defer managed.switching.Store(false)

	if r.lookupSession(key) != managed {
		return "", model.NewError(model.CodeConflict, "app.runtime.model",
			"session was replaced; retry")
	}
	if managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 {
		return "", model.NewError(model.CodeConflict, "app.runtime.model",
			"cannot switch model while a turn is running or queued")
	}
	previous := managed.currentModel()
	if modelSpec == previous {
		return previous, nil
	}
	if _, err := r.router.Resolve(modelSpec); err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "app.runtime.model", err,
			"model %q", modelSpec)
	}
	runner, err := managed.newRunner(modelSpec)
	if err != nil {
		return "", err
	}
	sessionID := managed.actor.SessionID()
	if err := r.store.SetSessionModel(ctx, sessionID, modelSpec); err != nil {
		return "", err
	}
	if err := managed.actor.SwapRunner(runner); err != nil {
		if restoreErr := r.store.SetSessionModel(ctx, sessionID, previous); restoreErr != nil {
			r.logger.Warn("restore session model after failed switch",
				observability.Component("app.runtime"),
				observability.SessionID(sessionID),
				observability.Err(restoreErr))
		}
		return "", err
	}
	// Keep the non-actor reference in sync so ReloadSkills and the next
	// replacement built from this session use the current runner.
	managed.runner = runner
	managed.setModel(modelSpec)
	r.recordModelChange(sessionID, managed.conversationID, previous, modelSpec)
	return modelSpec, nil
}

// ReloadSkills rebuilds and persists the frozen prompt snapshot for the
// session's active segment. The actor must be idle; submissions during the
// reload are rejected just like during a model switch.
func (r *Runtime) ReloadSkills(ctx context.Context, key string) (string, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return "", err
	}
	managed.lifecycle.Lock()
	defer managed.lifecycle.Unlock()
	managed.switching.Store(true)
	defer managed.switching.Store(false)

	if r.lookupSession(key) != managed {
		return "", model.NewError(model.CodeConflict, "app.runtime.skills",
			"session was replaced; retry")
	}
	if managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 {
		return "", model.NewError(model.CodeConflict, "app.runtime.skills",
			"cannot reload skills while a turn is running or queued")
	}
	sessionID := managed.actor.SessionID()
	if err := managed.runner.ReloadPrompt(ctx, sessionID); err != nil {
		return "", err
	}
	return sessionID, nil
}

func (r *Runtime) recordModelChange(sessionID, conversationID, from, to string) {
	if r.audit == nil {
		return
	}
	r.audit.Write(observability.AuditEvent{
		Time:           time.Now().UTC(),
		Type:           "session.model.changed",
		SessionID:      sessionID,
		ConversationID: conversationID,
		Detail:         fmt.Sprintf("from=%s to=%s", from, to),
	})
}

// publishToolSnapshot records a new immutable snapshot for a workspace.
func (r *Runtime) publishToolSnapshot(workspace string, tools *agentops.ChatTools, set *tool.Set) (*tool.ToolSnapshot, error) {
	if r.snapshots == nil {
		r.snapshots = agentops.NewSnapshotService(8)
	}
	var mcpStates []tool.MCPServerState
	if tools != nil && tools.MCP() != nil {
		mcpStates = tools.MCP().ServerStates()
	}
	return r.snapshots.PublishBuiltinWithServerStates(context.Background(), workspace, set, mcpStates)
}

// ToolSnapshot returns the current snapshot for workspace.
func (r *Runtime) ToolSnapshot(workspace string) *tool.ToolSnapshot {
	if r == nil || r.snapshots == nil {
		return nil
	}
	return r.snapshots.Current(workspace)
}

func (r *Runtime) markSessionToolsStale(workspace string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	sessions := make([]*runtimeSession, 0, len(r.sessions))
	for _, managed := range r.sessions {
		if agentops.SameWorkspace(managed.workspace, workspace) {
			sessions = append(sessions, managed)
		}
	}
	r.mu.Unlock()
	for _, managed := range sessions {
		managed.mu.Lock()
		managed.toolsStale = true
		managed.mu.Unlock()
	}
}

func (r *Runtime) sessionToolsStale(managed *runtimeSession) bool {
	if managed == nil {
		return false
	}
	managed.mu.Lock()
	defer managed.mu.Unlock()
	return managed.toolsStale
}

func (r *Runtime) refreshSessionToolsForTurn(ctx context.Context, managed *runtimeSession) error {
	if managed == nil || !r.sessionToolsStale(managed) {
		return nil
	}
	managed.lifecycle.Lock()
	defer managed.lifecycle.Unlock()
	if managed.actor.State() != "idle" || managed.actor.Pending() > 0 {
		return nil
	}
	if managed.switching.Load() {
		return nil
	}
	snapshot := r.ToolSnapshot(managed.workspace)
	if snapshot == nil || snapshot.Set == nil {
		return nil
	}
	managed.switching.Store(true)
	defer managed.switching.Store(false)
	if managed.stack != nil {
		managed.stack.set = snapshot.Set
	}
	runner, err := managed.newRunner(managed.currentModel())
	if err != nil {
		return err
	}
	if err := managed.actor.SwapRunner(runner); err != nil {
		return err
	}
	managed.runner = runner
	managed.mu.Lock()
	managed.toolVersion = snapshot.Version
	managed.toolsStale = false
	managed.mu.Unlock()
	_ = ctx
	return nil
}

// workspaceStack is one workspace's tool stack: its own execution environment,
// checkpoint manager, process manager, registry and frozen tool set. MCP
// servers are process-wide, so secondary stacks register the shared manager
// instead of starting their own. The default workspace reuses the stack built
// at startup and is never reference-counted; other stacks are cached per
// canonical workspace and closed when the last session releases them.
type workspaceStack struct {
	workspace string
	tools     *agentops.ChatTools
	set       *tool.Set
	refs      int
	closed    bool
	// shared marks the default stack owned by Runtime. It is never closed here;
	// Runtime.Close closes it after every session has been stopped.
	shared bool
}

// acquireWorkspaceStack returns the stack for workspace, building and caching
// one on first use for non-default workspaces. The caller must release the
// returned stack.
func (r *Runtime) acquireWorkspaceStack(ctx context.Context, workspace string) (*workspaceStack, error) {
	if workspace == "" || agentops.SameWorkspace(workspace, r.defaultWorkspace) {
		stack := &workspaceStack{
			workspace: r.defaultWorkspace,
			tools:     r.tools,
			set:       r.toolSet,
			shared:    true,
		}
		if stack.tools == nil || stack.set == nil {
			return nil, model.NewError(model.CodeConflict, "app.runtime.workspace", "runtime is shutting down")
		}
		return stack, nil
	}
	key := agentops.PathKey(workspace)
	r.workspaceMu.Lock()
	if r.workspaceStacks == nil {
		r.workspaceMu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.workspace", "runtime is shutting down")
	}
	if stack := r.workspaceStacks[key]; stack != nil {
		stack.refs++
		r.workspaceMu.Unlock()
		return stack, nil
	}
	r.workspaceMu.Unlock()

	stack, err := r.buildWorkspaceStack(ctx, workspace)
	if err != nil {
		return nil, err
	}
	r.workspaceMu.Lock()
	if r.workspaceStacks == nil {
		r.workspaceMu.Unlock()
		stack.tools.Close()
		return nil, model.NewError(model.CodeConflict, "app.runtime.workspace", "runtime is shutting down")
	}
	if existing := r.workspaceStacks[key]; existing != nil {
		// Another session built the same stack while this one was working.
		existing.refs++
		r.workspaceMu.Unlock()
		stack.tools.Close()
		return existing, nil
	}
	stack.refs = 1
	r.workspaceStacks[key] = stack
	r.workspaceMu.Unlock()
	return stack, nil
}

// buildWorkspaceStack builds a complete tool stack rooted at workspace. It
// shares the process-wide MCP manager with the default stack.
func (r *Runtime) buildWorkspaceStack(ctx context.Context, workspace string) (*workspaceStack, error) {
	built, err := agentops.NewChatTools(ctx, r.config(), r.paths, r.memories, r.approvals, r.cronService, r.store,
		r.settings().Env, r.version, r.logger, agentops.ChatToolsConfig{
			Workspace: workspace,
			SharedMCP: true,
			MCP:       r.mcp,
		})
	if err != nil {
		return nil, err
	}
	if err := built.RegisterSkills(r.skills); err != nil {
		built.Close()
		return nil, err
	}
	set, err := built.Freeze(ctx)
	if err != nil {
		built.Close()
		return nil, err
	}
	if r.snapshots != nil {
		if _, err := r.publishToolSnapshot(workspace, built, set); err != nil {
			built.Close()
			return nil, err
		}
	}
	return &workspaceStack{workspace: workspace, tools: built, set: set}, nil
}

// releaseWorkspaceStack drops one reference and closes a non-default stack
// once no session uses it. Closing outside the lock keeps the teardown from
// blocking other workspace acquisitions.
func (r *Runtime) releaseWorkspaceStack(stack *workspaceStack) {
	if stack == nil || stack.shared {
		return
	}
	r.workspaceMu.Lock()
	stack.refs--
	if stack.refs > 0 {
		r.workspaceMu.Unlock()
		return
	}
	if r.workspaceStacks != nil {
		key := agentops.PathKey(stack.workspace)
		if r.workspaceStacks[key] == stack {
			delete(r.workspaceStacks, key)
		}
	}
	r.workspaceMu.Unlock()
	r.closeWorkspaceStack(stack)
}

// closeWorkspaceStack closes a stack exactly once.
func (r *Runtime) closeWorkspaceStack(stack *workspaceStack) {
	r.workspaceMu.Lock()
	if stack.closed {
		r.workspaceMu.Unlock()
		return
	}
	stack.closed = true
	r.workspaceMu.Unlock()
	stack.tools.Close()
}

// closeWorkspaceStacks closes every cached non-default stack. Sessions are
// stopped before this runs; it is a safety net for stacks whose sessions were
// already evicted.
func (r *Runtime) closeWorkspaceStacks() {
	r.workspaceMu.Lock()
	stacks := make([]*workspaceStack, 0, len(r.workspaceStacks))
	for _, stack := range r.workspaceStacks {
		stacks = append(stacks, stack)
	}
	r.workspaceStacks = nil
	r.workspaceMu.Unlock()
	for _, stack := range stacks {
		r.closeWorkspaceStack(stack)
	}
}

// ReloadMCP re-discovers MCP tools and publishes new immutable snapshots.
// It never waits for running sessions: current turns keep their snapshot and
// the next turn picks up the new version at a turn boundary.
func (r *Runtime) ReloadMCP(ctx context.Context) ([]string, error) {
	result, err := r.ReloadMCPDetailed(ctx)
	if err != nil {
		return nil, err
	}
	return result.Tools, nil
}

// ReloadMCPDetailed refreshes MCP tools and publishes snapshots without
// requiring any resident session to be idle.
func (r *Runtime) ReloadMCPDetailed(ctx context.Context) (localapi.MCPReloadResponse, error) {
	if r == nil || r.mcp == nil {
		return localapi.MCPReloadResponse{}, model.NewError(model.CodeUnavailable, "app.runtime.mcp", "MCP is not configured")
	}
	if ctx == nil {
		return localapi.MCPReloadResponse{}, model.NewError(model.CodeInvalidInput, "app.runtime.mcp", "context is nil")
	}
	reload, err := r.mcp.ReloadDetailed(ctx)
	if err != nil {
		return localapi.MCPReloadResponse{Version: 0, Tools: reload.Tools, Servers: serverStates(reload.Servers), Warnings: reload.Warnings},
			model.WrapError(model.CodeUnavailable, "app.runtime.mcp", err)
	}
	r.createMu.Lock()
	defer r.createMu.Unlock()

	mcpStates := agentops.MCPServerStatesFromReload(reload.Servers)
	refresh := func(tools *agentops.ChatTools) (*tool.Set, []tool.ToolSource, error) {
		if tools == nil {
			return nil, nil, nil
		}
		tools.Registry().UnregisterToolsetPrefix("mcp:")
		if _, err := r.mcp.RegisterTools(tools.Registry(), r.approvals); err != nil {
			return nil, nil, model.WrapError(model.CodeInternal, "app.runtime.mcp", err)
		}
		set, err := tools.Freeze(ctx)
		if err != nil {
			return nil, nil, err
		}
		sources := []tool.ToolSource{{Kind: "builtin", Count: len(set.Names())}}
		if len(reload.Tools) > 0 {
			sources = append(sources, tool.ToolSource{Kind: "mcp", Count: len(reload.Tools)})
		}
		return set, sources, nil
	}
	var version uint64
	if r.tools != nil {
		set, sources, err := refresh(r.tools)
		if err != nil {
			return localapi.MCPReloadResponse{}, err
		}
		r.toolSet = set
		snapshot, err := r.snapshots.Publish(ctx, r.defaultWorkspace, set, sources, mcpStates)
		if err != nil {
			return localapi.MCPReloadResponse{}, err
		}
		version = snapshot.Version
		r.markSessionToolsStale(r.defaultWorkspace)
	}
	r.workspaceMu.Lock()
	stacks := make([]*workspaceStack, 0, len(r.workspaceStacks))
	for _, stack := range r.workspaceStacks {
		stacks = append(stacks, stack)
	}
	r.workspaceMu.Unlock()
	for _, stack := range stacks {
		set, sources, err := refresh(stack.tools)
		if err != nil {
			return localapi.MCPReloadResponse{}, err
		}
		stack.set = set
		snapshot, err := r.snapshots.Publish(ctx, stack.workspace, set, sources, mcpStates)
		if err != nil {
			return localapi.MCPReloadResponse{}, err
		}
		if version == 0 || snapshot.Version > version {
			version = snapshot.Version
		}
		r.markSessionToolsStale(stack.workspace)
	}
	return localapi.MCPReloadResponse{Version: version, Tools: reload.Tools, Servers: serverStates(reload.Servers), Warnings: reload.Warnings}, nil
}

var _ = strings.TrimSpace

func serverStates(servers []mcpclient.ServerReloadResult) []localapi.MCPServerState {
	out := make([]localapi.MCPServerState, 0, len(servers))
	for _, server := range servers {
		out = append(out, localapi.MCPServerState{Name: server.Name, Status: server.Status,
			ToolCount: server.ToolCount, ErrorSummary: server.ErrorSummary})
	}
	return out
}

// healthTimeout bounds /healthz work so a stalled database cannot hang a
// supervisor probe.
const healthTimeout = 3 * time.Second

// Queue backlog thresholds mirror design.md §26.18.4's capacity of 10,000.
// A backlog alone never makes health fail: restarting the process neither
// drains the queue nor resolves ambiguous rows.
const (
	healthQueueCapacity = 10_000
	healthQueueWarn     = 8_000
	healthOldestWarn    = 5 * time.Minute
)

// inboundLimiterStats is the read-only surface the limiter exposes to health.
type inboundLimiterStats interface {
	Stats() gateway.InboundRateLimiterStats
}

// healthReporter composes the resident runtime, messaging adapters and cron
// scheduler into the unauthenticated /healthz response. It deliberately does
// not expose profile paths or credentials.
type healthReporter struct {
	runtime   *Runtime
	scheduler *cron.Engine

	// controlPlane enables the durable queue checks. It is false while the v1.1
	// gateway flag is off, so the legacy /healthz response is unchanged.
	controlPlane bool
	// controlPlaneLive reports the external channels owned by the durable
	// control plane. It is nil when the flag is off or no adapter is enabled.
	controlPlaneLive *gatewayControlPlane
	outbox           *outboxRuntime
	recovery         *gatewayRecoveryRuntime
	limiter          inboundLimiterStats
	// Queue thresholds come from gateway.control_plane.limits. Zero values
	// keep the v1.2 defaults, so a reporter built by tests is unchanged.
	inboxQueue  queueThresholds
	outboxQueue queueThresholds
}

// queueThresholds are the capacity and backlog thresholds evaluated by
// /healthz for one durable queue.
type queueThresholds struct {
	Capacity   int
	Warn       int
	OldestWarn time.Duration
}

func (t queueThresholds) normalize() queueThresholds {
	if t.Capacity <= 0 {
		t.Capacity = healthQueueCapacity
	}
	if t.Warn <= 0 {
		t.Warn = healthQueueWarn
	}
	if t.OldestWarn <= 0 {
		t.OldestWarn = healthOldestWarn
	}
	return t
}

// Health implements localapi.HealthReporter.
func (h healthReporter) Health(ctx context.Context) localapi.HealthReport {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	report := localapi.HealthReport{Checks: make([]localapi.HealthCheck, 0, 8)}
	add := func(name, status, detail string) {
		report.Checks = append(report.Checks, localapi.HealthCheck{Name: name, Status: status, Detail: detail})
	}

	if h.runtime != nil && h.runtime.store != nil {
		if err := h.runtime.store.Ping(ctx); err != nil {
			add("database", localapi.HealthError, "ping failed")
		} else if version, err := h.runtime.store.SchemaVersion(ctx); err != nil {
			add("database", localapi.HealthError, "schema version unreadable")
		} else if latest, err := sqlite.LatestSchemaVersion(); err != nil {
			add("database", localapi.HealthError, "embedded schema version unreadable")
		} else if version != latest {
			add("database", localapi.HealthDegraded,
				fmt.Sprintf("schema version %d, expected %d", version, latest))
		} else {
			add("database", localapi.HealthOK, fmt.Sprintf("schema version %d", version))
		}
	} else {
		add("database", localapi.HealthError, "runtime unavailable")
	}

	if h.runtime != nil && h.runtime.lock != nil {
		add("profile_lock", localapi.HealthOK, "held")
	} else {
		add("profile_lock", localapi.HealthError, "not held")
	}

	if h.controlPlaneLive != nil && len(h.controlPlaneLive.Channels()) > 0 {
		names := h.controlPlaneLive.Channels()
		sort.Strings(names)
		health := h.controlPlaneLive.ChannelHealth()
		status := localapi.HealthOK
		states := make([]string, 0, len(names))
		for _, name := range names {
			snapshot := health[name]
			states = append(states, name+"="+string(snapshot.Status))
			switch snapshot.Status {
			case gateway.HealthUnavailable:
				status = localapi.HealthError
			case gateway.HealthHealthy:
			default:
				if status == localapi.HealthOK {
					status = localapi.HealthDegraded
				}
			}
		}
		detail := fmt.Sprintf("%d channel(s): %s", len(names), strings.Join(states, ","))
		if h.limiter != nil {
			detail += "; inbound " + limiterDetail(h.limiter)
		}
		add("gateway", status, detail)
	} else if h.limiter == nil {
		add("gateway", localapi.HealthDisabled, "no adapters enabled")
	} else {
		add("gateway", localapi.HealthOK, "control plane inbound "+limiterDetail(h.limiter))
	}

	h.addInboxCheck(ctx, add)
	h.addOutboxCheck(ctx, add)

	if h.scheduler == nil {
		add("cron", localapi.HealthDisabled, "scheduler disabled")
	} else {
		add("cron", localapi.HealthOK, "scheduler running")
	}

	// The goroutine count is a cheap leak signal for long-running deployments
	// and is what the M2 soak samples; it carries no user data. Session cache
	// counters are counts only and never include session keys.
	detail := fmt.Sprintf("goroutines %d", runtime.NumGoroutine())
	if h.runtime != nil {
		stats := h.runtime.sessionStats()
		detail += fmt.Sprintf("; sessions %d/%d; evictions %d; over_cap=%t",
			stats.Active, stats.Limit, stats.Evictions, stats.OverCap)
	}
	add("runtime", localapi.HealthOK, detail)

	report.Status = overallHealth(report.Checks)
	return report
}

func (h healthReporter) addInboxCheck(ctx context.Context,
	add func(name, status, detail string),
) {
	if !h.controlPlane {
		add("gateway_inbox", localapi.HealthDisabled, "control plane disabled")
		return
	}
	if h.runtime == nil || h.runtime.store == nil {
		add("gateway_inbox", localapi.HealthError, "runtime unavailable")
		return
	}
	stats, err := h.runtime.store.GatewayInboxStats(ctx)
	if err != nil {
		add("gateway_inbox", localapi.HealthError, "queue stats unavailable")
		return
	}
	status, notes := queueHealth(stats, time.Now().UTC(), false, h.inboxQueue)
	if h.recovery == nil || h.recovery.stopped() {
		status = localapi.HealthError
		notes = append(notes, "reaper=stopped")
	} else {
		notes = append(notes, "reaper=running")
	}
	add("gateway_inbox", status, strings.Join(notes, " "))
}

func (h healthReporter) addOutboxCheck(ctx context.Context,
	add func(name, status, detail string),
) {
	if !h.controlPlane {
		add("gateway_outbox", localapi.HealthDisabled, "control plane disabled")
		return
	}
	if h.runtime == nil || h.runtime.store == nil {
		add("gateway_outbox", localapi.HealthError, "runtime unavailable")
		return
	}
	stats, err := h.runtime.store.GatewayOutboxStats(ctx)
	if err != nil {
		add("gateway_outbox", localapi.HealthError, "queue stats unavailable")
		return
	}
	status, notes := queueHealth(stats, time.Now().UTC(), true, h.outboxQueue)
	if h.outbox == nil || h.outbox.stopped() {
		status = localapi.HealthError
		notes = append(notes, "worker=stopped")
	} else {
		notes = append(notes, "worker=running")
	}
	add("gateway_outbox", status, strings.Join(notes, " "))
}

// queueHealth evaluates one queue snapshot. Details contain counts and ages
// only; no principal, session or message content is exposed.
func queueHealth(stats model.GatewayQueueStats, now time.Time, includeDelivery bool,
	thresholds queueThresholds,
) (string, []string) {
	thresholds = thresholds.normalize()
	status := localapi.HealthOK
	notes := []string{fmt.Sprintf("depth=%d/%d", stats.Depth, thresholds.Capacity)}
	if stats.Depth >= int64(thresholds.Warn) {
		status = localapi.HealthDegraded
	}
	if stats.OldestPending != nil {
		age := now.Sub(*stats.OldestPending)
		if age < 0 {
			age = 0
		}
		notes = append(notes, "oldest="+age.Truncate(time.Second).String())
		if age >= thresholds.OldestWarn {
			status = localapi.HealthDegraded
		}
	} else {
		notes = append(notes, "oldest=none")
	}
	unknown := stats.Counts[model.GatewayInboxUnknown]
	if includeDelivery {
		unknown = stats.Counts[model.GatewayOutboxUnknown]
		dead := stats.Counts[model.GatewayOutboxDead]
		notes = append(notes, fmt.Sprintf("retry=%d unknown=%d dead=%d",
			stats.Counts[model.GatewayOutboxRetryWait], unknown, dead))
		if dead > 0 {
			status = localapi.HealthDegraded
		}
	} else {
		notes = append(notes, fmt.Sprintf("unknown=%d", unknown))
	}
	if unknown > 0 {
		status = localapi.HealthDegraded
	}
	return status, notes
}

// overallHealth derives the report status from its checks. Disabled
// subsystems do not affect readiness.
func overallHealth(checks []localapi.HealthCheck) string {
	status := localapi.HealthOK
	for _, check := range checks {
		switch check.Status {
		case localapi.HealthError:
			return localapi.HealthError
		case localapi.HealthDegraded:
			status = localapi.HealthDegraded
		}
	}
	return status
}

func limiterDetail(limiter inboundLimiterStats) string {
	stats := limiter.Stats()
	return fmt.Sprintf("allowed=%d denied_principal=%d denied_channel=%d",
		stats.Allowed, stats.DeniedPrincipal, stats.DeniedChannel)
}

func (o *outboxRuntime) stopped() bool {
	if o == nil || o.done == nil {
		return true
	}
	select {
	case <-o.done:
		return true
	default:
		return false
	}
}

func (r *gatewayRecoveryRuntime) stopped() bool {
	if r == nil || r.done == nil {
		return true
	}
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

var _ localapi.HealthReporter = healthReporter{}

const metricsCollectTimeout = 5 * time.Second

// metricsStore is the read-only aggregation surface /local/metrics needs.
type metricsStore interface {
	GatewayInboxStats(ctx context.Context) (model.GatewayQueueStats, error)
	GatewayOutboxStats(ctx context.Context) (model.GatewayQueueStats, error)
	ListCronJobs(ctx context.Context) ([]model.CronJob, error)
}

// channelHealthSource exposes enabled channel names and health. The gateway
// control plane implements it; a nil source simply omits channel samples.
type channelHealthSource interface {
	Channels() []string
	ChannelHealth() map[string]gateway.Health
}

// Metrics source labels. They are a fixed enum: no user-controlled value ever
// reaches the source label.
const (
	metricsSourceRuntime  = "runtime"
	metricsSourceInbox    = "inbox"
	metricsSourceOutbox   = "outbox"
	metricsSourceChannels = "channels"
	metricsSourceCron     = "cron"
)

var (
	inboxStatusOrder = []string{
		model.GatewayInboxReceived,
		model.GatewayInboxAdmitted,
		model.GatewayInboxQueued,
		model.GatewayInboxDispatched,
		model.GatewayInboxRunning,
		model.GatewayInboxCompleted,
		model.GatewayInboxRejected,
		model.GatewayInboxExpired,
		model.GatewayInboxFailed,
		model.GatewayInboxCancelled,
		model.GatewayInboxUnknown,
	}
	outboxStatusOrder = []string{
		model.GatewayOutboxPending,
		model.GatewayOutboxSending,
		model.GatewayOutboxRetryWait,
		model.GatewayOutboxSent,
		model.GatewayOutboxFailed,
		model.GatewayOutboxDead,
		model.GatewayOutboxCancelled,
		model.GatewayOutboxUnknown,
	}
)

type metricsOptions struct {
	runtime    *Runtime
	store      metricsStore
	gateway    bool
	channels   channelHealthSource
	limiter    inboundLimiterStats
	cron       bool
	version    string
	commit     string
	histograms *metricsHistograms
	// now and startedAt are injectable for deterministic tests.
	now       func() time.Time
	startedAt time.Time
	timeout   time.Duration
}

// metricsCollector renders the frozen §28.4.2 metric set. It is safe for
// concurrent scrapes: counters are atomic and every scrape renders into its
// own buffer.
type metricsCollector struct {
	runtime    *Runtime
	store      metricsStore
	gateway    bool
	channels   channelHealthSource
	limiter    inboundLimiterStats
	cron       bool
	version    string
	commit     string
	histograms *metricsHistograms
	now        func() time.Time
	started    time.Time
	timeout    time.Duration
	// sources is the fixed ordered label set for collect errors.
	sources []string
	errors  map[string]*atomic.Uint64
}

func newMetricsCollector(options metricsOptions) *metricsCollector {
	collector := &metricsCollector{
		runtime:    options.runtime,
		store:      options.store,
		gateway:    options.gateway,
		channels:   options.channels,
		limiter:    options.limiter,
		cron:       options.cron,
		version:    strings.TrimSpace(options.version),
		commit:     strings.TrimSpace(options.commit),
		histograms: options.histograms,
		now:        options.now,
		started:    options.startedAt,
		timeout:    options.timeout,
		errors:     make(map[string]*atomic.Uint64),
	}
	if collector.now == nil {
		collector.now = time.Now
	}
	if collector.started.IsZero() {
		collector.started = collector.now()
	}
	if collector.timeout <= 0 {
		collector.timeout = metricsCollectTimeout
	}
	if collector.version == "" {
		collector.version = "unknown"
	}
	if collector.commit == "" {
		collector.commit = "none"
	}
	collector.sources = append(collector.sources, metricsSourceRuntime)
	if collector.gateway {
		collector.sources = append(collector.sources,
			metricsSourceInbox, metricsSourceOutbox, metricsSourceChannels)
	}
	if collector.cron {
		collector.sources = append(collector.sources, metricsSourceCron)
	}
	for _, source := range collector.sources {
		collector.errors[source] = &atomic.Uint64{}
	}
	return collector
}

// Metrics implements the local API metrics provider. Source failures are
// recorded and skipped; the scrape itself always succeeds.
func (c *metricsCollector) Metrics(ctx context.Context) string {
	if c == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	var builder strings.Builder
	c.renderBuild(&builder)
	c.renderRuntime(&builder)
	if c.gateway {
		var oldest []oldestPendingSample
		if sample := c.renderInbox(ctx, &builder); sample != nil {
			oldest = append(oldest, *sample)
		}
		if sample := c.renderOutbox(ctx, &builder); sample != nil {
			oldest = append(oldest, *sample)
		}
		c.renderOldestPending(&builder, oldest)
		c.renderChannels(&builder)
		c.renderRateLimited(&builder)
	}
	if c.cron {
		c.renderCron(ctx, &builder)
	}
	if c.histograms != nil {
		c.histograms.Render(&builder)
	}
	c.renderCollectErrors(&builder)
	return builder.String()
}

func (c *metricsCollector) renderBuild(b *strings.Builder) {
	writeHelpType(b, "shelton_build_info", "gauge", "Build and version information; always 1.")
	fmt.Fprintf(b, "shelton_build_info{version=\"%s\",commit=\"%s\"} 1\n",
		escapeLabel(c.version), escapeLabel(c.commit))
	uptime := c.now().Sub(c.started).Seconds()
	if uptime < 0 {
		uptime = 0
	}
	writeHelpType(b, "shelton_uptime_seconds", "gauge", "Process uptime in seconds.")
	fmt.Fprintf(b, "shelton_uptime_seconds %.3f\n", uptime)
}

func (c *metricsCollector) renderRuntime(b *strings.Builder) {
	var stats kernel.SessionCacheStats
	turns := kernel.TurnStatusCounts{}
	budget := agent.BudgetSnapshot{}
	deprecated := map[string]uint64{}
	if c.runtime != nil {
		stats = c.runtime.sessionStats()
		turns = c.runtime.turnCounters.Snapshot()
		budget = c.runtime.budgetCounters.Snapshot()
		deprecated = c.runtime.deprecatedPathSnapshot()
	}
	overCap := 0
	if stats.Active > stats.Limit {
		overCap = stats.Active - stats.Limit
	}

	writeHelpType(b, "shelton_sessions_active", "gauge", "Resident session actors.")
	fmt.Fprintf(b, "shelton_sessions_active %d\n", stats.Active)
	writeHelpType(b, "shelton_sessions_over_cap", "gauge",
		"Session actors above the LRU soft cap.")
	fmt.Fprintf(b, "shelton_sessions_over_cap %d\n", overCap)
	writeHelpType(b, "shelton_sessions_evictions_total", "counter",
		"Session actors evicted by the LRU.")
	fmt.Fprintf(b, "shelton_sessions_evictions_total %d\n", stats.Evictions)

	writeHelpType(b, "shelton_turns_total", "counter", "Terminal turn outcomes.")
	for _, series := range []struct {
		status string
		value  uint64
	}{
		{"completed", turns.Completed},
		{"canceled", turns.Canceled},
		{"budget_exceeded", turns.BudgetExceeded},
		{"failed", turns.Failed},
		{"unknown", turns.Unknown},
	} {
		fmt.Fprintf(b, "shelton_turns_total{status=\"%s\"} %d\n", series.status, series.value)
	}

	writeHelpType(b, "shelton_budget_warnings_total", "counter",
		"80%% budget warnings.")
	fmt.Fprintf(b, "shelton_budget_warnings_total %d\n", budget.Warnings)
	writeHelpType(b, "shelton_budget_exceeded_total", "counter",
		"Budget terminations.")
	fmt.Fprintf(b, "shelton_budget_exceeded_total %d\n", budget.Exceeded)

	if c.runtime != nil {
		revision := uint64(0)
		if settings := c.runtime.settings(); settings != nil {
			revision = settings.Revision
		}
		writeHelpType(b, "shelton_config_revision", "gauge", "Active configuration revision.")
		fmt.Fprintf(b, "shelton_config_revision %d\n", revision)
		version := uint64(0)
		stale := map[string]int{}
		if snapshot := c.runtime.ToolSnapshot(c.runtime.defaultWorkspace); snapshot != nil {
			version = snapshot.Version
			for name, server := range snapshot.MCPServers {
				if server.Status == "stale" || server.Status == "failed" {
					stale[name] = 1
				}
			}
		}
		writeHelpType(b, "shelton_tool_snapshot_version", "gauge", "Current tool snapshot version.")
		fmt.Fprintf(b, "shelton_tool_snapshot_version %d\n", version)
		writeHelpType(b, "shelton_mcp_server_stale", "gauge", "MCP server stale/failed state.")
		for name, value := range stale {
			fmt.Fprintf(b, "shelton_mcp_server_stale{server=\"%s\"} %d\n", escapeLabel(name), value)
		}
	}

	if c.runtime != nil {
		writeHelpType(b, "shelton_config_reload_total", "counter", "Configuration reload outcomes.")
		fmt.Fprintf(b, "shelton_config_reload_total{result=\"ok\"} %d\n", c.runtime.configReloadOK.Load())
		fmt.Fprintf(b, "shelton_config_reload_total{result=\"rejected\"} %d\n", c.runtime.configReloadRejected.Load())
		fmt.Fprintf(b, "shelton_config_reload_total{result=\"error\"} %d\n", c.runtime.configReloadError.Load())
	}
	writeHelpType(b, "shelton_deprecated_path_total", "counter",
		"Uses of deprecated compatibility paths.")
	for _, path := range deprecatedPathOrder {
		fmt.Fprintf(b, "shelton_deprecated_path_total{path=\"%s\"} %d\n", path, deprecated[path])
	}
}

func (c *metricsCollector) renderInbox(ctx context.Context, b *strings.Builder) *oldestPendingSample {
	stats, err := c.gatewayStats(ctx, "inbox")
	if err != nil {
		c.recordError(metricsSourceInbox)
		return nil
	}
	writeHelpType(b, "shelton_gateway_inbox_messages", "gauge",
		"Durable inbox rows by status.")
	for _, status := range inboxStatusOrder {
		fmt.Fprintf(b, "shelton_gateway_inbox_messages{status=\"%s\"} %d\n",
			status, stats.Counts[status])
	}
	return c.oldestPendingSample("inbox", stats.OldestPending)
}

func (c *metricsCollector) renderOutbox(ctx context.Context, b *strings.Builder) *oldestPendingSample {
	stats, err := c.gatewayStats(ctx, "outbox")
	if err != nil {
		c.recordError(metricsSourceOutbox)
		return nil
	}
	writeHelpType(b, "shelton_gateway_outbox_messages", "gauge",
		"Durable outbox rows by status.")
	for _, status := range outboxStatusOrder {
		fmt.Fprintf(b, "shelton_gateway_outbox_messages{status=\"%s\"} %d\n",
			status, stats.Counts[status])
	}
	return c.oldestPendingSample("outbox", stats.OldestPending)
}

func (c *metricsCollector) gatewayStats(ctx context.Context, queue string) (model.GatewayQueueStats, error) {
	if c.store == nil {
		return model.GatewayQueueStats{}, fmt.Errorf("metrics store is nil")
	}
	switch queue {
	case "inbox":
		return c.store.GatewayInboxStats(ctx)
	default:
		return c.store.GatewayOutboxStats(ctx)
	}
}

// oldestPendingSample is one queue's oldest non-terminal row age. Samples are
// collected first so the metric family's HELP/TYPE is emitted exactly once,
// even when both queues have pending rows.
type oldestPendingSample struct {
	queue string
	age   float64
}

func (c *metricsCollector) oldestPendingSample(queue string, oldest *time.Time) *oldestPendingSample {
	if oldest == nil {
		return nil
	}
	age := c.now().Sub(*oldest).Seconds()
	if age < 0 {
		age = 0
	}
	return &oldestPendingSample{queue: queue, age: age}
}

func (c *metricsCollector) renderOldestPending(b *strings.Builder, samples []oldestPendingSample) {
	if len(samples) == 0 {
		return
	}
	writeHelpType(b, "shelton_gateway_oldest_pending_seconds", "gauge",
		"Age of the oldest non-terminal queue row in seconds.")
	for _, sample := range samples {
		fmt.Fprintf(b, "shelton_gateway_oldest_pending_seconds{queue=\"%s\"} %.3f\n",
			sample.queue, sample.age)
	}
}

func (c *metricsCollector) renderChannels(b *strings.Builder) {
	writeHelpType(b, "shelton_gateway_channels", "gauge",
		"Enabled gateway channels with their current health; always 1.")
	if c.channels == nil {
		return
	}
	names := append([]string(nil), c.channels.Channels()...)
	sort.Strings(names)
	health := c.channels.ChannelHealth()
	for _, name := range names {
		healthy := health[name].Healthy()
		fmt.Fprintf(b, "shelton_gateway_channels{channel=\"%s\",healthy=\"%s\"} 1\n",
			escapeLabel(name), strconv.FormatBool(healthy))
	}
}

func (c *metricsCollector) renderRateLimited(b *strings.Builder) {
	var stats gateway.InboundRateLimiterStats
	if c.limiter != nil {
		stats = c.limiter.Stats()
	}
	writeHelpType(b, "shelton_gateway_rate_limited_total", "counter",
		"Inbound messages refused by the rate limiter.")
	fmt.Fprintf(b, "shelton_gateway_rate_limited_total %d\n",
		stats.DeniedPrincipal+stats.DeniedChannel)
}

func (c *metricsCollector) renderCron(ctx context.Context, b *strings.Builder) {
	if c.store == nil {
		c.recordError(metricsSourceCron)
		return
	}
	jobs, err := c.store.ListCronJobs(ctx)
	if err != nil {
		c.recordError(metricsSourceCron)
		return
	}
	var active, paused int64
	for _, job := range jobs {
		if job.Paused {
			paused++
		} else {
			active++
		}
	}
	writeHelpType(b, "shelton_cron_jobs", "gauge", "Cron jobs by state.")
	fmt.Fprintf(b, "shelton_cron_jobs{state=\"active\"} %d\n", active)
	fmt.Fprintf(b, "shelton_cron_jobs{state=\"paused\"} %d\n", paused)
}

func (c *metricsCollector) renderCollectErrors(b *strings.Builder) {
	writeHelpType(b, "shelton_metrics_collect_errors_total", "counter",
		"Failed metric source collections.")
	for _, source := range c.sources {
		counter := c.errors[source]
		var value uint64
		if counter != nil {
			value = counter.Load()
		}
		fmt.Fprintf(b, "shelton_metrics_collect_errors_total{source=\"%s\"} %d\n", source, value)
	}
}

func (c *metricsCollector) recordError(source string) {
	if counter, ok := c.errors[source]; ok {
		counter.Add(1)
	}
}

func writeHelpType(b *strings.Builder, name, kind, help string) {
	fmt.Fprintf(b, "# HELP %s %s\n", name, help)
	fmt.Fprintf(b, "# TYPE %s %s\n", name, kind)
}

// escapeLabel applies the Prometheus text exposition escaping rules for label
// values: backslash, double quote and newline.
func escapeLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	return value
}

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
		ArtifactTTLDays: runtime.config().Context.ArtifactTTLDays,
		AuditFile:       runtime.config().Logging.AuditFile,
		AuditKeepDays:   runtime.config().Logging.AuditRetentionDays,
		CronRunKeepDays: runtime.config().Cron.RunRetentionDays,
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
			observability.Component("app.Retention"),
			slog.Int("deleted", deleted),
			slog.Int("failed", failed),
			observability.Err(err))
	} else {
		j.logger.Info("artifact retention cleanup",
			observability.Component("app.Retention"),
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
			observability.Component("app.Retention"),
			slog.Int("audit_files", auditDeleted),
			slog.Int("cron_runs", cronDeleted),
			observability.Err(auditErr),
			slog.Any("cron_error", cronErr))
	} else {
		j.logger.Info("retention cleanup",
			observability.Component("app.Retention"),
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

// BudgetStatus is the read-only view behind /budget. It contains counters and
// fixed labels only, never prompt or message text.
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
	status := BudgetStatus{Key: managed.key}
	conversationID := managed.conversationID
	activeSessionID := ""
	managed.mu.Lock()
	activeSessionID = managed.current
	status.LastTurnStatus = managed.lastTurnStatus
	status.LastTurnAt = managed.lastTurnAt
	status.LastTurnUsage = managed.lastTurnUsage
	managed.mu.Unlock()
	if activeSessionID == "" {
		activeSessionID = managed.actor.SessionID()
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
	if settings == nil || settings.Config == nil {
		return ops.LimitsFrom(config.ControlPlaneLimits{})
	}
	return ops.LimitsFrom(settings.Config.Gateway.ControlPlane.Limits)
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

var _ dashboard.Data = (*Runtime)(nil)

// DashboardSessions implements dashboard.Data.
func (r *Runtime) DashboardSessions(ctx context.Context, limit int) ([]dashboard.SessionInfo, error) {
	return r.dashboardSessions(ctx, limit, false)
}

// DashboardSessionsWithArchived is the archived-list extension.
func (r *Runtime) DashboardSessionsWithArchived(ctx context.Context, limit int, includeArchived bool) ([]dashboard.SessionInfo, error) {
	return r.dashboardSessions(ctx, limit, includeArchived)
}

func (r *Runtime) dashboardSessions(ctx context.Context, limit int, includeArchived bool) ([]dashboard.SessionInfo, error) {
	items, err := r.store.ListSessions(ctx, limit)
	if includeArchived {
		items, err = r.store.ListSessionsIncludingArchived(ctx, limit)
	}
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.SessionInfo, 0, len(items))
	for _, item := range items {
		out = append(out, dashboard.SessionInfo{
			ID:                item.Session.ID,
			Archived:          item.Archived,
			ConversationID:    item.Session.ConversationID,
			ConversationKind:  string(item.ConversationKind),
			ConversationTitle: dashboardText(item.ConversationTitle, dashboardTextRunes),
			SessionKey:        item.SessionKey,
			Live:              item.SessionKey != "",
			Source:            string(item.Session.Source),
			Model:             item.Session.Model,
			Status:            string(item.Session.Status),
			StartedAt:         item.Session.StartedAt,
			EndedAt:           item.Session.EndedAt,
			EndReason:         item.Session.EndReason,
			MessageCount:      item.Session.MessageCount,
			ToolCallCount:     item.Session.ToolCallCount,
			Usage:             item.Session.Usage,
			Queue:             r.dashboardQueue(ctx, item.SessionKey),
		})
	}
	return out, nil
}

func (r *Runtime) dashboardQueue(ctx context.Context, key string) dashboard.QueueInfo {
	if r.store == nil || key == "" {
		return dashboard.QueueInfo{}
	}
	stats, err := r.store.SessionQueueKeyStats(ctx, key)
	if err != nil {
		return dashboard.QueueInfo{}
	}
	return dashboard.QueueInfo{
		Queued: stats.Queued, Dispatched: stats.Dispatched, Interrupted: stats.Interrupted,
		Terminal: stats.Terminal, OldestQueuedAt: stats.OldestQueuedAt,
	}
}

// DashboardSession implements dashboard.Data.
func (r *Runtime) DashboardSession(ctx context.Context, sessionID string, limit int) (dashboard.SessionDetail, error) {
	shown, err := r.store.ShowSession(ctx, sessionID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	activeID := shown.ActiveSessionID
	if activeID == "" {
		activeID = shown.Session.ID
	}
	stored, err := r.store.GetSession(ctx, activeID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	title := ""
	kind := ""
	archived := false
	if conversation, err := r.store.GetConversation(ctx, stored.ConversationID); err == nil {
		title = conversation.Title
		kind = string(conversation.Kind)
		archived = conversation.ArchivedAt != nil
	} else if !model.IsCode(err, model.CodeNotFound) {
		return dashboard.SessionDetail{}, err
	}
	key, err := r.store.ActiveSessionKey(ctx, stored.ID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	history, err := r.store.RecentMessages(ctx, stored.ID, limit)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	truncated := stored.MessageCount > len(history)
	messages := make([]dashboard.MessageInfo, 0, len(history))
	for _, message := range history {
		text := dashboardText(message.Text(), dashboardMessageRunes)
		if text == "" && message.HasToolCalls() {
			names := make([]string, 0, len(message.ToolCalls))
			for _, call := range message.ToolCalls {
				names = append(names, call.Name)
			}
			text = "[requested tools: " + strings.Join(names, ", ") + "]"
		}
		messages = append(messages, dashboard.MessageInfo{
			ID:           message.ID,
			Role:         string(message.Role),
			ToolName:     message.ToolName,
			Text:         text,
			HasToolCalls: message.HasToolCalls(),
			CreatedAt:    message.CreatedAt,
		})
	}
	return dashboard.SessionDetail{
		SessionInfo: dashboard.SessionInfo{
			ID:                shown.Session.ID,
			Archived:          archived,
			ConversationID:    stored.ConversationID,
			ConversationKind:  kind,
			ConversationTitle: dashboardText(title, dashboardTextRunes),
			SessionKey:        key,
			Live:              key != "",
			Source:            string(stored.Source),
			Model:             stored.Model,
			Status:            string(stored.Status),
			StartedAt:         stored.StartedAt,
			EndedAt:           stored.EndedAt,
			EndReason:         stored.EndReason,
			MessageCount:      stored.MessageCount,
			ToolCallCount:     stored.ToolCallCount,
			Usage:             stored.Usage,
			Queue:             r.dashboardQueue(ctx, key),
		},
		Messages:  messages,
		Truncated: truncated,
	}, nil
}

// DashboardMemory implements dashboard.Data.
func (r *Runtime) DashboardMemory(ctx context.Context) ([]dashboard.MemorySection, error) {
	if r.memories == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.memory", "memory manager is unavailable")
	}
	sections := make([]dashboard.MemorySection, 0, 2)
	for _, target := range []memorystore.Target{memorystore.TargetMemory, memorystore.TargetUser} {
		state, err := r.memories.State(target)
		if err != nil {
			return nil, err
		}
		entries := make([]string, 0, len(state.Entries))
		for _, entry := range state.Entries {
			entries = append(entries, dashboardText(entry, dashboardMessageRunes))
		}
		sections = append(sections, dashboard.MemorySection{
			Target:    string(state.Target),
			Entries:   entries,
			Chars:     state.Usage.Chars,
			Limit:     state.Usage.Limit,
			Remaining: state.Usage.Remaining,
			Percent:   state.Usage.Percent,
		})
	}
	return sections, nil
}

// DashboardSkills implements dashboard.Data.
func (r *Runtime) DashboardSkills(ctx context.Context) ([]dashboard.SkillInfo, error) {
	if r.skills == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.skills", "skill manager is unavailable")
	}
	entries, err := r.skills.List()
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.SkillInfo, 0, len(entries))
	for _, entry := range entries {
		out = append(out, dashboard.SkillInfo{
			Name:        entry.Name,
			Description: dashboardText(entry.Description, dashboardTextRunes),
			Category:    entry.Category,
			Version:     entry.Version,
			Platforms:   append([]string(nil), entry.Platforms...),
			Tags:        append([]string(nil), entry.Tags...),
			Source:      string(entry.Source),
			ReadOnly:    entry.ReadOnly,
		})
	}
	return out, nil
}

// DashboardCron implements dashboard.Data.
func (r *Runtime) DashboardCron(ctx context.Context) ([]dashboard.CronJobInfo, error) {
	if r.cronService == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	jobs, err := r.cronService.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.CronJobInfo, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, dashboardCronJob(job))
	}
	return out, nil
}

// DashboardCronRuns implements dashboard.Data.
func (r *Runtime) DashboardCronRuns(ctx context.Context, ref string, limit int) ([]dashboard.CronRunInfo, error) {
	if r.cronService == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	runs, err := r.cronService.Runs(ctx, ref, limit)
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.CronRunInfo, 0, len(runs))
	for _, run := range runs {
		out = append(out, dashboard.CronRunInfo{
			ID:        run.ID,
			JobID:     run.JobID,
			SessionID: run.SessionID,
			StartedAt: run.StartedAt,
			EndedAt:   run.EndedAt,
			Status:    string(run.Status),
			Output:    dashboardText(run.Output, dashboardMessageRunes),
			Error:     dashboardText(run.Error, dashboardMessageRunes),
		})
	}
	return out, nil
}

// DashboardCronAction implements dashboard.Data. The action is confirmed by
// the HTTP layer and recorded in the audit trail here.
func (r *Runtime) DashboardCronAction(ctx context.Context, action, ref string) (dashboard.CronJobInfo, error) {
	if r.cronService == nil {
		return dashboard.CronJobInfo{}, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	var (
		job model.CronJob
		err error
	)
	switch action {
	case "pause":
		job, err = r.cronService.Pause(ctx, ref)
	case "resume":
		job, err = r.cronService.Resume(ctx, ref)
	case "run":
		job, err = r.cronService.RunNow(ctx, ref)
	default:
		return dashboard.CronJobInfo{}, model.NewError(model.CodeInvalidInput, "app.dashboard.cron",
			"unsupported cron action "+action)
	}
	if err != nil {
		detail := "failed: " + dashboardText(err.Error(), 240)
		r.audit.DashboardAction("cron."+action, ref, detail)
		return dashboard.CronJobInfo{}, err
	}
	r.audit.DashboardAction("cron."+action, job.ID, "job="+dashboardText(job.Name, 120))
	return dashboardCronJob(job), nil
}

func dashboardCronJob(job model.CronJob) dashboard.CronJobInfo {
	info := dashboard.CronJobInfo{
		ID:           job.ID,
		Name:         dashboardText(job.Name, dashboardTextRunes),
		ScheduleKind: string(job.ScheduleKind),
		ScheduleExpr: dashboardText(job.ScheduleExpr, dashboardTextRunes),
		Timezone:     job.Timezone,
		Prompt:       dashboardText(job.Prompt, dashboardMessageRunes),
		Skills:       append([]string(nil), job.Skills...),
		Workdir:      job.Workdir,
		Script:       strings.TrimSpace(job.Script) != "",
		Paused:       job.Paused,
		NextRunAt:    job.NextRunAt,
		LastRunAt:    job.LastRunAt,
		LastStatus:   job.LastStatus,
		LastError:    dashboardText(job.LastError, dashboardTextRunes),
		CreatedAt:    job.CreatedAt,
		UpdatedAt:    job.UpdatedAt,
	}
	if job.Delivery != nil {
		info.Delivery = &dashboard.DeliveryInfo{Platform: job.Delivery.Platform}
	}
	return info
}

// DashboardConfig implements dashboard.Data. Only non-secret fields are
// copied; literal API keys and provider key environment values never leave
// the config package.
func (r *Runtime) DashboardConfig(ctx context.Context) (dashboard.ConfigInfo, error) {
	cfg := r.config()
	if cfg == nil {
		return dashboard.ConfigInfo{}, model.NewError(model.CodeUnavailable, "app.dashboard.config",
			"configuration is unavailable")
	}
	info := dashboard.ConfigInfo{
		Profile: cfg.Profile,
		Model: dashboard.ModelInfo{
			Default:         cfg.Model.Default,
			Fallbacks:       append([]string(nil), cfg.Model.Fallbacks...),
			MaxOutputTokens: cfg.Model.MaxOutputTokens,
			Temperature:     cfg.Model.Temperature,
		},
		Agent: dashboard.AgentInfo{
			Workspace:            cfg.Agent.Workspace,
			MaxIterations:        cfg.Agent.MaxIterations,
			MaxTokensPerTurn:     cfg.Agent.MaxTokensPerTurn,
			MaxCostPerSessionUSD: cfg.Agent.MaxCostPerSessionUSD,
			InterruptBehavior:    cfg.Agent.InterruptBehavior,
		},
		Terminal: dashboard.TerminalInfo{
			Backend:        cfg.Terminal.Backend,
			TimeoutSeconds: cfg.Terminal.TimeoutSeconds,
			MaxOutputChars: cfg.Terminal.MaxOutputChars,
			DockerImage:    cfg.Terminal.Docker.Image,
			DockerNetwork:  cfg.Terminal.Docker.Network,
			SSHHost:        cfg.Terminal.SSH.Host,
			SSHUser:        cfg.Terminal.SSH.User,
			SSHWorkspace:   cfg.Terminal.SSH.Workspace,
		},
		Approvals: dashboard.ApprovalsInfo{
			Mode:             cfg.Approvals.Mode,
			TimeoutSeconds:   cfg.Approvals.TimeoutSeconds,
			CronMode:         cfg.Approvals.CronMode,
			AllowlistEntries: len(cfg.Approvals.CommandAllowlist),
		},
		Gateway: dashboard.GatewayInfo{
			Enabled:         cfg.Gateway.Enabled,
			DefaultDeny:     cfg.Gateway.DefaultDeny,
			Pairing:         cfg.Gateway.Pairing.Enabled,
			TelegramEnabled: cfg.Gateway.Telegram.Enabled,
			WebhookEnabled:  cfg.Gateway.Webhook.Enabled,
			WebhookRoutes:   len(cfg.Gateway.Webhook.Routes),
		},
		Cron: dashboard.CronInfo{
			Enabled:               cfg.Cron.Enabled,
			MaxParallelJobs:       cfg.Cron.MaxParallelJobs,
			DefaultTimeoutSeconds: cfg.Cron.DefaultTimeoutSeconds,
			CatchUpGraceSeconds:   cfg.Cron.CatchUpGraceSeconds,
		},
		Delegation: dashboard.DelegationInfo{
			Enabled:               cfg.Delegation.Enabled,
			MaxConcurrentChildren: cfg.Delegation.MaxConcurrentChildren,
			MaxIterations:         cfg.Delegation.MaxIterations,
			MaxSpawnDepth:         cfg.Delegation.MaxSpawnDepth,
			Model:                 cfg.Delegation.Model,
		},
		Memory: dashboard.MemoryInfo{
			MemoryLimitChars: cfg.Memory.MemoryLimitChars,
			UserLimitChars:   cfg.Memory.UserLimitChars,
			AutoCurate:       cfg.Memory.AutoCurate,
		},
		Skills: dashboard.SkillsInfo{
			ExternalDirs:     len(cfg.Skills.ExternalDirs),
			IndexTokenBudget: cfg.Skills.IndexTokenBudget,
			AllowAgentCreate: cfg.Skills.AllowAgentCreate,
		},
		Logging: dashboard.LoggingInfo{
			Level:     cfg.Logging.Level,
			Format:    cfg.Logging.Format,
			File:      cfg.Logging.File,
			AuditFile: cfg.Logging.AuditFile,
		},
	}
	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	info.Providers = make([]dashboard.ProviderInfo, 0, len(names))
	for _, name := range names {
		provider := cfg.Providers[name]
		keyCount := len(provider.APIKeys)
		if strings.TrimSpace(provider.APIKey) != "" {
			keyCount++
		}
		info.Providers = append(info.Providers, dashboard.ProviderInfo{
			Name:     name,
			Type:     provider.Type,
			BaseURL:  provider.BaseURL,
			KeyEnv:   append([]string(nil), provider.APIKeyEnv...),
			KeyCount: keyCount,
			HasKey:   keyCount > 0 || len(provider.APIKeyEnv) > 0,
		})
	}
	tasks := make([]string, 0, len(cfg.Auxiliary))
	for task := range cfg.Auxiliary {
		tasks = append(tasks, task)
	}
	sort.Strings(tasks)
	info.Auxiliary = make([]dashboard.AuxInfo, 0, len(tasks))
	for _, task := range tasks {
		aux := cfg.Auxiliary[task]
		info.Auxiliary = append(info.Auxiliary, dashboard.AuxInfo{
			Task:      task,
			Provider:  aux.Provider,
			Model:     aux.Model,
			Fallbacks: append([]string(nil), aux.Fallbacks...),
		})
	}
	return info, nil
}

// DashboardAudit implements dashboard.Data. It reads the newest daily audit
// file backwards and returns at most limit parsed events.
func (r *Runtime) DashboardAudit(ctx context.Context, limit int) ([]observability.AuditEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "app.dashboard.audit", err)
	}
	path := r.dashboardAuditPath()
	if path == "" {
		return []observability.AuditEvent{}, nil
	}
	events, err := readAuditTail(path, limit)
	if err != nil {
		return nil, err
	}
	return events, nil
}

// dashboardAuditPath picks the newest daily audit file, falling back to the
// configured base path for custom non-daily writers.
func (r *Runtime) dashboardAuditPath() string {
	base := ""
	if r.config() != nil {
		base = strings.TrimSpace(r.config().Logging.AuditFile)
	}
	if base == "" {
		base = filepath.Join(r.paths.LogsDir(), "audit.jsonl")
	}
	ext := filepath.Ext(base)
	prefix := strings.TrimSuffix(filepath.Base(base), ext)
	pattern := filepath.Join(filepath.Dir(base), prefix+"-*"+ext)
	matches, _ := filepath.Glob(pattern)
	if len(matches) > 0 {
		sort.Strings(matches)
		return matches[len(matches)-1]
	}
	if _, err := os.Stat(base); err == nil {
		return base
	}
	return ""
}

func readAuditTail(path string, limit int) ([]observability.AuditEvent, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []observability.AuditEvent{}, nil
		}
		return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
	}
	size := info.Size()
	start := int64(0)
	if size > dashboardAuditReadBytes {
		start = size - dashboardAuditReadBytes
	}
	buffer := make([]byte, size-start)
	if len(buffer) > 0 {
		if _, err := file.ReadAt(buffer, start); err != nil && !errors.Is(err, io.EOF) {
			return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
		}
	}
	if start > 0 {
		// Drop the partial first line.
		if index := bytes.IndexByte(buffer, '\n'); index >= 0 {
			buffer = buffer[index+1:]
		} else {
			buffer = nil
		}
	}
	lines := bytes.Split(buffer, []byte{'\n'})
	events := make([]observability.AuditEvent, 0, limit)
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var event observability.AuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		events = append(events, event)
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, nil
}

// DashboardUsage implements dashboard.Data.
func (r *Runtime) DashboardUsage(ctx context.Context, query dashboard.UsageQuery) (model.UsageSummary, error) {
	return r.store.QueryUsage(ctx, model.UsageFilter{
		Since:     query.Since,
		Until:     query.Until,
		SessionID: query.SessionID,
		Model:     query.Model,
	})
}

// dashboardText redacts common credential patterns, then bounds the value.
func dashboardText(value string, limit int) string {
	value = observability.RedactString(value)
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return strings.TrimSpace(string(runes[:limit])) + "…(truncated)"
}

// ModelCatalog implements localapi.ModelCatalogRuntime.
func (r *Runtime) ModelCatalog(ctx context.Context) (localapi.ModelCatalogResponse, error) {
	if err := ctx.Err(); err != nil {
		return localapi.ModelCatalogResponse{}, model.WrapError(model.CodeCanceled, "app.model_catalog", err)
	}
	if r == nil || r.config() == nil || r.router == nil {
		return localapi.ModelCatalogResponse{}, model.NewError(model.CodeInternal, "app.model_catalog", "runtime is not configured")
	}
	specs := make(map[string]bool)
	add := func(spec string) {
		if spec = strings.TrimSpace(spec); spec != "" {
			specs[spec] = true
		}
	}
	defaultSpec := strings.TrimSpace(r.config().Model.Default)
	add(defaultSpec)
	for _, spec := range r.config().Model.Fallbacks {
		add(spec)
	}
	for spec := range r.config().Model.Metadata {
		add(spec)
	}
	for spec := range r.config().Model.Pricing {
		add(spec)
	}
	for _, aux := range r.config().Auxiliary {
		add(aux.Model)
		for _, spec := range aux.Fallbacks {
			add(spec)
		}
	}
	items := make([]localapi.ModelInfo, 0, len(specs))
	for spec := range specs {
		items = append(items, r.modelInfoForSpec(spec))
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].ID == defaultSpec {
			return true
		}
		if items[j].ID == defaultSpec {
			return false
		}
		if items[i].Provider != items[j].Provider {
			return items[i].Provider < items[j].Provider
		}
		return items[i].ID < items[j].ID
	})
	return localapi.ModelCatalogResponse{Default: defaultSpec, Models: items}, nil
}

func (r *Runtime) modelInfoForSpec(spec string) localapi.ModelInfo {
	info := localapi.ModelInfo{ID: spec, Model: spec}
	target, err := r.router.Resolve(spec)
	if err != nil {
		if providerName, modelName, ok := strings.Cut(spec, "/"); ok {
			info.Provider, info.Model = providerName, modelName
		}
		return info
	}
	info.Provider = target.ProviderName
	info.Model = target.Model
	info.Available = true
	info.ContextWindow = target.Info.ContextWindow
	info.MaxOutputTokens = target.Info.MaxOutputTokens
	info.SupportsTools = target.Info.SupportsTools
	info.SupportsVision = target.Info.SupportsVision
	info.SupportsReasoning = target.Info.SupportsReasoning
	info.SupportsStreaming = target.Info.SupportsStreaming
	info.Priced = target.Info.Pricing != nil
	info.DisplayName = target.Info.ID
	if info.DisplayName == "" {
		info.DisplayName = spec
	}
	return info
}

// SessionModelState implements localapi.SessionModelStateRuntime.
func (r *Runtime) SessionModelState(ctx context.Context, key string) (localapi.SessionModelResponse, error) {
	if r == nil || r.store == nil {
		return localapi.SessionModelResponse{}, model.NewError(model.CodeInternal, "app.model_state", "runtime is not configured")
	}
	status, statusErr := r.SessionStatus(ctx, key)
	response := localapi.SessionModelResponse{Source: "session"}
	activeSessionID := ""
	if statusErr == nil {
		response.SessionID = status.SessionID
		activeSessionID = status.SessionID
		if segment, segErr := r.store.ActiveSegment(ctx, key); segErr == nil {
			activeSessionID = segment.ID
		}
		response.Model = status.Model
		response.Busy = status.State != "idle" || status.Queued > 0
	} else {
		binding, bindErr := r.store.Binding(ctx, key)
		if bindErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		session, sessionErr := r.store.GetSession(ctx, binding.ActiveSessionID)
		if sessionErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		publicID, stableErr := r.store.StableSessionID(ctx, binding.ConversationID)
		if stableErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		response.SessionID = publicID
		activeSessionID = session.ID
		response.Model = session.Model
		if conversation, convErr := r.store.GetConversation(ctx, binding.ConversationID); convErr == nil {
			response.Archived = conversation.ArchivedAt != nil
		}
	}
	if strings.TrimSpace(response.Model) == "" && r.config() != nil {
		response.Model = strings.TrimSpace(r.config().Model.Default)
		response.Source = "default"
	}
	info := r.modelInfoForSpec(response.Model)
	response.Provider = info.Provider
	response.ModelInfo = &info
	if activeSessionID == "" {
		activeSessionID = response.SessionID
	}
	if record, err := r.store.LatestUsage(ctx, activeSessionID); err == nil {
		actual := strings.TrimSpace(record.Model)
		if record.Provider != "" && actual != "" {
			actual = record.Provider + "/" + actual
		}
		response.LastTurn = &localapi.SessionModelLastTurn{
			RequestedModel: response.Model,
			ActualProvider: record.Provider,
			ActualModel:    actual,
			FallbackUsed:   actual != "" && !sameModelSpec(info, record.Provider, record.Model),
			CompletedAt:    record.CreatedAt.UTC().Format(time.RFC3339),
		}
	}
	return response, nil
}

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

func (r *Runtime) contractModelState(ctx context.Context, key string) (contract.ModelState, error) {
	state, err := r.SessionModelState(ctx, key)
	if err != nil {
		return contract.ModelState{}, err
	}
	return convertModelState(state), nil
}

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
const sessionDeleteCloseTimeout = 30 * time.Second

// DeleteSession implements localapi.Runtime. It previews or deletes one
// conversation cascade while the runtime is live (design.md §30.5).
//
// The deleting marker is installed before the actor is touched, so submissions,
// subscriptions and commands that arrive afterwards fail with
// SESSION_DELETING instead of racing the cascade. A dry run never installs the
// marker and never writes.
func (r *Runtime) DeleteSession(ctx context.Context, key string,
	request localapi.SessionDeleteRequest,
) (localapi.SessionDeleteResult, error) {
	if ctx == nil {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.delete_session", "context is nil")
	}
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	if !request.DryRun && !request.Confirm {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.delete_session", "confirm is required to delete a session")
	}
	if r.sessionDeleting(key) {
		return localapi.SessionDeleteResult{}, sessionDeletingError()
	}

	target := model.SessionDeleteTarget{Session: key}
	if request.DryRun {
		if err := r.checkSessionDeleteable(ctx, key); err != nil {
			return localapi.SessionDeleteResult{}, err
		}
		plan, err := r.store.PreviewSessionDelete(ctx, target)
		if err != nil {
			return localapi.SessionDeleteResult{}, err
		}
		return localapi.SessionDeleteResult{DryRun: true, SessionDeletePlan: plan}, nil
	}

	// Surface store-level refusals (unknown key, non-terminal gateway rows,
	// unfinished subagent jobs) before closing a healthy actor. The real
	// transaction re-runs the same checks, so this is an early-out only.
	if _, err := r.store.PreviewSessionDelete(ctx, target); err != nil {
		return localapi.SessionDeleteResult{}, err
	}

	managed, err := r.beginSessionDelete(ctx, key)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	finished := false
	defer func() {
		if !finished {
			r.finishSessionDelete(key, managed)
		}
	}()

	plan, err := r.store.DeleteSessionConversation(ctx, target)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	for _, sessionID := range plan.SessionIDs {
		r.approvals.ClearSession(sessionID)
	}
	writeSessionDeletedAudit(r.config().Logging.AuditFile, plan)

	finished = true
	r.finishSessionDelete(key, managed)
	return localapi.SessionDeleteResult{Deleted: true, SessionDeletePlan: plan}, nil
}

// checkSessionOperation rejects work on a session whose delete is in flight or
// which has been replaced while the caller waited for the lifecycle lock.
// Caller holds the session's lifecycle lock.
func (r *Runtime) checkSessionOperation(op, key string, managed *runtimeSession) error {
	if r.sessionDeleting(key) {
		return sessionDeletingError()
	}
	if managed == nil || managed.isClosed() || r.lookupSession(key) != managed {
		return model.NewError(model.CodeConflict, op, "session was replaced; retry")
	}
	return nil
}

// checkSessionDeleteable applies the runtime-only live-state preconditions for
// a dry run. It does not install the deleting marker, so a concurrent turn can
// start after the check; the preview is advisory either way.
func (r *Runtime) checkSessionDeleteable(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "app.runtime.delete_session", err)
	}
	managed := r.lookupSession(key)
	if managed == nil {
		return nil
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if managed.isClosed() {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session is closing; retry")
	}
	if err := r.sessionDeletePreconditions(managed); err != nil {
		return err
	}
	if other := r.otherSessionForConversation(managed.conversationID, managed); other != "" {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the conversation is also open under session key "+other+
				"; disconnect it or use offline delete")
	}
	return nil
}

// beginSessionDelete installs the deleting marker, tears down an idle actor
// while holding its lifecycle write lock, and keeps createMu locked through the
// caller's cascade so no new actor can bind to the conversation mid-delete. On
// success the caller must call finishSessionDelete. On error every lock and the
// marker are released here.
func (r *Runtime) beginSessionDelete(ctx context.Context, key string) (*runtimeSession, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"runtime is shutting down")
	}
	if r.deleting == nil {
		r.deleting = make(map[string]struct{})
	}
	if _, exists := r.deleting[key]; exists {
		r.mu.Unlock()
		return nil, sessionDeletingError()
	}
	r.deleting[key] = struct{}{}
	r.mu.Unlock()

	// Serialize with an in-flight openManagedSession. Any creation that already
	// passed its deleting check completes before this lock is acquired and is
	// therefore visible to the precondition check below. The lock stays held
	// until finishSessionDelete so the cascade cannot race a fresh actor for
	// another key bound to the same conversation.
	r.createMu.Lock()
	cleanup := true
	defer func() {
		if cleanup {
			r.runtimeClearDeleting(key)
			r.createMu.Unlock()
		}
	}()

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"runtime is shutting down")
	}
	managed := r.sessions[key]
	r.mu.Unlock()

	conversationID := ""
	if managed != nil {
		managed.lifecycle.Lock()
		r.mu.Lock()
		current := r.sessions[key]
		r.mu.Unlock()
		if current != managed {
			// The LRU reaper removed the actor while this delete waited. The
			// deleting marker already blocks recreation, so the store cascade can
			// proceed without closing an actor another goroutine owns.
			managed.lifecycle.Unlock()
			managed = nil
		}
	}
	if managed != nil {
		conversationID = managed.conversationID
		if err := r.sessionDeletePreconditions(managed); err != nil {
			managed.lifecycle.Unlock()
			return nil, err
		}
	} else {
		binding, err := r.store.Binding(ctx, key)
		if err != nil && !model.IsCode(err, model.CodeNotFound) {
			return nil, err
		}
		if err == nil {
			conversationID = binding.ConversationID
		}
	}
	if other := r.otherSessionForConversation(conversationID, managed); other != "" {
		if managed != nil {
			managed.lifecycle.Unlock()
		}
		return nil, model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the conversation is also open under session key "+other+
				"; disconnect it or use offline delete")
	}
	if managed != nil {
		r.mu.Lock()
		if r.sessions[key] == managed {
			delete(r.sessions, key)
		}
		r.mu.Unlock()
		managed.beginClose()
		closeCtx, cancel := context.WithTimeout(context.Background(), sessionDeleteCloseTimeout)
		closeErr := managed.close(closeCtx)
		cancel()
		if closeErr != nil {
			managed.lifecycle.Unlock()
			return nil, closeErr
		}
	}
	cleanup = false
	return managed, nil
}

// otherSessionForConversation reports another resident key bound to the same
// conversation. Caller holds createMu.
func (r *Runtime) otherSessionForConversation(conversationID string, exclude *runtimeSession) string {
	if conversationID == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, managed := range r.sessions {
		if managed == nil || managed == exclude {
			continue
		}
		if managed.conversationID == conversationID {
			return key
		}
	}
	return ""
}

// sessionDeletePreconditions requires an idle actor with no queued message,
// live subscriber, pending approval or unfinished subagent batch. Caller holds
// the lifecycle write lock or read lock.
func (r *Runtime) sessionDeletePreconditions(managed *runtimeSession) error {
	if managed == nil || managed.actor == nil {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session runtime is unavailable")
	}
	if managed.isClosed() {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session is closing; retry")
	}
	if managed.actor.State() != session.StateIdle {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has a running turn")
	}
	if managed.actor.Pending() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has queued messages")
	}
	if managed.events != nil && managed.events.SubscriberCount() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: an event stream is still connected")
	}
	if r.approvals != nil && len(managed.pendingApprovals(r.approvals.Pending())) > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has a pending approval")
	}
	if r.subagents != nil && r.subagents.HasUnfinishedForParent(managed.conversationID) {
		return model.NewError(model.CodeConflict, "app.runtime.delete_session",
			"delete refused: the session has unfinished subagent work")
	}
	return nil
}

// finishSessionDelete releases the actor lifecycle lock (when one was removed
// from the cache), clears the deleting marker and finally releases createMu.
// Submit checks the marker under the lifecycle lock and session creation
// re-checks it under createMu, so no waiter can slip in between.
func (r *Runtime) finishSessionDelete(key string, managed *runtimeSession) {
	if managed != nil {
		managed.lifecycle.Unlock()
	}
	r.runtimeClearDeleting(key)
	r.createMu.Unlock()
}

func (r *Runtime) runtimeClearDeleting(key string) {
	r.mu.Lock()
	delete(r.deleting, key)
	r.mu.Unlock()
}

// sessionDeleting reports whether a delete has installed the marker for key.
func (r *Runtime) sessionDeleting(key string) bool {
	key = strings.TrimSpace(key)
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.deleting[key]
	return ok
}

func sessionDeletingError() error {
	return model.NewError(model.CodeSessionDeleting, "app.runtime.delete_session",
		"session is being deleted; retry after the delete completes")
}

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

// ResumeSession continues a conversation and rebinds a session key to its
// active segment. Old actors for the key are closed only after all idle/queue
// checks pass.
func (r *Runtime) resumeSession(ctx context.Context, identifier string,
	request contract.ResumeRequest,
) (kernel.SessionLifecycleResult, error) {
	if ctx == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.resume_session", "context is nil")
	}
	key := strings.TrimSpace(request.Key)
	if err := session.ValidateKey(key); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.resume_session", "session identifier is required")
	}

	r.createMu.Lock()
	defer r.createMu.Unlock()
	if err := r.checkLifecycleKeyIdle(key); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	if err := r.checkConversationIdle(ctx, identifier); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	newSessionID, _ := newID("sess")
	resumed, err := r.store.ResumeConversation(ctx, identifier, key, newSessionID, request.Switch, time.Now().UTC())
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	if err := r.closeKeyActor(ctx, key); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	publicID, err := r.store.StableSessionID(ctx, resumed.ConversationID)
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	return kernel.SessionLifecycleResult{
		SessionID: publicID, SessionKey: resumed.SessionKey, Created: resumed.Created,
		FollowedCompression: resumed.FollowedCompression,
	}, nil
}

// ForkSession copies a completed conversation transcript into a new
// independent conversation and binds a new key.
func (r *Runtime) forkSession(ctx context.Context, identifier string,
	request contract.ForkRequest,
) (kernel.SessionLifecycleResult, error) {
	if ctx == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.fork_session", "context is nil")
	}
	key := strings.TrimSpace(request.Key)
	if err := session.ValidateKey(key); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.fork_session", "session identifier is required")
	}
	if _, err := r.store.Binding(ctx, key); err == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeConflict,
			"app.runtime.fork_session", "target session key is already bound")
	} else if !model.IsCode(err, model.CodeNotFound) {
		return kernel.SessionLifecycleResult{}, err
	}

	r.createMu.Lock()
	defer r.createMu.Unlock()
	if err := r.checkConversationIdle(ctx, identifier); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	var boundary int64
	if raw := strings.TrimSpace(request.BeforeMessageID); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed <= 0 {
			return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
				"app.runtime.fork_session", "before_message_id must be a positive message id")
		}
		boundary = parsed
	}
	conversationID, _ := newID("conv")
	sessionID, _ := newID("sess")
	forked, err := r.store.ForkConversation(ctx, identifier, conversationID, sessionID, key,
		request.Title, boundary, time.Now().UTC())
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	publicID, err := r.store.StableSessionID(ctx, forked.ConversationID)
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	return kernel.SessionLifecycleResult{
		SessionID: publicID, SessionKey: forked.SessionKey, MessageCount: forked.MessageCount,
	}, nil
}

// ArchiveSession hides a conversation without deleting history. The key is
// accepted as an id or binding key for the CLI/API; callers should prefer the
// offline command for a stable key.
func (r *Runtime) archiveSession(ctx context.Context, identifier string,
	request contract.ArchiveRequest,
) (kernel.SessionLifecycleResult, error) {
	if ctx == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.archive_session", "context is nil")
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.archive_session", "session identifier is required")
	}
	r.createMu.Lock()
	defer r.createMu.Unlock()
	conversationID, _, key, err := r.sessionResolver.ResolveConversation(ctx, identifier)
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	if err := r.checkConversationIdleByID(conversationID); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	if err := r.store.ArchiveConversation(ctx, conversationID, request.Reason, time.Now().UTC()); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	r.closeConversationActors(ctx, conversationID)
	publicID, err := r.store.StableSessionID(ctx, conversationID)
	if err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	return kernel.SessionLifecycleResult{
		SessionID: publicID, SessionKey: key, Archived: true,
	}, nil
}

// UnarchiveSession restores visibility; it never resumes automatically.
func (r *Runtime) unarchiveSession(ctx context.Context, identifier string) (kernel.SessionLifecycleResult, error) {
	if ctx == nil {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.unarchive_session", "context is nil")
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return kernel.SessionLifecycleResult{}, model.NewError(model.CodeInvalidInput,
			"app.runtime.unarchive_session", "session identifier is required")
	}
	if err := r.store.UnarchiveConversation(ctx, identifier); err != nil {
		return kernel.SessionLifecycleResult{}, err
	}
	conversationID, sessionID, key, resolveErr := r.sessionResolver.ResolveConversation(ctx, identifier)
	if resolveErr != nil {
		return kernel.SessionLifecycleResult{Archived: false}, nil
	}
	stableID := sessionID
	if id, stableErr := r.store.StableSessionID(ctx, conversationID); stableErr == nil {
		stableID = id
	}
	return kernel.SessionLifecycleResult{
		SessionID: stableID, SessionKey: key, Archived: false,
	}, nil
}

func (r *Runtime) checkLifecycleKeyIdle(key string) error {
	managed := r.lookupSession(key)
	if managed == nil {
		return nil
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 {
		return model.NewError(model.CodeConflict, "app.runtime.session_lifecycle",
			"session has a running or queued turn")
	}
	return nil
}

func (r *Runtime) checkConversationIdle(ctx context.Context, identifier string) error {
	conversationID, _, _, err := r.sessionResolver.ResolveConversation(ctx, identifier)
	if err != nil {
		return err
	}
	return r.checkConversationIdleByID(conversationID)
}

func (r *Runtime) checkConversationIdleByID(conversationID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, managed := range r.sessions {
		if managed.conversationID != conversationID {
			continue
		}
		if managed.actor.State() != session.StateIdle || managed.actor.Pending() > 0 || managed.actor.State() == session.StateClosing {
			return model.NewError(model.CodeConflict, "app.runtime.session_lifecycle",
				"conversation has a running or queued turn")
		}
	}
	return nil
}

func (r *Runtime) closeKeyActor(ctx context.Context, key string) error {
	managed := r.lookupSession(key)
	if managed == nil {
		return nil
	}
	r.mu.Lock()
	delete(r.sessions, key)
	managed.beginClose()
	r.mu.Unlock()
	return managed.close(ctx)
}

func (r *Runtime) closeConversationActors(ctx context.Context, conversationID string) {
	var closing []*runtimeSession
	r.mu.Lock()
	for key, managed := range r.sessions {
		if managed.conversationID == conversationID {
			delete(r.sessions, key)
			managed.beginClose()
			closing = append(closing, managed)
		}
	}
	r.mu.Unlock()
	for _, managed := range closing {
		_ = managed.close(ctx)
	}
}

func (r *Runtime) ResumeSession(ctx context.Context, identifier string,
	request localapi.SessionResumeRequest,
) (localapi.SessionLifecycleResult, error) {
	result, err := r.resumeSession(ctx, identifier, contract.ResumeRequest{Key: request.Key, Switch: request.Switch})
	return localapi.SessionLifecycleResult{SessionID: result.SessionID, SessionKey: result.SessionKey,
		Created: result.Created, FollowedCompression: result.FollowedCompression,
		MessageCount: result.MessageCount, Archived: result.Archived}, err
}

func (r *Runtime) ForkSession(ctx context.Context, identifier string,
	request localapi.SessionForkRequest,
) (localapi.SessionLifecycleResult, error) {
	result, err := r.forkSession(ctx, identifier, contract.ForkRequest{Key: request.Key,
		Title: request.Title, BeforeMessageID: request.BeforeMessageID})
	return localapi.SessionLifecycleResult{SessionID: result.SessionID, SessionKey: result.SessionKey,
		MessageCount: result.MessageCount, Archived: result.Archived}, err
}

func (r *Runtime) ArchiveSession(ctx context.Context, identifier string,
	request localapi.SessionArchiveRequest,
) (localapi.SessionLifecycleResult, error) {
	result, err := r.archiveSession(ctx, identifier, contract.ArchiveRequest{Reason: request.Reason})
	return localapi.SessionLifecycleResult{SessionID: result.SessionID, SessionKey: result.SessionKey,
		Archived: result.Archived}, err
}

func (r *Runtime) UnarchiveSession(ctx context.Context, identifier string) (localapi.SessionLifecycleResult, error) {
	result, err := r.unarchiveSession(ctx, identifier)
	return localapi.SessionLifecycleResult{SessionID: result.SessionID, SessionKey: result.SessionKey,
		Archived: result.Archived}, err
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
		store: store, key: key, conversationID: conversationID, source: queueSourceFor(key),
		metrics: metrics, enqueued: make(map[string]time.Time),
	}
}

func queueSourceFor(key string) string {
	switch {
	case strings.HasPrefix(key, "cli:"):
		return "cli"
	case strings.HasPrefix(key, "web:"):
		return "web"
	case strings.HasPrefix(key, "acp:"):
		return "acp"
	case strings.HasPrefix(key, "api:"):
		return "api"
	case strings.HasPrefix(key, "gw:"):
		return "gateway"
	default:
		return "local"
	}
}

func (q *runtimeQueueStore) Enqueue(ctx context.Context, text string, attachments []model.ContentPart) (string, error) {
	id, err := newID("q")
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

func (r *Runtime) recoverSessionQueue(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	interrupted, err := r.store.RecoverSessionQueue(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	if interrupted > 0 {
		r.logger.Warn("marked dispatched queued messages interrupted",
			observability.Component("app.runtime"),
			slog.Int("count", interrupted))
	}
	retention := 30
	if r.config() != nil && r.config().Agent.QueueRetentionDays > 0 {
		retention = r.config().Agent.QueueRetentionDays
	}
	if _, err := r.store.PruneSessionQueue(ctx, time.Now().UTC().AddDate(0, 0, -retention)); err != nil {
		return err
	}
	return nil
}

func (r *Runtime) recoverTurnDeliveries(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	count, err := r.store.RecoverTurnDeliveries(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	if count > 0 {
		r.logger.Warn("reconciled non-terminal turn deliveries after restart",
			observability.Component("app.runtime"),
			slog.Int("count", count))
	}
	return nil
}

// SessionQueue returns a non-content durable queue view for one key.
func (r *Runtime) SessionQueue(ctx context.Context, key string, limit int) (localapi.QueueStatus, error) {
	if err := session.ValidateKey(key); err != nil {
		return localapi.QueueStatus{}, err
	}
	if limit <= 0 {
		limit = 100
	}
	messages, err := r.store.ListQueuedSessionMessages(ctx, key, limit)
	if err != nil {
		return localapi.QueueStatus{}, err
	}
	depth, err := r.store.SessionQueueDepth(ctx, key)
	if err != nil {
		return localapi.QueueStatus{}, err
	}
	status := localapi.QueueStatus{Key: key, Queued: depth}
	for _, message := range messages {
		status.Items = append(status.Items, localapi.QueueItem{
			ID: message.ID, Source: message.Source, CreatedAt: message.CreatedAt,
			AttachmentCount: len(message.Attachments), TextBytes: len(message.Text),
		})
	}
	return status, nil
}

type sessionState = kernel.SessionState

func (r *Runtime) resolveSessionState(ctx context.Context, identifier string) (sessionState, error) {
	return r.sessionResolver.Resolve(ctx, identifier)
}

func (r *Runtime) activeSessionState(ctx context.Context, key string) (sessionState, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return sessionState{}, err
	}
	activeID := managed.actor.SessionID()
	stableID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return sessionState{}, err
	}
	stored, err := r.store.GetSession(ctx, activeID)
	if err != nil {
		return sessionState{}, err
	}
	return kernel.NewActiveSessionState(kernel.ActiveSessionInput{
		StableID: stableID, Key: managed.key, ActiveSegmentID: activeID,
		ConversationID: managed.conversationID, ParentSegmentID: stored.ParentSessionID,
		Workspace: managed.workspace, Model: managed.currentModel(),
		Status: string(stored.Status), Source: string(stored.Source),
		State: string(managed.actor.State()), QueueMode: managed.actor.QueueMode(),
		Queued: managed.actor.Pending(), MessageCount: stored.MessageCount,
		PendingApprovals: pendingContractFromLocal(managed.pendingApprovals(r.approvals.Pending())),
	}), nil
}

func pendingContractFromLocal(items []localapi.PendingApproval) []contract.PendingApproval {
	out := make([]contract.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, contract.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

func pendingLocalFromContract(items []contract.PendingApproval) []localapi.PendingApproval {
	out := make([]localapi.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, localapi.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

// Session resolver helpers keep all direct store lookups out of the contract
// services and entry adapters.
func (r *Runtime) sessionBinding(ctx context.Context, key string) (kernel.Binding, error) {
	return r.sessionResolver.Binding(ctx, key)
}
func (r *Runtime) sessionRecord(ctx context.Context, id string) (model.Session, error) {
	return r.sessionResolver.Record(ctx, id)
}
func (r *Runtime) sessionConversation(ctx context.Context, id string) (model.Conversation, error) {
	return r.sessionResolver.Conversation(ctx, id)
}
func (r *Runtime) sessionStableID(ctx context.Context, conversationID string) (string, error) {
	return r.sessionResolver.StableID(ctx, conversationID)
}
func (r *Runtime) sessionStableEventID(ctx context.Context, sessionID, conversationID string) (string, error) {
	return r.sessionResolver.StableEventID(ctx, sessionID, conversationID)
}
func (r *Runtime) sessionPublicID(ctx context.Context, identifier string) (string, error) {
	return r.sessionResolver.PublicID(ctx, identifier)
}
func (r *Runtime) sessionMessages(ctx context.Context, sessionID string) ([]model.Message, error) {
	return r.sessionResolver.Messages(ctx, sessionID)
}

// ReloadConfig reloads config.yaml/.env, classifies the diff and applies only
// hot-reloadable operational fields. Any restart/forbidden change rejects the
// entire reload without touching the running configuration.
func (r *Runtime) ReloadConfig(ctx context.Context) (localapi.ConfigReloadResponse, error) {
	if r == nil || r.config() == nil {
		return localapi.ConfigReloadResponse{}, model.NewError(model.CodeInternal, "app.config_reload", "runtime is not configured")
	}
	if ctx == nil {
		return localapi.ConfigReloadResponse{}, model.NewError(model.CodeInvalidInput, "app.config_reload", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return localapi.ConfigReloadResponse{}, model.WrapError(model.CodeCanceled, "app.config_reload", err)
	}
	r.contractMu.Lock()
	defer r.contractMu.Unlock()
	loaded, err := config.LoadAndValidate(config.Options{
		Home: r.paths.BaseHome, Profile: r.paths.Profile,
	})
	if err != nil {
		r.configReloadError.Add(1)
		return localapi.ConfigReloadResponse{}, model.WrapError(model.CodeInvalidInput, "app.config_reload", err)
	}
	current := r.settings()
	if len(current.Env) > 0 && !reflect.DeepEqual(current.Env, loaded.Env) {
		r.configReloadRejected.Add(1)
		return localapi.ConfigReloadResponse{Forbidden: []string{"env"}},
			model.NewError(model.CodeConflict, "app.config_reload", "environment/.env changes require restart")
	}
	plan := config.ClassifyChanges(current.Config, loaded.Config)
	result := localapi.ConfigReloadResponse{Applied: append([]string(nil), plan.Hot...),
		RestartRequired: append([]string(nil), plan.RestartRequired...),
		Forbidden:       append([]string(nil), plan.Forbidden...)}
	if !plan.CanApply() {
		parts := make([]string, 0, 2)
		if len(result.RestartRequired) > 0 {
			parts = append(parts, "restart required: "+strings.Join(result.RestartRequired, ", "))
		}
		if len(result.Forbidden) > 0 {
			parts = append(parts, "forbidden online change: "+strings.Join(result.Forbidden, ", "))
		}
		r.configReloadRejected.Add(1)
		return result, model.NewError(model.CodeConflict, "app.config_reload", strings.Join(parts, "; "))
	}
	// Only hot operational fields are swapped. Sessions, tools, listener and
	// security policy remain untouched.
	level, levelErr := observability.ParseLevel(loaded.Config.Logging.Level)
	if levelErr != nil {
		return result, model.WrapError(model.CodeInvalidInput, "app.config_reload", levelErr)
	}
	r.publishSettings(&kernel.Settings{Config: loaded.Config, Env: loaded.Env,
		Revision: current.Revision + 1, StartedAt: current.StartedAt, LoadedAt: time.Now().UTC()})
	if r.leveler != nil {
		r.leveler.Set(level)
	}
	r.configReloadOK.Add(1)
	return result, nil
}

// turnMarkerTimeout bounds the two small state_meta writes per turn. They are
// synchronous so a crash cannot outrun the "turn started" marker.
const turnMarkerTimeout = 2 * time.Second

// turnStateStore is the persistence needed to make crash recovery aware of
// in-flight turns. Implemented by the SQLite store.
type turnStateStore interface {
	MarkTurnRunning(ctx context.Context, turnID, sessionID string) error
	ClearTurnRunning(ctx context.Context, turnID string) error
}

type eventEmitter interface {
	Emit(ctx context.Context, event model.Event)
}

// turnStateSink records turn.start/finish markers before forwarding events to
// the UI bus. A failed marker write is logged but never fails the turn; a
// stale marker only causes a conservative "interrupted" status next startup.
type turnStateSink struct {
	next   eventEmitter
	store  turnStateStore
	logger *slog.Logger
	// turns is optional; the resident Runtime uses it to count terminal turn
	// states for /local/metrics.
	turns *kernel.TurnCounters
}

func (s *turnStateSink) Emit(ctx context.Context, event model.Event) {
	switch event.Type {
	case model.EventTurnStarted:
		if event.TurnID != "" && event.SessionID != "" {
			s.write(event, true)
		}
	case model.EventTurnFinished:
		if event.TurnID != "" {
			s.write(event, false)
		}
		s.turns.Observe(event.Status)
	}
	if s.next != nil {
		s.next.Emit(ctx, event)
	}
}

func (s *turnStateSink) write(event model.Event, mark bool) {
	if s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnMarkerTimeout)
	defer cancel()
	var err error
	if mark {
		err = s.store.MarkTurnRunning(ctx, event.TurnID, event.SessionID)
	} else {
		err = s.store.ClearTurnRunning(ctx, event.TurnID)
	}
	if err == nil || s.logger == nil {
		return
	}
	s.logger.Warn("record turn state",
		observability.Component("app.turnstate"),
		observability.SessionID(event.SessionID),
		observability.TurnID(event.TurnID),
		observability.Err(err))
}

// ContractSessionService returns the internal SessionService implementation.
func (r *Runtime) ContractSessionService() contract.SessionService {
	return contractSessionService{runtime: r}
}

// ContractCommandService returns the internal CommandService implementation.
func (r *Runtime) ContractCommandService() contract.CommandService {
	return &contractCommandService{runtime: r}
}

// ContractModelService returns the internal ModelService implementation.
func (r *Runtime) ContractModelService() contract.ModelService {
	return contractModelService{runtime: r}
}

type contractSessionService struct{ runtime *Runtime }

func (s contractSessionService) Resolve(ctx context.Context, identifier string) (contract.SessionRef, error) {
	state, err := s.runtime.resolveSessionState(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return contractRefFromState(state), nil
}

func contractRefFromState(state sessionState) contract.SessionRef {
	return state.ContractRef()
}

func (s contractSessionService) Open(ctx context.Context, key, workspace string) (contract.SessionRef, error) {
	if _, err := s.runtime.OpenSession(ctx, key, workspace); err != nil {
		return contract.SessionRef{}, err
	}
	state, err := s.runtime.activeSessionState(ctx, key)
	if err != nil {
		return contract.SessionRef{}, err
	}
	state.Active = true
	return contractRefFromState(state), nil
}

func (s contractSessionService) Submit(ctx context.Context, key string, input contract.SessionInput) (contract.Submission, error) {
	parts := make([]model.ContentPart, 0, len(input.Attachments))
	for _, ref := range input.Attachments {
		parts = append(parts, model.ContentPart{Type: model.ContentFile, Ref: ref})
	}
	var delivery *model.TurnDelivery
	if input.Delivery != nil {
		delivery = &model.TurnDelivery{Target: model.TurnDeliveryTarget{
			Channel: input.Delivery.Channel, Account: input.Delivery.Account,
			Peer: input.Delivery.Peer, Thread: input.Delivery.Thread,
			ReplyTo: input.Delivery.ReplyTo, PrincipalID: input.Delivery.PrincipalID,
			BindingID: input.Delivery.BindingID,
		}}
	}
	submitted, queueID, err := s.runtime.submitContent(ctx, key, input.Text, parts,
		input.Queue, input.QueueID, delivery)
	if err != nil {
		return contract.Submission{}, err
	}
	return contract.Submission{Key: submitted.Key, ID: submitted.SessionID,
		Queued: submitted.Queued, QueueID: queueID}, nil
}

func (s contractSessionService) Subscribe(ctx context.Context, key string) (contract.EventStream, error) {
	internal, err := s.SubscribeInternal(ctx, key)
	if err != nil {
		return nil, err
	}
	return kernel.NewPublicEventStream(internal), nil
}

// SubscribeInternal exposes the runtime's internal segment identity to
// trusted delivery adapters without serializing it on public streams.
func (s contractSessionService) SubscribeInternal(ctx context.Context, key string) (contract.InternalEventStream, error) {
	stream, err := s.runtime.Subscribe(ctx, key)
	if err != nil {
		return nil, err
	}
	return kernel.NewInternalEventStream(stream), nil
}

func (s contractSessionService) Stop(ctx context.Context, key string) (bool, error) {
	return s.runtime.Interrupt(ctx, key)
}

func (s contractSessionService) Status(ctx context.Context, key string) (contract.SessionRef, error) {
	state, stateErr := s.runtime.activeSessionState(ctx, key)
	if stateErr == nil {
		return contractRefFromState(state), nil
	}
	binding, bindErr := s.runtime.sessionBinding(ctx, key)
	if bindErr != nil {
		return contract.SessionRef{}, stateErr
	}
	stored, sessionErr := s.runtime.sessionRecord(ctx, binding.ActiveSessionID)
	if sessionErr != nil {
		return contract.SessionRef{}, stateErr
	}
	stableID, stableErr := s.runtime.sessionStableID(ctx, stored.ConversationID)
	if stableErr != nil {
		return contract.SessionRef{}, stableErr
	}
	ref := contract.SessionRef{ID: stableID, Key: key, Model: stored.Model,
		Status: string(stored.Status), Source: string(stored.Source)}
	if conversation, convErr := s.runtime.sessionConversation(ctx, stored.ConversationID); convErr == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	return ref, nil
}

func (s contractSessionService) Messages(ctx context.Context, identifier string, limit int) (contract.Messages, error) {
	page, err := s.runtime.Messages(ctx, identifier, limit)
	if err != nil {
		return contract.Messages{}, err
	}
	out := contract.Messages{ID: page.SessionID,
		Messages: make([]contract.Message, 0, len(page.Messages))}
	for _, item := range page.Messages {
		out.Messages = append(out.Messages, contract.Message{ID: item.ID, Role: item.Role,
			Text: item.Text, HasToolCalls: item.HasToolCalls, CreatedAt: item.CreatedAt})
	}
	return out, nil
}

func (s contractSessionService) MessagesForSession(ctx context.Context, sessionID string, limit int) (contract.Messages, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return contract.Messages{}, model.NewError(model.CodeInvalidInput, "app.contract.messages", "session id is empty")
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	history, err := s.runtime.sessionMessages(ctx, sessionID)
	if err != nil {
		return contract.Messages{}, err
	}
	stableID := sessionID
	if stored, getErr := s.runtime.sessionRecord(ctx, sessionID); getErr == nil {
		if id, stableErr := s.runtime.sessionStableID(ctx, stored.ConversationID); stableErr == nil {
			stableID = id
		}
	}
	out := contract.Messages{ID: stableID,
		Messages: make([]contract.Message, 0, len(history))}
	for _, message := range history {
		if message.Role != model.RoleUser && message.Role != model.RoleAssistant {
			continue
		}
		out.Messages = append(out.Messages, contract.Message{ID: message.ID, Role: string(message.Role),
			Text: message.Text(), HasToolCalls: message.HasToolCalls(), CreatedAt: message.CreatedAt})
	}
	if len(out.Messages) > limit {
		out.Messages = out.Messages[len(out.Messages)-limit:]
	}
	return out, nil
}

func (s contractSessionService) Compact(ctx context.Context, key string) (string, error) {
	commands, err := s.runtime.contractCommandPlane()
	if err != nil {
		return "", err
	}
	response, err := commands.Command(ctx, key, "/compact", false)
	if err != nil {
		return "", err
	}
	return response.Text, nil
}

func (s contractSessionService) Resume(ctx context.Context, identifier string, request contract.ResumeRequest) (contract.SessionRef, error) {
	result, err := s.runtime.resumeSession(ctx, identifier, request)
	key, sessionID := result.SessionKey, result.SessionID
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, key, sessionID, ""), nil
}

func (s contractSessionService) Fork(ctx context.Context, identifier string, request contract.ForkRequest) (contract.SessionRef, error) {
	result, err := s.runtime.forkSession(ctx, identifier, request)
	key, sessionID := result.SessionKey, result.SessionID
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, key, sessionID, ""), nil
}

func (s contractSessionService) Archive(ctx context.Context, identifier string, request contract.ArchiveRequest) (contract.SessionRef, error) {
	result, err := s.runtime.archiveSession(ctx, identifier, request)
	key, sessionID := result.SessionKey, result.SessionID
	if err != nil {
		return contract.SessionRef{}, err
	}
	ref := s.refForKey(ctx, key, sessionID, "")
	ref.Archived = true
	return ref, nil
}

func (s contractSessionService) Unarchive(ctx context.Context, identifier string) (contract.SessionRef, error) {
	result, err := s.runtime.unarchiveSession(ctx, identifier)
	key, sessionID := result.SessionKey, result.SessionID
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, key, sessionID, ""), nil
}

func (s contractSessionService) refForKey(ctx context.Context, key, sessionID, conversationID string) contract.SessionRef {
	ref := contract.SessionRef{ID: sessionID, Key: key}
	if key != "" {
		if binding, err := s.runtime.sessionBinding(ctx, key); err == nil {
			if conversationID == "" {
				conversationID = binding.ConversationID
			}
			if stored, err := s.runtime.sessionRecord(ctx, binding.ActiveSessionID); err == nil {
				ref.Model = stored.Model
				if ref.ID == "" {
					ref.ID = stored.ID
				}
			}
		}
	}
	if conversation, err := s.runtime.sessionConversation(ctx, conversationID); err == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	if conversationID != "" {
		if stableID, err := s.runtime.sessionStableID(ctx, conversationID); err == nil {
			ref.ID = stableID
		}
	}
	return ref
}

type contractCommandService struct {
	runtime *Runtime
	once    sync.Once
	plane   *localCommandPlane
	err     error
}

func (s *contractCommandService) Execute(ctx context.Context, request contract.CommandRequest) (contract.CommandResult, error) {
	s.once.Do(func() { s.plane, s.err = newLocalCommandPlane(s.runtime) })
	if s.err != nil {
		return contract.CommandResult{}, s.err
	}
	key := request.Session.Key
	if key == "" {
		key = request.Session.ID
	}
	response, err := s.plane.Command(ctx, key, request.Text, request.Queue)
	if err != nil {
		return contract.CommandResult{}, err
	}
	outcome := contract.CommandOutcome(response.Outcome)
	stableID := response.SessionID
	if stableID == "" && key != "" {
		stableID, _ = s.runtime.sessionPublicID(ctx, key)
	}
	return contract.CommandResult{Outcome: outcome, Text: response.Text,
		Name: response.Name, Rejection: response.Rejection, ID: stableID,
		QueueMode: response.QueueMode, Queued: response.Queued,
		ErrorCode: response.ErrorCode, RetryAfterMS: response.RetryAfterMS}, nil
}

func (r *Runtime) contractCommandPlane() (*localCommandPlane, error) {
	r.contractMu.Lock()
	defer r.contractMu.Unlock()
	if r.contractPlane != nil {
		return r.contractPlane, nil
	}
	plane, err := newLocalCommandPlane(r)
	if err != nil {
		return nil, err
	}
	r.contractPlane = plane
	return plane, nil
}

type contractModelService struct{ runtime *Runtime }

func (s contractModelService) Catalog(ctx context.Context) (contract.ModelCatalog, error) {
	catalog, err := s.runtime.ModelCatalog(ctx)
	if err != nil {
		return contract.ModelCatalog{}, err
	}
	out := contract.ModelCatalog{Default: catalog.Default, Models: make([]contract.ModelInfo, 0, len(catalog.Models))}
	for _, item := range catalog.Models {
		out.Models = append(out.Models, contract.ModelInfo{ID: item.ID, Provider: item.Provider,
			Model: item.Model, DisplayName: item.DisplayName, ContextWindow: item.ContextWindow,
			MaxOutputTokens: item.MaxOutputTokens, SupportsTools: item.SupportsTools,
			SupportsVision: item.SupportsVision, SupportsReasoning: item.SupportsReasoning,
			Priced: item.Priced, Available: item.Available})
	}
	return out, nil
}

func (s contractModelService) State(ctx context.Context, key string) (contract.ModelState, error) {
	return s.runtime.contractModelState(ctx, key)
}

func (s contractModelService) Switch(ctx context.Context, key, modelSpec string) (contract.ModelState, error) {
	if _, err := s.runtime.SwitchModel(ctx, key, modelSpec); err != nil {
		return contract.ModelState{}, err
	}
	return s.State(ctx, key)
}

var _ contract.SessionService = contractSessionService{}
var _ contract.CommandService = (*contractCommandService)(nil)
var _ contract.ModelService = contractModelService{}
var _ = errors.New
