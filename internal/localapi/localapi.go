package localapi

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"shelton/internal/contract"
	"shelton/internal/model"
	"shelton/internal/session"
)

const (
	// maxRequestBody bounds one JSON request body.
	maxRequestBody = 1 << 20
	// maxAttachmentUploadBody bounds one base64 attachment upload.
	maxAttachmentUploadBody = 16 << 20
	// maxSessionQueueLimit caps the non-content queue view.
	maxSessionQueueLimit = 1000
	// defaultMessageLimit is the default history page size.
	defaultMessageLimit = 20
	// maxMessageLimit caps one history page.
	maxMessageLimit = 200
	// maxMessageTextBytes caps the optional per-message display truncation on
	// GET /local/sessions/{key}/messages. Clients that only need a bounded
	// preview (ACP history replay) can keep the response well under the JSON
	// response limit without changing the stored messages.
	maxMessageTextBytes = 64 << 10
	// heartbeatInterval keeps idle SSE streams and intermediaries alive.
	heartbeatInterval = 15 * time.Second
	// defaultGatewayEventLimit is the default page size for the gateway event
	// cursor; maxGatewayEventLimit bounds one page (design.md §27.5).
	defaultGatewayEventLimit = 100
	maxGatewayEventLimit     = 1000
	// maxGatewayEventStreams bounds concurrent SSE readers of the gateway
	// observation projection (design.md §30.6). Each stream holds one slot for
	// the lifetime of the connection; over the cap the endpoint answers 429.
	maxGatewayEventStreams = 16
	// gatewayEventStreamPage is the page size pulled per replay/follow read.
	gatewayEventStreamPage = 100
	// gatewayEventStreamPoll is the follow poll interval; the design range is
	// 500ms–1s and 500ms keeps latency bounded without busy-waiting.
	gatewayEventStreamPoll = 500 * time.Millisecond
	// metricsContentType is the Prometheus text exposition format (design.md
	// §28.4.1).
	metricsContentType = "text/plain; version=0.0.4; charset=utf-8"
)

// EventStream is one live event subscription owned by the runtime. The
// channel closes when the session ends or the runtime shuts down.
type EventStream interface {
	Events() <-chan model.Event
	Close()
}

// Runtime is the local API's view of the resident runtime. It is implemented
// by app.Runtime; the interface is declared here by the consumer.
type Runtime interface {
	// Submit accepts one user message for a session key. It returns once the
	// message is queued, not when the turn finishes.
	Submit(ctx context.Context, key, text string, queue bool) (Submitted, error)
	// Subscribe returns the live event stream for a session key, creating the
	// session if this is its first use.
	Subscribe(ctx context.Context, key string) (EventStream, error)
	// ResolveApproval resolves a pending approval. Decision "confirm" is the
	// second step of the two-step "always" flow.
	ResolveApproval(ctx context.Context, id, decision string) (ApprovalResult, error)
	// SessionStatus reports the current session segment and actor state.
	SessionStatus(ctx context.Context, key string) (SessionStatus, error)
	// SessionExists reports whether the key has a persisted binding. Unlike
	// SessionStatus it is strictly read-only and never creates a session.
	SessionExists(ctx context.Context, key string) (bool, error)
	// ResolveSession maps a session id or key to the conversation's active
	// segment and its attachable key. It never creates a session or actor.
	ResolveSession(ctx context.Context, identifier string) (SessionResolve, error)
	// OpenSession creates or reopens a session bound to workspace. The
	// workspace is fixed once the conversation exists; requesting a different
	// one for an existing session returns a conflict.
	OpenSession(ctx context.Context, key, workspace string) (SessionStatus, error)
	// Interrupt cancels the running turn, if any.
	Interrupt(ctx context.Context, key string) (bool, error)
	// NewSession starts a fresh conversation for the key and returns its
	// active session id.
	NewSession(ctx context.Context, key string) (string, error)
	// Messages returns a bounded page of user/assistant messages from the
	// active session segment, oldest first.
	Messages(ctx context.Context, key string, limit int) (Messages, error)
	// DeleteSession previews or performs the conversation-level cascade delete
	// for a session key while the runtime is live. Dry-run never writes; a real
	// delete requires Confirm.
	DeleteSession(ctx context.Context, key string, request SessionDeleteRequest) (SessionDeleteResult, error)
	// ResumeSession continues a conversation and optionally switches the key.
	ResumeSession(ctx context.Context, identifier string, request SessionResumeRequest) (SessionLifecycleResult, error)
	// ForkSession copies a conversation into an independent active conversation.
	ForkSession(ctx context.Context, identifier string, request SessionForkRequest) (SessionLifecycleResult, error)
	// ArchiveSession hides a conversation without deleting it.
	ArchiveSession(ctx context.Context, key string, request SessionArchiveRequest) (SessionLifecycleResult, error)
	// UnarchiveSession restores a hidden conversation.
	UnarchiveSession(ctx context.Context, key string) (SessionLifecycleResult, error)
}

// Submitted is the response to a message submission.
type Submitted struct {
	Key       string `json:"key"`
	SessionID string `json:"session_id"`
	Queued    bool   `json:"queued"`
}

// ApprovalResult reports a resolved approval. ConfirmationRequired is true
// after the first "always" call: the frontend must call again with "confirm".
type ApprovalResult struct {
	ApprovalID           string `json:"approval_id"`
	Decision             string `json:"decision"`
	ConfirmationRequired bool   `json:"confirmation_required,omitempty"`
}

// FeatureControlPlane advertises that the runtime routes local input through
// the gateway local channel and unified command service. Clients that see it
// may use POST /local/sessions/{key}/commands instead of parsing commands
// themselves.
const FeatureControlPlane = "control_plane"

// FeatureAttachments advertises the attachment upload and content submission
// endpoints. Clients that do not see it must stay text-only.
const FeatureAttachments = "attachments"

// FeatureQueue advertises the read-only durable queue endpoint.
const FeatureQueue = "queue"

// ModelCatalogRuntime is the optional model catalog surface.
type ModelCatalogRuntime interface {
	ModelCatalog(ctx context.Context) (ModelCatalogResponse, error)
}

// SessionModelStateRuntime returns the enriched session model state.
type SessionModelStateRuntime interface {
	SessionModelState(ctx context.Context, key string) (SessionModelResponse, error)
}

// ModelInfo is the provider-independent model description exposed to clients.
type ModelInfo struct {
	ID                string `json:"id"`
	Provider          string `json:"provider"`
	Model             string `json:"model"`
	DisplayName       string `json:"display_name,omitempty"`
	ContextWindow     int    `json:"context_window,omitempty"`
	MaxOutputTokens   int    `json:"max_output_tokens,omitempty"`
	SupportsTools     bool   `json:"supports_tools"`
	SupportsVision    bool   `json:"supports_vision"`
	SupportsReasoning bool   `json:"supports_reasoning"`
	SupportsStreaming bool   `json:"supports_streaming"`
	Priced            bool   `json:"priced"`
	Available         bool   `json:"available"`
}

