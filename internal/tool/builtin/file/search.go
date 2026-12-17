package file

import (
	"context"
	"encoding/json"
	"regexp"
	"unicode/utf8"

	"shelton/internal/env"
	"shelton/internal/tool"
)

const searchSchema = `{
	"type": "object",
	"properties": {
		"pattern": {"type": "string", "minLength": 1, "description": "Go regular expression to search for."},
		"path": {"type": "string", "minLength": 1, "description": "Directory to search, relative to the workspace root. Defaults to the workspace root."},
		"glob": {"type": "string", "minLength": 1, "description": "Optional glob filter such as *.go or src/*.go."},
		"max_results": {"type": "integer", "minimum": 1, "maximum": 1000, "description": "Maximum matching lines to return. Defaults to 200."}
	},
	"required": ["pattern"],
	"additionalProperties": false
}`

type searchTool struct {
	config *config
}

// Name implements tool.Tool.
func (*searchTool) Name() string { return "search_files" }

// Description implements tool.Tool.
func (*searchTool) Description() string {
	return "Search text files with a Go regular expression. Skips binary files, protected paths, and common build directories; supports a glob filter."
}

// Schema implements tool.Tool.
func (*searchTool) Schema() json.RawMessage { return json.RawMessage(searchSchema) }

// Toolset implements tool.Tool.
func (*searchTool) Toolset() string { return "core" }

// IsAvailable implements tool.Tool.
func (t *searchTool) IsAvailable(context.Context) bool {
	return t.config != nil && t.config.environment != nil
}

type searchArguments struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path"`
	Glob       string `json:"glob"`
	MaxResults *int   `json:"max_results"`
}

type searchMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

type searchResult struct {
	Pattern   string        `json:"pattern"`
	Path      string        `json:"path"`
	Matches   []searchMatch `json:"matches"`
	Truncated bool          `json:"truncated,omitempty"`
}

type searchPlan struct {
	pattern   string
	display   string
	searchDir string
	glob      string
	max       int
}

func (t *searchTool) preparePlan(call tool.Call) (searchPlan, error) {
	var args searchArguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return searchPlan{}, tool.Errorf(tool.CodeInvalidArguments, "invalid search_files arguments")
	}
	if args.Pattern == "" {
		return searchPlan{}, tool.NewError(tool.CodeInvalidArguments, "pattern is required")
	}
	if _, err := regexp.Compile(args.Pattern); err != nil {
		return searchPlan{}, tool.Errorf(tool.CodeInvalidArguments, "invalid regular expression: %v", err)
	}
	searchPath := args.Path
	if searchPath == "" {
		searchPath = "."
	}
	maxResults := defaultSearchLimit
	if maxResults > t.config.maxSearchResults {
		maxResults = t.config.maxSearchResults
	}
	if args.MaxResults != nil {
		maxResults = *args.MaxResults
	}
	if maxResults <= 0 {
		return searchPlan{}, tool.NewError(tool.CodeInvalidArguments, "max_results must be at least 1")
	}
	if maxResults > t.config.maxSearchResults {
		return searchPlan{}, tool.Errorf(tool.CodeInvalidArguments,
			"max_results exceeds the maximum of %d", t.config.maxSearchResults)
	}
	return searchPlan{pattern: args.Pattern, display: displayPath(searchPath), searchDir: searchPath,
		glob: args.Glob, max: maxResults}, nil
}

// Execute implements tool.Tool.
func (t *searchTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if ctx == nil {
		return tool.Result{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	plan, err := t.preparePlan(call)
	if err != nil {
		return tool.Result{}, err
	}
	return t.executePlan(ctx, plan)
}

func (t *searchTool) executePlan(ctx context.Context, plan searchPlan) (tool.Result, error) {
	raw, err := t.config.environment.Grep(ctx, plan.pattern, plan.searchDir, env.GrepOptions{
		Glob:         plan.glob,
		MaxResults:   plan.max + 1,
		MaxFileBytes: t.config.maxSearchFileBytes,
		ExcludeDirs:  t.config.excludeDirs,
	})
	if err != nil {
		return tool.Result{}, mapExecutionError(ctx, err, plan.display)
	}

	truncated := len(raw) > plan.max
	if truncated {
		raw = raw[:plan.max]
	}
	matches := make([]searchMatch, 0, len(raw))
	used := 0
	for _, match := range raw {
		text := truncateRunes(match.Text, maxMatchRunes)
		cost := utf8.RuneCountInString(match.Path) + utf8.RuneCountInString(text) + searchBudgetOverhead
		if used+cost > t.config.maxOutputChars {
			truncated = true
			break
		}
		matches = append(matches, searchMatch{
			Path: match.Path,
			Line: match.Line,
			Text: text,
		})
		used += cost
	}
	return marshalResult(searchResult{
		Pattern:   plan.pattern,
		Path:      plan.display,
		Matches:   matches,
		Truncated: truncated,
	})
}
