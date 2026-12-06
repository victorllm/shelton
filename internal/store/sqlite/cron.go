package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelton/internal/model"
)

const cronJobColumns = `
	id, name, schedule_kind, schedule_expr, timezone, prompt, skills,
	workdir, script, delivery, paused, next_run_at, last_run_at,
	last_status, last_error, created_at, updated_at`

// CreateCronJob inserts a job. Zero timestamps default to now.
func (s *Store) CreateCronJob(ctx context.Context, job model.CronJob) error {
	if err := job.Validate(); err != nil {
		return err
	}
	now := time.Now().UTC()
	created := normalizeTime(job.CreatedAt, now)
	updated := normalizeTime(job.UpdatedAt, created)
	skills, err := marshalSkills(job.Skills)
	if err != nil {
		return err
	}
	delivery, err := marshalDelivery(job.Delivery)
	if err != nil {
		return err
	}
	return s.withWriteTx(ctx, "store.create_cron_job", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO cron_jobs (
				id, name, schedule_kind, schedule_expr, timezone, prompt, skills,
				workdir, script, delivery, paused, next_run_at, last_run_at,
				last_status, last_error, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			job.ID,
			job.Name,
			string(job.ScheduleKind),
			job.ScheduleExpr,
			nullString(job.Timezone),
			nullString(job.Prompt),
			skills,
			nullString(job.Workdir),
			nullString(job.Script),
			delivery,
			boolInt(job.Paused),
			nullTime(job.NextRunAt),
			nullTime(job.LastRunAt),
			nullString(job.LastStatus),
			nullString(job.LastError),
			created.Unix(),
			updated.Unix(),
		)
		return classifyError("store.create_cron_job", err)
	})
}

// GetCronJob loads a job by id.
func (s *Store) GetCronJob(ctx context.Context, id string) (model.CronJob, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+cronJobColumns+` FROM cron_jobs WHERE id = ?`, id)
	job, err := scanCronJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.CronJob{}, notFound("store.get_cron_job", "cron job", id)
	}
	if err != nil {
		return model.CronJob{}, classifyError("store.get_cron_job", err)
	}
	return job, nil
}

// GetCronJobByName loads a job by its human-readable name. Names are intended
// to be unique; the oldest matching job wins if legacy data contains duplicates.
func (s *Store) GetCronJobByName(ctx context.Context, name string) (model.CronJob, error) {
	name = strings.TrimSpace(name)
	row := s.db.QueryRowContext(ctx, `
		SELECT `+cronJobColumns+` FROM cron_jobs
		WHERE name = ? ORDER BY created_at, id LIMIT 1`, name)
	job, err := scanCronJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.CronJob{}, notFound("store.get_cron_job_by_name", "cron job", name)
	}
	if err != nil {
		return model.CronJob{}, classifyError("store.get_cron_job_by_name", err)
	}
	return job, nil
}

