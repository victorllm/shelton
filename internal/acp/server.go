package acp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// apiCallTimeout bounds one non-streaming Local API call. The runtime
	// answers these synchronously; a hung call should fail the ACP request
	// rather than stall the editor session forever.
	apiCallTimeout = 30 * time.Second
	// healthTimeout bounds the startup workspace probe.
	healthTimeout = 10 * time.Second
	// approvalResolveTimeout bounds one approval decision call, including the
	// best-effort deny sent while cleaning up a canceled prompt.
	approvalResolveTimeout = 15 * time.Second
	// shutdownGrace is how long Run waits for prompt handlers to finish after
	// stdin closes or a termination signal arrives.
	shutdownGrace = 5 * time.Second
	// maxErrorSummaryBytes caps sanitized error text sent to the editor.
	maxErrorSummaryBytes = 300

	// acpSessionIDPrefix and acpSessionKeyPrefix define the deterministic
	// session/load identity mapping: acp_<32 hex> <-> acp:local:<32 hex>.
	acpSessionIDPrefix  = "acp_"
	acpSessionKeyPrefix = "acp:local:"

	// loadHistoryLimit and loadHistoryTextBytes bound session/load replay.
	// 100 messages x 4 KiB keeps the Local API JSON response and the replay
	// frame stream well within their limits even for long coding sessions.
	loadHistoryLimit     = 100
	loadHistoryTextBytes = 4 << 10
)

// Options configures one ACP stdio bridge.
type Options struct {
	// Client is the running resident runtime's Local API client. Run never
	// creates sessions, opens SQLite or takes the profile lock itself.
	Client *localapi.Client
	// Version is the build version reported by initialize.
	Version string
	// In, Out and Err default to the process standard streams. Out carries
	// protocol frames only; diagnostics go to Err.
	In  io.Reader
	Out io.Writer
	Err io.Writer
}

// Run serves ACP v1 over stdio until the input ends or ctx is canceled. A
// session/prompt request may run concurrently with other ACP sessions; the
// shared runtime remains the only writer.
func Run(parent context.Context, options Options) error {
	if parent == nil {
		return model.NewError(model.CodeInvalidInput, "acp.run", "context is nil")
	}
	if options.Client == nil {
		return model.NewError(model.CodeInvalidInput, "acp.run", "local API client is nil")
	}
	in := options.In
	if in == nil {
		in = os.Stdin
	}
	out := options.Out
	if out == nil {
		out = os.Stdout
	}
	errOut := options.Err
	if errOut == nil {
		errOut = os.Stderr
	}
	version := strings.TrimSpace(options.Version)
	if version == "" {
		version = "dev"
	}
	ctx, cancel := context.WithCancel(parent)
	server := &server{
		client:           options.Client,
		version:          version,
		reader:           bufio.NewReaderSize(in, 64*1024),
		writer:           newFrameWriter(out),
		errOut:           errOut,
		sessions:         make(map[string]*acpSession),
		permissions:      make(map[int64]permissionWait),
		nextPermissionID: 0,
		cancel:           cancel,
	}
	return server.run(ctx, cancel)
}

// server is the stdio bridge state. stdout has exactly one writer; sessions
// and pending permission requests are guarded by mu.
type server struct {
	client  *localapi.Client
	version string
	reader  *bufio.Reader
	writer  *frameWriter
	errOut  io.Writer
	cancel  context.CancelFunc

	// taskMu linearizes task registration against shutdown so WaitGroup.Add
	// never races with Wait.
	taskMu   sync.Mutex
	tasks    sync.WaitGroup
	stopping bool

	mu               sync.Mutex
	sessions         map[string]*acpSession
	permissions      map[int64]permissionWait
	nextPermissionID int64
}

// permissionWait ties an outgoing JSON-RPC id to the prompt that requested it.
type permissionWait struct {
	run        *promptRun
	approvalID string
}

func (s *server) run(ctx context.Context, cancel context.CancelFunc) error {
	readErr := make(chan error, 1)
	go func() { readErr <- s.readLoop(ctx) }()

	var err error
	select {
	case err = <-readErr:
	case <-ctx.Done():
	}

	s.beginShutdown()
	cancel()
	s.waitTasks(shutdownGrace)
	return err
}

