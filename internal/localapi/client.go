package localapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"shelton/internal/model"
)

const (
	// maxJSONResponse bounds one non-streaming response body.
	maxJSONResponse = 1 << 20
	// maxSSELine bounds one EventSource line.
	maxSSELine = 1 << 20
)

// APIError is a non-2xx local API response.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("local API: HTTP %d: %s", e.StatusCode, e.Message)
	}
	if e.Message == "" {
		return fmt.Sprintf("local API: HTTP %d: %s", e.StatusCode, e.Code)
	}
	return fmt.Sprintf("local API: HTTP %d: %s: %s", e.StatusCode, e.Code, e.Message)
}

// Client talks to a local runtime over a Unix socket or TCP.
type Client struct {
	baseURL   string
	token     string
	tokenFile string
	tokenMu   sync.RWMutex
	http      *http.Client
}

// SetTokenFile enables one automatic token reload after a 401/403 response.
func (c *Client) SetTokenFile(path string) {
	if c == nil {
		return
	}
	c.tokenMu.Lock()
	c.tokenFile = strings.TrimSpace(path)
	c.tokenMu.Unlock()
}

func (c *Client) currentToken() string {
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.token
}

func (c *Client) refreshToken() bool {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.tokenFile == "" {
		return false
	}
	data, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return false
	}
	token := strings.TrimSpace(string(data))
	if token == "" || token == c.token {
		return false
	}
	c.token = token
	return true
}

// NewUnixClient connects to the runtime's Unix domain socket. The dialer uses
// the socket path directly, so the URL host is a placeholder.
func NewUnixClient(socketPath string) (*Client, error) {
	socketPath = strings.TrimSpace(socketPath)
	if socketPath == "" {
		return nil, errors.New("localapi: socket path is empty")
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{
		baseURL: "http://unix",
		http:    &http.Client{Transport: transport},
	}, nil
}

// NewTCPClient connects to a token-protected TCP endpoint. The caller should
// pass a loopback URL; the runtime refuses to listen on non-loopback
// addresses unless explicitly overridden.
func NewTCPClient(baseURL, token string) (*Client, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("localapi: invalid base URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("localapi: unsupported base URL scheme %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, errors.New("localapi: base URL has no host")
	}
	return &Client{
		baseURL: strings.TrimRight(parsed.String(), "/"),
		token:   strings.TrimSpace(token),
		http:    &http.Client{},
	}, nil
}

// CloseIdleConnections releases pooled connections.
func (c *Client) CloseIdleConnections() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

// Health verifies that the runtime is reachable.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var health Health
	err := c.doJSON(ctx, http.MethodGet, "/local/health", nil, &health)
	return health, err
}

// HealthReport fetches the unauthenticated /healthz report, including the
// per-subsystem checks and the runtime goroutine gauge.
func (c *Client) HealthReport(ctx context.Context) (HealthReport, error) {
	var report HealthReport
	err := c.doJSON(ctx, http.MethodGet, "/healthz", nil, &report)
	return report, err
}

// Submit sends one user message. It returns once the runtime has queued the
// message; assistant output arrives on the event stream.
func (c *Client) Submit(ctx context.Context, key, text string, queue bool) (Submitted, error) {
	return c.SubmitContent(ctx, key, text, nil, queue)
}

// SubmitContent sends one user message with opaque attachment references.
func (c *Client) SubmitContent(ctx context.Context, key, text string,
	attachments []model.ContentPart, queue bool,
) (Submitted, error) {
	var submitted Submitted
	err := c.doJSON(ctx, http.MethodPost, sessionPath(key, "/messages"),
		submitRequest{Text: text, Queue: queue, Attachments: attachments}, &submitted)
	return submitted, err
}

// UploadAttachment sends one base64 attachment to the runtime and returns its
// stored reference and metadata.
func (c *Client) UploadAttachment(ctx context.Context, key, name, mimeType string, data []byte) (model.ContentPart, error) {
	var part model.ContentPart
	err := c.doJSON(ctx, http.MethodPost, sessionPath(key, "/attachments"),
		attachmentUploadRequest{
			Name: name, MIMEType: mimeType,
			Data: base64.StdEncoding.EncodeToString(data),
		}, &part)
	return part, err
}

// SessionQueue returns the read-only durable queue view for one key.
func (c *Client) SessionQueue(ctx context.Context, key string, limit int) (QueueStatus, error) {
	if limit <= 0 {
		limit = 100
	}
	var status QueueStatus
	path := sessionPath(key, "/queue") + "?limit=" + strconv.Itoa(limit)
	err := c.doJSON(ctx, http.MethodGet, path, nil, &status)
	return status, err
}

