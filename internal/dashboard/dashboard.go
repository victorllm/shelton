// Package dashboard serves the embedded local web dashboard. It is a thin
// HTTP layer over a read-mostly data interface implemented by the resident
// runtime; it never opens SQLite or bypasses approvals itself.
//
// The static shell is deliberately unauthenticated (it contains no data) so a
// browser can load it and collect the local API bearer token. Every data
// endpoint stays behind the local API's bearer authentication when the server
// listens on TCP. Mutating requests additionally require a same-origin
// dashboard header and an explicit confirmation flag.
package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/web"
)

const (
	defaultSessionLimit = 50
	maxSessionLimit     = 200
	defaultHistoryLimit = 200
	maxHistoryLimit     = 500
	defaultLogLimit     = 200
	maxLogLimit         = 500
	maxRequestBody      = 64 << 10
)

// Data is the dashboard's read model. It is implemented by app.Runtime so the
// dashboard shares the runtime's Store, memory, skills and cron service instead
// of opening the profile database itself.
type Data interface {
	DashboardSessions(ctx context.Context, limit int) ([]SessionInfo, error)
	DashboardSession(ctx context.Context, sessionID string, limit int) (SessionDetail, error)
	DashboardMemory(ctx context.Context) ([]MemorySection, error)
	DashboardSkills(ctx context.Context) ([]SkillInfo, error)
	DashboardCron(ctx context.Context) ([]CronJobInfo, error)
	DashboardCronRuns(ctx context.Context, ref string, limit int) ([]CronRunInfo, error)
	DashboardCronAction(ctx context.Context, action, ref string) (CronJobInfo, error)
	DashboardConfig(ctx context.Context) (ConfigInfo, error)
	DashboardAudit(ctx context.Context, limit int) ([]observability.AuditEvent, error)
	DashboardUsage(ctx context.Context, query UsageQuery) (model.UsageSummary, error)
}

// ArchivedSessionData is the optional dashboard extension for archived lists.
type ArchivedSessionData interface {
	DashboardSessionsWithArchived(ctx context.Context, limit int, includeArchived bool) ([]SessionInfo, error)
}

// SessionInfo is one session row in the dashboard list.
type QueueInfo struct {
	Queued         int        `json:"queued"`
	Dispatched     int        `json:"dispatched"`
	Interrupted    int        `json:"interrupted"`
	Terminal       int        `json:"terminal"`
	OldestQueuedAt *time.Time `json:"oldest_queued_at,omitempty"`
}

type SessionInfo struct {
	// ID is the stable public session id.
	ID string `json:"id"`
	// ConversationID and SessionKey are internal binding details and are
	// never serialized. Live reports whether a keyed session can stream live.
	ConversationID    string      `json:"-"`
	ConversationKind  string      `json:"conversation_kind"`
	ConversationTitle string      `json:"conversation_title,omitempty"`
	SessionKey        string      `json:"-"`
	Live              bool        `json:"live,omitempty"`
	Archived          bool        `json:"archived,omitempty"`
	Source            string      `json:"source"`
	Model             string      `json:"model,omitempty"`
	Status            string      `json:"status"`
	StartedAt         time.Time   `json:"started_at"`
	EndedAt           *time.Time  `json:"ended_at,omitempty"`
	EndReason         string      `json:"end_reason,omitempty"`
	MessageCount      int         `json:"message_count"`
	ToolCallCount     int         `json:"tool_call_count"`
	Usage             model.Usage `json:"usage"`
	Queue             QueueInfo   `json:"queue"`
}

// MessageInfo is one bounded, redacted transcript row.
type MessageInfo struct {
	ID           string    `json:"id"`
	Role         string    `json:"role"`
	ToolName     string    `json:"tool_name,omitempty"`
	Text         string    `json:"text"`
	HasToolCalls bool      `json:"has_tool_calls,omitempty"`
	CreatedAt    time.Time `json:"created_at,omitempty"`
}

// SessionDetail is one session plus its bounded transcript.
type SessionDetail struct {
	SessionInfo
	Messages  []MessageInfo `json:"messages"`
	Truncated bool          `json:"truncated,omitempty"`
}

