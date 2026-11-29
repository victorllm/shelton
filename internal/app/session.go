package app

import (
	"context"

	"shelton/internal/config"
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
// profile database. It is used by the offline CLI and does not start any
// runtime component.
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

// SessionSearchCLI opens the profile database for an offline search and calls
// fn with a read-only service. Like the cron CLI it holds the profile lock, so
// a running serve process must be stopped first.
func SessionSearchCLI(ctx context.Context, options SessionCLIOptions, fn func(context.Context, *SessionSearchService) error) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.session.cli", "context is nil")
	}
	if fn == nil {
		return model.NewError(model.CodeInvalidInput, "app.session.cli", "callback is nil")
	}
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return model.WrapError(model.CodeInternal, "app.session.cli", err)
	}
	lock, err := acquireProfileLock(res.Paths, options.Version)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	store, err := sqlite.Open(ctx, res.Paths.StateDB())
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	return fn(ctx, &SessionSearchService{store: store})
}
