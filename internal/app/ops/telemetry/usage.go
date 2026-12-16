package telemetry

import (
	"context"

	"shelton/internal/model"
	"shelton/internal/store"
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
	store store.UsageReadStore
}

// NewUsageService wraps a read-only usage source.
func NewUsageService(source store.UsageReadStore) *UsageService {
	return &UsageService{store: source}
}

// Summary aggregates usage events matching the filter.
func (s *UsageService) Summary(ctx context.Context, filter model.UsageFilter) (model.UsageSummary, error) {
	if s == nil || s.store == nil {
		return model.UsageSummary{}, model.NewError(model.CodeUnavailable, "app.usage.cli",
			"usage store is unavailable")
	}
	return s.store.QueryUsage(ctx, filter)
}
