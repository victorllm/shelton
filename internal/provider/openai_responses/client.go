// Package openairesponses implements the OpenAI Responses provider adapter. It
// maps the normalized provider request/response types onto the Responses API:
// instruction text, input items, function_call items and function_call_output
// items. Output item ids are persisted in Message.Extras so multi-turn tool
// loops can replay the same items. Requests stream over SSE; an endpoint that
// ignores the stream flag is parsed as one JSON response, and a stream that
// fails before any visible output triggers one non-streaming fallback request.
package openairesponses

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/provider"
)

const (
	defaultBaseURL    = "https://api.openai.com/v1"
	defaultName       = "openai"
	defaultTimeout    = 120 * time.Second
	defaultMaxBytes   = 16 << 20
	dialTimeout       = 10 * time.Second
	tlsTimeout        = 10 * time.Second
	firstByteTimeout  = 60 * time.Second
	idleConnTimeout   = 90 * time.Second
	keepAliveInterval = 30 * time.Second
)

// Options configures one Responses endpoint. BaseURL empty selects the public
// OpenAI API. Timeout zero selects 120 seconds; it covers one complete HTTP
// request, including the full streamed response.
type Options struct {
	Name              string
	BaseURL           string
	APIKey            string
	HTTPClient        *http.Client
	Timeout           time.Duration
	StreamIdleTimeout time.Duration
	MaxResponseBytes  int64
}

// Client is an OpenAI Responses provider adapter.
type Client struct {
	name              string
	endpoint          string
	apiKey            string
	httpClient        *http.Client
	timeout           time.Duration
	streamIdleTimeout time.Duration
	maxResponseBytes  int64
}

// New validates options and creates a client. The API key is never included in
// returned errors or in the client's String representation.
func New(options Options) (*Client, error) {
	name := strings.TrimSpace(options.Name)
	if name == "" {
		name = defaultName
	}
	if strings.ContainsAny(name, "/ \t\r\n") {
		return nil, configErrorf("provider name %q contains an invalid character", name)
	}

	baseURL, err := normalizeBaseURL(options.BaseURL)
	if err != nil {
		return nil, err
	}

	apiKey := options.APIKey
	if apiKey != strings.TrimSpace(apiKey) {
		return nil, configErrorf("api key has surrounding whitespace")
	}
	if strings.ContainsAny(apiKey, "\r\n") {
		return nil, configErrorf("api key contains a line break")
	}

	if options.Timeout < 0 {
		return nil, configErrorf("timeout must not be negative")
	}
	timeout := options.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	if options.StreamIdleTimeout < 0 {
		return nil, configErrorf("stream idle timeout must not be negative")
	}
	streamIdleTimeout := options.StreamIdleTimeout
	if streamIdleTimeout == 0 {
		streamIdleTimeout = provider.DefaultStreamIdleTimeout
	}

	maxBytes := options.MaxResponseBytes
	if maxBytes < 0 {
		return nil, configErrorf("max response bytes must not be negative")
	}
	if maxBytes == 0 {
		maxBytes = defaultMaxBytes
	}

	httpClient := options.HTTPClient
	if httpClient == nil {
		httpClient = newHTTPClient()
	}

	return &Client{
		name:              name,
		endpoint:          responsesEndpoint(baseURL),
		apiKey:            apiKey,
		httpClient:        httpClient,
		timeout:           timeout,
		streamIdleTimeout: streamIdleTimeout,
		maxResponseBytes:  maxBytes,
	}, nil
}

// Name implements provider.Provider.
func (c *Client) Name() string { return c.name }

// Endpoint returns the resolved Responses URL for diagnostics. It never
// contains credentials because URL userinfo is rejected by New.
func (c *Client) Endpoint() string { return c.endpoint }

// String renders the client for logs without exposing the API key.
func (c *Client) String() string {
	return "openai_responses(" + c.name + " " + c.endpoint + ")"
}

// GoString prevents %#v from dumping the struct and leaking the API key.
func (c *Client) GoString() string { return c.String() }

// Stream performs one Responses request. When the endpoint responds with
// text/event-stream, provider events are emitted while the body is read. Other
// content types are parsed as one non-streaming response. If a stream fails
// before any text or reasoning was emitted, Stream retries once without
// streaming (design.md §5.4/§6.4).
func (c *Client) Stream(ctx context.Context, request provider.Request) (<-chan provider.Event, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "openai_responses.stream", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "openai_responses.stream", err)
	}

	response, requestCtx, cancel, err := c.doRequest(ctx, request, true)
	if err != nil {
		return nil, err
	}
	if !isEventStream(response.Header.Get("Content-Type")) {
		defer cancel()
		defer response.Body.Close()
		data, err := readResponseBody(response.Body, c.maxResponseBytes)
		if err != nil {
			return nil, classifyReadError(requestCtx, err)
		}
		parsed, err := c.parseResponse(data)
		if err != nil {
			return nil, err
		}
		return bufferedEvents(parsed), nil
	}

	events := make(chan provider.Event, 64)
	go func() {
		defer close(events)
		visible, streamErr := func() (bool, error) {
			body := provider.NewIdleReader(response.Body, c.streamIdleTimeout)
			defer body.Close()
			defer cancel()
			limited := &limitedBodyReader{reader: body, remaining: c.maxResponseBytes}
			return c.consumeSSE(requestCtx, limited, events)
		}()
		if streamErr == nil {
			return
		}
		if errors.Is(streamErr, provider.ErrStreamIdle) {
			streamErr = &model.Error{
				Code:      model.CodeTimeout,
				Op:        "openai_responses.stream",
				Message:   "provider stream idle timeout",
				Retryable: true,
			}
		}
		if ctx.Err() != nil {
			streamErr = canceledStreamError(ctx.Err())
			c.sendErrorEvent(ctx, events, streamErr)
			return
		}
		if !visible {
			if fallbackErr := c.fallbackNonStreaming(ctx, request, events); fallbackErr == nil {
				return
			} else {
				streamErr = fallbackErr
			}
		}
		c.sendErrorEvent(ctx, events, streamErr)
	}()
	return events, nil
}