func (s *server) beginShutdown() {
	s.taskMu.Lock()
	s.stopping = true
	s.taskMu.Unlock()
}

func (s *server) startTask() bool {
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	if s.stopping {
		return false
	}
	s.tasks.Add(1)
	return true
}

func (s *server) taskDone() { s.tasks.Done() }

func (s *server) waitTasks(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		s.tasks.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (s *server) readLoop(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		frame, err := readFrame(s.reader)
		if err != nil {
			switch {
			case errors.Is(err, io.EOF):
				return nil
			case errors.Is(err, errFrameTooLarge):
				s.respondError(nil, newRPCError(codeInvalidParams,
					"request frame exceeds 1 MiB", ""))
				continue
			default:
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("acp: read stdin: %w", err)
			}
		}
		s.handleFrame(ctx, frame)
	}
}

func (s *server) handleFrame(ctx context.Context, frame []byte) {
	trimmed := bytes.TrimSpace(frame)
	if len(trimmed) == 0 {
		return
	}
	if trimmed[0] == '[' {
		s.respondError(nil, newRPCError(codeInvalidRequest,
			"JSON-RPC batch requests are not supported", ""))
		return
	}

	var incoming rpcIncoming
	if err := json.Unmarshal(trimmed, &incoming); err != nil {
		s.respondError(nil, newRPCError(codeInvalidRequest, "invalid JSON-RPC frame", ""))
		return
	}
	if !validRequestID(incoming.ID.raw) {
		s.respondError(nil, newRPCError(codeInvalidRequest, "invalid JSON-RPC id", ""))
		return
	}

	if incoming.Method == "" {
		if incoming.ID.present() && (len(incoming.Result) > 0 || incoming.Error != nil) {
			if incoming.JSONRPC == jsonrpcVersion {
				s.handleClientResponse(incoming)
			}
			return
		}
		s.respondError(nil, newRPCError(codeInvalidRequest, "invalid JSON-RPC request", ""))
		return
	}

	hasID := incoming.ID.present()
	if incoming.JSONRPC != jsonrpcVersion {
		if hasID {
			s.respondError(incoming.ID.raw, newRPCError(codeInvalidRequest,
				`jsonrpc must be "2.0"`, ""))
		}
		return
	}
	if !hasID {
		s.handleNotification(incoming.Method, incoming.Params)
		return
	}
	if !s.startTask() {
		return
	}
	id := incoming.ID.raw
	method := incoming.Method
	params := incoming.Params
	go func() {
		defer s.taskDone()
		s.handleRequest(ctx, id, method, params)
	}()
}

// validRequestID accepts the JSON-RPC scalar id forms only. Objects, arrays and
// booleans are rejected; null is a legal (unroutable) value.
func validRequestID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return true
	}
	switch trimmed[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'n':
		return true
	default:
		return false
	}
}

func (s *server) handleRequest(ctx context.Context, id json.RawMessage, method string, params json.RawMessage) {
	result, rpcErr := s.execute(ctx, method, params)
	if rpcErr != nil {
		s.respondError(id, rpcErr)
		return
	}
	s.respond(id, result)
}

func (s *server) execute(ctx context.Context, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return s.initialize(params)
	case "session/new":
		return s.newSession(ctx, params)
	case "session/load":
		return s.loadSession(ctx, params)
	case "shelton/session/resume":
		return s.resumeSession(ctx, params)
	case "shelton/session/fork":
		return s.forkSession(ctx, params)
	case "shelton/session/archive":
		return s.archiveSession(ctx, params)
	case "shelton/session/unarchive":
		return s.unarchiveSession(ctx, params)
	case "shelton/session/model":
		return s.sessionModel(ctx, params)
	case "shelton/mcp/reload":
		return s.reloadMCP(ctx)
	case "shelton/models/list":
		return s.listModels(ctx)
	case "session/prompt":
		return s.prompt(ctx, params)
	case "session/cancel":
		return s.cancelSession(params)
	default:
		return nil, newRPCError(codeMethodNotFound,
			fmt.Sprintf("method %q is not supported", method), "")
	}
}

