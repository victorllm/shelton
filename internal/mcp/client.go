package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/observability"
)

const (
	// ProtocolVersion is the MCP revision used by stdio transport.
	ProtocolVersion = "2024-11-05"
	// HTTPProtocolVersion is the Streamable HTTP MCP revision.
	HTTPProtocolVersion = "2025-06-18"

	defaultTimeout      = 60 * time.Second
	defaultMaxFrame     = 8 << 20
	defaultStderrTail   = 4 << 10
	maxToolPages        = 50
	maxToolsPerServer   = 256
	restartBackoffBase  = 250 * time.Millisecond
	restartBackoffLimit = 30 * time.Second
	shutdownWait        = 2 * time.Second
)

// ClientOptions configures one MCP server connection.
type ClientOptions struct {
	Name string
	// Transport is "stdio" (default) or "http".
	Transport string
	// URL is the Streamable HTTP endpoint when Transport is "http".
	URL string
	// Headers are sent on every HTTP request. Values may come from resolved
	// environment references and are never logged.
	Headers http.Header
	Command string
	Args    []string
	// Env is the explicit environment allowlist. The child never inherits
	// Shelton's full environment.
	Env map[string]string
	// Workspace is the child's working directory. It is also exported as PWD.
	Workspace string
	// LookupEnv resolves the small safe environment baseline. It normally
	// reads the loaded profile environment, not os.Environ directly.
	LookupEnv func(string) (string, bool)
	// Version is reported in clientInfo during initialize.
	Version string
	// Timeout bounds one JSON-RPC request, including initialize.
	Timeout time.Duration
	Logger  *slog.Logger
}

func (o ClientOptions) withDefaults() ClientOptions {
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return o
}

// DiscoveredTool is one tool returned by tools/list.
type DiscoveredTool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	ReadOnly    bool
	Destructive bool
}

type rawTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations struct {
		ReadOnlyHint    bool `json:"readOnlyHint"`
		DestructiveHint bool `json:"destructiveHint"`
	} `json:"annotations"`
}