func (c *Client) doRequest(ctx context.Context, request provider.Request, stream bool) (*http.Response, context.Context, context.CancelFunc, error) {
	payload, err := c.buildRequestWithStream(request, stream)
	if err != nil {
		return nil, nil, nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, nil, model.WrapError(model.CodeInternal, "openai_responses.marshal", err)
	}

	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	httpRequest, err := http.NewRequestWithContext(requestCtx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, nil, nil, model.WrapError(model.CodeInvalidInput, "openai_responses.request", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	if stream {
		httpRequest.Header.Set("Accept", "text/event-stream")
	} else {
		httpRequest.Header.Set("Accept", "application/json")
	}
	if c.apiKey != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if requestID := newRequestID(); requestID != "" {
		httpRequest.Header.Set("X-Client-Request-Id", requestID)
	}

	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		classified := classifyTransportError(ctx, requestCtx, err)
		cancel()
		return nil, nil, nil, classified
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		err := c.httpError(response)
		_ = response.Body.Close()
		cancel()
		return nil, nil, nil, err
	}
	return response, requestCtx, cancel, nil
}

func (c *Client) fallbackNonStreaming(ctx context.Context, request provider.Request, events chan<- provider.Event) error {
	response, requestCtx, cancel, err := c.doRequest(ctx, request, false)
	if err != nil {
		return err
	}
	defer cancel()
	defer response.Body.Close()

	data, err := readResponseBody(response.Body, c.maxResponseBytes)
	if err != nil {
		return classifyReadError(requestCtx, err)
	}
	parsed, err := c.parseResponse(data)
	if err != nil {
		return err
	}
	usage := parsed.Usage
	if !sendProviderEvent(ctx, events, provider.Event{Type: provider.EventUsage, Usage: &usage}) {
		return canceledStreamError(ctx.Err())
	}
	message := parsed.Message
	if !sendProviderEvent(ctx, events, provider.Event{
		Type:         provider.EventCompleted,
		Message:      &message,
		FinishReason: message.FinishReason,
	}) {
		return canceledStreamError(ctx.Err())
	}
	return nil
}

func (c *Client) sendErrorEvent(ctx context.Context, events chan<- provider.Event, err error) {
	if err == nil {
		return
	}
	_ = sendProviderEvent(ctx, events, provider.Event{Type: provider.EventError, Err: err})
}

func bufferedEvents(parsed provider.Response) <-chan provider.Event {
	events := make(chan provider.Event, 2)
	usage := parsed.Usage
	events <- provider.Event{Type: provider.EventUsage, Usage: &usage}
	message := parsed.Message
	events <- provider.Event{
		Type:         provider.EventCompleted,
		Message:      &message,
		FinishReason: message.FinishReason,
	}
	close(events)
	return events
}

func canceledStreamError(err error) error {
	if err == nil {
		err = context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &model.Error{
			Code:      model.CodeTimeout,
			Op:        "openai_responses.stream",
			Message:   "provider stream timed out",
			Retryable: true,
		}
	}
	return model.WrapError(model.CodeCanceled, "openai_responses.stream", err)
}

func isEventStream(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return strings.EqualFold(mediaType, "text/event-stream")
}

// normalizeBaseURL validates a provider endpoint and strips trailing slashes.
// Credentials in the URL and query/fragment components are rejected so error
// messages and logs cannot leak secrets.
func normalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultBaseURL, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", configErrorf("invalid base_url: %v", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", configErrorf("base_url must use http or https")
	}
	if parsed.Host == "" || strings.ContainsAny(parsed.Host, " \t\r\n") {
		return "", configErrorf("base_url has no valid host")
	}
	if parsed.Opaque != "" {
		return "", configErrorf("base_url must be a hierarchical URL")
	}
	if parsed.User != nil {
		return "", configErrorf("base_url must not contain credentials")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", configErrorf("base_url must not contain a query or fragment")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String(), nil
}

// responsesEndpoint resolves the Responses URL from a base URL. The public
// OpenAI base already includes /v1; proxies commonly do too. A base that
// already names /v1/responses is used as-is.
func responsesEndpoint(baseURL string) string {
	switch {
	case strings.HasSuffix(baseURL, "/responses"):
		return baseURL
	case strings.HasSuffix(baseURL, "/v1"):
		return baseURL + "/responses"
	default:
		return baseURL + "/v1/responses"
	}
}

func configErrorf(format string, args ...any) error {
	return model.NewError(model.CodeInvalidInput, "openai_responses.config", fmt.Sprintf(format, args...))
}

func newRequestID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(buf[:])
}

func newHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: keepAliveInterval}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       idleConnTimeout,
		TLSHandshakeTimeout:   tlsTimeout,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: firstByteTimeout,
	}
	return &http.Client{Transport: transport}
}