func (s *server) handleNotification(method string, params json.RawMessage) {
	if method == "session/cancel" {
		_, _ = s.cancelSession(params)
	}
}

func (s *server) cancelSession(params json.RawMessage) (any, *rpcError) {
	var request cancelParams
	if len(bytes.TrimSpace(params)) == 0 {
		return nil, newRPCError(codeInvalidParams, "session/cancel requires params", "")
	}
	if err := json.Unmarshal(params, &request); err != nil || strings.TrimSpace(request.SessionID) == "" {
		return nil, newRPCError(codeInvalidParams, "session/cancel requires sessionId", "")
	}
	session := s.lookupSession(request.SessionID)
	if session == nil {
		return nil, newRPCError(codeInvalidParams, "unknown sessionId", "")
	}
	session.cancelPrompt()
	return struct{}{}, nil
}

// handleClientResponse routes a response to one of our outgoing
// session/request_permission requests. Unknown ids are ignored: the client may
// answer after the approval was already resolved elsewhere.
func (s *server) handleClientResponse(incoming rpcIncoming) {
	var id int64
	if err := json.Unmarshal(incoming.ID.raw, &id); err != nil {
		return
	}
	s.mu.Lock()
	wait, ok := s.permissions[id]
	s.mu.Unlock()
	if !ok {
		return
	}
	reply := permissionReply{id: id}
	if incoming.Error != nil {
		reply.rpcErr = incoming.Error
	} else if len(incoming.Result) > 0 {
		if err := json.Unmarshal(incoming.Result, &reply.result); err != nil {
			reply.rpcErr = &rpcError{Code: codeInvalidParams, Message: "invalid permission response"}
		}
	} else {
		reply.rpcErr = &rpcError{Code: codeInvalidParams, Message: "missing permission response"}
	}
	select {
	case wait.run.results <- reply:
	default:
		s.diag("permission response queue is full")
	}
}

func (s *server) registerPermission(run *promptRun, approvalID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Outgoing permission requests use negative ids so they can never collide
	// with the client's own request ids.
	s.nextPermissionID--
	id := s.nextPermissionID
	s.permissions[id] = permissionWait{run: run, approvalID: approvalID}
	return id
}

func (s *server) unregisterPermission(id int64) {
	s.mu.Lock()
	delete(s.permissions, id)
	s.mu.Unlock()
}

func (s *server) lookupSession(id string) *acpSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *server) respond(id json.RawMessage, result any) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	if err := s.writer.write(rpcOutgoing{
		JSONRPC: jsonrpcVersion,
		ID:      id,
		Result:  result,
	}); err != nil {
		s.diag("write response failed: %v", err)
		s.cancel()
	}
}

func (s *server) respondError(id json.RawMessage, rpcErr *rpcError) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	if err := s.writer.write(rpcOutgoing{
		JSONRPC: jsonrpcVersion,
		ID:      id,
		Error:   rpcErr,
	}); err != nil {
		s.diag("write error response failed: %v", err)
		s.cancel()
	}
}

func (s *server) sendNotification(method string, params any) error {
	return s.writer.write(rpcOutgoing{
		JSONRPC: jsonrpcVersion,
		Method:  method,
		Params:  params,
	})
}

func (s *server) diag(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintf(s.errOut, "shelton acp: %s\n", message)
}

func newRPCError(code int, message, sessionKey string) *rpcError {
	return &rpcError{
		Code:    code,
		Message: message,
		Data:    errorData(code, sessionKey),
	}
}

