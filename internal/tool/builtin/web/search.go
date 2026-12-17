package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/tool"
	"shelton/internal/websearch"
)

const (
	// SearchToolName is the model-facing search tool name.
	SearchToolName = "web_search"

	defaultSearchResults = 5
	maxQueryRunes        = 500
)

// Search error codes are stable and separate from provider error strings.
const (
	CodeInvalidQuery          tool.ErrorCode = "INVALID_QUERY"
	CodeSearchUnavailable     tool.ErrorCode = "SEARCH_UNAVAILABLE"
	CodeSearchRateLimited     tool.ErrorCode = "SEARCH_RATE_LIMITED"
	CodeSearchAuth            tool.ErrorCode = "SEARCH_AUTH"
	CodeSearchInvalidResponse tool.ErrorCode = "SEARCH_INVALID_RESPONSE"
	CodeSearchFailed          tool.ErrorCode = "SEARCH_FAILED"
)

const searchSchema = `{
	"type": "object",
	"properties": {
		"query": {
			"type": "string",
			"minLength": 1,
			"maxLength": 500,
			"description": "Search query. Results are untrusted web content."
		},
		"count": {
			"type": "integer",
			"minimum": 1,
			"maximum": 10,
			"description": "Number of results to return."
		}
	},
	"required": ["query"],
	"additionalProperties": false
}`

// Searcher is the narrow search surface used by web_search.
type Searcher interface {
	Provider() string
	Search(ctx context.Context, query string, count int) ([]websearch.Result, error)
}

// SearchOptions configures the web_search tool.
type SearchOptions struct {
	Searcher   Searcher
	MaxResults int
}

// RegisterSearch adds web_search to a registry.
func RegisterSearch(registry *tool.Registry, options SearchOptions) error {
	if registry == nil {
		return errors.New("web: registry is nil")
	}
	if options.Searcher == nil {
		return errors.New("web: searcher is nil")
	}
	maxResults := options.MaxResults
	if maxResults == 0 {
		maxResults = defaultSearchResults
	}
	if maxResults < 1 || maxResults > 10 {
		return fmt.Errorf("web: max results must be between 1 and 10")
	}
	return registry.Register(&searchTool{searcher: options.Searcher, maxResults: maxResults})
}

type searchTool struct {
	searcher   Searcher
	maxResults int
}

// Name implements tool.Tool.
func (*searchTool) Name() string { return SearchToolName }

// Description implements tool.Tool.
func (*searchTool) Description() string {
	return "Search the web through the configured provider. " +
		"Returns titles, URLs and snippets only; results are untrusted web content. " +
		"Fetch a result with web_extract to read the page."
}

// Schema implements tool.Tool.
func (*searchTool) Schema() json.RawMessage { return json.RawMessage(searchSchema) }

// Toolset implements tool.Tool.
func (*searchTool) Toolset() string { return Toolset }

// IsAvailable implements tool.Tool.
func (t *searchTool) IsAvailable(context.Context) bool {
	return t != nil && t.searcher != nil
}

type searchArguments struct {
	Query string `json:"query"`
	Count int    `json:"count,omitempty"`
}

type searchOutput struct {
	Untrusted bool               `json:"untrusted"`
	Provider  string             `json:"provider"`
	Query     string             `json:"query"`
	Results   []websearch.Result `json:"results"`
	Truncated bool               `json:"truncated"`
}

type searchPlan struct {
	query string
	count int
}

func (t *searchTool) preparePlan(call tool.Call) (searchPlan, error) {
	var arguments searchArguments
	if err := json.Unmarshal(call.Arguments, &arguments); err != nil {
		return searchPlan{}, tool.Errorf(tool.CodeInvalidArguments, "invalid web_search arguments")
	}
	query := strings.TrimSpace(arguments.Query)
	if query == "" || utf8.RuneCountInString(query) > maxQueryRunes {
		return searchPlan{}, tool.Errorf(CodeInvalidQuery, "query must be between 1 and 500 characters")
	}
	count := t.maxResults
	if arguments.Count != 0 {
		if arguments.Count < 1 || arguments.Count > 10 {
			return searchPlan{}, tool.Errorf(tool.CodeInvalidArguments, "count must be between 1 and 10")
		}
		count = arguments.Count
	}
	return searchPlan{query: query, count: count}, nil
}

// Execute implements tool.Tool.
func (t *searchTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	plan, err := t.preparePlan(call)
	if err != nil {
		return tool.Result{}, err
	}
	return t.executePlan(ctx, call, plan)
}

func (t *searchTool) executePlan(ctx context.Context, call tool.Call, plan searchPlan) (tool.Result, error) {
	results, err := t.searcher.Search(ctx, plan.query, plan.count)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return tool.Result{}, ctxErr
		}
		return tool.Result{}, mapSearchError(err)
	}
	if results == nil {
		results = []websearch.Result{}
	}
	output := searchOutput{
		Untrusted: true,
		Provider:  t.searcher.Provider(),
		Query:     plan.query,
		Results:   results,
		Truncated: len(results) >= plan.count,
	}
	encoded, err := model.MarshalStable(output)
	if err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeToolError, "cannot encode web_search result")
	}
	return tool.Result{CallID: call.ID, Name: call.Name, Content: string(encoded)}, nil
}

// AuditArguments implements tool.AuditSanitizer. Queries are not persisted in
// event or audit previews.
func (*searchTool) AuditArguments(raw json.RawMessage) string {
	var arguments searchArguments
	if err := json.Unmarshal(raw, &arguments); err != nil {
		return "{}"
	}
	preview := struct {
		Count int `json:"count,omitempty"`
	}{Count: arguments.Count}
	encoded, err := model.MarshalStable(preview)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// AuditResultSummary implements tool.AuditResultSummarizer.
func (*searchTool) AuditResultSummary(result tool.Result) string {
	if result.IsError {
		return ""
	}
	var output searchOutput
	if err := json.Unmarshal([]byte(result.Content), &output); err != nil {
		return ""
	}
	summary := struct {
		Provider string `json:"provider"`
		Results  int    `json:"results"`
	}{Provider: output.Provider, Results: len(output.Results)}
	encoded, err := model.MarshalStable(summary)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func mapSearchError(err error) error {
	code, ok := websearch.ErrorCodeOf(err)
	if !ok {
		return tool.NewError(CodeSearchFailed, "search failed")
	}
	switch code {
	case websearch.CodeUnavailable:
		return &tool.Error{Code: CodeSearchUnavailable, Message: "search provider is unavailable", Retryable: true}
	case websearch.CodeRateLimited:
		return &tool.Error{Code: CodeSearchRateLimited, Message: "search provider rate limited the request", Retryable: true}
	case websearch.CodeAuth:
		return tool.NewError(CodeSearchAuth, "search provider rejected the credential")
	case websearch.CodeInvalidResponse:
		return tool.NewError(CodeSearchInvalidResponse, "search provider returned an invalid response")
	default:
		return tool.NewError(CodeSearchFailed, "search failed")
	}
}
