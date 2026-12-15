package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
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
	// defaultSessionCacheSize is the design default for resident session
	// actors. It is a soft cap: protected sessions may exceed it.
	defaultSessionCacheSize = 128
	// defaultSessionIdleTimeout is the design default idle eviction age.
	defaultSessionIdleTimeout = 45 * time.Minute
	// sessionReapInterval is how often the idle reaper scans the cache.
	sessionReapInterval = time.Minute
)

// RuntimeOptions configures the resident runtime. Home, Profile and
// ConfigFile follow config.LoadAndValidate precedence.
type RuntimeOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	// Version is recorded in the profile lock for diagnostics.
	Version string
	// CuratorReviewDelay overrides the idle review debounce; zero uses
	// curator.DefaultReviewDelay. Tests use a short value.
	CuratorReviewDelay time.Duration
}

// Runtime is the resident Shelton runtime: one process per profile that owns
// SQLite, the agent runners, session actors, approvals and the local API's
// dependencies. Frontends must use the local API instead of opening the
// database directly (design.md §2.2).
type Runtime struct {
	cfg         *config.Config
	settingsPtr atomic.Pointer[RuntimeSettings]
	paths       config.Paths
	env         map[string]string
	logger      *slog.Logger
	store       *sqlite.Store
	router      *provider.Router
	// attachments stores user-provided images and text files behind opaque
	// att_<sha256> references; messages never contain binary payloads.
	attachments *attachment.Store
	// toolSet is the frozen tool snapshot shared by every session runner that
	// uses the default workspace.
	toolSet   *tool.Set
	snapshots *tool.SnapshotStore
	leveler   *observability.DynamicLeveler
	memories  *memorystore.Manager
	skills    *skillstore.Manager
	tools     *chatTools
	mcp       *mcpclient.Manager
	// workspaces enforces the per-session workspace allowlist. Sessions bound
	// to a non-default workspace get their own tool stack (environment,
	// checkpoints, process manager and registry) while sharing the
	// process-wide MCP manager.
	workspaces       *workspacePolicy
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
	turnCounters *turnCounters
	// metrics holds low-cardinality duration histograms for /local/metrics.
	metrics *metricsHistograms
	// titles generates automatic conversation titles in the background.
	titles *titleGenerator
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
func OpenRuntime(ctx context.Context, options RuntimeOptions) (*Runtime, error) {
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
		Policy:            approvalPolicyRules(cfg),
		SessionGrantStore: newFileSessionGrantStore(res.Paths.RunDir()),
		AlwaysGrantStore:  alwaysGrantStoreFor(cfg, res.Paths.RunDir()),
		AlwaysGrantTTL:    alwaysGrantTTL(cfg),
		EventSink:         &auditEventSink{next: approvalRouter, audit: audit},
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

	workspaces, err := newWorkspacePolicy(cfg)
	if err != nil {
		return nil, err
	}
	composed, err := newChatTools(ctx, cfg, res.Paths, memories, approvals, cronService, store,
		res.Env, options.Version, logger, chatToolsConfig{workspace: workspaces.Default()})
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
		logger, composed.registry, composed.MCP(), audit, budgetCounters, nil)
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
		cfg:                cfg,
		attachments:        attachmentStore,
		backgroundCtx:      backgroundCtx,
		backgroundCancel:   backgroundCancel,
		paths:              res.Paths,
		env:                res.Env,
		logger:             logger,
		store:              store,
		router:             router,
		toolSet:            availableTools,
		leveler:            leveler,
		snapshots:          tool.NewSnapshotStore(8),
		memories:           memories,
		skills:             skills,
		tools:              composed,
		mcp:                composed.MCP(),
		audit:              audit,
		cronService:        cronService,
		cronApprovals:      cronApprovals,
		subagents:          subagents,
		budgetCounters:     budgetCounters,
		turnCounters:       &turnCounters{},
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
		sessionCacheSize:   effectiveSessionCacheSize(cfg.Server.SessionCacheSize),
		sessionIdleTimeout: effectiveSessionIdleTimeout(cfg.Server.SessionIdleTimeoutSeconds),
	}
	runtime.titles = newTitleGenerator(titleGeneratorOptions{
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
	now := time.Now().UTC()
	runtime.settingsPtr.Store(&RuntimeSettings{Config: runtime.cfg, Env: runtime.env, Revision: 1, StartedAt: now, LoadedAt: now})
	return runtime, nil
}

// Config returns the effective configuration. Callers must not mutate it.
func (r *Runtime) Config() *config.Config { return r.cfg }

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

type sessionCacheStats struct {
	Active    int
	Limit     int
	Evictions uint64
	OverCap   bool
}

func effectiveSessionCacheSize(value int) int {
	if value <= 0 {
		return defaultSessionCacheSize
	}
	return value
}

func effectiveSessionIdleTimeout(seconds int) time.Duration {
	if seconds <= 0 {
		return defaultSessionIdleTimeout
	}
	return time.Duration(seconds) * time.Second
}

func (r *Runtime) sessionLimitLocked() int {
	if r.sessionCacheSize <= 0 {
		return defaultSessionCacheSize
	}
	return r.sessionCacheSize
}

func (r *Runtime) sessionIdleLocked() time.Duration {
	if r.sessionIdleTimeout <= 0 {
		return defaultSessionIdleTimeout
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
func (r *Runtime) sessionStats() sessionCacheStats {
	if r == nil {
		return sessionCacheStats{Limit: defaultSessionCacheSize}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	limit := r.sessionLimitLocked()
	active := len(r.sessions)
	return sessionCacheStats{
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

// Submit implements localapi.Runtime.
func (r *Runtime) Submit(ctx context.Context, key, text string, queue bool) (localapi.Submitted, error) {
	return r.SubmitContent(ctx, key, text, nil, queue)
}

// SubmitContent submits text plus attachment references. Attachments must
// already exist in this profile's attachment store; raw bytes are rejected.
func (r *Runtime) SubmitContent(ctx context.Context, key, text string,
	attachments []model.ContentPart, queue bool,
) (localapi.Submitted, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return localapi.Submitted{}, err
	}
	text = strings.TrimSpace(text)
	if text == "" && len(attachments) == 0 {
		return localapi.Submitted{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
			"message text is empty")
	}
	if len(attachments) > 0 {
		if r.cfg != nil && !r.cfg.Attachments.Enabled {
			return localapi.Submitted{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
				"attachments are disabled")
		}
		if len(attachments) > effectiveAttachmentMaxPerMessage(r.cfg) {
			return localapi.Submitted{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
				"too many attachments")
		}
		for index := range attachments {
			part := &attachments[index]
			if strings.TrimSpace(part.Ref) == "" {
				return localapi.Submitted{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
					"attachments must use a stored attachment reference")
			}
			if err := part.Validate(); err != nil {
				return localapi.Submitted{}, model.WrapErrorf(model.CodeInvalidInput,
					"app.runtime.submit", err, "attachment %d", index+1)
			}
		}
	}
	text, err = r.expandSkillCommand(ctx, text)
	if err != nil {
		return localapi.Submitted{}, err
	}
	// A model switch or skills reload mutates the runner. Submissions that
	// arrive during the switch are rejected instead of queueing onto the old
	// runner; the reader lock keeps the window race-free.
	if managed.switching.Load() {
		return localapi.Submitted{}, model.NewError(model.CodeConflict, "app.runtime.submit",
			"session is switching model or reloading skills; retry")
	}
	if err := r.refreshSessionToolsForTurn(ctx, managed); err != nil {
		return localapi.Submitted{}, err
	}
	managed.lifecycle.RLock()
	defer managed.lifecycle.RUnlock()
	if err := r.checkSessionOperation("app.runtime.submit", key, managed); err != nil {
		return localapi.Submitted{}, err
	}
	if managed.switching.Load() {
		return localapi.Submitted{}, model.NewError(model.CodeConflict, "app.runtime.submit",
			"session is switching model or reloading skills; retry")
	}
	settings := r.settings()
	versions := agent.AuditVersions{ConfigRevision: settings.Revision,
		ToolSnapshotVersion: managed.toolVersion, RuntimeStartedAt: settings.StartedAt}
	actorCtx := agent.WithAuditVersions(ctx, versions)
	var submitErr error
	if queue {
		submitErr = managed.actor.SubmitQueuedContent(actorCtx, text, attachments)
	} else {
		submitErr = managed.actor.SubmitContent(actorCtx, text, attachments)
	}
	if submitErr != nil {
		return localapi.Submitted{}, submitErr
	}
	publicID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return localapi.Submitted{}, err
	}
	return localapi.Submitted{
		Key:       managed.key,
		SessionID: publicID,
		Queued:    queue,
	}, nil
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
func (r *Runtime) Subscribe(ctx context.Context, key string) (localapi.EventStream, error) {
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
	managed, err := r.session(ctx, key)
	if err != nil {
		return localapi.SessionStatus{}, err
	}
	sessionID := managed.actor.SessionID()
	publicID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return localapi.SessionStatus{}, err
	}
	status := localapi.SessionStatus{
		Key:             managed.key,
		SessionID:       publicID,
		ActiveSessionID: sessionID,
		ConversationID:  managed.conversationID,
		State:           string(managed.actor.State()),
		QueueMode:       managed.actor.QueueMode(),
		Queued:          managed.actor.Pending(),
		Model:           managed.currentModel(),
		Workspace:       managed.workspace,
	}
	stored, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return localapi.SessionStatus{}, err
	}
	status.Status = string(stored.Status)
	status.Messages = stored.MessageCount
	status.PendingApprovals = managed.pendingApprovals(r.approvals.Pending())
	return status, nil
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
	r.audit.write(observability.AuditEvent{
		Time:           time.Now().UTC(),
		Type:           "session.model.changed",
		SessionID:      sessionID,
		ConversationID: conversationID,
		Detail:         fmt.Sprintf("from=%s to=%s", from, to),
	})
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
		if resolved != "" && !sameWorkspace(managed.workspace, resolved) {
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
		SessionID:       resolved.StableSessionID,
		ActiveSessionID: resolved.SessionID,
		ConversationID:  resolved.ConversationID,
		SessionKey:      resolved.SessionKey,
		Source:          string(resolved.Source),
		Status:          string(resolved.Status),
		Active:          resolved.Active,
	}, nil
}

// publicSessionID resolves the stable session id bound to key. It is read-only
// and returns "" when the key has no persisted binding yet.
func (r *Runtime) publicSessionID(ctx context.Context, key string) string {
	binding, err := r.store.Binding(ctx, key)
	if err != nil {
		return ""
	}
	publicID, err := r.store.StableSessionID(ctx, binding.ConversationID)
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
	conversationID, sessionID, err := r.createConversation(ctx, r.cfg.Model.Default, now, "", workspace)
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
	managed, err := r.newRuntimeSession(ctx, key, conversationID, sessionID, r.cfg.Model.Default, workspace)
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
		conversationID, sessionID, err := r.createConversation(ctx, r.cfg.Model.Default, now, "", workspace)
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
		return r.newRuntimeSession(ctx, key, conversationID, sessionID, r.cfg.Model.Default, workspace)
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
	if requested := strings.TrimSpace(requestedWorkspace); requested != "" && !sameWorkspace(requested, workspace) {
		return nil, model.NewError(model.CodeConflict, "app.runtime.workspace",
			"the session is already bound to a different workspace")
	}
	modelSpec := strings.TrimSpace(active.Model)
	if modelSpec == "" {
		modelSpec = r.cfg.Model.Default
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
		Model:           r.cfg.Model.Default,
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
	sink := &sessionEventSink{bus: events, observe: managed.observeEventSession, onEvent: managed.observeTurnEvent}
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
	var queueStore session.QueueStore
	var durableQueue *runtimeQueueStore
	if !strings.HasPrefix(key, "gw:") {
		durableQueue = newRuntimeQueueStore(r.store, key, conversationID, r.metrics)
		queueStore = durableQueue
	}
	actor, err := session.New(session.Options{
		SessionID:        sessionID,
		Key:              key,
		Runner:           runner,
		QueueWhenRunning: r.cfg.Agent.InterruptBehavior == "queue",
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
	summaryTarget, err := factory.AuxiliaryTarget(r.router, r.cfg.Auxiliary["compression"])
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.runtime.auxiliary", err)
	}
	temperature := r.cfg.Model.Temperature
	return agent.NewRunner(r.store, target, agent.Options{
		MaxIterations: r.cfg.Agent.MaxIterations,
		MaxTokens:     r.cfg.Model.MaxOutputTokens,
		Temperature:   &temperature,
		Logger:        r.logger,
		EventSink:     &auditEventSink{next: sink, audit: r.audit},
		Workspace:     workspace,
		Home:          r.paths.Home(),
		Memory:        r.memories,
		Skills:        r.skills,
		Notices:       r.subagents,
		Attachments:   attachmentResolver{store: r.attachments},

		ProtectLastN:           r.cfg.Context.ProtectLastN,
		PreflightThreshold:     r.cfg.Context.PreflightThreshold,
		MicroCompactChars:      r.cfg.Context.MicroCompactChars,
		ArtifactsDir:           r.paths.ArtifactsDir(),
		Tools:                  tools,
		ToolAudit:              r.audit,
		SummaryTarget:          summaryTarget,
		MaxTokensPerTurn:       r.cfg.Agent.MaxTokensPerTurn,
		MaxConversationCostUSD: r.cfg.Agent.MaxCostPerSessionUSD,
		ConversationUsage:      r.store,
		BudgetCounters:         r.budgetCounters,
		Metrics:                r.metrics,
		MetricsSource:          "runtime",
	})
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
	sink := &sessionEventSink{bus: s.events, observe: s.observeEventSession, onEvent: s.observeTurnEvent}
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

const backgroundCompactionTimeout = 5 * time.Minute

// scheduleBackgroundCompact starts at most one detached post-turn compaction
// for a gateway session. It never blocks the actor outcome loop.
func (r *Runtime) scheduleBackgroundCompact(managed *runtimeSession) {
	if managed == nil || r.cfg == nil || r.cfg.Context.GatewayThreshold <= 0 ||
		r.cfg.Context.GatewayThreshold >= 1 {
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
	should, estimate, err := managed.runner.ShouldCompactAt(ctx, sessionID, r.cfg.Context.GatewayThreshold)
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

// emitTitleEvent forwards title-generated budget events through the same
// session bus and audit pipeline as turn events.
func (s *runtimeSession) emitTitleEvent(event model.Event) {
	sink := &auditEventSink{
		next:  &sessionEventSink{bus: s.events, observe: s.observeEventSession},
		audit: s.runtime.audit,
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
	s.runtime.releaseWorkspaceStack(s.stack)
	s.stack = nil
	return closeErr
}

// sessionEventSink forwards runner events to the session bus and records any
// new segment ids for approval routing.
type sessionEventSink struct {
	bus     *agentevent.Bus
	observe func(string)
	onEvent func(model.Event)
}

func (s *sessionEventSink) Emit(ctx context.Context, event model.Event) {
	if s.observe != nil && event.SessionID != "" {
		s.observe(event.SessionID)
	}
	if s.onEvent != nil {
		s.onEvent(event)
	}
	s.bus.Emit(ctx, event)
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