// mapLocalError converts Local API and transport failures into stable ACP
// errors. The message never includes the token, request body or tool input.
func mapLocalError(err error, sessionKey string) *rpcError {
	if err == nil {
		return nil
	}
	var apiErr *localapi.APIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.StatusCode == 401 || apiErr.StatusCode == 403:
			return newRPCError(codeServerUnavailable,
				"the local runtime rejected the client credentials", sessionKey)
		case apiErr.StatusCode == 404:
			return newRPCError(codeUnsupported,
				"the local runtime does not support this operation", sessionKey)
		case apiErr.StatusCode == 409 || apiErr.StatusCode == 429:
			return newRPCError(codeBusy, "the session is busy", sessionKey)
		case apiErr.StatusCode == 400:
			return newRPCError(codeInvalidParams,
				sanitizeSummary(apiErr.Message), sessionKey)
		case apiErr.StatusCode == 502 || apiErr.StatusCode == 503 || apiErr.StatusCode == 504:
			return newRPCError(codeServerUnavailable,
				"the local runtime is unavailable", sessionKey)
		case apiErr.StatusCode >= 500:
			return newRPCError(codeInternal, "the local runtime failed", sessionKey)
		default:
			return newRPCError(codeInternal, "the local API request failed", sessionKey)
		}
	}
	if errors.Is(err, context.Canceled) {
		return newRPCError(codeInternal, "the request was canceled", sessionKey)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return newRPCError(codeServerUnavailable,
			"the local runtime did not respond in time", sessionKey)
	}
	return newRPCError(codeServerUnavailable,
		"the local runtime is unreachable; start `shelton serve`", sessionKey)
}

func sanitizeSummary(value string) string {
	value = strings.TrimSpace(observability.RedactString(value))
	if value == "" {
		return "request rejected"
	}
	if len(value) > maxErrorSummaryBytes {
		value = truncateUTF8(value, maxErrorSummaryBytes) + "..."
	}
	return value
}

// truncateUTF8 cuts value to at most limit bytes without splitting a rune.
func truncateUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8Start(value[cut]) {
		cut--
	}
	return value[:cut]
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

func (s *server) initialize(params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return nil, newRPCError(codeInvalidParams, "initialize requires params", "")
	}
	var request initializeParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, newRPCError(codeInvalidParams, "invalid initialize params", "")
	}
	if request.ProtocolVersion != protocolVersion {
		return nil, newRPCError(codeInvalidParams,
			"unsupported ACP protocol version; only 1 is supported", "")
	}
	return initializeResult{
		ProtocolVersion: protocolVersion,
		AgentInfo:       agentInfo{Name: "Shelton", Version: s.version},
		AgentCapabilities: agentCapabilities{
			LoadSession: true,
			PromptCapabilities: promptCapabilities{
				Image: true, Audio: false, EmbeddedContext: false,
			},
			MCPCapabilities: mcpCapabilities{HTTP: false, SSE: false},
		},
		AuthMethods: []any{},
		Metadata: map[string]any{"shelton": map[string]any{
			"sessionLifecycle": []string{"load", "resume", "fork", "archive", "unarchive"},
			"sessionModel":     true,
			"mcpReload":        true,
			"modelsList":       true,
			"sessionIdSchemes": []string{"acp", "sl", "sid"},
		}},
	}, nil
}

func (s *server) newSession(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return nil, newRPCError(codeInvalidParams, "session/new requires params", "")
	}
	var request newSessionParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, newRPCError(codeInvalidParams, "invalid session/new params", "")
	}
	resolvedCwd, health, rpcErr := s.validateEditorRequest(ctx, "", request.Cwd, request.MCPServers)
	if rpcErr != nil {
		return nil, rpcErr
	}

	sessionID, sessionKey, err := newSessionIdentity()
	if err != nil {
		return nil, newRPCError(codeInternal, "could not allocate a session id", "")
	}

	// Ask the runtime to bind the key to this editor's cwd. Runtimes with the
	// per-session workspace endpoint answer with the canonical directory. An
	// older serve (404) can only run in its single configured workspace, so the
	// request is accepted there only when cwd already equals it.
	statusCtx, cancelStatus := context.WithTimeout(ctx, apiCallTimeout)
	status, err := s.client.OpenSession(statusCtx, sessionKey, resolvedCwd)
	cancelStatus()
	workspace := strings.TrimSpace(status.Workspace)
	if err != nil {
		if !isStatus(err, 404) {
			return nil, mapLocalError(err, sessionKey)
		}
		workspace, rpcErr = s.legacyWorkspace(ctx, sessionKey, resolvedCwd, health)
		if rpcErr != nil {
			return nil, rpcErr
		}
		statusCtx, cancelStatus = context.WithTimeout(ctx, apiCallTimeout)
		status, err = s.client.SessionStatus(statusCtx, sessionKey)
		cancelStatus()
		if err != nil {
			return nil, mapLocalError(err, sessionKey)
		}
	}
	if strings.TrimSpace(status.SessionID) == "" {
		return nil, newRPCError(codeInternal, "the runtime returned no session id", sessionKey)
	}
	if workspace == "" {
		workspace = resolvedCwd
	}

	session := newACPSession(sessionID, sessionKey, workspace,
		health.HasFeature(localapi.FeatureControlPlane))
	session.addKnown(status.SessionID)
	s.mu.Lock()
	s.sessions[sessionID] = session
	s.mu.Unlock()
	if err := s.sendAvailableCommands(sessionID); err != nil {
		return nil, newRPCError(codeServerUnavailable,
			"the editor connection closed", sessionKey)
	}

	return newSessionResult{
		SessionID:         sessionID,
		AvailableCommands: AvailableCommands(),
		Metadata: sessionMetadata{
			SessionKey: sessionKey,
			Workspace:  workspace,
		},
	}, nil
}