// ModelCatalogResponse lists configured models without secrets.
type ModelCatalogResponse struct {
	Default string      `json:"default"`
	Models  []ModelInfo `json:"models"`
}

// SessionModelLastTurn reports the most recent actual model call.
type SessionModelLastTurn struct {
	RequestedModel string `json:"requested_model,omitempty"`
	ActualProvider string `json:"actual_provider,omitempty"`
	ActualModel    string `json:"actual_model,omitempty"`
	FallbackUsed   bool   `json:"fallback_used"`
	CompletedAt    string `json:"completed_at,omitempty"`
}

// MCPRuntime is the optional MCP reload surface.
type MCPRuntime interface {
	ReloadMCP(ctx context.Context) ([]string, error)
}

// MCPServerState reports one server after reload.
type MCPServerState struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	ToolCount    int    `json:"tool_count"`
	ErrorSummary string `json:"error_summary,omitempty"`
}

// MCPReloadResponse reports reloaded tools, snapshot version and per-server state.
type MCPReloadResponse struct {
	Version  uint64           `json:"version,omitempty"`
	Tools    []string         `json:"tools"`
	Servers  []MCPServerState `json:"servers,omitempty"`
	Warnings []string         `json:"warnings,omitempty"`
}

// MCPReloadDetailedRuntime is the extended reload surface.
type MCPReloadDetailedRuntime interface {
	ReloadMCPDetailed(ctx context.Context) (MCPReloadResponse, error)
}

// ConfigReloadRuntime is the optional hot-reload surface.
type ConfigReloadRuntime interface {
	ReloadConfig(ctx context.Context) (ConfigReloadResponse, error)
}

// ConfigReloadResponse reports applied and rejected configuration fields.
type ConfigReloadResponse struct {
	Applied         []string `json:"applied,omitempty"`
	RestartRequired []string `json:"restart_required,omitempty"`
	Forbidden       []string `json:"forbidden,omitempty"`
	Revision        uint64   `json:"revision,omitempty"`
}

// ModelRuntime is the optional model switching surface.
type ModelRuntime interface {
	SwitchModel(ctx context.Context, key, modelSpec string) (string, error)
}

// SessionModelRequest changes the active segment model.
type SessionModelRequest struct {
	Model string `json:"model"`
}

// SessionModelResponse reports the active segment model.
type SessionModelResponse struct {
	Model     string                `json:"model"`
	SessionID string                `json:"session_id,omitempty"`
	Provider  string                `json:"provider,omitempty"`
	Source    string                `json:"source,omitempty"`
	Busy      bool                  `json:"busy,omitempty"`
	Archived  bool                  `json:"archived,omitempty"`
	ModelInfo *ModelInfo            `json:"model_info,omitempty"`
	LastTurn  *SessionModelLastTurn `json:"last_turn,omitempty"`
}

// FeatureAudit advertises the read-only redacted audit endpoint.
const FeatureAudit = "audit"

// AuditRuntime is the optional audit query surface.
type AuditRuntime interface {
	AuditQuery(ctx context.Context, query model.AuditQuery) (model.AuditResult, error)
}

// QueueRuntime is the optional durable queue inspection surface.
type QueueRuntime interface {
	SessionQueue(ctx context.Context, key string, limit int) (QueueStatus, error)
}

// QueueItem is a non-content queue summary.
type QueueItem struct {
	ID              string    `json:"id"`
	Source          string    `json:"source"`
	CreatedAt       time.Time `json:"created_at"`
	AttachmentCount int       `json:"attachment_count"`
	TextBytes       int       `json:"text_bytes"`
}

// QueueStatus is the read-only durable queue view for one session key.
type QueueStatus struct {
	Key    string      `json:"key"`
	Queued int         `json:"queued"`
	Items  []QueueItem `json:"items,omitempty"`
}

// ContentRuntime is the optional attachment-aware submit surface. It is
// implemented by app.Runtime; older/fake runtimes keep the text-only Runtime.
type ContentRuntime interface {
	SubmitContent(ctx context.Context, key, text string, attachments []model.ContentPart, queue bool) (Submitted, error)
	ImportAttachment(ctx context.Context, key, name, mimeType string, data []byte, source string) (model.ContentPart, error)
}

// CommandRuntime is the local API's view of the unified command service. It is
// implemented by the composition root, which resolves the local transport into
// a verified local_owner principal and dispatches through gateway.CommandService.
type CommandRuntime interface {
	// Command classifies and executes one local input line. Semantic refusals
	// are returned in the response; only infrastructure failures return an error.
	Command(ctx context.Context, key, text string, queue bool) (CommandResponse, error)
}

// Command outcome values. They mirror gateway.CommandOutcome without making
// the transport depend on the gateway package.
const (
	CommandOutcomeMessage  = "message"
	CommandOutcomeSkill    = "skill"
	CommandOutcomeHandled  = "handled"
	CommandOutcomeRejected = "rejected"
)

