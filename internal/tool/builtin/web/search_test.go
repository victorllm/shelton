package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
	"shelton/internal/websearch"
)

type fakeSearcher struct {
	results  []websearch.Result
	err      error
	provider string
	gotQuery string
	gotCount int
}

func (f *fakeSearcher) Provider() string { return f.provider }

func (f *fakeSearcher) Search(_ context.Context, query string, count int) ([]websearch.Result, error) {
	f.gotQuery = query
	f.gotCount = count
	return f.results, f.err
}

func TestWebSearchSuccess(t *testing.T) {
	searcher := &fakeSearcher{
		provider: "searxng",
		results: []websearch.Result{
			{Title: "One", URL: "https://example.com/1", Snippet: "first", Source: "searxng"},
			{Title: "Two", URL: "https://example.com/2", Snippet: "second", Source: "searxng"},
		},
	}
	search := &searchTool{searcher: searcher, maxResults: 5}
	result, err := search.Execute(context.Background(), callFor(t, `{"query":"hello","count":2}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if searcher.gotQuery != "hello" || searcher.gotCount != 2 {
		t.Fatalf("search called with %q/%d", searcher.gotQuery, searcher.gotCount)
	}
	var payload struct {
		Untrusted bool               `json:"untrusted"`
		Provider  string             `json:"provider"`
		Query     string             `json:"query"`
		Results   []websearch.Result `json:"results"`
	}
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !payload.Untrusted || payload.Provider != "searxng" || payload.Query != "hello" || len(payload.Results) != 2 {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestWebSearchEmptyResults(t *testing.T) {
	search := &searchTool{searcher: &fakeSearcher{provider: "searxng"}, maxResults: 5}
	result, err := search.Execute(context.Background(), callFor(t, `{"query":"nothing"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(result.Content, `"results":[]`) {
		t.Fatalf("empty results should be an array: %s", result.Content)
	}
}

func TestWebSearchErrors(t *testing.T) {
	tests := []struct {
		code websearch.ErrorCode
		want tool.ErrorCode
	}{
		{websearch.CodeUnavailable, CodeSearchUnavailable},
		{websearch.CodeRateLimited, CodeSearchRateLimited},
		{websearch.CodeAuth, CodeSearchAuth},
		{websearch.CodeInvalidResponse, CodeSearchInvalidResponse},
		{websearch.CodeFailed, CodeSearchFailed},
	}
	for _, test := range tests {
		t.Run(string(test.code), func(t *testing.T) {
			search := &searchTool{searcher: &fakeSearcher{err: &websearch.Error{Code: test.code}}, maxResults: 5}
			_, err := search.Execute(context.Background(), callFor(t, `{"query":"hello"}`))
			var toolErr *tool.Error
			if !errors.As(err, &toolErr) || toolErr.Code != test.want {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}
}

func TestWebSearchInvalidArguments(t *testing.T) {
	search := &searchTool{searcher: &fakeSearcher{}, maxResults: 5}
	tests := []struct {
		name string
		args string
		code tool.ErrorCode
	}{
		{"empty query", `{"query":""}`, CodeInvalidQuery},
		{"long query", `{"query":"` + strings.Repeat("a", 501) + `"}`, CodeInvalidQuery},
		{"count", `{"query":"x","count":11}`, tool.CodeInvalidArguments},
		{"bad json", `{`, tool.CodeInvalidArguments},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := search.Execute(context.Background(), callFor(t, test.args))
			var toolErr *tool.Error
			if !errors.As(err, &toolErr) || toolErr.Code != test.code {
				t.Fatalf("error = %v, want %s", err, test.code)
			}
		})
	}
}

func TestWebSearchAuditSanitizers(t *testing.T) {
	search := &searchTool{searcher: &fakeSearcher{provider: "brave"}, maxResults: 5}
	preview := search.AuditArguments([]byte(`{"query":"private query","count":3}`))
	if strings.Contains(preview, "private query") {
		t.Fatalf("audit preview leaked query: %s", preview)
	}
	if !strings.Contains(preview, `"count":3`) {
		t.Fatalf("audit preview lost count: %s", preview)
	}
	result := tool.Result{Content: `{"untrusted":true,"provider":"brave","query":"private query","results":[{"title":"x","url":"https://example.com/"}],"truncated":true}`}
	summary := search.AuditResultSummary(result)
	if strings.Contains(summary, "private query") || strings.Contains(summary, "example.com") {
		t.Fatalf("audit summary leaked search content: %s", summary)
	}
	if !strings.Contains(summary, `"provider":"brave"`) || !strings.Contains(summary, `"results":1`) {
		t.Fatalf("audit summary lacks metadata: %s", summary)
	}
}

func TestRegisterSearchValidation(t *testing.T) {
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := RegisterSearch(nil, SearchOptions{Searcher: &fakeSearcher{}}); err == nil {
		t.Fatal("nil registry should fail")
	}
	if err := RegisterSearch(registry, SearchOptions{}); err == nil {
		t.Fatal("nil searcher should fail")
	}
	if err := RegisterSearch(registry, SearchOptions{Searcher: &fakeSearcher{}, MaxResults: 11}); err == nil {
		t.Fatal("large max results should fail")
	}
	if err := RegisterSearch(registry, SearchOptions{Searcher: &fakeSearcher{}}); err != nil {
		t.Fatalf("RegisterSearch: %v", err)
	}
}

func TestSearchToolMetadata(t *testing.T) {
	search := &searchTool{searcher: &fakeSearcher{}, maxResults: 5}
	if search.Name() != SearchToolName {
		t.Fatalf("name = %q", search.Name())
	}
	if search.Toolset() != Toolset {
		t.Fatalf("toolset = %q", search.Toolset())
	}
	if !search.IsAvailable(context.Background()) {
		t.Fatal("searcher-backed tool should be available")
	}
	if (*searchTool)(nil).IsAvailable(context.Background()) {
		t.Fatal("nil tool should not be available")
	}
}