// Command classifies and executes one input line through the runtime's unified
// gateway command service. Servers without the control_plane feature return a
// structured not-found error.
func (c *Client) Command(ctx context.Context, key, text string, queue bool) (CommandResponse, error) {
	var response CommandResponse
	err := c.doJSON(ctx, http.MethodPost, sessionPath(key, "/commands"),
		commandRequest{Text: text, Queue: queue}, &response)
	return response, err
}

// Audit returns redacted tool/approval audit records. Servers without the
// audit feature return a structured not-found error.
func (c *Client) Audit(ctx context.Context, query model.AuditQuery) (model.AuditResult, error) {
	values := url.Values{}
	if query.SessionID != "" {
		values.Set("session", query.SessionID)
	}
	if query.ToolName != "" {
		values.Set("tool", query.ToolName)
	}
	if query.Status != "" {
		values.Set("status", query.Status)
	}
	if query.Decision != "" {
		values.Set("decision", query.Decision)
	}
	if !query.Since.IsZero() {
		values.Set("since", query.Since.UTC().Format(time.RFC3339))
	}
	if !query.Until.IsZero() {
		values.Set("until", query.Until.UTC().Format(time.RFC3339))
	}
	if query.Limit > 0 {
		values.Set("limit", strconv.Itoa(query.Limit))
	}
	var result model.AuditResult
	path := "/local/audit"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	err := c.doJSON(ctx, http.MethodGet, path, nil, &result)
	return result, err
}

// GatewayEvents returns one bounded page of the gateway observation projection
// for a session key. It is a read-only cursor surface; a runtime without the
// control plane answers 404.
func (c *Client) GatewayEvents(ctx context.Context, key, cursor string, limit int) (GatewayEventPage, error) {
	if limit <= 0 {
		limit = defaultGatewayEventLimit
	}
	query := url.Values{}
	query.Set("session", key)
	query.Set("limit", strconv.Itoa(limit))
	if cursor = strings.TrimSpace(cursor); cursor != "" {
		query.Set("cursor", cursor)
	}
	var page GatewayEventPage
	err := c.doJSON(ctx, http.MethodGet, "/local/gateway/events?"+query.Encode(), nil, &page)
	return page, err
}

// SessionStatus returns the runtime's status snapshot for a session key.
func (c *Client) SessionStatus(ctx context.Context, key string) (SessionStatus, error) {
	var status SessionStatus
	err := c.doJSON(ctx, http.MethodGet, sessionPath(key, ""), nil, &status)
	return status, err
}

// SessionExists reports whether the key already has a persisted binding.
// Unlike SessionStatus it is a read-only probe: an unknown key is not created.
func (c *Client) SessionExists(ctx context.Context, key string) (bool, error) {
	var response struct {
		Exists bool `json:"exists"`
	}
	err := c.doJSON(ctx, http.MethodGet, sessionPath(key, "/exists"), nil, &response)
	return response.Exists, err
}

// ResolveSession maps a session id or key to the conversation's active segment
// and the key an attach client should use. It is read-only.
func (c *Client) ResolveSession(ctx context.Context, identifier string) (SessionResolve, error) {
	query := url.Values{}
	query.Set("session_id", identifier)
	var resolved SessionResolve
	err := c.doJSON(ctx, http.MethodGet, "/local/sessions/resolve?"+query.Encode(), nil, &resolved)
	return resolved, err
}

// OpenSession creates or reopens a session in workspace and returns its
// canonical status. Servers without the endpoint answer 404.
func (c *Client) OpenSession(ctx context.Context, key, workspace string) (SessionStatus, error) {
	var status SessionStatus
	err := c.doJSON(ctx, http.MethodPost, sessionPath(key, "/open"),
		openSessionRequest{Workspace: workspace}, &status)
	return status, err
}

// ResumeSession continues a conversation and returns its active segment.
func (c *Client) ResumeSession(ctx context.Context, identifier string,
	request SessionResumeRequest,
) (SessionLifecycleResult, error) {
	var result SessionLifecycleResult
	err := c.doJSON(ctx, http.MethodPost, sessionPath(identifier, "/resume"), request, &result)
	return result, err
}

// ForkSession copies a conversation transcript into a new conversation.
func (c *Client) ForkSession(ctx context.Context, identifier string,
	request SessionForkRequest,
) (SessionLifecycleResult, error) {
	var result SessionLifecycleResult
	err := c.doJSON(ctx, http.MethodPost, sessionPath(identifier, "/fork"), request, &result)
	return result, err
}

// ArchiveSession hides a conversation without deleting it.
func (c *Client) ArchiveSession(ctx context.Context, identifier string,
	request SessionArchiveRequest,
) (SessionLifecycleResult, error) {
	var result SessionLifecycleResult
	err := c.doJSON(ctx, http.MethodPost, sessionPath(identifier, "/archive"), request, &result)
	return result, err
}