// CommandResponse is the unified result of one local command invocation. Text
// is the reply to render for handled and rejected outcomes, or the message to
// submit for message and skill outcomes. SessionID and QueueMode are hints for
// frontends that keep local state; they are empty/false when unknown.
type CommandResponse struct {
	Key       string `json:"key"`
	SessionID string `json:"session_id,omitempty"`
	Outcome   string `json:"outcome"`
	Name      string `json:"name,omitempty"`
	Text      string `json:"text,omitempty"`
	Rejection string `json:"rejection,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	// RetryAfterMS is set only for a rate-limited rejection.
	RetryAfterMS int64 `json:"retry_after_ms,omitempty"`
	Queued       bool  `json:"queued,omitempty"`
	QueueMode    bool  `json:"queue_mode"`
}

// GatewayEvent is one row of the bounded gateway observability projection. It
// deliberately excludes principal, inbox/outbox ids and payload fields; the
// summary is already sanitized and truncated at write time (design.md §26.14).
type GatewayEvent struct {
	Seq        int64     `json:"seq"`
	EventID    string    `json:"event_id"`
	Type       string    `json:"type"`
	Channel    string    `json:"channel"`
	SessionKey string    `json:"session_key"`
	Summary    string    `json:"summary"`
	CreatedAt  time.Time `json:"created_at"`
}

// GatewayEventPage is one bounded page of the gateway event projection.
type GatewayEventPage struct {
	Events    []GatewayEvent `json:"events"`
	Cursor    string         `json:"cursor"`
	HasMore   bool           `json:"has_more"`
	Reset     bool           `json:"reset"`
	OldestSeq int64          `json:"oldest_seq"`
	LatestSeq int64          `json:"latest_seq"`
}

// GatewayEventReader reads resumable pages of the gateway observability
// projection. It is implemented by the composition root on top of
// gateway.EventCursor; the interface is declared here by the consumer.
type GatewayEventReader interface {
	// Read returns events after cursor (oldest first) for one session key.
	// limit is already validated by the transport.
	Read(ctx context.Context, cursor, sessionKey string, limit int) (GatewayEventPage, error)
}

// MetricsProvider renders one Prometheus text exposition scrape. The provider
// owns collection bounds and degradation semantics; the transport only
// authenticates and serves the bytes (design.md §28.4.1).
type MetricsProvider interface {
	Metrics(ctx context.Context) string
}

// PendingApproval is one approval waiting for a frontend decision.
type PendingApproval struct {
	ID       string `json:"id"`
	ToolName string `json:"tool_name,omitempty"`
	Command  string `json:"command,omitempty"`
	Risk     string `json:"risk,omitempty"`
}

// SessionStatus is the local API's status snapshot for one session key.
type SessionStatus struct {
	Key string `json:"key"`
	// SessionID is the stable public session id.
	SessionID string `json:"session_id"`
	// ActiveSessionID is the internal active segment and is never serialized.
	ActiveSessionID string `json:"-"`
	// ConversationID is retained for internal callers and never serialized.
	ConversationID string `json:"-"`
	State          string `json:"state"`
	QueueMode      bool   `json:"queue_mode"`
	Queued         int    `json:"queued"`
	Model          string `json:"model"`
	// Workspace is the canonical working directory this session's tools run
	// in. ACP uses it to verify the editor's cwd and to restore it on load.
	Workspace        string            `json:"workspace,omitempty"`
	Status           string            `json:"status"`
	Messages         int               `json:"messages"`
	PendingApprovals []PendingApproval `json:"pending_approvals,omitempty"`
}

// SessionResolve is the attachable view of a session id or key. SessionID is
// the conversation's current active segment after compression.
type SessionResolve struct {
	SessionID string `json:"session_id"` // stable public session id
	// ActiveSessionID is internal to runtime callers and never serialized.
	ActiveSessionID string `json:"-"`
	ConversationID  string `json:"-"`
	SessionKey      string `json:"session_key"`
	Source          string `json:"source"`
	Status          string `json:"status"`
	Active          bool   `json:"active"`
}

// Message is one displayable conversation message. Tool traffic is omitted by
// the runtime; frontends use the event stream for live tool progress.
type Message struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Text string `json:"text"`
	// HasToolCalls marks an intermediate assistant message that requested
	// tools. Attach uses it to print only final assistant answers.
	HasToolCalls bool      `json:"has_tool_calls,omitempty"`
	CreatedAt    time.Time `json:"created_at,omitempty"`
}

// Messages is one bounded history page, oldest first.
type Messages struct {
	Key       string    `json:"key"`
	SessionID string    `json:"session_id"`
	Messages  []Message `json:"messages"`
}

// SessionDeleteRequest selects a preview or a real conversation cascade
// delete. DryRun never writes and does not require Confirm; a real delete
// requires Confirm.
// SessionResumeRequest selects the key for continuing a conversation.
type SessionResumeRequest struct {
	Key    string `json:"key"`
	Switch bool   `json:"switch,omitempty"`
}

// SessionForkRequest creates an independent copy of a completed transcript.
type SessionForkRequest struct {
	Key             string `json:"key"`
	Title           string `json:"title,omitempty"`
	BeforeMessageID string `json:"before_message_id,omitempty"`
}

// SessionArchiveRequest hides a conversation without deleting it.
type SessionArchiveRequest struct {
	Reason string `json:"reason,omitempty"`
}

// SessionLifecycleResult is shared by resume/fork/archive/unarchive.
type SessionLifecycleResult struct {
	// ConversationID is internal and never serialized.
	ConversationID      string `json:"-"`
	SessionID           string `json:"session_id,omitempty"`
	SessionKey          string `json:"session_key,omitempty"`
	Created             bool   `json:"created,omitempty"`
	FollowedCompression bool   `json:"followed_compression,omitempty"`
	MessageCount        int    `json:"message_count,omitempty"`
	Archived            bool   `json:"archived,omitempty"`
}

type SessionDeleteRequest struct {
	Confirm bool `json:"confirm"`
	DryRun  bool `json:"dry_run"`
}

// SessionDeleteResult carries the same plan offline `session delete` prints.
// Deleted is true only after the cascade committed; DryRun echoes the request.
type SessionDeleteResult struct {
	Deleted bool `json:"deleted"`
	DryRun  bool `json:"dry_run"`
	model.SessionDeletePlan
}

// Health is the readiness response used by attach and other local clients.
type Health struct {
	Status   string   `json:"status"`
	Version  string   `json:"version,omitempty"`
	Features []string `json:"features,omitempty"`
	// Workspace is the runtime's resolved absolute workspace for local and
	// docker backends. It is empty for the ssh backend, whose workspace lives
	// on the remote host and cannot be compared with a client cwd.
	Workspace string `json:"workspace,omitempty"`
}

// HasFeature reports whether the runtime advertised the named feature.
func (h Health) HasFeature(name string) bool {
	for _, feature := range h.Features {
		if feature == name {
			return true
		}
	}
	return false
}

// Health status values.
const (
	HealthOK       = "ok"
	HealthDegraded = "degraded"
	HealthError    = "error"
	HealthDisabled = "disabled"
)

// HealthCheck is one subsystem's contribution to the health report.
type HealthCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// HealthReport is the unauthenticated /healthz response. Overall status is
// "error" when any check errors; only then does the endpoint return 503.
type HealthReport struct {
	Status  string        `json:"status"`
	Version string        `json:"version,omitempty"`
	Checks  []HealthCheck `json:"checks,omitempty"`
}

// HealthReporter is implemented by the composition root so /healthz can cover
// the database, gateway adapters and the cron scheduler.
type HealthReporter interface {
	Health(ctx context.Context) HealthReport
}

// DashboardHandler serves the embedded web dashboard. It is declared here by
// the consumer so localapi does not depend on the dashboard implementation.
type DashboardHandler interface {
	// StaticHandler serves the public shell relative to /dashboard/.
	StaticHandler() http.Handler
	// APIHandler serves data endpoints relative to /local/dashboard/.
	APIHandler() http.Handler
}

// Options configures a Server.
type Options struct {
	Runtime Runtime
	// Commands, when set, mounts the unified command endpoint and advertises
	// FeatureControlPlane. Without it the server keeps the pre-control-plane
	// protocol only.
	Commands CommandRuntime
	// GatewayEvents, when set, enables GET /local/gateway/events. The endpoint
	// is only wired while the gateway control plane is enabled; without it the
	// route returns 404 so clients treat the cursor as unavailable.
	GatewayEvents GatewayEventReader
	// Metrics, when set, enables GET /local/metrics. It is always mounted by
	// `shelton serve`; without a provider the route returns 404.
	Metrics MetricsProvider
	// Token enables bearer authentication when non-empty. Unix socket
	// listeners rely on file permissions instead.
	Token   string
	Version string
	Logger  *slog.Logger
	// Workspace advertises the runtime's absolute workspace on /local/health.
	// It is empty when the workspace is remote (ssh) or unknown.
	Workspace string
	// Health, when set, backs the unauthenticated /healthz endpoint. The
	// endpoint stays outside bearer authentication so local supervisors and
	// container probes can use it without reading the token file.
	Health HealthReporter
	// Dashboard, when set, mounts the static UI at /dashboard/ and its data
	// API at /local/dashboard/. The shell is public because it contains no
	// data; the API inherits the same bearer authentication as every other
	// /local route.
	Dashboard DashboardHandler
	// ContractSession, when set, routes session handlers through the unified
	// internal contract. Legacy Runtime remains the fallback during v1.16.
	ContractSession contract.SessionService
	// ContractModel, when set, routes model catalog/state handlers through the
	// unified internal contract.
	ContractModel contract.ModelService
	// ContractCommand, when set, routes the command endpoint through the
	// unified internal command contract.
	ContractCommand contract.CommandService
}

// Server serves the local runtime API. It is safe for concurrent use.
type Server struct {
	runtime         Runtime
	commands        CommandRuntime
	gatewayEvents   GatewayEventReader
	metrics         MetricsProvider
	token           string
	version         string
	logger          *slog.Logger
	health          HealthReporter
	workspace       string
	contractSession contract.SessionService
	contractModel   contract.ModelService
	contractCommand contract.CommandService
	// gatewayEventSlots is the semaphore for SSE stream readers. It is always
	// allocated; the route is only reachable while gatewayEvents is set.
	gatewayEventSlots chan struct{}
	handler           http.Handler
}

// NewServer validates options and builds the HTTP handler.
func NewServer(options Options) (*Server, error) {
	if options.Runtime == nil {
		return nil, errors.New("localapi: runtime is nil")
	}
	if options.ContractSession == nil {
		options.ContractSession = runtimeSessionAdapter{runtime: options.Runtime}
	}
	if options.ContractModel == nil {
		options.ContractModel = runtimeModelAdapter{runtime: options.Runtime}
	}
	if options.ContractCommand == nil && options.Commands != nil {
		options.ContractCommand = commandRuntimeAdapter{inner: options.Commands}
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	server := &Server{
		runtime:           options.Runtime,
		commands:          options.Commands,
		gatewayEvents:     options.GatewayEvents,
		metrics:           options.Metrics,
		token:             strings.TrimSpace(options.Token),
		version:           options.Version,
		logger:            logger,
		health:            options.Health,
		workspace:         strings.TrimSpace(options.Workspace),
		contractSession:   options.ContractSession,
		contractModel:     options.ContractModel,
		contractCommand:   options.ContractCommand,
		gatewayEventSlots: make(chan struct{}, maxGatewayEventStreams),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /local/health", server.handleHealth)
	mux.HandleFunc("GET /local/events", server.handleEvents)
	mux.HandleFunc("POST /local/sessions/{key}/messages", server.handleSubmit)
	mux.HandleFunc("POST /local/sessions/{key}/attachments", server.handleAttachmentUpload)
	mux.HandleFunc("GET /local/sessions/{key}/queue", server.handleSessionQueue)
	mux.HandleFunc("GET /local/audit", server.handleAudit)
	mux.HandleFunc("GET /local/sessions/{key}/messages", server.handleMessages)
	mux.HandleFunc("GET /local/sessions/{key}/exists", server.handleSessionExists)
	mux.HandleFunc("GET /local/sessions/resolve", server.handleResolveSession)
	mux.HandleFunc("POST /local/sessions/{key}/open", server.handleOpenSession)
	mux.HandleFunc("GET /local/sessions/{key}", server.handleStatus)
	mux.HandleFunc("POST /local/sessions/{key}/stop", server.handleStop)
	mux.HandleFunc("POST /local/sessions/{key}/new", server.handleNewSession)
	mux.HandleFunc("POST /local/sessions/{key}/delete", server.handleDeleteSession)
	mux.HandleFunc("POST /local/sessions/{key}/resume", server.handleResumeSession)
	mux.HandleFunc("POST /local/sessions/{key}/fork", server.handleForkSession)
	mux.HandleFunc("POST /local/sessions/{key}/archive", server.handleArchiveSession)
	mux.HandleFunc("POST /local/sessions/{key}/unarchive", server.handleUnarchiveSession)
	mux.HandleFunc("GET /local/sessions/{key}/model", server.handleGetModel)
	mux.HandleFunc("POST /local/sessions/{key}/model", server.handleSetModel)
	mux.HandleFunc("POST /local/mcp/reload", server.handleMCPReload)
	mux.HandleFunc("GET /local/models", server.handleModelCatalog)
	mux.HandleFunc("POST /local/config/reload", server.handleConfigReload)
	mux.HandleFunc("POST /local/sessions/{key}/commands", server.handleCommand)
	mux.HandleFunc("GET /local/gateway/events", server.handleGatewayEvents)
	mux.HandleFunc("GET /local/gateway/events/stream", server.handleGatewayEventStream)
	mux.HandleFunc("GET /local/metrics", server.handleMetrics)
	mux.HandleFunc("POST /local/approvals/{id}", server.handleApproval)
	if options.Dashboard != nil {
		mux.Handle("/local/dashboard/", http.StripPrefix("/local/dashboard", options.Dashboard.APIHandler()))
	}

	// /healthz and the dashboard shell are deliberately outside withAuth; every
	// other path goes through the bearer token when one is configured. The
	// shell contains no data and must load before the browser can submit the
	// token to the protected data API.
	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", server.handleHealthz)
	if options.Dashboard != nil {
		root.Handle("GET /dashboard", http.RedirectHandler("/dashboard/", http.StatusTemporaryRedirect))
		root.Handle("GET /dashboard/", http.StripPrefix("/dashboard", options.Dashboard.StaticHandler()))
	}
	root.Handle("/", server.withAuth(mux))
	server.handler = root
	return server, nil
}

// Handler returns the HTTP handler, including authentication middleware.
func (s *Server) Handler() http.Handler { return s.handler }

// withAuth enforces the bearer token when one is configured. The comparison is
// constant-time so a local attacker cannot learn the token byte by byte.
func (s *Server) withAuth(next http.Handler) http.Handler {
	if s.token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(header, prefix) ||
			subtle.ConstantTimeCompare([]byte(strings.TrimSpace(header[len(prefix):])), []byte(s.token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="shelton"`)
			writeError(w, &model.Error{Code: model.CodeUnauthorized, Op: "localapi.auth",
				Message: "missing or invalid bearer token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	health := Health{Status: "ok", Version: s.version, Workspace: s.workspace}
	if s.commands != nil {
		health.Features = append(health.Features, FeatureControlPlane)
	}
	if _, ok := s.runtime.(ContentRuntime); ok {
		health.Features = append(health.Features, FeatureAttachments)
	}
	if _, ok := s.runtime.(QueueRuntime); ok {
		health.Features = append(health.Features, FeatureQueue)
	}
	if _, ok := s.runtime.(AuditRuntime); ok {
		health.Features = append(health.Features, FeatureAudit)
	}
	writeJSON(w, http.StatusOK, health)
}

type commandRequest struct {
	Text  string `json:"text"`
	Queue bool   `json:"queue,omitempty"`
}

// handleCommand routes one input line through the unified command service.
// Semantic refusals are ordinary 200 responses so clients can render the same
// text as every other channel; only infrastructure failures use writeError.
func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	if s.commands == nil {
		writeError(w, model.NewError(model.CodeNotFound, "localapi.commands",
			"command control plane is not enabled"))
		return
	}
	var request commandRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	if s.contractCommand != nil {
		key := r.PathValue("key")
		result, err := s.contractCommand.Execute(r.Context(), contract.CommandRequest{
			Session: contract.SessionRef{Key: key}, Text: request.Text, Queue: request.Queue,
		})
		if err != nil {
			writeError(w, err)
			return
		}
		publicID := result.ID
		if publicID == "" {
			publicID = result.SessionID
		}
		writeJSON(w, http.StatusOK, CommandResponse{Key: key, SessionID: publicID,
			Outcome: string(result.Outcome), Name: result.Name, Text: result.Text,
			Rejection: result.Rejection, ErrorCode: result.ErrorCode,
			RetryAfterMS: result.RetryAfterMS, Queued: result.Queued,
			QueueMode: result.QueueMode})
		return
	}
	response, err := s.commands.Command(r.Context(), r.PathValue("key"), request.Text, request.Queue)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// handleGatewayEvents returns one bounded page of the gateway observation
// projection. It is a read-only cursor surface: it never creates a session,
// triggers a turn, or writes to the database. When the control plane is off
// (reader nil) the route answers 404 so clients treat it as unavailable.
func (s *Server) handleGatewayEvents(w http.ResponseWriter, r *http.Request) {
	if s.gatewayEvents == nil {
		writeError(w, model.NewError(model.CodeNotFound, "localapi.gateway_events",
			"gateway control plane is not enabled"))
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("session"))
	if key == "" {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.gateway_events",
			"session query parameter is required"))
		return
	}
	if err := session.ValidateKey(key); err != nil {
		writeError(w, err)
		return
	}
	limit := defaultGatewayEventLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > maxGatewayEventLimit {
			writeError(w, model.NewError(model.CodeInvalidInput, "localapi.gateway_events",
				fmt.Sprintf("limit must be between 1 and %d", maxGatewayEventLimit)))
			return
		}
		limit = value
	}
	page, err := s.gatewayEvents.Read(r.Context(), strings.TrimSpace(r.URL.Query().Get("cursor")), key, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// gatewayEventReset is the SSE payload sent when the supplied cursor can no
// longer be resumed. It carries the same bounds as the REST page so a stream
// client can discard local state and continue from the oldest retained event.
type gatewayEventReset struct {
	OldestSeq int64 `json:"oldest_seq"`
	LatestSeq int64 `json:"latest_seq"`
}

// handleGatewayEventStream replays the gateway observation projection after the
// supplied cursor and then follows new rows until the client disconnects or the
// server shuts down. It is strictly read-only: the production reader only
// queries the bounded gateway_events projection, and the handler never touches
// the runtime, a session actor, or the database write path.
//
// Cursor precedence is the query `cursor` then the SSE `Last-Event-ID` header.
// We emit the bare sequence as the SSE id, so a reconnecting EventSource sends
// a decimal header; it is normalized back to the opaque cursor form here. A
// stale or ahead cursor produces an `event: reset` frame instead of silently
// skipping history.
func (s *Server) handleGatewayEventStream(w http.ResponseWriter, r *http.Request) {
	if s.gatewayEvents == nil {
		writeError(w, model.NewError(model.CodeNotFound, "localapi.gateway_events_stream",
			"gateway control plane is not enabled"))
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("session"))
	if key == "" {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.gateway_events_stream",
			"session query parameter is required"))
		return
	}
	if err := session.ValidateKey(key); err != nil {
		writeError(w, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, model.NewError(model.CodeUnavailable, "localapi.gateway_events_stream",
			"streaming is not supported"))
		return
	}
	select {
	case s.gatewayEventSlots <- struct{}{}:
		defer func() { <-s.gatewayEventSlots }()
	default:
		writeError(w, model.NewError(model.CodeRateLimited, "localapi.gateway_events_stream",
			"too many concurrent gateway event streams"))
		return
	}

	// Fetch the first page before committing to SSE headers so an invalid
	// cursor is still reported as a normal JSON 400 response.
	page, err := s.gatewayEvents.Read(r.Context(), gatewayEventStreamCursor(r), key, gatewayEventStreamPage)
	if err != nil {
		writeError(w, err)
		return
	}

	headers := w.Header()
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("Connection", "keep-alive")
	headers.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()
	poll := time.NewTicker(gatewayEventStreamPoll)
	defer poll.Stop()

	cursor := ""
	for {
		if !writeGatewayEventStreamPage(s.logger, w, flusher, page) {
			return
		}
		cursor = page.Cursor
		if page.HasMore {
			// Drain a replay backlog immediately rather than waiting one poll
			// interval per page. Reads stay bounded and the request context is
			// re-checked on every page by the store call.
			page, err = s.gatewayEvents.Read(r.Context(), cursor, key, gatewayEventStreamPage)
			if err != nil {
				s.logGatewayEventStreamError(err)
				return
			}
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-poll.C:
			page, err = s.gatewayEvents.Read(r.Context(), cursor, key, gatewayEventStreamPage)
			if err != nil {
				s.logGatewayEventStreamError(err)
				return
			}
		}
	}
}

