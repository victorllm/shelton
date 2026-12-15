package telemetry

import (
	"context"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// UsageCLIOptions configures offline usage reporting.
type UsageCLIOptions struct {
	Home       string
	Profile    string
	ConfigFile string
}

// UsageService exposes read-only usage and cost aggregation over one profile
// database. It opens the database in read-only mode, so `shelton usage` works
// while a serve process owns the profile.
type UsageService struct {
	store *sqlite.Store
}

// Summary aggregates usage events matching the filter.
func (s *UsageService) Summary(ctx context.Context, filter model.UsageFilter) (model.UsageSummary, error) {
	if s == nil || s.store == nil {
		return model.UsageSummary{}, model.NewError(model.CodeUnavailable, "app.usage.cli",
			"usage store is unavailable")
	}
	return s.store.QueryUsage(ctx, filter)
}

// UsageCLI opens the profile database read-only and calls fn with a usage
// service. Unlike the cron and session CLIs it does not take the profile lock;
// SQLite WAL readers can aggregate committed events while serve is running.
func UsageCLI(ctx context.Context, options UsageCLIOptions, fn func(context.Context, *UsageService) error) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.usage.cli", "context is nil")
	}
	if fn == nil {
		return model.NewError(model.CodeInvalidInput, "app.usage.cli", "callback is nil")
	}
	// Load (not LoadAndValidate): reporting should still work when a provider
	// key or gateway setting is temporarily broken.
	res, err := config.Load(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return err
	}
	store, err := sqlite.OpenReadOnly(ctx, res.Paths.StateDB())
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return fn(ctx, &UsageService{store: store})
}
