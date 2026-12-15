package app

import (
	"context"

	"shelton/internal/app/sessionadmin"
	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

type SessionCLIOptions = sessionadmin.SessionCLIOptions
type SessionSearchService = sessionadmin.SessionSearchService
type SessionDeleteOptions = sessionadmin.SessionDeleteOptions
type SessionDeleteOnlineOptions = sessionadmin.SessionDeleteOnlineOptions
type SessionExportOptions = sessionadmin.SessionExportOptions
type SessionExportResult = sessionadmin.SessionExportResult
type fileSessionGrantStore = sessionadmin.FileSessionGrantStore

func SessionSearchCLI(ctx context.Context, options SessionCLIOptions, fn func(context.Context, *SessionSearchService) error) error {
	return sessionadmin.SessionSearchCLI(ctx, options, fn)
}
func SessionListCLI(ctx context.Context, options SessionCLIOptions, query model.SessionListQuery) (model.SessionListResult, error) {
	return sessionadmin.SessionListCLI(ctx, options, query)
}
func SessionShowCLI(ctx context.Context, options SessionCLIOptions, identifier string) (model.SessionDetail, error) {
	return sessionadmin.SessionShowCLI(ctx, options, identifier)
}
func fillSessionContext(ctx context.Context, store *sqlite.Store, detail *model.SessionDetail) error {
	return sessionadmin.FillSessionContext(ctx, store, detail)
}
func SessionDeleteCLI(ctx context.Context, options SessionDeleteOptions) (model.SessionDeletePlan, error) {
	return sessionadmin.SessionDeleteCLI(ctx, options)
}
func writeSessionDeletedAudit(auditFile string, plan model.SessionDeletePlan) {
	sessionadmin.WriteSessionDeletedAudit(auditFile, plan)
}
func SessionQueueCLI(ctx context.Context, options SessionCLIOptions, key string, limit int) (localapi.QueueStatus, error) {
	status, err := sessionadmin.SessionQueueCLI(ctx, options, key, limit)
	if err != nil {
		return localapi.QueueStatus{}, err
	}
	out := localapi.QueueStatus{Key: status.Key, Queued: status.Queued}
	for _, item := range status.Items {
		out.Items = append(out.Items, localapi.QueueItem{
			ID: item.ID, Source: item.Source, CreatedAt: item.CreatedAt,
			AttachmentCount: item.AttachmentCount, TextBytes: item.TextBytes,
		})
	}
	return out, nil
}
func CancelSessionQueueCLI(ctx context.Context, options SessionCLIOptions, key string, confirm bool) (int, error) {
	return sessionadmin.CancelSessionQueueCLI(ctx, options, key, confirm)
}
func SessionExportCLI(ctx context.Context, options SessionExportOptions, identifier string) (SessionExportResult, error) {
	return sessionadmin.SessionExportCLI(ctx, options, identifier)
}
func newFileSessionGrantStore(runDir string) *fileSessionGrantStore {
	return sessionadmin.NewFileSessionGrantStore(runDir)
}
func WithReadOnlySessionStore(ctx context.Context, options SessionCLIOptions, fn func(context.Context, *sqlite.Store) error) error {
	return sessionadmin.WithReadOnlySessionStore(ctx, options, fn)
}

var _ = config.Paths{}
