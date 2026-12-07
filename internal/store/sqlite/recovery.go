package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"shelton/internal/model"
)

// runningTurnPrefix marks a turn that started but has not finished. The marker
// lives in state_meta so crash recovery does not need a schema change. The key
// includes the turn id; the value is the segment that was active at turn start.
const runningTurnPrefix = "runtime.running_turn."

// Recovery reports what startup recovery changed.
type Recovery struct {
	// InterruptedSessions lists the session segments that were active when the
	// previous process died. They are marked interrupted and reopened lazily.
	InterruptedSessions []string
	// InterruptedCronRuns lists cron runs left running by the previous process.
	// They are marked interrupted; the cron engine recomputes next_run_at when
	// it starts.
	InterruptedCronRuns []string
	// InterruptedSubagentJobs lists delegated jobs left queued or running. They
	// become unknown and remain deliverable as a failed batch to the parent.
	InterruptedSubagentJobs []string
}

// Checkpoint folds the WAL into the main database file. It is called at
// startup (before serving) and by Close, so a clean stop leaves no WAL to
// replay. SQLite would recover a leftover WAL anyway; this bounds its size.
func (s *Store) Checkpoint(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return classifyError("store.checkpoint", err)
	}
	return nil
}

func (s *Store) checkIntegrity(ctx context.Context) error {
	var result string
	if err := s.db.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&result); err != nil {
		return classifyError("store.integrity", err)
	}
	if result != "ok" {
		return model.NewError(model.CodeStore, "store.integrity",
			"sqlite quick_check failed: "+result)
	}
	return nil
}

// MarkTurnRunning records an in-flight turn before the first model call. The
// marker is removed by ClearTurnRunning on turn.finished, including canceled
// and failed turns.
func (s *Store) MarkTurnRunning(ctx context.Context, turnID, sessionID string) error {
	turnID = strings.TrimSpace(turnID)
	sessionID = strings.TrimSpace(sessionID)
	if turnID == "" {
		return model.NewError(model.CodeInvalidInput, "store.mark_turn_running", "turn id is empty")
	}
	if sessionID == "" {
		return model.NewError(model.CodeInvalidInput, "store.mark_turn_running", "session id is empty")
	}
	return s.withWriteTx(ctx, "store.mark_turn_running", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO state_meta (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			runningTurnPrefix+turnID, sessionID)
		return classifyError("store.mark_turn_running", err)
	})
}