// gatewayEventStreamCursor resolves the resume position. The query cursor wins
// over the SSE Last-Event-ID header; a bare decimal header (what the stream
// itself emits as `id`) is converted to the opaque cursor form.
func gatewayEventStreamCursor(r *http.Request) string {
	if cursor := strings.TrimSpace(r.URL.Query().Get("cursor")); cursor != "" {
		return cursor
	}
	last := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if last == "" {
		return ""
	}
	if seq, err := strconv.ParseInt(last, 10, 64); err == nil && seq >= 0 {
		return "evt_" + last
	}
	return last
}

// writeGatewayEventStreamPage writes one replay/follow page: a reset frame
// first (if any), then one `gateway.event` frame per row. The JSON data is the
// same localapi.GatewayEvent projection the REST endpoint returns.
func writeGatewayEventStreamPage(logger *slog.Logger, w io.Writer, flusher http.Flusher, page GatewayEventPage) bool {
	if page.Reset {
		data, err := json.Marshal(gatewayEventReset{OldestSeq: page.OldestSeq, LatestSeq: page.LatestSeq})
		if err != nil {
			logger.Warn("encode gateway event reset", slog.String("error", err.Error()))
		} else if _, err := fmt.Fprintf(w, "event: reset\ndata: %s\n\n", data); err != nil {
			return false
		}
	}
	for _, event := range page.Events {
		data, err := json.Marshal(event)
		if err != nil {
			logger.Warn("encode gateway event", slog.String("error", err.Error()))
			continue
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: gateway.event\ndata: %s\n\n", event.Seq, data); err != nil {
			return false
		}
	}
	flusher.Flush()
	return true
}