// ListCronJobs returns every job ordered by creation time and id.
func (s *Store) ListCronJobs(ctx context.Context) ([]model.CronJob, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+cronJobColumns+` FROM cron_jobs ORDER BY created_at, id`)
	if err != nil {
		return nil, classifyError("store.list_cron_jobs", err)
	}
	defer func() { _ = rows.Close() }()
	var jobs []model.CronJob
	for rows.Next() {
		job, err := scanCronJob(rows)
		if err != nil {
			return nil, classifyError("store.list_cron_jobs", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.list_cron_jobs", err)
	}
	return jobs, nil
}

// ListDueCronJobs returns unpaused jobs whose next run is at or before now.
func (s *Store) ListDueCronJobs(ctx context.Context, now time.Time, limit int) ([]model.CronJob, error) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+cronJobColumns+` FROM cron_jobs
		WHERE paused = 0 AND next_run_at IS NOT NULL AND next_run_at <= ?
		ORDER BY next_run_at, id LIMIT ?`, now.UTC().Unix(), limit)
	if err != nil {
		return nil, classifyError("store.list_due_cron_jobs", err)
	}
	defer func() { _ = rows.Close() }()
	var jobs []model.CronJob
	for rows.Next() {
		job, err := scanCronJob(rows)
		if err != nil {
			return nil, classifyError("store.list_due_cron_jobs", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.list_due_cron_jobs", err)
	}
	return jobs, nil
}

// SetCronJobPaused pauses or resumes a job. Pausing clears next_run_at so a
// resume starts from the new call time instead of catching up.
func (s *Store) SetCronJobPaused(ctx context.Context, id string, paused bool, nextRun time.Time, now time.Time) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, model.NewError(model.CodeInvalidInput, "store.set_cron_job_paused", "job id is empty")
	}
	var updated int64
	err := s.withWriteTx(ctx, "store.set_cron_job_paused", func(ctx context.Context, tx *sql.Tx) error {
		var next any
		if !paused {
			next = nullTime(nextRun)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE cron_jobs SET paused = ?, next_run_at = ?, updated_at = ?
			WHERE id = ?`,
			boolInt(paused), next, now.UTC().Unix(), id)
		if err != nil {
			return classifyError("store.set_cron_job_paused", err)
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.set_cron_job_paused", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated > 0, nil
}

// SetCronJobNextRun replaces a job's next run without changing its paused
// state. Startup recovery uses it to fill a missing schedule; an empty time
// clears the schedule.
func (s *Store) SetCronJobNextRun(ctx context.Context, id string, next time.Time, now time.Time) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, model.NewError(model.CodeInvalidInput, "store.set_cron_job_next", "job id is empty")
	}
	var updated int64
	err := s.withWriteTx(ctx, "store.set_cron_job_next", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE cron_jobs SET next_run_at = ?, updated_at = ? WHERE id = ?`,
			nullTime(next), now.UTC().Unix(), id)
		if err != nil {
			return classifyError("store.set_cron_job_next", err)
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.set_cron_job_next", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated > 0, nil
}

// ScheduleCronJobNow makes a paused or waiting job due on the next scheduler
// tick. The scheduler still owns execution and concurrency.
func (s *Store) ScheduleCronJobNow(ctx context.Context, id string, now time.Time) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, model.NewError(model.CodeInvalidInput, "store.schedule_cron_job_now", "job id is empty")
	}
	var updated int64
	err := s.withWriteTx(ctx, "store.schedule_cron_job_now", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE cron_jobs SET paused = 0, next_run_at = ?, updated_at = ?
			WHERE id = ?`, now.UTC().Unix(), now.UTC().Unix(), id)
		if err != nil {
			return classifyError("store.schedule_cron_job_now", err)
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.schedule_cron_job_now", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated > 0, nil
}

// ClaimCronRun atomically advances a job's next_run_at and records a run. It
// returns false when another scheduler already claimed the same due tick.
func (s *Store) ClaimCronRun(ctx context.Context, jobID string, expectedNext, next time.Time, run model.CronRun) (bool, error) {
	if strings.TrimSpace(jobID) == "" {
		return false, model.NewError(model.CodeInvalidInput, "store.claim_cron_run", "job id is empty")
	}
	if expectedNext.IsZero() {
		return false, model.NewError(model.CodeInvalidInput, "store.claim_cron_run", "expected next run is zero")
	}
	if err := run.Validate(); err != nil {
		return false, err
	}
	if run.JobID != jobID {
		return false, model.NewError(model.CodeInvalidInput, "store.claim_cron_run", "run job id does not match")
	}
	started := normalizeTime(run.StartedAt, time.Now().UTC())
	ended := nullTimeValue(run.EndedAt)
	var claimed bool
	err := s.withWriteTx(ctx, "store.claim_cron_run", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE cron_jobs SET next_run_at = ?, updated_at = ?
			WHERE id = ? AND paused = 0 AND next_run_at = ?`,
			nullTime(next), time.Now().UTC().Unix(), jobID, expectedNext.UTC().Unix())
		if err != nil {
			return classifyError("store.claim_cron_run", err)
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.claim_cron_run", err)
		}
		if updated == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO cron_runs (id, job_id, session_id, started_at, ended_at, status, output, error)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			run.ID, jobID, nullString(run.SessionID), started.Unix(), ended,
			string(run.Status), nullString(run.Output), nullString(run.Error)); err != nil {
			return classifyError("store.claim_cron_run", err)
		}
		claimed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return claimed, nil
}