// MemorySection is MEMORY.md or USER.md with its usage meter.
type MemorySection struct {
	Target    string   `json:"target"`
	Entries   []string `json:"entries"`
	Chars     int      `json:"chars"`
	Limit     int      `json:"limit"`
	Remaining int      `json:"remaining"`
	Percent   int      `json:"percent"`
}

// SkillInfo is one discovered skill.
type SkillInfo struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Category    string   `json:"category"`
	Version     string   `json:"version,omitempty"`
	Platforms   []string `json:"platforms,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Source      string   `json:"source"`
	ReadOnly    bool     `json:"read_only"`
}

// DeliveryInfo intentionally omits the chat id; the dashboard shows that a
// destination exists without exposing the full routing key.
type DeliveryInfo struct {
	Platform string `json:"platform"`
}

// CronJobInfo is one scheduled job with prompt/script bodies redacted.
type CronJobInfo struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	ScheduleKind string        `json:"schedule_kind"`
	ScheduleExpr string        `json:"schedule_expr"`
	Timezone     string        `json:"timezone,omitempty"`
	Prompt       string        `json:"prompt,omitempty"`
	Skills       []string      `json:"skills,omitempty"`
	Workdir      string        `json:"workdir,omitempty"`
	Script       bool          `json:"script"`
	Delivery     *DeliveryInfo `json:"delivery,omitempty"`
	Paused       bool          `json:"paused"`
	NextRunAt    time.Time     `json:"next_run_at,omitempty"`
	LastRunAt    time.Time     `json:"last_run_at,omitempty"`
	LastStatus   string        `json:"last_status,omitempty"`
	LastError    string        `json:"last_error,omitempty"`
	CreatedAt    time.Time     `json:"created_at"`
	UpdatedAt    time.Time     `json:"updated_at"`
}

// CronRunInfo is one bounded, redacted cron run.
type CronRunInfo struct {
	ID        string     `json:"id"`
	JobID     string     `json:"job_id"`
	SessionID string     `json:"session_id,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Status    string     `json:"status"`
	Output    string     `json:"output,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// ModelInfo is the safe subset of model configuration.
type ModelInfo struct {
	Default         string   `json:"default"`
	Fallbacks       []string `json:"fallbacks,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	Temperature     float64  `json:"temperature"`
}

// ProviderInfo describes a provider without exposing credential material.
type ProviderInfo struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	BaseURL  string   `json:"base_url,omitempty"`
	KeyEnv   []string `json:"key_env,omitempty"`
	KeyCount int      `json:"key_count"`
	HasKey   bool     `json:"has_key"`
}

// AuxInfo is one auxiliary route.
type AuxInfo struct {
	Task      string   `json:"task"`
	Provider  string   `json:"provider,omitempty"`
	Model     string   `json:"model,omitempty"`
	Fallbacks []string `json:"fallbacks,omitempty"`
}

// AgentInfo is the safe subset of agent limits.
type AgentInfo struct {
	Workspace            string  `json:"workspace"`
	MaxIterations        int     `json:"max_iterations"`
	MaxTokensPerTurn     int     `json:"max_tokens_per_turn"`
	MaxCostPerSessionUSD float64 `json:"max_cost_per_session_usd"`
	InterruptBehavior    string  `json:"interrupt_behavior"`
}

