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
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/observability"
)

const (
	maxHTTPResponseBytes = 8 << 20
	maxHTTPHeaders       = 16
	maxHTTPHeaderValue   = 4 << 10
	maxHTTPSessionBytes  = 256
)

var (
	errHTTPSessionExpired = errors.New("mcp: http session expired")
	httpHeaderName        = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+\\-.^_`|~]+$")
	httpForbiddenHeaders  = map[string]bool{
		"Host":              true,
		"Content-Length":    true,
		"Content-Type":      true,
		"Accept":            true,
		"Connection":        true,
		"Transfer-Encoding": true,
		"Keep-Alive":        true,
		"Proxy-Connection":  true,
		"Te":                true,
		"Trailer":           true,
		"Upgrade":           true,
		"Mcp-Session-Id":    true,
	}
)

type httpState struct {
	endpoint  string
	headers   http.Header
	timeout   time.Duration
	version   string
	logger    *slog.Logger
	client    *http.Client
	transport *http.Transport

	mu          sync.Mutex
	initialized bool
	sessionID   string
	nextID      atomic.Int64
}

func newHTTPState(options ClientOptions) (*httpState, error) {
	rawURL := strings.TrimSpace(options.URL)
	if rawURL == "" {
		return nil, fmt.Errorf("http transport requires url")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("http url is invalid")
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("http url must not contain user information")
	}
	if parsed.Fragment != "" {
		return nil, fmt.Errorf("http url must not contain a fragment")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, fmt.Errorf("http url must use http or https")
	}
	if scheme == "http" && !isLoopbackHost(parsed.Hostname()) {
		return nil, fmt.Errorf("http url must use https unless the host is loopback")
	}
	headers, err := validateHTTPHeaders(options.Headers)
	if err != nil {
		return nil, err
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	version := strings.TrimSpace(options.Version)
	if version == "" {
		version = "dev"
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	return &httpState{
		endpoint:  parsed.String(),
		headers:   headers,
		timeout:   timeout,
		version:   version,
		logger:    logger,
		transport: transport,
		client: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (s *httpState) close() {
	if s != nil && s.transport != nil {
		s.transport.CloseIdleConnections()
	}
}

func (s *httpState) resetSession() {
	s.mu.Lock()
	s.initialized = false
	s.sessionID = ""
	s.mu.Unlock()
}

func (s *httpState) ensureInitialized(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initialized {
		return nil
	}
	return s.initializeLocked(ctx)
}

func (s *httpState) initializeLocked(ctx context.Context) error {
	result, headers, err := s.post(ctx, "", "initialize", map[string]any{
		"protocolVersion": HTTPProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "shelton",
			"version": s.version,
		},
	}, false)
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
	if payload.ProtocolVersion != HTTPProtocolVersion {
		// The server may negotiate an older supported revision. Tools/list and
		// tools/call are stable across the revisions we accept.
		s.logger.Debug("MCP HTTP server negotiated a different protocol version",
			observability.Component("mcp"),
			slog.String("server_version", payload.ProtocolVersion))
	}
	session := strings.TrimSpace(headers.Get("Mcp-Session-Id"))
	if len(session) > maxHTTPSessionBytes || strings.ContainsAny(session, "\r\n\x00") {
		return protocolError("invalid MCP session id", nil)
	}
	if _, _, err := s.post(ctx, session, "notifications/initialized", nil, true); err != nil {
		return err
	}
	s.sessionID = session
	s.initialized = true
	return nil
}

func (s *httpState) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.mu.Lock()
	session := s.sessionID
	s.mu.Unlock()
	raw, _, err := s.post(ctx, session, method, params, false)
	return raw, err
}

func (c *Client) requestHTTP(ctx context.Context, method string, params any) (json.RawMessage, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.http.ensureInitialized(ctx); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		raw, err := c.http.request(ctx, method, params)
		if err == nil {
			return raw, nil
		}
		if errors.Is(err, errHTTPSessionExpired) && method != "tools/call" && attempt == 0 {
			c.http.resetSession()
			continue
		}
		if errors.Is(err, errHTTPSessionExpired) {
			return nil, unavailableError("MCP HTTP session expired; retry the call", nil)
		}
		return nil, err
	}
	return nil, unavailableError("MCP HTTP session cannot be established", nil)
}

func (s *httpState) post(ctx context.Context, session, method string, params any, notification bool) (json.RawMessage, http.Header, error) {
	if ctx == nil {
		return nil, nil, fmt.Errorf("mcp: context is nil")
	}
	callCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	payload := map[string]any{"jsonrpc": "2.0", "method": method}
	id := ""
	if !notification {
		id = strconv.FormatInt(s.nextID.Add(1), 10)
		payload["id"] = id
	}
	if params != nil {
		payload["params"] = params
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, protocolError("cannot encode MCP request", err)
	}
	request, err := http.NewRequestWithContext(callCtx, http.MethodPost, s.endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, nil, protocolError("cannot build MCP request", err)
	}
	for name, values := range s.headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		request.Header.Set("Mcp-Session-Id", session)
	}
	response, err := s.client.Do(request)
	if err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, nil, timeoutError(method)
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, unavailableError("MCP HTTP request failed", err)
	}
	defer response.Body.Close()

	if notification {
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxHTTPResponseBytes))
			return nil, response.Header, nil
		}
		return nil, nil, httpStatusError(method, response.StatusCode, session != "")
	}
	switch {
	case response.StatusCode == http.StatusOK:
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return nil, nil, mcpError(CodeUnavailable, "MCP HTTP server rejected the credential", false, nil)
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusBadRequest:
		if session != "" {
			return nil, nil, errHTTPSessionExpired
		}
		return nil, nil, httpStatusError(method, response.StatusCode, false)
	case response.StatusCode == http.StatusTooManyRequests:
		return nil, nil, mcpError(CodeUnavailable, "MCP HTTP server rate limited the request", true, nil)
	case response.StatusCode >= 500:
		return nil, nil, mcpError(CodeUnavailable, fmt.Sprintf("MCP HTTP server returned HTTP %d", response.StatusCode), true, nil)
	default:
		return nil, nil, httpStatusError(method, response.StatusCode, session != "")
	}

	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	body, err := io.ReadAll(io.LimitReader(response.Body, maxHTTPResponseBytes+1))
	if err != nil {
		return nil, nil, unavailableError("cannot read MCP HTTP response", err)
	}
	if len(body) > maxHTTPResponseBytes {
		return nil, nil, protocolError("MCP HTTP response is too large", nil)
	}
	switch strings.ToLower(mediaType) {
	case "text/event-stream":
		result, err := parseSSEResponse(body, id, method)
		return result, response.Header, err
	default:
		result, err := parseJSONRPCResponse(body, id, method)
		return result, response.Header, err
	}
}

func parseJSONRPCResponse(body []byte, id, method string) (json.RawMessage, error) {
	var message wireMessage
	if err := json.Unmarshal(body, &message); err != nil {
		return nil, protocolError("MCP response is not valid JSON", err)
	}
	return responseFromMessage(message, id, method)
}

func parseSSEResponse(body []byte, id, method string) (json.RawMessage, error) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 64<<10), maxHTTPResponseBytes)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var message wireMessage
		if err := json.Unmarshal([]byte(data), &message); err != nil {
			continue
		}
		if message.ID == nil || !sameRPCID(message.ID, id) {
			continue
		}
		return responseFromMessage(message, id, method)
	}
	if err := scanner.Err(); err != nil {
		return nil, protocolError("cannot read MCP SSE response", err)
	}
	return nil, protocolError("MCP SSE response did not include the request id", nil)
}

func responseFromMessage(message wireMessage, id, method string) (json.RawMessage, error) {
	if message.ID == nil || !sameRPCID(message.ID, id) {
		return nil, protocolError("MCP response id does not match the request", nil)
	}
	if message.Error != nil {
		return nil, serverError(method, message.Error.Code, message.Error.Message)
	}
	if len(bytes.TrimSpace(message.Result)) == 0 || bytes.Equal(bytes.TrimSpace(message.Result), []byte("null")) {
		return nil, invalidResultError(method, "result is empty")
	}
	return cloneRaw(message.Result), nil
}

func sameRPCID(raw json.RawMessage, id string) bool {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text == id
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		return number.String() == id
	}
	return strings.TrimSpace(string(raw)) == id
}

func httpStatusError(method string, status int, hadSession bool) error {
	if hadSession && (status == http.StatusNotFound || status == http.StatusBadRequest) {
		return errHTTPSessionExpired
	}
	return mcpError(CodeUnavailable, fmt.Sprintf("MCP HTTP server returned HTTP %d", status), status >= 500, nil)
}

func validateHTTPHeaders(headers http.Header) (http.Header, error) {
	result := make(http.Header, len(headers))
	count := 0
	for name, values := range headers {
		name = strings.TrimSpace(name)
		if !httpHeaderName.MatchString(name) {
			return nil, fmt.Errorf("invalid http header name")
		}
		canonical := http.CanonicalHeaderKey(name)
		if httpForbiddenHeaders[canonical] {
			return nil, fmt.Errorf("http header %q is managed by the client", canonical)
		}
		if len(values) != 1 {
			return nil, fmt.Errorf("http header %q must have exactly one value", canonical)
		}
		value := values[0]
		if len(value) > maxHTTPHeaderValue || strings.ContainsAny(value, "\r\n\x00") {
			return nil, fmt.Errorf("http header %q has an invalid value", canonical)
		}
		result.Set(canonical, value)
		count++
	}
	if count > maxHTTPHeaders {
		return nil, fmt.Errorf("too many http headers")
	}
	return result, nil
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
