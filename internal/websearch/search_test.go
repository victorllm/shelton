package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSearXNGSearch(t *testing.T) {
	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			t.Errorf("path = %q, want /search", r.URL.Path)
		}
		gotQuery = r.URL.Query().Get("q")
		if r.URL.Query().Get("format") != "json" {
			t.Errorf("format = %q, want json", r.URL.Query().Get("format"))
		}
		if r.URL.Query().Get("count") != "3" {
			t.Errorf("count = %q, want 3", r.URL.Query().Get("count"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"title": "One", "url": "https://example.com/1", "content": "first"},
				{"title": "One again", "url": "https://example.com/1", "content": "duplicate"},
				{"title": "Two", "url": "https://example.com/2", "content": "second"},
				{"title": "Bad", "url": "javascript:alert(1)", "content": "skip"},
			},
		})
	}))
	defer server.Close()
	client, err := New(Options{Provider: "searxng", BaseURL: server.URL, MaxResults: 5, Client: server.Client()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	results, err := client.Search(context.Background(), "golang http", 3)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if gotQuery != "golang http" {
		t.Fatalf("query = %q, want golang http", gotQuery)
	}
	if len(results) != 2 {
		t.Fatalf("results = %#v, want 2 after dedupe/validation", results)
	}
	if results[0].Title != "One" || results[0].Snippet != "first" || results[0].Source != "searxng" {
		t.Fatalf("first result = %#v", results[0])
	}
	if results[1].URL != "https://example.com/2" {
		t.Fatalf("second URL = %q", results[1].URL)
	}
}

func TestBraveSearch(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Subscription-Token") != "secret-key" {
			t.Errorf("missing Brave token header")
		}
		if r.URL.Query().Get("q") != "test" || r.URL.Query().Get("count") != "2" {
			t.Errorf("query = %q count = %q", r.URL.Query().Get("q"), r.URL.Query().Get("count"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"web": map[string]any{"results": []map[string]any{
				{"title": "Result", "url": "https://example.com/", "description": "snippet"},
			}},
		})
	}))
	defer server.Close()
	client, err := New(Options{
		Provider: "brave", BaseURL: server.URL, APIKey: "secret-key",
		MaxResults: 5, Client: server.Client(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	results, err := client.Search(context.Background(), "test", 2)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 1 || results[0].Source != "brave" || results[0].Snippet != "snippet" {
		t.Fatalf("results = %#v", results)
	}
}

func TestSearchErrors(t *testing.T) {
	tests := []struct {
		status int
		body   string
		want   ErrorCode
	}{
		{http.StatusUnauthorized, "", CodeAuth},
		{http.StatusForbidden, "", CodeAuth},
		{http.StatusTooManyRequests, "", CodeRateLimited},
		{http.StatusInternalServerError, "", CodeUnavailable},
		{http.StatusBadRequest, "bad", CodeUnavailable},
		{http.StatusOK, "{", CodeInvalidResponse},
	}
	for _, test := range tests {
		t.Run(http.StatusText(test.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			client, err := New(Options{Provider: "searxng", BaseURL: server.URL, Client: server.Client()})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			_, err = client.Search(context.Background(), "query", 1)
			code, ok := ErrorCodeOf(err)
			if !ok || code != test.want {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}
}

func TestSearchDoesNotFollowRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Redirect(w, r, "http://127.0.0.1/other", http.StatusFound)
			return
		}
		t.Errorf("redirect was followed to %s", r.URL.Path)
	}))
	defer server.Close()
	httpClient := server.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	client, err := New(Options{Provider: "searxng", BaseURL: server.URL, Client: httpClient})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Search(context.Background(), "query", 1)
	code, ok := ErrorCodeOf(err)
	if !ok || code != CodeUnavailable {
		t.Fatalf("error = %v, want SEARCH_UNAVAILABLE", err)
	}
}

func TestSearchTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(100 * time.Millisecond)
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()
	client, err := New(Options{
		Provider: "searxng", BaseURL: server.URL,
		Client: &http.Client{Timeout: 20 * time.Millisecond},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Search(context.Background(), "query", 1)
	code, ok := ErrorCodeOf(err)
	if !ok || code != CodeUnavailable {
		t.Fatalf("error = %v, want SEARCH_UNAVAILABLE", err)
	}
}

func TestSearchResponseTooLarge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", maxResponseSize+1)))
	}))
	defer server.Close()
	client, err := New(Options{Provider: "searxng", BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Search(context.Background(), "query", 1)
	code, ok := ErrorCodeOf(err)
	if !ok || code != CodeInvalidResponse {
		t.Fatalf("error = %v, want SEARCH_INVALID_RESPONSE", err)
	}
}

func TestSearchConfigValidation(t *testing.T) {
	tests := []struct {
		name    string
		options Options
	}{
		{"provider", Options{Provider: "google"}},
		{"searxng url", Options{Provider: "searxng"}},
		{"bad scheme", Options{Provider: "searxng", BaseURL: "ftp://example.com"}},
		{"http remote", Options{Provider: "searxng", BaseURL: "http://example.com"}},
		{"brave http", Options{Provider: "brave", BaseURL: "http://127.0.0.1:1234", APIKey: "x"}},
		{"brave key", Options{Provider: "brave", BaseURL: "https://example.com"}},
		{"max results", Options{Provider: "searxng", BaseURL: "http://127.0.0.1:1234", MaxResults: 11}},
		{"timeout", Options{Provider: "searxng", BaseURL: "http://127.0.0.1:1234", Timeout: -time.Second}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := New(test.options); err == nil {
				t.Fatalf("New(%+v) = nil, want error", test.options)
			}
		})
	}
}

func TestSearchQueryValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer server.Close()
	client, err := New(Options{Provider: "searxng", BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, query := range []string{"", "   ", strings.Repeat("a", 501)} {
		_, err := client.Search(context.Background(), query, 1)
		code, ok := ErrorCodeOf(err)
		if !ok || code != CodeFailed {
			t.Fatalf("query %q error = %v, want SEARCH_FAILED", query, err)
		}
	}
	if _, err := client.Search(context.Background(), "ok", 11); err == nil {
		t.Fatal("count 11 should fail")
	}
}

func TestSearchErrorsDoNotLeakSecrets(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	client, err := New(Options{Provider: "brave", BaseURL: server.URL, APIKey: "super-secret", Client: server.Client()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Search(context.Background(), "private query", 1)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "super-secret") || strings.Contains(err.Error(), "private query") {
		t.Fatalf("error leaked secret/query: %v", err)
	}
}

func TestErrorCodeOfWrapped(t *testing.T) {
	base := &Error{Code: CodeRateLimited}
	wrapped := errors.Join(errors.New("outer"), base)
	code, ok := ErrorCodeOf(wrapped)
	if !ok || code != CodeRateLimited {
		t.Fatalf("code = %v, want %s", code, CodeRateLimited)
	}
}
