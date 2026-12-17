package sessionsearch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
)

type fakeSearcher struct {
	query  model.SessionSearchQuery
	result model.SessionSearchResult
	err    error
}

func (f *fakeSearcher) SearchSessionMessages(_ context.Context, query model.SessionSearchQuery) (model.SessionSearchResult, error) {
	f.query = query
	return f.result, f.err
}

func testTool(t *testing.T, searcher Searcher) *tool.Registry {
	t.Helper()
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := Register(registry, Options{Searcher: searcher}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	return registry
}

func execute(t *testing.T, registry *tool.Registry, args string) tool.Result {
	t.Helper()
	result, err := registry.Execute(context.Background(), tool.Call{
		ID:        "call-1",
		Name:      ToolName,
		Arguments: json.RawMessage(args),
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	return result
}

func decodePayload(t *testing.T, result tool.Result) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("decode payload %q: %v", result.Content, err)
	}
	return payload
}

func TestExecuteBuildsQueryAndReturnsHits(t *testing.T) {
	searcher := &fakeSearcher{result: model.SessionSearchResult{
		Hits: []model.SessionSearchHit{{
			Message:        model.UserMessage("needle in a haystack"),
			SessionID:      "sess-1",
			ConversationID: "conv-1",
			Source:         model.SourceCLI,
		}},
		NextScroll: "next-token",
	}}
	registry := testTool(t, searcher)
	result := execute(t, registry, `{
		"query": "needle",
		"limit": 3,
		"context": 0,
		"after": "2026-11-01",
		"before": "2026-12-01T00:00:00Z",
		"source": "cli",
		"session_id": "sess-1",
		"scroll": "prev-token"
	}`)
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	query := searcher.query
	if query.Query != "needle" || query.Limit != 3 || query.Context != 0 ||
		query.Source != model.SourceCLI || query.SessionID != "sess-1" || query.Scroll != "prev-token" {
		t.Fatalf("query = %+v", query)
	}
	if query.After == nil || query.After.Format(time.RFC3339) != "2026-11-01T00:00:00Z" {
		t.Fatalf("after = %v", query.After)
	}
	if query.Before == nil || query.Before.Format(time.RFC3339) != "2026-12-01T00:00:00Z" {
		t.Fatalf("before = %v", query.Before)
	}
	payload := decodePayload(t, result)
	if payload["ok"] != true || payload["count"] != float64(1) || payload["next_scroll"] != "next-token" {
		t.Fatalf("payload = %v", payload)
	}
}

func TestExecuteDefaultsContextAndLimit(t *testing.T) {
	searcher := &fakeSearcher{}
	registry := testTool(t, searcher)
	result := execute(t, registry, `{"query":"hello"}`)
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if searcher.query.Context != defaultContext || searcher.query.Limit != defaultLimit {
		t.Fatalf("defaults = context %d limit %d", searcher.query.Context, searcher.query.Limit)
	}
	payload := decodePayload(t, result)
	hits, ok := payload["hits"].([]any)
	if !ok || len(hits) != 0 {
		t.Fatalf("hits = %v, want empty array", payload["hits"])
	}
}

func TestExecutePreservesExplicitZeroContext(t *testing.T) {
	searcher := &fakeSearcher{}
	registry := testTool(t, searcher)
	if result := execute(t, registry, `{"query":"hello","context":0}`); result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if searcher.query.Context != 0 {
		t.Fatalf("context = %d, want 0", searcher.query.Context)
	}
}

func TestExecuteRejectsInvalidArguments(t *testing.T) {
	tests := []struct {
		name string
		args string
		code string
	}{
		{name: "empty query", args: `{"query":"  "}`, code: string(CodeInvalidQuery)},
		// Schema bounds are enforced by the registry before the tool runs.
		{name: "negative limit", args: `{"query":"a","limit":-1}`, code: string(tool.CodeInvalidArguments)},
		{name: "large limit", args: `{"query":"a","limit":51}`, code: string(tool.CodeInvalidArguments)},
		{name: "negative context", args: `{"query":"a","context":-1}`, code: string(tool.CodeInvalidArguments)},
		{name: "large context", args: `{"query":"a","context":11}`, code: string(tool.CodeInvalidArguments)},
		{name: "bad source", args: `{"query":"a","source":"pigeon"}`, code: string(tool.CodeInvalidArguments)},
		{name: "bad after", args: `{"query":"a","after":"yesterday"}`, code: string(CodeInvalidFilter)},
		{name: "reversed range", args: `{"query":"a","before":"2026-01-01","after":"2026-02-01"}`, code: string(CodeInvalidFilter)},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			searcher := &fakeSearcher{}
			registry := testTool(t, searcher)
			result := execute(t, registry, test.args)
			if !result.IsError {
				t.Fatalf("result = %s, want an error", result.Content)
			}
			payload := decodePayload(t, result)
			if payload["code"] != test.code {
				t.Fatalf("code = %v, want %s", payload["code"], test.code)
			}
			if searcher.query.Query != "" {
				t.Fatal("searcher was called for an invalid request")
			}
		})
	}
}

func TestExecuteMapsSearcherErrors(t *testing.T) {
	tests := []struct {
		name string
		args string
		err  error
		code string
	}{
		{
			name: "invalid query",
			args: `{"query":"a"}`,
			err:  model.NewError(model.CodeInvalidInput, "store.search_sessions", "query has no searchable terms"),
			code: string(CodeInvalidQuery),
		},
		{
			name: "invalid scroll",
			args: `{"query":"a","scroll":"bad"}`,
			err:  model.NewError(model.CodeInvalidInput, "store.search_sessions", "invalid scroll token"),
			code: string(CodeInvalidScroll),
		},
		{
			name: "store failure",
			args: `{"query":"a"}`,
			err:  model.WrapError(model.CodeStore, "store.search_sessions", errors.New("disk exploded")),
			code: string(CodeSearchFailed),
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			registry := testTool(t, &fakeSearcher{err: test.err})
			result := execute(t, registry, test.args)
			if !result.IsError {
				t.Fatalf("result = %s, want an error", result.Content)
			}
			payload := decodePayload(t, result)
			if payload["code"] != test.code {
				t.Fatalf("code = %v, want %s", payload["code"], test.code)
			}
			if strings.Contains(payload["error"].(string), "disk exploded") {
				t.Fatal("internal store detail leaked into the tool error")
			}
		})
	}
}

func TestRegisterValidatesOptions(t *testing.T) {
	if err := Register(nil, Options{Searcher: &fakeSearcher{}}); err == nil {
		t.Fatal("Register(nil) succeeded")
	}
	if err := Register(tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()}), Options{}); err == nil {
		t.Fatal("Register without a searcher succeeded")
	}
}