// logGatewayEventStreamError records a mid-stream read failure. Cancellation is
// the normal shutdown path and is not logged as a warning.
func (s *Server) logGatewayEventStreamError(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	s.logger.Warn("gateway event stream read failed", slog.String("error", err.Error()))
}

// handleMetrics serves one Prometheus text scrape. Authentication is inherited
// from the wrapping /local mux; a missing provider answers 404 like other
// optional control-plane surfaces. The handler never writes to the runtime.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if s.metrics == nil {
		writeError(w, model.NewError(model.CodeNotFound, "localapi.metrics",
			"metrics are not enabled"))
		return
	}
	body := s.metrics.Metrics(r.Context())
	w.Header().Set("Content-Type", metricsContentType)
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

// handleHealthz reports readiness. A database failure or another hard error
// makes the endpoint return 503 so supervisors can restart or hold traffic.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	report := HealthReport{Status: HealthOK, Version: s.version}
	if s.health != nil {
		report = s.health.Health(r.Context())
		if report.Status == "" {
			report.Status = HealthOK
		}
		if report.Version == "" {
			report.Version = s.version
		}
	}
	status := http.StatusOK
	if report.Status == HealthError {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, report)
}

type submitRequest struct {
	Text        string              `json:"text"`
	Queue       bool                `json:"queue,omitempty"`
	Attachments []model.ContentPart `json:"attachments,omitempty"`
}

