package sessionadmin

import (
	"context"

	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// SessionCLIOptions configures offline session commands.
type SessionCLIOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
}

// SessionSearchService exposes read-only cross-session search over one
// profile database. It is used by the CLI and does not start any runtime
// component.
type SessionSearchService struct {
	store *sqlite.Store
}

// Search runs one session search query.
func (s *SessionSearchService) Search(ctx context.Context, query model.SessionSearchQuery) (model.SessionSearchResult, error) {
	if s == nil || s.store == nil {
		return model.SessionSearchResult{}, model.NewError(model.CodeUnavailable, "app.session.cli",
			"session search store is unavailable")
	}
	return s.store.SearchSessionMessages(ctx, query)
}

// SessionSearchCLI opens the profile database read-only and calls fn with a
// search service. Like session list/show it does not take the profile lock, so
// it works while `shelton serve` is running. No database writes occur.
func SessionSearchCLI(ctx context.Context, options SessionCLIOptions, fn func(context.Context, *SessionSearchService) error) error {
	return WithReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
		return fn(ctx, &SessionSearchService{store: store})
	})
}