// ClearTurnRunning removes a turn marker after the runner has persisted the
// turn's final state. Clearing a missing marker is a no-op.
func (s *Store) ClearTurnRunning(ctx context.Context, turnID string) error {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return model.NewError(model.CodeInvalidInput, "store.clear_turn_running", "turn id is empty")
	}
	return s.withWriteTx(ctx, "store.clear_turn_running", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM state_meta WHERE key = ?`, runningTurnPrefix+turnID)
		return classifyError("store.clear_turn_running", err)
	})
}

// Recover performs the startup checks from design.md §4.3: fold the WAL,
// verify database integrity, and mark segments with an unfinished turn as
// interrupted. A marker may point at a segment that was replaced by
// compression; in that case the conversation's current active segment is
// marked instead. Markers are cleared in the same transaction.
func (s *Store) Recover(ctx context.Context, now time.Time) (Recovery, error) {
	var recovery Recovery
	if err := s.Checkpoint(ctx); err != nil {
		return recovery, err
	}
	if err := s.checkIntegrity(ctx); err != nil {
		return recovery, err
	}

	var interrupted []string
	var interruptedCron []string
	var interruptedSubagents []string
	err := s.withWriteTx(ctx, "store.recover", func(ctx context.Context, tx *sql.Tx) error {
		subagentRows, err := tx.QueryContext(ctx, `
			SELECT id FROM subagent_jobs
			WHERE status IN ('queued', 'running')
			ORDER BY id`)
		if err != nil {
			return classifyError("store.recover", err)
		}
		for subagentRows.Next() {
			var id string
			if err := subagentRows.Scan(&id); err != nil {
				_ = subagentRows.Close()
				return classifyError("store.recover", err)
			}
			interruptedSubagents = append(interruptedSubagents, id)
		}
		if err := subagentRows.Err(); err != nil {
			_ = subagentRows.Close()
			return classifyError("store.recover", err)
		}
		_ = subagentRows.Close()
		if len(interruptedSubagents) > 0 {
			if _, err := tx.ExecContext(ctx, `
				UPDATE subagent_jobs
				SET status = ?, completed_at = ?,
				    result = COALESCE(result, ?)
				WHERE status IN ('queued', 'running')`,
				string(model.SubagentUnknown), now.UTC().Unix(),
				"job interrupted by an unclean shutdown"); err != nil {
				return classifyError("store.recover", err)
			}
		}

		cronRows, err := tx.QueryContext(ctx,
			`SELECT id FROM cron_runs WHERE status = ? ORDER BY id`,
			string(model.CronRunRunning))
		if err != nil {
			return classifyError("store.recover", err)
		}
		for cronRows.Next() {
			var id string
			if err := cronRows.Scan(&id); err != nil {
				_ = cronRows.Close()
				return classifyError("store.recover", err)
			}
			interruptedCron = append(interruptedCron, id)
		}
		if err := cronRows.Err(); err != nil {
			_ = cronRows.Close()
			return classifyError("store.recover", err)
		}
		_ = cronRows.Close()
		if len(interruptedCron) > 0 {
			if _, err := tx.ExecContext(ctx, `
				UPDATE cron_runs
				SET status = ?, ended_at = ?, error = ?
				WHERE status = ?`,
				string(model.CronRunInterrupted), now.UTC().Unix(),
				"run interrupted by an unclean shutdown", string(model.CronRunRunning)); err != nil {
				return classifyError("store.recover", err)
			}
		}

		rows, err := tx.QueryContext(ctx,
			`SELECT key, value FROM state_meta WHERE key GLOB ?`, runningTurnPrefix+"*")
		if err != nil {
			return classifyError("store.recover", err)
		}
		defer func() { _ = rows.Close() }()

		var keys []string
		sessionIDs := make(map[string]struct{})
		for rows.Next() {
			var key, sessionID string
			if err := rows.Scan(&key, &sessionID); err != nil {
				return classifyError("store.recover", err)
			}
			keys = append(keys, key)
			if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
				sessionIDs[sessionID] = struct{}{}
			}
		}
		if err := rows.Err(); err != nil {
			return classifyError("store.recover", err)
		}
		_ = rows.Close()

		conversations := make(map[string]struct{})
		for sessionID := range sessionIDs {
			var conversationID string
			err := tx.QueryRowContext(ctx,
				`SELECT conversation_id FROM sessions WHERE id = ?`, sessionID).
				Scan(&conversationID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return classifyError("store.recover", err)
			}
			conversations[conversationID] = struct{}{}
		}

		for conversationID := range conversations {
			activeRows, err := tx.QueryContext(ctx,
				`SELECT id FROM sessions WHERE conversation_id = ? AND status = ?`,
				conversationID, string(model.SessionActive))
			if err != nil {
				return classifyError("store.recover", err)
			}
			var active []string
			for activeRows.Next() {
				var id string
				if err := activeRows.Scan(&id); err != nil {
					_ = activeRows.Close()
					return classifyError("store.recover", err)
				}
				active = append(active, id)
			}
			if err := activeRows.Err(); err != nil {
				_ = activeRows.Close()
				return classifyError("store.recover", err)
			}
			_ = activeRows.Close()
			if len(active) == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE sessions
				SET status = ?, ended_at = ?, end_reason = ?
				WHERE conversation_id = ? AND status = ?`,
				string(model.SessionInterrupted), now.UTC().Unix(),
				model.SessionEndReasonInterrupted, conversationID,
				string(model.SessionActive)); err != nil {
				return classifyError("store.recover", err)
			}
			interrupted = append(interrupted, active...)
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE approvals
			SET decision = ?, resolved_at = ?
			WHERE decision = '' OR decision = 'pending'`,
			"interrupted", now.UTC().Unix()); err != nil {
			return classifyError("store.recover", err)
		}

		for _, key := range keys {
			if _, err := tx.ExecContext(ctx, `DELETE FROM state_meta WHERE key = ?`, key); err != nil {
				return classifyError("store.recover", err)
			}
		}
		return nil
	})
	if err != nil {
		return recovery, err
	}

	sort.Strings(interrupted)
	recovery.InterruptedSessions = dedupeStrings(interrupted)
	recovery.InterruptedCronRuns = dedupeStrings(interruptedCron)
	recovery.InterruptedSubagentJobs = dedupeStrings(interruptedSubagents)
	return recovery, nil
}

// ReactivateSession reopens a segment that was marked interrupted at startup.
// The runner only appends turns to active sessions; reopening keeps the
// original segment (and its history) instead of starting an empty child.
func (s *Store) ReactivateSession(ctx context.Context, sessionID string) (model.Session, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return model.Session{}, model.NewError(model.CodeInvalidInput, "store.reactivate_session", "session id is empty")
	}
	var updated int64
	err := s.withWriteTx(ctx, "store.reactivate_session", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE sessions SET status = ?, ended_at = NULL, end_reason = NULL
			WHERE id = ? AND status = ?`,
			string(model.SessionActive), sessionID, string(model.SessionInterrupted))
		if err != nil {
			return classifyError("store.reactivate_session", err)
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return classifyError("store.reactivate_session", err)
		}
		return nil
	})
	if err != nil {
		return model.Session{}, err
	}
	if updated == 0 {
		existing, getErr := s.GetSession(ctx, sessionID)
		if getErr != nil {
			return model.Session{}, getErr
		}
		if existing.Status == model.SessionActive {
			return existing, nil
		}
		return model.Session{}, model.NewError(model.CodeConflict, "store.reactivate_session",
			fmt.Sprintf("session %q is not interrupted (status %q)", sessionID, existing.Status))
	}
	return s.GetSession(ctx, sessionID)
}

func dedupeStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	out := values[:1]
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}
