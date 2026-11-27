// Package openaichat implements the OpenAI Chat Completions provider adapter.
// It maps the normalized provider request/response types onto the wire format
// used by OpenAI and compatible endpoints (OpenRouter, DeepSeek, Ollama,
// llama.cpp and similar). The M0 implementation is non-streaming: Stream
// performs one HTTP request and emits a usage event followed by a completed
// event.
package openaichat

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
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

// Options configures one OpenAI-compatible provider endpoint. BaseURL empty
// selects the public OpenAI API. Timeout zero selects 120 seconds; it covers
// one complete non-streaming request.
type Options struct {
	Name             string
	BaseURL          string
	APIKey           string
	HTTPClient       *http.Client
	Timeout          time.Duration
	MaxResponseBytes int64
}

// Client is an OpenAI Chat Completions provider adapter.
type Client struct {
	name             string
	endpoint         string
	apiKey           string
	httpClient       *http.Client
	timeout          time.Duration
	maxResponseBytes int64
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
		name:             name,
		endpoint:         baseURL + "/chat/completions",
		apiKey:           apiKey,
		httpClient:       httpClient,
		timeout:          timeout,
		maxResponseBytes: maxBytes,
	}, nil
}

// Name implements provider.Provider.
func (c *Client) Name() string { return c.name }

// Endpoint returns the resolved chat completions URL for diagnostics. It never
// contains credentials because URL userinfo is rejected by New.
func (c *Client) Endpoint() string { return c.endpoint }

// String renders the client for logs without exposing the API key.
func (c *Client) String() string {
	return "openai_chat(" + c.name + " " + c.endpoint + ")"
}

// GoString prevents %#v from dumping the struct and leaking the API key.
func (c *Client) GoString() string { return c.String() }

// Stream performs one non-streaming Chat Completions request and returns a
// closed channel containing a usage event and a completed event. Validation,
// transport, HTTP, and response-contract errors are returned directly.
func (c *Client) Stream(ctx context.Context, request provider.Request) (<-chan provider.Event, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "openai_chat.stream", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "openai_chat.stream", err)
	}

	payload, err := buildRequest(request)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "openai_chat.marshal", err)
	}

	requestCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	httpRequest, err := http.NewRequestWithContext(requestCtx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "openai_chat.request", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if requestID := newRequestID(); requestID != "" {
		httpRequest.Header.Set("X-Client-Request-Id", requestID)
	}

	response, err := c.httpClient.Do(httpRequest)
	if err != nil {
		return nil, classifyTransportError(ctx, requestCtx, err)
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, c.httpError(response)
	}
	data, err := readResponseBody(response.Body, c.maxResponseBytes)
	if err != nil {
		return nil, classifyReadError(requestCtx, err)
	}
	parsed, err := c.parseResponse(data)
	if err != nil {
		return nil, err
	}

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
	return events, nil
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

// newRequestID returns a random client request id for troubleshooting. It is
// never part of the prompt and contains no user data.
func newRequestID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(raw[:])
}

func configErrorf(format string, args ...any) error {
	return model.NewError(model.CodeInvalidInput, "openai_chat.config", fmt.Sprintf(format, args...))
}