// legacyWorkspace resolves the workspace for a serve that predates the
// per-session workspace endpoint. Such a runtime has exactly one workspace, so
// the editor's cwd must equal it.
func (s *server) legacyWorkspace(ctx context.Context, sessionKey, resolvedCwd string, health localapi.Health) (string, *rpcError) {
	resolvedWorkspace, err := resolveExistingPath(health.Workspace)
	if err != nil {
		return "", newRPCError(codeUnsupported,
			"the runtime workspace cannot be resolved", sessionKey)
	}
	if !samePath(resolvedCwd, resolvedWorkspace) {
		return "", newRPCError(codeUnsupported,
			"the local runtime does not support per-session working directories", sessionKey)
	}
	return resolvedWorkspace, nil
}

// validateEditorRequest applies the workspace and MCP preconditions shared by
// session/new and session/load. It returns the resolved absolute cwd and the
// runtime health snapshot (which carries the workspace fallback and the
// control-plane feature flag). Workspace containment is enforced by the
// runtime: the bridge only checks that the editor supplied a usable path.
func (s *server) validateEditorRequest(
	ctx context.Context,
	sessionKey, cwd string,
	mcpServers []json.RawMessage,
) (string, localapi.Health, *rpcError) {
	if strings.TrimSpace(cwd) == "" {
		return "", localapi.Health{}, newRPCError(codeInvalidParams, "cwd is required", sessionKey)
	}
	if !filepath.IsAbs(cwd) {
		return "", localapi.Health{}, newRPCError(codeInvalidParams,
			"cwd must be an absolute path", sessionKey)
	}
	if len(mcpServers) > 0 {
		return "", localapi.Health{}, newRPCError(codeInvalidParams,
			"mcpServers are not supported; Shelton uses its own MCP configuration", sessionKey)
	}

	healthCtx, cancelHealth := context.WithTimeout(ctx, healthTimeout)
	health, err := s.client.Health(healthCtx)
	cancelHealth()
	if err != nil {
		return "", localapi.Health{}, mapLocalError(err, sessionKey)
	}
	if strings.TrimSpace(health.Workspace) == "" {
		return "", localapi.Health{}, newRPCError(codeUnsupported,
			"the runtime does not expose a local workspace for editor sessions", sessionKey)
	}

	resolvedCwd, err := resolveExistingPath(cwd)
	if err != nil {
		return "", localapi.Health{}, newRPCError(codeInvalidParams, "cwd cannot be resolved", sessionKey)
	}
	return resolvedCwd, health, nil
}

func resolveExistingPath(value string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(value))
	if !filepath.IsAbs(cleaned) {
		return "", errors.New("path is not absolute")
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", err
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

func samePath(left, right string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}

func newSessionIdentity() (sessionID, sessionKey string, err error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	hexID := hex.EncodeToString(raw[:])
	return acpSessionIDPrefix + hexID, acpSessionKeyPrefix + hexID, nil
}