// ContentBlock is one MCP tools/call content item. Binary payloads are kept
// only as metadata and are never returned to the model.
type ContentBlock struct {
	Type        string         `json:"type"`
	Text        string         `json:"text,omitempty"`
	Data        string         `json:"data,omitempty"`
	MIMEType    string         `json:"mimeType,omitempty"`
	URI         string         `json:"uri,omitempty"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Resource    *ResourceBlock `json:"resource,omitempty"`
}

// ResourceBlock is the embedded resource of a content block.
type ResourceBlock struct {
	URI      string `json:"uri,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// ToolCallResult is the outcome of tools/call.
type ToolCallResult struct {
	Content           []ContentBlock
	StructuredContent json.RawMessage
	IsError           bool
}

// Client owns one lazy, restartable stdio MCP server process. Requests are
// multiplexed by JSON-RPC id; a crashed process is restarted on the next call
// after an exponential backoff.
type Client struct {
	options   ClientOptions
	transport string
	http      *httpState

	startMu   sync.Mutex
	mu        sync.Mutex
	proc      *process
	failures  int
	nextStart time.Time
	closed    bool

	nextID atomic.Int64
}

// NewClient validates options and creates a client without starting it.
func NewClient(options ClientOptions) (*Client, error) {
	options = options.withDefaults()
	options.Name = strings.TrimSpace(options.Name)
	options.Command = strings.TrimSpace(options.Command)
	if !serverNamePattern.MatchString(options.Name) {
		return nil, fmt.Errorf("mcp: server name %q must match %s", options.Name, serverNamePattern.String())
	}
	transport := strings.ToLower(strings.TrimSpace(options.Transport))
	if transport == "" {
		transport = "stdio"
	}
	switch transport {
	case "stdio":
		if options.Command == "" {
			return nil, fmt.Errorf("mcp: server %q command is empty", options.Name)
		}
		if strings.ContainsRune(options.Command, '\x00') {
			return nil, fmt.Errorf("mcp: server %q command contains NUL", options.Name)
		}
		if options.LookupEnv == nil {
			return nil, fmt.Errorf("mcp: server %q has no environment lookup", options.Name)
		}
		if len(options.Args) > 128 {
			return nil, fmt.Errorf("mcp: server %q has too many arguments", options.Name)
		}
		for _, arg := range options.Args {
			if strings.ContainsRune(arg, '\x00') {
				return nil, fmt.Errorf("mcp: server %q argument contains NUL", options.Name)
			}
		}
		return &Client{options: options, transport: "stdio"}, nil
	case "http":
		if options.Command != "" || len(options.Args) > 0 || len(options.Env) > 0 {
			return nil, fmt.Errorf("mcp: server %q http transport does not accept command/args/env", options.Name)
		}
		state, err := newHTTPState(options)
		if err != nil {
			return nil, fmt.Errorf("mcp: server %q: %w", options.Name, err)
		}
		return &Client{options: options, transport: "http", http: state}, nil
	default:
		return nil, fmt.Errorf("mcp: server %q has unsupported transport %q", options.Name, options.Transport)
	}
}

// Name returns the configured server name.
func (c *Client) Name() string { return c.options.Name }

// ListTools fetches every page of tools/list. A server error, timeout or
// protocol violation is returned as *Error.
func (c *Client) ListTools(ctx context.Context) ([]DiscoveredTool, error) {
	var tools []DiscoveredTool
	seen := make(map[string]bool)
	cursor := ""
	for page := 0; page < maxToolPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.request(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var result struct {
			Tools      []rawTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, invalidResultError("tools/list", "tools must be an array")
		}
		for _, item := range result.Tools {
			name := strings.TrimSpace(item.Name)
			if name == "" || seen[name] {
				c.options.Logger.Warn("skipping MCP tool with an empty or duplicate name",
					observability.Component("mcp"),
					slog.String("server", c.options.Name))
				continue
			}
			seen[name] = true
			tools = append(tools, DiscoveredTool{
				Name:        name,
				Description: item.Description,
				InputSchema: cloneRaw(item.InputSchema),
				ReadOnly:    item.Annotations.ReadOnlyHint,
				Destructive: item.Annotations.DestructiveHint,
			})
			if len(tools) > maxToolsPerServer {
				return nil, invalidResultError("tools/list", "server returned too many tools")
			}
		}
		if result.NextCursor == "" {
			return tools, nil
		}
		if result.NextCursor == cursor {
			return nil, protocolError("tools/list returned the same pagination cursor", nil)
		}
		cursor = result.NextCursor
	}
	return nil, protocolError("tools/list exceeded the pagination limit", nil)
}

// CallTool invokes one tool. The arguments must be a JSON object; callers pass
// the model's already validated arguments.
func (c *Client) CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolCallResult, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ToolCallResult{}, invalidResultError("tools/call", "tool name is empty")
	}
	if len(arguments) == 0 || bytes.Equal(bytes.TrimSpace(arguments), []byte("null")) {
		arguments = json.RawMessage(`{}`)
	}
	raw, err := c.request(ctx, "tools/call", struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{Name: name, Arguments: arguments})
	if err != nil {
		return ToolCallResult{}, err
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return ToolCallResult{}, invalidResultError("tools/call", "result is empty")
	}
	var result struct {
		Content           []ContentBlock  `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return ToolCallResult{}, invalidResultError("tools/call", "result content is malformed")
	}
	return ToolCallResult{
		Content:           result.Content,
		StructuredContent: cloneRaw(result.StructuredContent),
		IsError:           result.IsError,
	}, nil
}

// Close stops the server process and fails any in-flight requests.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	p := c.proc
	c.proc = nil
	c.mu.Unlock()
	if p != nil {
		p.shutdown(unavailableError("MCP client closed", nil))
	}
	if c.http != nil {
		c.http.close()
	}
	return nil
}

func (c *Client) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if ctx == nil {
		return nil, fmt.Errorf("mcp: context is nil")
	}
	if c.transport == "http" {
		return c.requestHTTP(ctx, method, params)
	}
	p, err := c.ensureProcess(ctx)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, c.options.Timeout)
	defer cancel()
	raw, err := p.request(callCtx, method, params)
	if err == nil {
		return raw, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return nil, timeoutError(method)
	}
	return nil, err
}

// ensureProcess returns a live process, starting one when needed. Starts are
// serialized so a burst of calls cannot spawn duplicate servers.
func (c *Client) ensureProcess(ctx context.Context) (*process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.startMu.Lock()
	defer c.startMu.Unlock()

	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, unavailableError("MCP client is closed", nil)
		}
		if c.proc != nil {
			if c.proc.alive() {
				p := c.proc
				c.mu.Unlock()
				return p, nil
			}
			// A crash is a start failure for backoff purposes; otherwise a
			// server that exits immediately would be respawned in a tight loop.
			c.proc = nil
			c.failures++
			c.nextStart = time.Now().Add(c.backoffLocked())
		}
		delay := time.Until(c.nextStart)
		c.mu.Unlock()
		if delay <= 0 {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
		timer.Stop()
	}

	p, err := c.startProcess(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.failures++
		c.nextStart = time.Now().Add(c.backoffLocked())
		c.options.Logger.Warn("MCP server start failed",
			observability.Component("mcp"),
			slog.String("server", c.options.Name),
			slog.Int("consecutive_failures", c.failures),
			observability.Err(err))
		return nil, err
	}
	c.failures = 0
	c.nextStart = time.Time{}
	if c.closed {
		c.mu.Unlock()
		p.shutdown(unavailableError("MCP client closed", nil))
		c.mu.Lock()
		return nil, unavailableError("MCP client is closed", nil)
	}
	c.proc = p
	return p, nil
}

func (c *Client) backoffLocked() time.Duration {
	delay := restartBackoffBase
	for i := 1; i < c.failures && delay < restartBackoffLimit; i++ {
		delay *= 2
	}
	if delay > restartBackoffLimit {
		delay = restartBackoffLimit
	}
	return delay
}

func (c *Client) startProcess(ctx context.Context) (*process, error) {
	environment, err := buildEnvironment(c.options.Env, c.options.LookupEnv, c.options.Workspace)
	if err != nil {
		return nil, unavailableError("invalid MCP server environment", err)
	}
	cmd := exec.Command(c.options.Command, c.options.Args...)
	if c.options.Workspace != "" {
		cmd.Dir = c.options.Workspace
	}
	cmd.Env = environment
	configureProcessGroup(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, unavailableError("create MCP stdin pipe", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, unavailableError("create MCP stdout pipe", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, unavailableError("create MCP stderr pipe", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, unavailableError("start MCP server "+c.options.Name, err)
	}

	p := newProcess(c, cmd, stdin, stdout, stderr)
	go p.readLoop()
	go p.waitLoop()

	initCtx, cancel := context.WithTimeout(ctx, c.options.Timeout)
	defer cancel()
	if err := p.initialize(initCtx, c.options.Version); err != nil {
		p.terminate(err)
		select {
		case <-p.done:
		case <-time.After(shutdownWait):
		}
		return nil, err
	}
	return p, nil
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type wireMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type responseMessage struct {
	result  json.RawMessage
	err     *rpcError
	failure error
}

type pendingCall struct {
	method string
	ch     chan responseMessage
}

type process struct {
	client *Client
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	writeMu    sync.Mutex
	mu         sync.Mutex
	pending    map[string]*pendingCall
	done       chan struct{}
	finished   bool
	exitErr    error
	stderrTail *tailBuffer
}

func newProcess(client *Client, cmd *exec.Cmd, stdin io.WriteCloser, stdout, stderr io.ReadCloser) *process {
	return &process{
		client:     client,
		cmd:        cmd,
		stdin:      stdin,
		stdout:     stdout,
		stderr:     stderr,
		pending:    make(map[string]*pendingCall),
		done:       make(chan struct{}),
		stderrTail: newTailBuffer(defaultStderrTail),
	}
}

func (p *process) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *process) initialize(ctx context.Context, version string) error {
	if version = strings.TrimSpace(version); version == "" {
		version = "dev"
	}
	result, err := p.request(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "shelton",
			"version": version,
		},
	})
	if err != nil {
		return err
	}
	var payload struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		return invalidResultError("initialize", "result is not an object")
	}
	if strings.TrimSpace(payload.ProtocolVersion) == "" {
		return invalidResultError("initialize", "protocolVersion is empty")
	}
	if payload.ProtocolVersion != ProtocolVersion {
		p.client.options.Logger.Info("MCP server negotiated a different protocol version",
			observability.Component("mcp"),
			slog.String("server", p.client.options.Name),
			slog.String("server_version", payload.ProtocolVersion))
	}
	// Instructions are untrusted server prose. They are deliberately not
	// inserted into the system prompt; only their presence is logged.
	if payload.Instructions != "" {
		p.client.options.Logger.Debug("ignoring MCP server instructions",
			observability.Component("mcp"),
			slog.String("server", p.client.options.Name),
			slog.Int("runes", runeCount(payload.Instructions)))
	}
	if err := p.notify("notifications/initialized", nil); err != nil {
		return err
	}
	return nil
}

func (p *process) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if ctx == nil {
		return nil, fmt.Errorf("mcp: context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := strconv.FormatInt(p.client.nextID.Add(1), 10)
	call := &pendingCall{method: method, ch: make(chan responseMessage, 1)}

	p.mu.Lock()
	if p.finished {
		p.mu.Unlock()
		return nil, p.exitedError()
	}
	p.pending[id] = call
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}()

	payload := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		payload["params"] = params
	}
	if err := p.write(payload); err != nil {
		p.terminate(unavailableError("write to MCP server "+p.client.options.Name, err))
		return nil, unavailableError("write to MCP server "+p.client.options.Name, err)
	}

	select {
	case response := <-call.ch:
		if response.failure != nil {
			return nil, response.failure
		}
		if response.err != nil {
			return nil, serverError(method, response.err.Code, response.err.Message)
		}
		if len(response.result) == 0 {
			return nil, invalidResultError(method, "response has neither result nor error")
		}
		return response.result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.done:
		return nil, p.exitedError()
	}
}

func (p *process) notify(method string, params any) error {
	payload := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		payload["params"] = params
	}
	if err := p.write(payload); err != nil {
		return unavailableError("write to MCP server "+p.client.options.Name, err)
	}
	return nil
}

func (p *process) write(payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return protocolError("encode JSON-RPC message", err)
	}
	encoded = append(encoded, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, err := p.stdin.Write(encoded); err != nil {
		return err
	}
	return nil
}

func (p *process) readLoop() {
	defer func() { _ = p.stdout.Close() }()
	scanner := bufio.NewScanner(p.stdout)
	scanner.Buffer(make([]byte, 64*1024), defaultMaxFrame)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var message wireMessage
		if err := json.Unmarshal(line, &message); err != nil {
			p.terminate(protocolError("MCP server sent malformed JSON", err))
			return
		}
		if message.JSONRPC != "2.0" {
			p.terminate(protocolError("MCP server sent an invalid jsonrpc version", nil))
			return
		}
		switch {
		case message.Method != "" && hasID(message.ID):
			// Server-to-client request. Shelton implements no MCP client
			// capabilities, so answer with method-not-found.
			_ = p.write(map[string]any{
				"jsonrpc": "2.0",
				"id":      message.ID,
				"error": map[string]any{
					"code":    -32601,
					"message": "method not supported by Shelton",
				},
			})
		case message.Method != "":
			p.client.options.Logger.Debug("MCP server notification",
				observability.Component("mcp"),
				slog.String("server", p.client.options.Name),
				slog.String("method", message.Method))
		case hasID(message.ID):
			p.deliver(message)
		default:
			p.terminate(protocolError("MCP server sent a message without id or method", nil))
			return
		}
	}
	if err := scanner.Err(); err != nil {
		// cmd.Wait closes the parent's read end of StdoutPipe, and terminate
		// closes pipes on purpose. Both surface here as ErrClosed; the owner of
		// that shutdown reports the real error through finish, so do not
		// overwrite it with a protocol violation.
		if errors.Is(err, os.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
			return
		}
		p.terminate(protocolError("read from MCP server", err))
		return
	}
	// stdout closed; cmd.Wait will report the exit status.
}

func (p *process) deliver(message wireMessage) {
	id, ok := decodeID(message.ID)
	if !ok {
		p.client.options.Logger.Debug("dropping MCP response with an unsupported id type",
			observability.Component("mcp"),
			slog.String("server", p.client.options.Name))
		return
	}
	p.mu.Lock()
	call := p.pending[id]
	if call != nil {
		delete(p.pending, id)
	}
	p.mu.Unlock()
	if call == nil {
		return
	}
	response := responseMessage{result: message.Result, err: message.Error}
	if message.Error == nil && len(message.Result) == 0 {
		response.result = nil
	}
	select {
	case call.ch <- response:
	default:
	}
}

func (p *process) waitLoop() {
	_, _ = io.Copy(p.stderrTail, p.stderr)
	err := p.cmd.Wait()
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		p.client.options.Logger.Debug("MCP server exited",
			observability.Component("mcp"),
			slog.String("server", p.client.options.Name),
			observability.Err(err),
			slog.Int("stderr_bytes", p.stderrTail.Len()))
	}
	p.finish(unavailableError("MCP server "+p.client.options.Name+" exited", err))
}

func (p *process) finish(err error) {
	if err == nil {
		err = unavailableError("MCP server stopped", nil)
	}
	p.mu.Lock()
	if p.finished {
		p.mu.Unlock()
		return
	}
	p.finished = true
	p.exitErr = err
	pending := p.pending
	p.pending = make(map[string]*pendingCall)
	p.mu.Unlock()

	close(p.done)
	for _, call := range pending {
		select {
		case call.ch <- responseMessage{failure: err}:
		default:
		}
	}
}

func (p *process) exitedError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exitErr != nil {
		return p.exitErr
	}
	return unavailableError("MCP server stopped", nil)
}

func (p *process) terminate(err error) {
	if err == nil {
		err = unavailableError("MCP server stopped", nil)
	}
	p.mu.Lock()
	finished := p.finished
	p.mu.Unlock()
	if finished {
		return
	}
	if p.cmd.Process != nil {
		_ = killProcessGroup(p.cmd.Process.Pid)
	}
	// Publish the intended error before closing the pipes. Closing them wakes
	// the read loop, and the wait loop may race to report a generic exit error.
	p.finish(err)
	_ = p.stdin.Close()
	_ = p.stdout.Close()
}

func (p *process) shutdown(err error) {
	p.terminate(err)
	select {
	case <-p.done:
	case <-time.After(shutdownWait):
	}
}

func hasID(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func decodeID(raw json.RawMessage) (string, bool) {
	var id string
	if err := json.Unmarshal(raw, &id); err != nil {
		return "", false
	}
	if id == "" {
		return "", false
	}
	return id, true
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

type tailBuffer struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func newTailBuffer(limit int) *tailBuffer {
	return &tailBuffer{limit: limit}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return len(p), nil
	}
	if len(p) >= b.limit {
		b.data = append(b.data[:0], p[len(p)-b.limit:]...)
		return len(p), nil
	}
	b.data = append(b.data, p...)
	if len(b.data) > b.limit {
		copy(b.data, b.data[len(b.data)-b.limit:])
		b.data = b.data[:b.limit]
	}
	return len(p), nil
}

func (b *tailBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.data)
}
