package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelton/internal/model"
)

const subagentJobColumns = `
	id, parent_conversation_id, batch_id, task_index, child_conversation_id,
	goal, context, status, result, created_at, completed_at, delivered_at`

// CreateSubagentJobs inserts one delegated batch. All jobs share a batch id and
// are written atomically so a crash never leaves a partially registered batch.
func (s *Store) CreateSubagentJobs(ctx context.Context, jobs []model.SubagentJob) error {
	if len(jobs) == 0 {
		return model.NewError(model.CodeInvalidInput, "store.create_subagent_jobs", "jobs are empty")
	}
	now := time.Now().UTC()
	created := make([]time.Time, len(jobs))
	for i := range jobs {
		if err := jobs[i].Validate(); err != nil {
			return err
		}
		created[i] = normalizeTime(jobs[i].CreatedAt, now)
	}
	return s.withWriteTx(ctx, "store.create_subagent_jobs", func(ctx context.Context, tx *sql.Tx) error {
		for i, job := range jobs {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO subagent_jobs (
					id, parent_conversation_id, batch_id, task_index,
					child_conversation_id, goal, context, status, result,
					created_at, completed_at, delivered_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				job.ID,
				job.ParentConversationID,
				job.BatchID,
				job.TaskIndex,
				nullString(job.ChildConversationID),
				job.Goal,
				nullString(job.Context),
				string(job.Status),
				nullString(job.Result),
				created[i].Unix(),
				nullTimeValue(job.CompletedAt),
				nullTimeValue(job.DeliveredAt),
			)
			if err != nil {
				return classifyError("store.create_subagent_jobs", err)
			}
		}
		return nil
	})
}

// GetSubagentJob loads one job by id.
func (s *Store) GetSubagentJob(ctx context.Context, id string) (model.SubagentJob, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+subagentJobColumns+` FROM subagent_jobs WHERE id = ?`, id)
	job, err := scanSubagentJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.SubagentJob{}, notFound("store.get_subagent_job", "subagent job", id)
	}
	if err != nil {
		return model.SubagentJob{}, classifyError("store.get_subagent_job", err)
	}
	return job, nil
}