// TerminalInfo describes the execution backend without secrets or key paths.
type TerminalInfo struct {
	Backend        string `json:"backend"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	MaxOutputChars int    `json:"max_output_chars"`
	DockerImage    string `json:"docker_image,omitempty"`
	DockerNetwork  string `json:"docker_network,omitempty"`
	SSHHost        string `json:"ssh_host,omitempty"`
	SSHUser        string `json:"ssh_user,omitempty"`
	SSHWorkspace   string `json:"ssh_workspace,omitempty"`
}

// ApprovalsInfo is the safe subset of approval policy.
type ApprovalsInfo struct {
	Mode             string `json:"mode"`
	TimeoutSeconds   int    `json:"timeout_seconds"`
	CronMode         string `json:"cron_mode"`
	AllowlistEntries int    `json:"allowlist_entries"`
}

// GatewayInfo reports adapter state without listing users or secrets.
type GatewayInfo struct {
	Enabled         bool `json:"enabled"`
	DefaultDeny     bool `json:"default_deny"`
	Pairing         bool `json:"pairing"`
	TelegramEnabled bool `json:"telegram_enabled"`
	WebhookEnabled  bool `json:"webhook_enabled"`
	WebhookRoutes   int  `json:"webhook_routes"`
}

// CronInfo reports scheduler limits.
type CronInfo struct {
	Enabled               bool `json:"enabled"`
	MaxParallelJobs       int  `json:"max_parallel_jobs"`
	DefaultTimeoutSeconds int  `json:"default_timeout_seconds"`
	CatchUpGraceSeconds   int  `json:"catch_up_grace_seconds"`
}

// DelegationInfo reports child-agent limits.
type DelegationInfo struct {
	Enabled               bool   `json:"enabled"`
	MaxConcurrentChildren int    `json:"max_concurrent_children"`
	MaxIterations         int    `json:"max_iterations"`
	MaxSpawnDepth         int    `json:"max_spawn_depth"`
	Model                 string `json:"model,omitempty"`
}

// MemoryInfo reports memory limits.
type MemoryInfo struct {
	MemoryLimitChars int  `json:"memory_limit_chars"`
	UserLimitChars   int  `json:"user_limit_chars"`
	AutoCurate       bool `json:"auto_curate"`
}

// SkillsInfo reports discovery limits.
type SkillsInfo struct {
	ExternalDirs     int  `json:"external_dirs"`
	IndexTokenBudget int  `json:"index_token_budget"`
	AllowAgentCreate bool `json:"allow_agent_create"`
}

// LoggingInfo reports log locations. Log files contain no credentials.
type LoggingInfo struct {
	Level     string `json:"level"`
	Format    string `json:"format"`
	File      string `json:"file,omitempty"`
	AuditFile string `json:"audit_file,omitempty"`
}

// ConfigInfo is the read-only, secret-free configuration view.
type ConfigInfo struct {
	Profile    string         `json:"profile"`
	Model      ModelInfo      `json:"model"`
	Providers  []ProviderInfo `json:"providers"`
	Auxiliary  []AuxInfo      `json:"auxiliary,omitempty"`
	Agent      AgentInfo      `json:"agent"`
	Terminal   TerminalInfo   `json:"terminal"`
	Approvals  ApprovalsInfo  `json:"approvals"`
	Gateway    GatewayInfo    `json:"gateway"`
	Cron       CronInfo       `json:"cron"`
	Delegation DelegationInfo `json:"delegation"`
	Memory     MemoryInfo     `json:"memory"`
	Skills     SkillsInfo     `json:"skills"`
	Logging    LoggingInfo    `json:"logging"`
}

// UsageQuery is the dashboard's usage filter.
type UsageQuery struct {
	Since     *time.Time
	Until     *time.Time
	SessionID string
	Model     string
}

// Options configures a Dashboard.
type Options struct {
	Data   Data
	Logger *slog.Logger
}

// Dashboard serves the static shell and the dashboard data API.
type Dashboard struct {
	data   Data
	logger *slog.Logger
	static http.Handler
	api    http.Handler
}

// New validates options, loads the embedded assets and builds the handlers.
func New(options Options) (*Dashboard, error) {
	if options.Data == nil {
		return nil, errors.New("dashboard: data source is nil")
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	static, err := newStaticHandler()
	if err != nil {
		return nil, err
	}
	d := &Dashboard{data: options.Data, logger: logger, static: static}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sessions", d.handleSessions)
	mux.HandleFunc("GET /sessions/{id}", d.handleSession)
	mux.HandleFunc("GET /memory", d.handleMemory)
	mux.HandleFunc("GET /skills", d.handleSkills)
	mux.HandleFunc("GET /cron", d.handleCron)
	mux.HandleFunc("GET /cron/{id}/runs", d.handleCronRuns)
	mux.HandleFunc("POST /cron/{id}/pause", d.handleCronAction("pause"))
	mux.HandleFunc("POST /cron/{id}/resume", d.handleCronAction("resume"))
	mux.HandleFunc("POST /cron/{id}/run", d.handleCronAction("run"))
	mux.HandleFunc("GET /config", d.handleConfig)
	mux.HandleFunc("GET /logs", d.handleLogs)
	mux.HandleFunc("GET /usage", d.handleUsage)
	d.api = d.withGuards(mux)
	return d, nil
}

// StaticHandler serves index.html, app.js and style.css. It expects paths
// relative to the mount point ("/" for the index).
func (d *Dashboard) StaticHandler() http.Handler { return d.static }

// APIHandler serves the authenticated dashboard data API. It expects paths
// relative to its mount point.
func (d *Dashboard) APIHandler() http.Handler { return d.api }

func newStaticHandler() (http.Handler, error) {
	type asset struct {
		name        string
		contentType string
	}
	assets := map[string]asset{
		"/":           {name: "static/index.html", contentType: "text/html; charset=utf-8"},
		"/index.html": {name: "static/index.html", contentType: "text/html; charset=utf-8"},
		"/app.js":     {name: "static/app.js", contentType: "text/javascript; charset=utf-8"},
		"/style.css":  {name: "static/style.css", contentType: "text/css; charset=utf-8"},
	}
	loaded := make(map[string][]byte, len(assets))
	for path, item := range assets {
		content, err := web.Files.ReadFile(item.name)
		if err != nil {
			return nil, fmt.Errorf("dashboard: read embedded %s: %w", item.name, err)
		}
		loaded[path] = content
	}
	types := make(map[string]string, len(assets))
	for path, item := range assets {
		types[path] = item.contentType
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		path := r.URL.Path
		content, ok := loaded[path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		headers := w.Header()
		headers.Set("Content-Type", types[path])
		headers.Set("Cache-Control", "no-store")
		headers.Set("Content-Security-Policy",
			"default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
				"connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		headers.Set("X-Content-Type-Options", "nosniff")
		headers.Set("X-Frame-Options", "DENY")
		headers.Set("Referrer-Policy", "no-referrer")
		headers.Set("Cross-Origin-Resource-Policy", "same-origin")
		http.ServeContent(w, r, path, time.Time{}, bytes.NewReader(content))
	}), nil
}

// withGuards applies same-origin/CSRF checks to mutations and disables caching
// for every API response.
func (d *Dashboard) withGuards(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if err := checkSameOrigin(r); err != nil {
				writeError(w, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// checkSameOrigin rejects cross-site mutations. The bearer token already makes
// cross-site form posts ineffective when TCP authentication is on; this is
// defense in depth for the Unix-socket/no-token mode and for future cookie use.
func checkSameOrigin(r *http.Request) error {
	if strings.TrimSpace(r.Header.Get("X-Shelton-Dashboard")) != "1" {
		return model.NewError(model.CodeForbidden, "dashboard.csrf",
			"missing X-Shelton-Dashboard header")
	}
	switch site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site {
	case "", "same-origin", "none":
	default:
		return model.NewError(model.CodeForbidden, "dashboard.csrf",
			fmt.Sprintf("cross-site request rejected (%s)", site))
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return nil
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || !strings.EqualFold(parsed.Host, r.Host) {
		return model.NewError(model.CodeForbidden, "dashboard.csrf", "origin does not match host")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return model.NewError(model.CodeForbidden, "dashboard.csrf", "unsupported origin scheme")
	}
	return nil
}

func (d *Dashboard) handleSessions(w http.ResponseWriter, r *http.Request) {
	limit := parseLimit(r, defaultSessionLimit, maxSessionLimit)
	includeArchived := r.URL.Query().Get("include_archived") == "true" || r.URL.Query().Get("include_archived") == "1"
	var sessions []SessionInfo
	var err error
	if includeArchived {
		if extended, ok := d.data.(ArchivedSessionData); ok {
			sessions, err = extended.DashboardSessionsWithArchived(r.Context(), limit, true)
		} else {
			sessions, err = d.data.DashboardSessions(r.Context(), limit)
		}
	} else {
		sessions, err = d.data.DashboardSessions(r.Context(), limit)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sessions)
}

func (d *Dashboard) handleSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, model.NewError(model.CodeInvalidInput, "dashboard.session", "session id is required"))
		return
	}
	limit := parseLimit(r, defaultHistoryLimit, maxHistoryLimit)
	detail, err := d.data.DashboardSession(r.Context(), id, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (d *Dashboard) handleMemory(w http.ResponseWriter, r *http.Request) {
	sections, err := d.data.DashboardMemory(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sections)
}

func (d *Dashboard) handleSkills(w http.ResponseWriter, r *http.Request) {
	skills, err := d.data.DashboardSkills(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, skills)
}

func (d *Dashboard) handleCron(w http.ResponseWriter, r *http.Request) {
	jobs, err := d.data.DashboardCron(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, jobs)
}

func (d *Dashboard) handleCronRuns(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.PathValue("id"))
	if ref == "" {
		writeError(w, model.NewError(model.CodeInvalidInput, "dashboard.cron", "job id is required"))
		return
	}
	limit := parseLimit(r, 20, 100)
	runs, err := d.data.DashboardCronRuns(r.Context(), ref, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

type actionRequest struct {
	Confirm bool `json:"confirm"`
}

func (d *Dashboard) handleCronAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ref := strings.TrimSpace(r.PathValue("id"))
		if ref == "" {
			writeError(w, model.NewError(model.CodeInvalidInput, "dashboard.cron", "job id is required"))
			return
		}
		var request actionRequest
		if err := decodeJSON(w, r, &request); err != nil {
			writeError(w, err)
			return
		}
		if !request.Confirm {
			writeError(w, model.NewError(model.CodeInvalidInput, "dashboard.cron",
				"confirmed action requires confirm=true"))
			return
		}
		job, err := d.data.DashboardCronAction(r.Context(), action, ref)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, job)
	}
}

func (d *Dashboard) handleConfig(w http.ResponseWriter, r *http.Request) {
	config, err := d.data.DashboardConfig(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, config)
}

func (d *Dashboard) handleLogs(w http.ResponseWriter, r *http.Request) {
	limit := parseLimit(r, defaultLogLimit, maxLogLimit)
	events, err := d.data.DashboardAudit(r.Context(), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, events)
}

func (d *Dashboard) handleUsage(w http.ResponseWriter, r *http.Request) {
	since, err := parseTimeParam(r.URL.Query().Get("since"))
	if err != nil {
		writeError(w, model.WrapError(model.CodeInvalidInput, "dashboard.usage", err))
		return
	}
	until, err := parseTimeParam(r.URL.Query().Get("until"))
	if err != nil {
		writeError(w, model.WrapError(model.CodeInvalidInput, "dashboard.usage", err))
		return
	}
	query := UsageQuery{
		Since:     since,
		Until:     until,
		SessionID: strings.TrimSpace(r.URL.Query().Get("session")),
		Model:     strings.TrimSpace(r.URL.Query().Get("model")),
	}
	summary, err := d.data.DashboardUsage(r.Context(), query)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func parseLimit(r *http.Request, fallback, maximum int) int {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return fallback
	}
	if value > maximum {
		return maximum
	}
	return value
}

func parseTimeParam(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		utc := parsed.UTC()
		return &utc, nil
	}
	if parsed, err := time.Parse("2006-01-02", raw); err == nil {
		utc := parsed.UTC()
		return &utc, nil
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		utc := time.Unix(seconds, 0).UTC()
		return &utc, nil
	}
	return nil, fmt.Errorf("invalid time %q; use RFC3339, YYYY-MM-DD or Unix seconds", raw)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return model.WrapError(model.CodeInvalidInput, "dashboard.decode", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		return model.WrapError(model.CodeInvalidInput, "dashboard.decode", err)
	}
	return nil
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, err error) {
	code := model.CodeOf(err)
	if code == "" || code == model.CodeUnknown {
		code = model.CodeInternal
	}
	status := http.StatusInternalServerError
	switch code {
	case model.CodeInvalidInput, model.CodeInvalidMessage, model.CodeInvalidSequence:
		status = http.StatusBadRequest
	case model.CodeUnauthorized:
		status = http.StatusUnauthorized
	case model.CodeForbidden, model.CodeSecurity:
		status = http.StatusForbidden
	case model.CodeNotFound:
		status = http.StatusNotFound
	case model.CodeConflict:
		status = http.StatusConflict
	case model.CodeRateLimited:
		status = http.StatusTooManyRequests
	case model.CodeTimeout, model.CodeCanceled:
		status = http.StatusRequestTimeout
	case model.CodeUnavailable:
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, errorBody{Error: errorDetail{Code: string(code), Message: err.Error()}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
}
