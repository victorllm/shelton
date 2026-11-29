package cron

import (
	"context"
	"time"

	"shelton/internal/model"
)

// EngineStore is the scheduler's persistence subset.
type EngineStore interface {
	ListCronJobs(ctx context.Context) ([]model.CronJob, error)
	ListDueCronJobs(ctx context.Context, now time.Time, limit int) ([]model.CronJob, error)
	SetCronJobNextRun(ctx context.Context, id string, next time.Time, now time.Time) (bool, error)
	ClaimCronRun(ctx context.Context, jobID string, expectedNext, next time.Time, run model.CronRun) (bool, error)
	FinishCronRun(ctx context.Context, runID string, status model.CronRunStatus, output, runErr, sessionID string, endedAt time.Time) (bool, error)
	SetCronJobResult(ctx context.Context, jobID string, lastRunAt time.Time, status string, lastError string, now time.Time) (bool, error)
}

// Store is the persistence surface used by the management service.
type Store interface {
	EngineStore
	CreateCronJob(ctx context.Context, job model.CronJob) error
	GetCronJob(ctx context.Context, id string) (model.CronJob, error)
	GetCronJobByName(ctx context.Context, name string) (model.CronJob, error)
	SetCronJobPaused(ctx context.Context, id string, paused bool, nextRun time.Time, now time.Time) (bool, error)
	ScheduleCronJobNow(ctx context.Context, id string, now time.Time) (bool, error)
	DeleteCronJob(ctx context.Context, id string) (bool, error)
	CronRuns(ctx context.Context, jobID string, limit int) ([]model.CronRun, error)
}