// UnarchiveSession restores a hidden conversation.
func (c *Client) UnarchiveSession(ctx context.Context, identifier string) (SessionLifecycleResult, error) {
	var result SessionLifecycleResult
	err := c.doJSON(ctx, http.MethodPost, sessionPath(identifier, "/unarchive"), SessionArchiveRequest{}, &result)
	return result, err
}

// Messages returns a bounded page of displayable history.
func (c *Client) Messages(ctx context.Context, key string, limit int) (Messages, error) {
	return c.MessagesBounded(ctx, key, limit, 0)
}

// MessagesBounded is Messages with an optional per-message display cap.
// maxTextBytes truncates each message text server-side before serialization so
// a large history stays within the response limit; stored messages are not
// modified. Zero keeps the full text.
func (c *Client) MessagesBounded(ctx context.Context, key string, limit, maxTextBytes int) (Messages, error) {
	if limit <= 0 {
		limit = defaultMessageLimit
	}
	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	if maxTextBytes > 0 {
		query.Set("max_text_bytes", strconv.Itoa(maxTextBytes))
	}
	path := sessionPath(key, "/messages") + "?" + query.Encode()
	var messages Messages
	err := c.doJSON(ctx, http.MethodGet, path, nil, &messages)
	return messages, err
}

// Interrupt cancels the running turn for the key.
func (c *Client) Interrupt(ctx context.Context, key string) (bool, error) {
	var response struct {
		Stopped bool `json:"stopped"`
	}
	err := c.doJSON(ctx, http.MethodPost, sessionPath(key, "/stop"), struct{}{}, &response)
	return response.Stopped, err
}

// NewSession starts a fresh conversation for the key.
func (c *Client) NewSession(ctx context.Context, key string) (string, error) {
	var response struct {
		SessionID string `json:"session_id"`
	}
	err := c.doJSON(ctx, http.MethodPost, sessionPath(key, "/new"), struct{}{}, &response)
	return response.SessionID, err
}

// DeleteSession previews or deletes the conversation bound to key. DryRun
// never writes; a real delete requires Confirm. The runtime refuses while the
// session is running, subscribed, awaiting approval or has unfinished work.
func (c *Client) DeleteSession(ctx context.Context, key string, request SessionDeleteRequest) (SessionDeleteResult, error) {
	var result SessionDeleteResult
	err := c.doJSON(ctx, http.MethodPost, sessionPath(key, "/delete"), request, &result)
	return result, err
}

// ResolveApproval resolves a pending approval. Decision is one of "once",
// "session", "deny", "always" or "confirm". The first "always" call returns
// ConfirmationRequired; call again with "confirm".
func (c *Client) ResolveApproval(ctx context.Context, id, decision string) (ApprovalResult, error) {
	var result ApprovalResult
	err := c.doJSON(ctx, http.MethodPost, "/local/approvals/"+url.PathEscape(id),
		approvalRequest{Decision: decision}, &result)
	return result, err
}

// Subscribe opens the live event stream for a session key. The returned
// stream stays open until Close or until the runtime closes it.
func (c *Client) Subscribe(ctx context.Context, key string) (*Subscription, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	path := "/local/events?session=" + url.QueryEscape(key)
	request, err := http.NewRequestWithContext(streamCtx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("localapi: build event request: %w", err)
	}
	request.Header.Set("Accept", "text/event-stream")
	token := c.currentToken()
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := c.http.Do(request)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("localapi: subscribe: %w", err)
	}
	if response.StatusCode == http.StatusUnauthorized && c.refreshToken() {
		_ = response.Body.Close()
		request, err = http.NewRequestWithContext(streamCtx, http.MethodGet, c.baseURL+path, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		request.Header.Set("Accept", "text/event-stream")
		if token = c.currentToken(); token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err = c.http.Do(request)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("localapi: subscribe: %w", err)
		}
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		apiErr := decodeAPIError(response)
		cancel()
		return nil, apiErr
	}
	stream := &Subscription{
		body:   response.Body,
		cancel: cancel,
		events: make(chan model.Event, 64),
		done:   make(chan struct{}),
		stop:   make(chan struct{}),
	}
	go stream.read()
	return stream, nil
}

// Subscription is a client-side SSE subscription.
type Subscription struct {
	body   io.ReadCloser
	cancel context.CancelFunc
	events chan model.Event
	done   chan struct{}
	stop   chan struct{}

	closeOnce sync.Once
	errMu     sync.Mutex
	err       error
}

// Events returns the decoded event channel. It closes when the stream ends.
func (s *Subscription) Events() <-chan model.Event { return s.events }

// Done closes when the reader goroutine has exited.
func (s *Subscription) Done() <-chan struct{} { return s.done }

// Err reports the terminal read error, if any. A normal server-side close is
// not an error.
func (s *Subscription) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}

