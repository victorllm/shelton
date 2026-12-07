// Package websearch implements the configured web search providers used by
// the web_search tool. Endpoints are user-configured; model input is limited
// to the query and a bounded result count.
package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Provider identifies a supported search backend.
type Provider string

const (
	// ProviderSearXNG queries a self-hosted SearXNG instance's JSON API.
	ProviderSearXNG Provider = "searxng"
	// ProviderBrave queries the Brave Search API.
	ProviderBrave Provider = "brave"

	defaultBraveURL = "https://api.search.brave.com/res/v1/web/search"
	defaultTimeout  = 10 * time.Second
	maxResponseSize = 2 << 20
	maxTitleRunes   = 300
	maxSnippetRunes = 500
)

// ErrorCode classifies search failures.
type ErrorCode string

const (
	// CodeUnavailable means the provider or network is unavailable.
	CodeUnavailable ErrorCode = "SEARCH_UNAVAILABLE"
	// CodeRateLimited means the provider returned 429.
	CodeRateLimited ErrorCode = "SEARCH_RATE_LIMITED"
	// CodeAuth means the provider rejected the configured credential.
	CodeAuth ErrorCode = "SEARCH_AUTH"
	// CodeInvalidResponse means the provider response was malformed.
	CodeInvalidResponse ErrorCode = "SEARCH_INVALID_RESPONSE"
	// CodeFailed means another provider error.
	CodeFailed ErrorCode = "SEARCH_FAILED"
)

// Error is a search failure with a stable code. Messages never include the
// query, API key or response body.
type Error struct {
	Code      ErrorCode
	Message   string
	Retryable bool
	Err       error
}

// Error implements error.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Message
}

// Unwrap exposes the underlying transport error.
func (e *Error) Unwrap() error { return e.Err }

// ErrorCodeOf returns the first search error code in err.
func ErrorCodeOf(err error) (ErrorCode, bool) {
	var target *Error
	if errors.As(err, &target) {
		return target.Code, true
	}
	return "", false
}

// Result is one normalized search hit.
type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
	Source  string `json:"source"`
}

// Options configures a search client.
type Options struct {
	Provider   string
	BaseURL    string
	APIKey     string
	Timeout    time.Duration
	MaxResults int
	UserAgent  string
	// Client is an optional test hook. Production callers leave it nil.
	Client *http.Client
}

// Client executes searches against one configured provider.
type Client struct {
	provider   Provider
	baseURL    *url.URL
	apiKey     string
	maxResults int
	userAgent  string
	client     *http.Client
}

// New validates the provider configuration and creates a client.
func New(options Options) (*Client, error) {
	provider := Provider(strings.ToLower(strings.TrimSpace(options.Provider)))
	switch provider {
	case ProviderSearXNG, ProviderBrave:
	default:
		return nil, fmt.Errorf("websearch: unsupported provider %q", options.Provider)
	}
	base := strings.TrimSpace(options.BaseURL)
	if provider == ProviderBrave && base == "" {
		base = defaultBraveURL
	}
	if base == "" {
		return nil, fmt.Errorf("websearch: base url is required for %s", provider)
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, fmt.Errorf("websearch: base url is invalid")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("websearch: base url must use http or https")
	}
	if scheme == "http" && !isLoopbackHost(parsed.Hostname()) {
		return nil, fmt.Errorf("websearch: base url must use https unless the host is loopback")
	}
	if provider == ProviderBrave && scheme != "https" {
		return nil, fmt.Errorf("websearch: brave requires https")
	}
	if provider == ProviderBrave && strings.TrimSpace(options.APIKey) == "" {
		return nil, fmt.Errorf("websearch: brave requires an api key")
	}
	maxResults := options.MaxResults
	if maxResults == 0 {
		maxResults = 5
	}
	if maxResults < 1 || maxResults > 10 {
		return nil, fmt.Errorf("websearch: max results must be between 1 and 10")
	}
	timeout := options.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	if timeout < 0 {
		return nil, fmt.Errorf("websearch: timeout must not be negative")
	}
	userAgent := strings.TrimSpace(options.UserAgent)
	if userAgent == "" {
		userAgent = "Shelton/1.5"
	}
	client := options.Client
	if client == nil {
		client = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy:                 nil,
				DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          8,
				MaxIdleConnsPerHost:   2,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 15 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Client{
		provider:   provider,
		baseURL:    parsed,
		apiKey:     strings.TrimSpace(options.APIKey),
		maxResults: maxResults,
		userAgent:  userAgent,
		client:     client,
	}, nil
}

// Provider returns the configured provider name.
func (c *Client) Provider() string {
	if c == nil {
		return ""
	}
	return string(c.provider)
}

// Search executes one query and returns at most count normalized results.
func (c *Client) Search(ctx context.Context, query string, count int) ([]Result, error) {
	if c == nil || c.client == nil {
		return nil, &Error{Code: CodeUnavailable, Message: "search client is not initialized"}
	}
	query = strings.TrimSpace(query)
	if query == "" || utf8.RuneCountInString(query) > 500 {
		return nil, &Error{Code: CodeFailed, Message: "query must be between 1 and 500 characters"}
	}
	if count == 0 {
		count = c.maxResults
	}
	if count < 1 || count > 10 {
		return nil, &Error{Code: CodeFailed, Message: "count must be between 1 and 10"}
	}
	endpoint := c.endpoint(query, count)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "cannot build search request", Err: err}
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", c.userAgent)
	switch c.provider {
	case ProviderSearXNG:
		if c.apiKey != "" {
			request.Header.Set("Authorization", "Bearer "+c.apiKey)
		}
	case ProviderBrave:
		request.Header.Set("X-Subscription-Token", c.apiKey)
	}
	response, err := c.client.Do(request)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, &Error{Code: CodeUnavailable, Message: "search request canceled or timed out", Retryable: true, Err: ctxErr}
		}
		return nil, &Error{Code: CodeUnavailable, Message: "search request failed", Retryable: true, Err: err}
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, &Error{Code: CodeAuth, Message: "search provider rejected the credential"}
	case http.StatusTooManyRequests:
		return nil, &Error{Code: CodeRateLimited, Message: "search provider rate limited the request", Retryable: true}
	default:
		retryable := response.StatusCode >= 500 || response.StatusCode == http.StatusRequestTimeout
		return nil, &Error{Code: CodeUnavailable, Message: fmt.Sprintf("search provider returned HTTP %d", response.StatusCode), Retryable: retryable}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseSize+1))
	if err != nil {
		return nil, &Error{Code: CodeInvalidResponse, Message: "cannot read search response", Err: err}
	}
	if len(body) > maxResponseSize {
		return nil, &Error{Code: CodeInvalidResponse, Message: "search response is too large"}
	}
	results, err := c.parse(body)
	if err != nil {
		return nil, err
	}
	return normalize(results, string(c.provider), count), nil
}