// SubagentBatchJobs returns one batch ordered by the parent's input index.
func (s *Store) SubagentBatchJobs(ctx context.Context, batchID string) ([]model.SubagentJob, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+subagentJobColumns+` FROM subagent_jobs
		WHERE batch_id = ? ORDER BY task_index, id`, batchID)
	if err != nil {
		return nil, classifyError("store.subagent_batch_jobs", err)
	}
	defer func() { _ = rows.Close() }()
	var jobs []model.SubagentJob
	for rows.Next() {
		job, err := scanSubagentJob(rows)
		if err != nil {
			return nil, classifyError("store.subagent_batch_jobs", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.subagent_batch_jobs", err)
	}
	return jobs, nil
}

// StartSubagentJob moves a queued job to running. It returns false when the job
// was cancelled or otherwise claimed before a worker reached it.
func (s *Store) StartSubagentJob(ctx context.Context, id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, model.NewError(model.CodeInvalidInput, "store.start_subagent_job", "job id is empty")
	}
	var updated int64
	err := s.withWriteTx(ctx, "store.start_subagent_job", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE subagent_jobs SET status = ? WHERE id = ? AND status = ?`,
			string(model.SubagentRunning), id, string(model.SubagentQueued))
		if err != nil {
			return classifyError("store.start_subagent_job", err)
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.start_subagent_job", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated > 0, nil
}

// FinishSubagentJob records a terminal state for a running job. A job that was
// cancelled while queued is not overwritten.
func (s *Store) FinishSubagentJob(ctx context.Context, id string, status model.SubagentStatus,
	resultText, childConversationID string, completedAt time.Time) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, model.NewError(model.CodeInvalidInput, "store.finish_subagent_job", "job id is empty")
	}
	if !status.Terminal() {
		return false, model.NewError(model.CodeInvalidInput, "store.finish_subagent_job",
			fmt.Sprintf("status %q is not terminal", status))
	}
	var updated int64
	err := s.withWriteTx(ctx, "store.finish_subagent_job", func(ctx context.Context, tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			`SELECT created_at FROM subagent_jobs WHERE id = ?`, id)
		var createdAt int64
		if err := row.Scan(&createdAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return notFound("store.finish_subagent_job", "subagent job", id)
			}
			return classifyError("store.finish_subagent_job", err)
		}
		ended := normalizeTime(completedAt, time.Now().UTC())
		if ended.Unix() < createdAt {
			ended = timeFromUnix(createdAt)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE subagent_jobs
			SET status = ?, result = ?, child_conversation_id = ?, completed_at = ?
			WHERE id = ? AND status = ?`,
			string(status),
			nullString(resultText),
			nullString(childConversationID),
			ended.Unix(),
			id,
			string(model.SubagentRunning))
		if err != nil {
			return classifyError("store.finish_subagent_job", err)
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.finish_subagent_job", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated > 0, nil
}

// CancelQueuedSubagentJobs marks every not-yet-started job for a parent
// conversation cancelled and returns the affected ids. Running jobs are left to
// their executor, which observes the manager's context cancellation.
func (s *Store) CancelQueuedSubagentJobs(ctx context.Context, parentConversationID string, now time.Time) ([]string, error) {
	parentConversationID = strings.TrimSpace(parentConversationID)
	if parentConversationID == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.cancel_subagent_jobs",
			"parent conversation id is empty")
	}
	var ids []string
	err := s.withWriteTx(ctx, "store.cancel_subagent_jobs", func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id FROM subagent_jobs
			WHERE parent_conversation_id = ? AND status = ?
			ORDER BY id`, parentConversationID, string(model.SubagentQueued))
		if err != nil {
			return classifyError("store.cancel_subagent_jobs", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return classifyError("store.cancel_subagent_jobs", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return classifyError("store.cancel_subagent_jobs", err)
		}
		_ = rows.Close()
		if len(ids) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE subagent_jobs
			SET status = ?, result = COALESCE(result, ?), completed_at = ?
			WHERE parent_conversation_id = ? AND status = ?`,
			string(model.SubagentCancelled), "cancelled before start", now.UTC().Unix(),
			parentConversationID, string(model.SubagentQueued)); err != nil {
			return classifyError("store.cancel_subagent_jobs", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// PendingSubagentBatch returns the oldest fully terminal, undelivered batch for
// a parent conversation, ordered by the parent's task index. It returns nil
// when no batch is ready.
func (s *Store) PendingSubagentBatch(ctx context.Context, parentConversationID string) ([]model.SubagentJob, error) {
	parentConversationID = strings.TrimSpace(parentConversationID)
	if parentConversationID == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.pending_subagent_batch",
			"parent conversation id is empty")
	}
	var batchID string
	err := s.db.QueryRowContext(ctx, `
		SELECT batch_id FROM subagent_jobs
		WHERE parent_conversation_id = ? AND delivered_at IS NULL
		GROUP BY batch_id
		HAVING SUM(CASE WHEN status IN ('done', 'failed', 'cancelled', 'unknown') THEN 1 ELSE 0 END) = COUNT(*)
		ORDER BY MIN(created_at), batch_id
		LIMIT 1`, parentConversationID).Scan(&batchID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, classifyError("store.pending_subagent_batch", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+subagentJobColumns+` FROM subagent_jobs
		WHERE batch_id = ? AND parent_conversation_id = ?
		ORDER BY task_index, id`, batchID, parentConversationID)
	if err != nil {
		return nil, classifyError("store.pending_subagent_batch", err)
	}
	defer func() { _ = rows.Close() }()
	var jobs []model.SubagentJob
	for rows.Next() {
		job, err := scanSubagentJob(rows)
		if err != nil {
			return nil, classifyError("store.pending_subagent_batch", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.pending_subagent_batch", err)
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	return jobs, nil
}

// SessionConversationID resolves a session segment to its conversation.
func (s *Store) SessionConversationID(ctx context.Context, sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", model.NewError(model.CodeInvalidInput, "store.session_conversation", "session id is empty")
	}
	var conversationID string
	err := s.db.QueryRowContext(ctx,
		`SELECT conversation_id FROM sessions WHERE id = ?`, sessionID).Scan(&conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", notFound("store.session_conversation", "session", sessionID)
	}
	if err != nil {
		return "", classifyError("store.session_conversation", err)
	}
	return conversationID, nil
}

// DeliverSubagentBatch appends the completion notice to a parent session and
// marks the whole batch delivered in one transaction. It returns false without
// writing when the batch is already delivered or not yet terminal.
func (s *Store) DeliverSubagentBatch(ctx context.Context, batchID, sessionID string,
	messages []model.Message, deliveredAt time.Time) (bool, error) {
	batchID = strings.TrimSpace(batchID)
	sessionID = strings.TrimSpace(sessionID)
	if batchID == "" {
		return false, model.NewError(model.CodeInvalidInput, "store.deliver_subagent_batch", "batch id is empty")
	}
	if sessionID == "" {
		return false, model.NewError(model.CodeInvalidInput, "store.deliver_subagent_batch", "session id is empty")
	}
	if len(messages) == 0 {
		return false, model.NewError(model.CodeInvalidInput, "store.deliver_subagent_batch", "messages are empty")
	}
	now := time.Now().UTC()
	prepared := make([]preparedMessage, len(messages))
	toolCallCount := 0
	var newest int64
	for i, message := range messages {
		item, err := prepareMessage(message, now)
		if err != nil {
			return false, err
		}
		prepared[i] = item
		toolCallCount += len(item.message.ToolCalls)
		if created := item.message.CreatedAt.Unix(); created > newest {
			newest = created
		}
	}

	var delivered bool
	err := s.withWriteTx(ctx, "store.deliver_subagent_batch", func(ctx context.Context, tx *sql.Tx) error {
		var conversationID string
		err := tx.QueryRowContext(ctx,
			`SELECT conversation_id FROM sessions WHERE id = ?`, sessionID).Scan(&conversationID)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("store.deliver_subagent_batch", "session", sessionID)
		}
		if err != nil {
			return classifyError("store.deliver_subagent_batch", err)
		}

		rows, err := tx.QueryContext(ctx, `
			SELECT parent_conversation_id, status, delivered_at
			FROM subagent_jobs WHERE batch_id = ?`, batchID)
		if err != nil {
			return classifyError("store.deliver_subagent_batch", err)
		}
		jobCount := 0
		ready := true
		for rows.Next() {
			var (
				parentConversationID string
				status               string
				deliveredAt          sql.NullInt64
			)
			if err := rows.Scan(&parentConversationID, &status, &deliveredAt); err != nil {
				_ = rows.Close()
				return classifyError("store.deliver_subagent_batch", err)
			}
			jobCount++
			if parentConversationID != conversationID {
				_ = rows.Close()
				return model.NewError(model.CodeConflict, "store.deliver_subagent_batch",
					fmt.Sprintf("batch %q does not belong to conversation %q", batchID, conversationID))
			}
			if deliveredAt.Valid || !model.SubagentStatus(status).Terminal() {
				ready = false
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return classifyError("store.deliver_subagent_batch", err)
		}
		_ = rows.Close()
		if jobCount == 0 {
			return notFound("store.deliver_subagent_batch", "subagent batch", batchID)
		}
		if !ready {
			return nil
		}

		if _, err := appendPreparedMessagesTx(ctx, tx, "store.deliver_subagent_batch",
			sessionID, prepared, toolCallCount, newest); err != nil {
			return err
		}
		stamp := deliveredAt.UTC()
		if stamp.IsZero() {
			stamp = now
		}
		update, err := tx.ExecContext(ctx, `
			UPDATE subagent_jobs SET delivered_at = ?
			WHERE batch_id = ? AND delivered_at IS NULL`, stamp.Unix(), batchID)
		if err != nil {
			return classifyError("store.deliver_subagent_batch", err)
		}
		affected, err := update.RowsAffected()
		if err != nil {
			return classifyError("store.deliver_subagent_batch", err)
		}
		if int(affected) != jobCount {
			return model.NewError(model.CodeConflict, "store.deliver_subagent_batch",
				"batch changed while it was being delivered")
		}
		delivered = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return delivered, nil
}

func scanSubagentJob(row interface{ Scan(...any) error }) (model.SubagentJob, error) {
	var (
		job         model.SubagentJob
		childID     sql.NullString
		contextText sql.NullString
		status      string
		result      sql.NullString
		createdAt   int64
		completedAt sql.NullInt64
		deliveredAt sql.NullInt64
	)
	if err := row.Scan(
		&job.ID,
		&job.ParentConversationID,
		&job.BatchID,
		&job.TaskIndex,
		&childID,
		&job.Goal,
		&contextText,
		&status,
		&result,
		&createdAt,
		&completedAt,
		&deliveredAt,
	); err != nil {
		return model.SubagentJob{}, err
	}
	job.ChildConversationID = childID.String
	job.Context = contextText.String
	job.Status = model.SubagentStatus(status)
	job.Result = result.String
	job.CreatedAt = timeFromUnix(createdAt)
	if completedAt.Valid {
		value := timeFromUnix(completedAt.Int64)
		job.CompletedAt = &value
	}
	if deliveredAt.Valid {
		value := timeFromUnix(deliveredAt.Int64)
		job.DeliveredAt = &value
	}
	return job, nil
}