// Close cancels the stream and closes the underlying response body.
func (s *Subscription) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		close(s.stop)
		s.cancel()
		_ = s.body.Close()
	})
}

func (s *Subscription) read() {
	defer close(s.done)
	defer close(s.events)
	defer s.body.Close()

	scanner := bufio.NewScanner(s.body)
	scanner.Buffer(make([]byte, 64*1024), maxSSELine)
	var data bytes.Buffer
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if data.Len() == 0 {
				continue
			}
			event, err := decodeEvent(data.Bytes())
			data.Reset()
			if err != nil {
				s.setErr(err)
				return
			}
			if event.Type == "" {
				continue
			}
			select {
			case s.events <- event:
			case <-s.stop:
				return
			}
		case strings.HasPrefix(line, "data:"):
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(value)
		case strings.HasPrefix(line, ":"):
			// Comment/heartbeat.
		default:
			// event:, id:, retry: and unknown fields are ignored; the JSON
			// payload carries the canonical event type.
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		s.setErr(err)
	}
}

func (s *Subscription) setErr(err error) {
	s.errMu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.errMu.Unlock()
}

func decodeEvent(data []byte) (model.Event, error) {
	var event model.Event
	if err := json.Unmarshal(data, &event); err != nil {
		return model.Event{}, fmt.Errorf("localapi: decode event: %w", err)
	}
	return event, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var encoded []byte
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("localapi: encode request: %w", err)
		}
		encoded = raw
	}
	for attempt := 0; attempt < 2; attempt++ {
		var reader io.Reader
		if encoded != nil {
			reader = bytes.NewReader(encoded)
		}
		request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
		if err != nil {
			return fmt.Errorf("localapi: build request: %w", err)
		}
		if encoded != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		if token := c.currentToken(); token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := c.http.Do(request)
		if err != nil {
			return fmt.Errorf("localapi: request %s %s: %w", method, path, err)
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 && c.refreshToken() {
			_ = response.Body.Close()
			continue
		}
		statusErr := error(nil)
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			statusErr = decodeAPIError(response)
			_ = response.Body.Close()
			return statusErr
		}
		if out == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxJSONResponse))
			_ = response.Body.Close()
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(response.Body, maxJSONResponse))
		_ = response.Body.Close()
		if err != nil {
			return fmt.Errorf("localapi: read response: %w", err)
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("localapi: decode response: %w", err)
		}
		return nil
	}
	return fmt.Errorf("localapi: request %s %s: unauthorized", method, path)
}
func decodeAPIError(response *http.Response) *APIError {
	apiErr := &APIError{StatusCode: response.StatusCode}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxJSONResponse))
	if err != nil {
		apiErr.Message = response.Status
		return apiErr
	}
	var body errorBody
	if err := json.Unmarshal(data, &body); err != nil || body.Error.Code == "" {
		apiErr.Message = strings.TrimSpace(string(data))
		if apiErr.Message == "" {
			apiErr.Message = response.Status
		}
		return apiErr
	}
	apiErr.Code = body.Error.Code
	apiErr.Message = body.Error.Message
	return apiErr
}

func sessionPath(key, suffix string) string {
	return "/local/sessions/" + url.PathEscape(strings.TrimSpace(key)) + suffix
}

// SessionModel returns the active segment model for a session key.
func (c *Client) SessionModel(ctx context.Context, key string) (SessionModelResponse, error) {
	var response SessionModelResponse
	err := c.doJSON(ctx, http.MethodGet, sessionPath(key, "/model"), nil, &response)
	return response, err
}

// SwitchModel changes the active segment model while idle.
func (c *Client) SwitchModel(ctx context.Context, key, modelSpec string) (SessionModelResponse, error) {
	var response SessionModelResponse
	err := c.doJSON(ctx, http.MethodPost, sessionPath(key, "/model"), SessionModelRequest{Model: modelSpec}, &response)
	return response, err
}

// ReloadMCP refreshes MCP tools and returns the imported tool names.
func (c *Client) ReloadMCP(ctx context.Context) (MCPReloadResponse, error) {
	var response MCPReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/local/mcp/reload", struct{}{}, &response)
	return response, err
}

// ModelCatalog lists configured models without secrets.
func (c *Client) ModelCatalog(ctx context.Context) (ModelCatalogResponse, error) {
	var response ModelCatalogResponse
	err := c.doJSON(ctx, http.MethodGet, "/local/models", nil, &response)
	return response, err
}

// ReloadConfig requests a hot configuration reload from the resident runtime.
func (c *Client) ReloadConfig(ctx context.Context) (ConfigReloadResponse, error) {
	var response ConfigReloadResponse
	err := c.doJSON(ctx, http.MethodPost, "/local/config/reload", struct{}{}, &response)
	return response, err
}