// FinishCronRun marks a running run terminal.
func (s *Store) FinishCronRun(ctx context.Context, runID string, status model.CronRunStatus, output, runErr, sessionID string, endedAt time.Time) (bool, error) {
	if !status.Valid() || status == model.CronRunRunning {
		return false, model.NewError(model.CodeInvalidInput, "store.finish_cron_run",
			fmt.Sprintf("invalid terminal run status %q", status))
	}
	var updated int64
	err := s.withWriteTx(ctx, "store.finish_cron_run", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE cron_runs
			SET status = ?, output = ?, error = ?, session_id = ?, ended_at = ?
			WHERE id = ? AND status = ?`,
			string(status), nullString(output), nullString(runErr), nullString(sessionID),
			endedAt.UTC().Unix(), runID, string(model.CronRunRunning))
		if err != nil {
			return classifyError("store.finish_cron_run", err)
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.finish_cron_run", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated > 0, nil
}

// SetCronJobResult records the latest execution outcome. It does not change
// next_run_at, which the claim already advanced.
func (s *Store) SetCronJobResult(ctx context.Context, jobID string, lastRunAt time.Time, status string, lastError string, now time.Time) (bool, error) {
	var updated int64
	err := s.withWriteTx(ctx, "store.set_cron_job_result", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE cron_jobs
			SET last_run_at = ?, last_status = ?, last_error = ?, updated_at = ?
			WHERE id = ?`,
			nullTime(lastRunAt), nullString(status), nullString(lastError), now.UTC().Unix(), jobID)
		if err != nil {
			return classifyError("store.set_cron_job_result", err)
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.set_cron_job_result", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated > 0, nil
}

// DeleteCronJob removes a job. Run history is retained for audit.
func (s *Store) DeleteCronJob(ctx context.Context, id string) (bool, error) {
	var deleted int64
	err := s.withWriteTx(ctx, "store.delete_cron_job", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM cron_jobs WHERE id = ?`, id)
		if err != nil {
			return classifyError("store.delete_cron_job", err)
		}
		deleted, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.delete_cron_job", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted > 0, nil
}

// CronRuns returns a job's runs, newest first.
func (s *Store) CronRuns(ctx context.Context, jobID string, limit int) ([]model.CronRun, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, job_id, session_id, started_at, ended_at, status, output, error
		FROM cron_runs WHERE job_id = ? ORDER BY started_at DESC, id DESC LIMIT ?`,
		jobID, limit)
	if err != nil {
		return nil, classifyError("store.cron_runs", err)
	}
	defer func() { _ = rows.Close() }()
	var runs []model.CronRun
	for rows.Next() {
		run, err := scanCronRun(rows)
		if err != nil {
			return nil, classifyError("store.cron_runs", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.cron_runs", err)
	}
	return runs, nil
}

// PruneCronRuns deletes at most limit terminal runs whose end time (or start
// time for runs that never recorded an end, such as missed ticks) is before
// cutoff. Each job's most recent terminal run is always kept, so pruning never
// empties a job's result history. Running rows are never deleted.
func (s *Store) PruneCronRuns(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if cutoff.IsZero() {
		return 0, model.NewError(model.CodeInvalidInput, "store.prune_cron_runs", "cutoff is zero")
	}
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	var deleted int64
	err := s.withWriteTx(ctx, "store.prune_cron_runs", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			DELETE FROM cron_runs
			WHERE id IN (
				SELECT run.id FROM cron_runs run
				WHERE run.status <> ?
				  AND COALESCE(run.ended_at, run.started_at) < ?
				  AND run.id <> (
					SELECT latest.id FROM cron_runs latest
					WHERE latest.job_id = run.job_id AND latest.status <> ?
					ORDER BY latest.started_at DESC, latest.id DESC
					LIMIT 1
				  )
				ORDER BY run.started_at ASC, run.id ASC
				LIMIT ?
			)`,
			string(model.CronRunRunning), cutoff.UTC().Unix(),
			string(model.CronRunRunning), limit)
		if err != nil {
			return classifyError("store.prune_cron_runs", err)
		}
		deleted, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.prune_cron_runs", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return int(deleted), nil
}

// RecoverableCronRuns returns finished execution runs that may still need
// delivery after a restart. Only success/error/timeout runs are eligible:
// skipped, missed and interrupted runs never execute and are not delivery
// obligations. Callers re-enqueue them with a stable idempotency key, so runs
// already recorded in the outbox are returned as duplicates instead of being
// sent twice.
func (s *Store) RecoverableCronRuns(ctx context.Context, since time.Time, limit int) ([]model.CronRun, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, job_id, session_id, started_at, ended_at, status, output, error
		FROM cron_runs
		WHERE ended_at IS NOT NULL AND ended_at >= ?
		  AND status IN (?, ?, ?)
		ORDER BY ended_at DESC, id DESC LIMIT ?`,
		since.UTC().Unix(), string(model.CronRunSuccess), string(model.CronRunError),
		string(model.CronRunTimeout), limit)
	if err != nil {
		return nil, classifyError("store.recoverable_cron_runs", err)
	}
	defer func() { _ = rows.Close() }()
	var runs []model.CronRun
	for rows.Next() {
		run, err := scanCronRun(rows)
		if err != nil {
			return nil, classifyError("store.recoverable_cron_runs", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.recoverable_cron_runs", err)
	}
	return runs, nil
}

func scanCronJob(row interface{ Scan(...any) error }) (model.CronJob, error) {
	var (
		job        model.CronJob
		kind       string
		timezone   sql.NullString
		prompt     sql.NullString
		skills     sql.NullString
		workdir    sql.NullString
		script     sql.NullString
		delivery   sql.NullString
		paused     int
		nextRun    sql.NullInt64
		lastRun    sql.NullInt64
		lastStatus sql.NullString
		lastError  sql.NullString
		createdAt  int64
		updatedAt  int64
	)
	if err := row.Scan(
		&job.ID, &job.Name, &kind, &job.ScheduleExpr, &timezone, &prompt, &skills,
		&workdir, &script, &delivery, &paused, &nextRun, &lastRun,
		&lastStatus, &lastError, &createdAt, &updatedAt,
	); err != nil {
		return model.CronJob{}, err
	}
	job.ScheduleKind = model.CronScheduleKind(kind)
	job.Timezone = timezone.String
	job.Prompt = prompt.String
	decodedSkills, err := unmarshalSkills(skills)
	if err != nil {
		return model.CronJob{}, err
	}
	job.Skills = decodedSkills
	job.Workdir = workdir.String
	job.Script = script.String
	decodedDelivery, err := unmarshalDelivery(delivery)
	if err != nil {
		return model.CronJob{}, err
	}
	job.Delivery = decodedDelivery
	job.Paused = paused != 0
	job.NextRunAt = timeFromUnixValue(nextRun)
	job.LastRunAt = timeFromUnixValue(lastRun)
	job.LastStatus = lastStatus.String
	job.LastError = lastError.String
	job.CreatedAt = timeFromUnix(createdAt)
	job.UpdatedAt = timeFromUnix(updatedAt)
	return job, nil
}

func scanCronRun(row interface{ Scan(...any) error }) (model.CronRun, error) {
	var (
		run       model.CronRun
		sessionID sql.NullString
		startedAt int64
		endedAt   sql.NullInt64
		status    string
		output    sql.NullString
		runError  sql.NullString
	)
	if err := row.Scan(&run.ID, &run.JobID, &sessionID, &startedAt, &endedAt,
		&status, &output, &runError); err != nil {
		return model.CronRun{}, err
	}
	run.SessionID = sessionID.String
	run.StartedAt = timeFromUnix(startedAt)
	if endedAt.Valid {
		ended := timeFromUnix(endedAt.Int64)
		run.EndedAt = &ended
	}
	run.Status = model.CronRunStatus(status)
	run.Output = output.String
	run.Error = runError.String
	return run, nil
}

func marshalSkills(skills []string) (any, error) {
	if len(skills) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(skills)
	if err != nil {
		return nil, model.WrapError(model.CodeStore, "store.cron_json", err)
	}
	return string(data), nil
}

func unmarshalSkills(value sql.NullString) ([]string, error) {
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return nil, nil
	}
	var skills []string
	if err := json.Unmarshal([]byte(value.String), &skills); err != nil {
		return nil, model.WrapError(model.CodeStore, "store.cron_json", err)
	}
	return skills, nil
}

func marshalDelivery(delivery *model.CronDelivery) (any, error) {
	if delivery == nil {
		return nil, nil
	}
	data, err := json.Marshal(delivery)
	if err != nil {
		return nil, model.WrapError(model.CodeStore, "store.cron_json", err)
	}
	return string(data), nil
}

func unmarshalDelivery(value sql.NullString) (*model.CronDelivery, error) {
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return nil, nil
	}
	var delivery model.CronDelivery
	if err := json.Unmarshal([]byte(value.String), &delivery); err != nil {
		return nil, model.WrapError(model.CodeStore, "store.cron_json", err)
	}
	return &delivery, nil
}

func nullTime(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC().Unix()
}

func nullTimeValue(value *time.Time) any {
	if value == nil {
		return nil
	}
	return nullTime(*value)
}

func timeFromUnixValue(value sql.NullInt64) time.Time {
	if !value.Valid || value.Int64 <= 0 {
		return time.Time{}
	}
	return timeFromUnix(value.Int64)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