type attachmentUploadRequest struct {
	Name     string `json:"name,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
	Data     string `json:"data"`
}

func (s *Server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var request submitRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	var submitted Submitted
	var err error
	if s.contractSession != nil {
		refs := make([]string, 0, len(request.Attachments))
		for _, part := range request.Attachments {
			if strings.TrimSpace(part.Ref) != "" {
				refs = append(refs, part.Ref)
			}
		}
		result, cErr := s.contractSession.Submit(r.Context(), key, contract.SessionInput{
			Text: request.Text, Queue: request.Queue, Attachments: refs,
		})
		if cErr != nil {
			writeError(w, cErr)
			return
		}
		publicID := result.ID
		if publicID == "" {
			publicID = result.SessionID
		}
		writeJSON(w, http.StatusAccepted, Submitted{Key: result.Key, SessionID: publicID, Queued: result.Queued})
		return
	}
	if len(request.Attachments) > 0 {
		contentRuntime, ok := s.runtime.(ContentRuntime)
		if !ok {
			writeError(w, model.NewError(model.CodeInvalidInput, "localapi.submit",
				"this runtime does not support attachments"))
			return
		}
		submitted, err = contentRuntime.SubmitContent(r.Context(), key, request.Text, request.Attachments, request.Queue)
	} else {
		submitted, err = s.runtime.Submit(r.Context(), key, request.Text, request.Queue)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, submitted)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	auditRuntime, ok := s.runtime.(AuditRuntime)
	if !ok {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.audit",
			"this runtime does not expose audit queries"))
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 1000 {
			writeError(w, model.NewError(model.CodeInvalidInput, "localapi.audit",
				"limit must be between 1 and 1000"))
			return
		}
		limit = value
	}
	parseTime := func(value string) (time.Time, error) {
		value = strings.TrimSpace(value)
		if value == "" {
			return time.Time{}, nil
		}
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			return parsed.UTC(), nil
		}
		if parsed, err := time.Parse("2006-01-02", value); err == nil {
			return parsed.UTC(), nil
		}
		if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
			return time.Unix(seconds, 0).UTC(), nil
		}
		return time.Time{}, fmt.Errorf("invalid time %q", value)
	}
	since, err := parseTime(r.URL.Query().Get("since"))
	if err != nil {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.audit", err.Error()))
		return
	}
	until, err := parseTime(r.URL.Query().Get("until"))
	if err != nil {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.audit", err.Error()))
		return
	}
	result, err := auditRuntime.AuditQuery(r.Context(), model.AuditQuery{
		SessionID: strings.TrimSpace(r.URL.Query().Get("session")),
		ToolName:  strings.TrimSpace(r.URL.Query().Get("tool")),
		Status:    strings.TrimSpace(r.URL.Query().Get("status")),
		Decision:  strings.TrimSpace(r.URL.Query().Get("decision")),
		Since:     since, Until: until, Limit: limit,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleSessionQueue(w http.ResponseWriter, r *http.Request) {
	queueRuntime, ok := s.runtime.(QueueRuntime)
	if !ok {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.queue",
			"this runtime does not expose a durable queue"))
		return
	}
	limit := defaultMessageLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > maxSessionQueueLimit {
			writeError(w, model.NewError(model.CodeInvalidInput, "localapi.queue",
				fmt.Sprintf("limit must be between 1 and %d", maxSessionQueueLimit)))
			return
		}
		limit = value
	}
	status, err := queueRuntime.SessionQueue(r.Context(), r.PathValue("key"), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleAttachmentUpload(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	contentRuntime, ok := s.runtime.(ContentRuntime)
	if !ok {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.attachment",
			"this runtime does not support attachments"))
		return
	}
	var request attachmentUploadRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAttachmentUploadBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, model.WrapError(model.CodeInvalidInput, "localapi.decode", err))
		return
	}
	data, err := base64.StdEncoding.DecodeString(request.Data)
	if err != nil {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.attachment",
			"attachment data is not valid base64"))
		return
	}
	part, err := contentRuntime.ImportAttachment(r.Context(), key, request.Name, request.MIMEType, data, "web")
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, part)
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	limit := defaultMessageLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > maxMessageLimit {
			writeError(w, model.NewError(model.CodeInvalidInput, "localapi.messages",
				fmt.Sprintf("limit must be between 1 and %d", maxMessageLimit)))
			return
		}
		limit = value
	}
	maxTextBytes := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("max_text_bytes")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > maxMessageTextBytes {
			writeError(w, model.NewError(model.CodeInvalidInput, "localapi.messages",
				fmt.Sprintf("max_text_bytes must be between 1 and %d", maxMessageTextBytes)))
			return
		}
		maxTextBytes = value
	}
	var messages Messages
	var err error
	if s.contractSession != nil {
		result, cErr := s.contractSession.Messages(r.Context(), key, limit)
		if cErr != nil {
			writeError(w, cErr)
			return
		}
		publicID := result.ID
		if publicID == "" {
			publicID = result.SessionID
		}
		messages = Messages{Key: key, SessionID: publicID, Messages: make([]Message, 0, len(result.Messages))}
		for _, item := range result.Messages {
			messages.Messages = append(messages.Messages, Message{ID: item.ID, Role: item.Role,
				Text: item.Text, HasToolCalls: item.HasToolCalls, CreatedAt: item.CreatedAt})
		}
	} else {
		messages, err = s.runtime.Messages(r.Context(), key, limit)
		if err != nil {
			writeError(w, err)
			return
		}
	}
	if maxTextBytes > 0 {
		// Copy before truncating: the runtime may return a slice that aliases
		// its stored messages, and display truncation must not mutate them.
		truncated := make([]Message, len(messages.Messages))
		copy(truncated, messages.Messages)
		for i := range truncated {
			truncated[i].Text = truncateMessageText(truncated[i].Text, maxTextBytes)
		}
		messages.Messages = truncated
	}
	writeJSON(w, http.StatusOK, messages)
}

// handleSessionExists answers whether a key already has a persisted binding.
// It is a read-only probe: the session is never created as a side effect, so
// ACP session/load can distinguish an unknown id from a restorable session.
func (s *Server) handleSessionExists(w http.ResponseWriter, r *http.Request) {
	exists, err := s.runtime.SessionExists(r.Context(), r.PathValue("key"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"exists": exists})
}

// handleResolveSession resolves a session id or key to the attachable active
// segment. It is read-only and does not create a session when the id is unknown.
func (s *Server) handleResolveSession(w http.ResponseWriter, r *http.Request) {
	identifier := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if identifier == "" || len(identifier) > 512 {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.resolve_session",
			"session_id is required"))
		return
	}
	if s.contractSession != nil {
		ref, err := s.contractSession.Resolve(r.Context(), identifier)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, SessionResolve{SessionID: ref.SessionID, SessionKey: ref.Key,
			Source: ref.Source, Status: ref.Status, Active: ref.Active})
		return
	}
	resolved, err := s.runtime.ResolveSession(r.Context(), identifier)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resolved)
}

type openSessionRequest struct {
	Workspace string `json:"workspace"`
}

// handleOpenSession binds a key to a workspace (or reopens it in its persisted
// workspace) and returns the canonical status. ACP session/new uses this to
// run one editor session per working directory in a shared runtime.
func (s *Server) handleOpenSession(w http.ResponseWriter, r *http.Request) {
	var request openSessionRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	if s.contractSession != nil {
		ref, err := s.contractSession.Open(r.Context(), r.PathValue("key"), request.Workspace)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, sessionStatusFromRef(ref))
		return
	}
	status, err := s.runtime.OpenSession(r.Context(), r.PathValue("key"), request.Workspace)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// truncateMessageText cuts value to at most limit bytes without splitting a
// rune and marks the truncation. Stored messages are unchanged.
func truncateMessageText(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "..."
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if s.contractSession != nil {
		ref, err := s.contractSession.Status(r.Context(), r.PathValue("key"))
		if err != nil {
			writeError(w, err)
			return
		}
		if ref.Archived {
			writeError(w, model.NewError(model.CodeConflict, "localapi.status", "conversation is archived"))
			return
		}
		writeJSON(w, http.StatusOK, sessionStatusFromRef(ref))
		return
	}
	status, err := s.runtime.SessionStatus(r.Context(), r.PathValue("key"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if s.contractSession != nil {
		stopped, err := s.contractSession.Stop(r.Context(), r.PathValue("key"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"stopped": stopped})
		return
	}
	stopped, err := s.runtime.Interrupt(r.Context(), r.PathValue("key"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"stopped": stopped})
}

func (s *Server) handleNewSession(w http.ResponseWriter, r *http.Request) {
	sessionID, err := s.runtime.NewSession(r.Context(), r.PathValue("key"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"session_id": sessionID})
}

// handleDeleteSession previews or deletes one conversation cascade. The
// runtime still enforces its live-state preconditions and confirm flag; the
// handler rejects an unconfirmed real delete before it can create the
// deleting marker.
func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	var request SessionDeleteRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	if !request.DryRun && !request.Confirm {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.delete_session",
			"confirm is required to delete a session"))
		return
	}
	result, err := s.runtime.DeleteSession(r.Context(), r.PathValue("key"), request)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleResumeSession(w http.ResponseWriter, r *http.Request) {
	var request SessionResumeRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	if s.contractSession != nil {
		ref, err := s.contractSession.Resume(r.Context(), r.PathValue("key"), contract.ResumeRequest{Key: request.Key, Switch: request.Switch})
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, lifecycleResultFromRef(ref))
		return
	}
	result, err := s.runtime.ResumeSession(r.Context(), r.PathValue("key"), request)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleForkSession(w http.ResponseWriter, r *http.Request) {
	var request SessionForkRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	if s.contractSession != nil {
		ref, err := s.contractSession.Fork(r.Context(), r.PathValue("key"), contract.ForkRequest{
			Key: request.Key, Title: request.Title, BeforeMessageID: request.BeforeMessageID})
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, lifecycleResultFromRef(ref))
		return
	}
	result, err := s.runtime.ForkSession(r.Context(), r.PathValue("key"), request)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleArchiveSession(w http.ResponseWriter, r *http.Request) {
	var request SessionArchiveRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	if s.contractSession != nil {
		ref, err := s.contractSession.Archive(r.Context(), r.PathValue("key"), contract.ArchiveRequest{Reason: request.Reason})
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, lifecycleResultFromRef(ref))
		return
	}
	result, err := s.runtime.ArchiveSession(r.Context(), r.PathValue("key"), request)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleUnarchiveSession(w http.ResponseWriter, r *http.Request) {
	if s.contractSession != nil {
		ref, err := s.contractSession.Unarchive(r.Context(), r.PathValue("key"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, lifecycleResultFromRef(ref))
		return
	}
	result, err := s.runtime.UnarchiveSession(r.Context(), r.PathValue("key"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type approvalRequest struct {
	Decision string `json:"decision"`
}

func (s *Server) handleApproval(w http.ResponseWriter, r *http.Request) {
	var request approvalRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	result, err := s.runtime.ResolveApproval(r.Context(), r.PathValue("id"), request.Decision)
	if err != nil {
		writeError(w, err)
		return
	}
	status := http.StatusOK
	if result.ConfirmationRequired {
		status = http.StatusAccepted
	}
	writeJSON(w, status, result)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("session"))
	if key == "" {
		writeError(w, model.NewError(model.CodeInvalidInput, "localapi.events", "session query parameter is required"))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, model.NewError(model.CodeUnavailable, "localapi.events", "streaming is not supported"))
		return
	}
	// Accept a stable session id, legacy segment id or binding key. Streaming
	// itself is keyed by the session's binding key inside the runtime.
	if resolved, resolveErr := s.runtime.ResolveSession(r.Context(), key); resolveErr == nil &&
		strings.TrimSpace(resolved.SessionKey) != "" {
		key = resolved.SessionKey
	}
	var stream EventStream
	var err error
	if s.contractSession != nil {
		contractStream, cErr := s.contractSession.Subscribe(r.Context(), key)
		if cErr != nil {
			writeError(w, cErr)
			return
		}
		stream = newContractLocalStream(contractStream)
	} else {
		stream, err = s.runtime.Subscribe(r.Context(), key)
		if err != nil {
			writeError(w, err)
			return
		}
	}
	defer stream.Close()
	publicSessionID := key
	if resolved, resolveErr := s.runtime.ResolveSession(r.Context(), key); resolveErr == nil &&
		strings.TrimSpace(resolved.SessionID) != "" {
		publicSessionID = resolved.SessionID
	}

	headers := w.Header()
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("Connection", "keep-alive")
	headers.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()
	events := stream.Events()
	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			// Public SSE carries the stable session id only. Segment and
			// binding internals stay inside the runtime.
			event.SessionID = publicSessionID
			event.ConversationID = ""
			data, err := json.Marshal(event)
			if err != nil {
				s.logger.Warn("encode local API event",
					slog.String("event_type", string(event.Type)),
					slog.String("error", err.Error()))
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, data); err != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return model.WrapError(model.CodeInvalidInput, "localapi.decode", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		return model.WrapError(model.CodeInvalidInput, "localapi.decode", err)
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

// writeError maps typed model errors to HTTP status codes. The local API is a
// trusted same-user surface, so the message is returned for debuggability.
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
	case model.CodeConflict, model.CodeSessionDeleting:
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

func lifecycleResultFromRef(ref contract.SessionRef) SessionLifecycleResult {
	publicID := ref.ID
	if publicID == "" {
		publicID = ref.SessionID
	}
	return SessionLifecycleResult{ConversationID: ref.ConversationID, SessionID: publicID,
		SessionKey: ref.Key, Created: ref.Created, FollowedCompression: ref.FollowedCompression,
		MessageCount: ref.MessageCount, Archived: ref.Archived}
}

type contractLocalStream struct {
	inner contract.EventStream
	out   chan model.Event
	done  chan struct{}
	once  sync.Once
}

func newContractLocalStream(inner contract.EventStream) *contractLocalStream {
	s := &contractLocalStream{inner: inner, out: make(chan model.Event, 64), done: make(chan struct{})}
	go func() {
		defer close(s.out)
		defer close(s.done)
		for event := range inner.Events() {
			s.out <- model.Event{Type: model.EventType(event.Type), At: event.CreatedAt,
				SessionID: event.SessionID, ConversationID: event.ConversationID,
				TurnID: event.TurnID, ToolCallID: event.ToolCallID, ToolName: event.ToolName,
				Text: event.Text, Status: event.Status, Usage: event.Usage, Error: event.Error,
				Data: event.Data}
		}
	}()
	return s
}
func (s *contractLocalStream) Events() <-chan model.Event { return s.out }
func (s *contractLocalStream) Close()                     { s.once.Do(func() { s.inner.Close(); <-s.done }) }

func sessionStatusFromRef(ref contract.SessionRef) SessionStatus {
	pending := make([]PendingApproval, 0, len(ref.PendingApprovals))
	for _, item := range ref.PendingApprovals {
		pending = append(pending, PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	publicID := ref.ID
	if publicID == "" {
		publicID = ref.SessionID
	}
	activeID := ref.ActiveSessionID
	if activeID == "" {
		activeID = ref.SessionID
	}
	return SessionStatus{PendingApprovals: pending, Key: ref.Key, SessionID: publicID,
		ActiveSessionID: activeID, ConversationID: ref.ConversationID,
		State: ref.State, QueueMode: ref.QueueMode, Queued: ref.Queued, Model: ref.Model,
		Workspace: ref.Workspace, Status: ref.Status, Messages: ref.MessageCount}
}

func sessionModelFromContract(state contract.ModelState) SessionModelResponse {
	out := SessionModelResponse{Model: state.Model, SessionID: state.SessionID,
		Provider: state.Provider, Source: state.Source, Busy: state.Busy, Archived: state.Archived}
	if state.Info != nil {
		out.ModelInfo = &ModelInfo{ID: state.Info.ID, Provider: state.Info.Provider,
			Model: state.Info.Model, DisplayName: state.Info.DisplayName,
			ContextWindow: state.Info.ContextWindow, MaxOutputTokens: state.Info.MaxOutputTokens,
			SupportsTools: state.Info.SupportsTools, SupportsVision: state.Info.SupportsVision,
			SupportsReasoning: state.Info.SupportsReasoning, SupportsStreaming: true,
			Priced: state.Info.Priced, Available: state.Info.Available}
	}
	if state.LastTurn != nil {
		out.LastTurn = &SessionModelLastTurn{RequestedModel: state.LastTurn.RequestedModel,
			ActualProvider: state.LastTurn.ActualProvider, ActualModel: state.LastTurn.ActualModel,
			FallbackUsed: state.LastTurn.FallbackUsed, CompletedAt: state.LastTurn.CompletedAt}
	}
	return out
}

func modelCatalogFromContract(catalog contract.ModelCatalog) ModelCatalogResponse {
	out := ModelCatalogResponse{Default: catalog.Default, Models: make([]ModelInfo, 0, len(catalog.Models))}
	for _, item := range catalog.Models {
		out.Models = append(out.Models, ModelInfo{ID: item.ID, Provider: item.Provider, Model: item.Model,
			DisplayName: item.DisplayName, ContextWindow: item.ContextWindow,
			MaxOutputTokens: item.MaxOutputTokens, SupportsTools: item.SupportsTools,
			SupportsVision: item.SupportsVision, SupportsReasoning: item.SupportsReasoning,
			SupportsStreaming: true, Priced: item.Priced, Available: item.Available})
	}
	return out
}

func (s *Server) handleGetModel(w http.ResponseWriter, r *http.Request) {
	if s.contractModel != nil {
		state, err := s.contractModel.State(r.Context(), r.PathValue("key"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, sessionModelFromContract(state))
		return
	}
	if stateRuntime, ok := s.runtime.(SessionModelStateRuntime); ok {
		response, err := stateRuntime.SessionModelState(r.Context(), r.PathValue("key"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	status, err := s.runtime.SessionStatus(r.Context(), r.PathValue("key"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, SessionModelResponse{Model: status.Model, SessionID: status.SessionID})
}

func (s *Server) handleModelCatalog(w http.ResponseWriter, r *http.Request) {
	if s.contractModel != nil {
		catalog, err := s.contractModel.Catalog(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, modelCatalogFromContract(catalog))
		return
	}
	runtime, ok := s.runtime.(ModelCatalogRuntime)
	if !ok {
		writeError(w, model.NewError(model.CodeNotFound, "localapi.models", "model catalog is not supported"))
		return
	}
	catalog, err := runtime.ModelCatalog(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, catalog)
}

func (s *Server) handleSetModel(w http.ResponseWriter, r *http.Request) {
	var request SessionModelRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	if s.contractModel != nil {
		state, err := s.contractModel.Switch(r.Context(), r.PathValue("key"), request.Model)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, sessionModelFromContract(state))
		return
	}
	models, ok := s.runtime.(ModelRuntime)
	if !ok {
		writeError(w, model.NewError(model.CodeNotFound, "localapi.model", "model switching is not supported"))
		return
	}
	modelSpec, err := models.SwitchModel(r.Context(), r.PathValue("key"), request.Model)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, SessionModelResponse{Model: modelSpec})
}

func (s *Server) handleMCPReload(w http.ResponseWriter, r *http.Request) {
	if detailed, ok := s.runtime.(MCPReloadDetailedRuntime); ok {
		response, err := detailed.ReloadMCPDetailed(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	runtime, ok := s.runtime.(MCPRuntime)
	if !ok {
		writeError(w, model.NewError(model.CodeNotFound, "localapi.mcp", "MCP reload is not supported"))
		return
	}
	tools, err := runtime.ReloadMCP(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, MCPReloadResponse{Tools: tools})
}

func (s *Server) handleConfigReload(w http.ResponseWriter, r *http.Request) {
	runtime, ok := s.runtime.(ConfigReloadRuntime)
	if !ok {
		writeError(w, model.NewError(model.CodeNotFound, "localapi.config", "config reload is not supported"))
		return
	}
	result, err := runtime.ReloadConfig(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