func (c *Client) endpoint(query string, count int) string {
	endpoint := *c.baseURL
	params := endpoint.Query()
	params.Set("q", query)
	params.Set("count", strconv.Itoa(count))
	switch c.provider {
	case ProviderSearXNG:
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/search"
		params.Set("format", "json")
	case ProviderBrave:
	}
	endpoint.RawQuery = params.Encode()
	return endpoint.String()
}

type searxResponse struct {
	Results []struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Content string `json:"content"`
		Engine  string `json:"engine"`
	} `json:"results"`
}

type braveResponse struct {
	Web struct {
		Results []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Description string `json:"description"`
		} `json:"results"`
	} `json:"web"`
}

func (c *Client) parse(body []byte) ([]Result, error) {
	switch c.provider {
	case ProviderSearXNG:
		var payload searxResponse
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, &Error{Code: CodeInvalidResponse, Message: "search response is not valid JSON", Err: err}
		}
		results := make([]Result, 0, len(payload.Results))
		for _, item := range payload.Results {
			results = append(results, Result{Title: item.Title, URL: item.URL, Snippet: item.Content, Source: string(c.provider)})
		}
		return results, nil
	case ProviderBrave:
		var payload braveResponse
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, &Error{Code: CodeInvalidResponse, Message: "search response is not valid JSON", Err: err}
		}
		results := make([]Result, 0, len(payload.Web.Results))
		for _, item := range payload.Web.Results {
			results = append(results, Result{Title: item.Title, URL: item.URL, Snippet: item.Description, Source: string(c.provider)})
		}
		return results, nil
	default:
		return nil, &Error{Code: CodeUnavailable, Message: "unsupported search provider"}
	}
}

func normalize(results []Result, source string, count int) []Result {
	out := make([]Result, 0, len(results))
	seen := make(map[string]bool, len(results))
	for _, item := range results {
		if len(out) >= count {
			break
		}
		parsed, err := url.Parse(strings.TrimSpace(item.URL))
		if err != nil || parsed.Host == "" || parsed.User != nil {
			continue
		}
		parsed.Fragment = ""
		parsed.RawFragment = ""
		scheme := strings.ToLower(parsed.Scheme)
		if scheme != "http" && scheme != "https" {
			continue
		}
		canonical := parsed.String()
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		title := bound(strings.TrimSpace(item.Title), maxTitleRunes)
		snippet := bound(strings.TrimSpace(item.Snippet), maxSnippetRunes)
		out = append(out, Result{
			Title:   title,
			URL:     canonical,
			Snippet: snippet,
			Source:  source,
		})
	}
	return out
}

func bound(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
