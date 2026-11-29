package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"shelton/internal/model"
)

func stateMetaValue(t *testing.T, store *Store, key string) (string, bool) {
	t.Helper()
	var value string
	err := store.db.QueryRowContext(context.Background(),
		`SELECT value FROM state_meta WHERE key = ?`, key).Scan(&value)
	if err != nil {
		return "", false
	}
	return value, true
}

func TestMarkAndClearTurnRunning(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	if err := store.MarkTurnRunning(ctx, "turn-1", "sess-1"); err != nil {
		t.Fatalf("MarkTurnRunning() error = %v", err)
	}
	value, ok := stateMetaValue(t, store, runningTurnPrefix+"turn-1")
	if !ok || value != "sess-1" {
		t.Fatalf("marker = %q, present %v; want sess-1", value, ok)
	}

	// Overwriting the same turn is idempotent (the runner emits started once,
	// but a retry after a failed turn.finished write must not fail).
	if err := store.MarkTurnRunning(ctx, "turn-1", "sess-1"); err != nil {
		t.Fatalf("MarkTurnRunning() repeat error = %v", err)
	}

	if err := store.ClearTurnRunning(ctx, "turn-1"); err != nil {
		t.Fatalf("ClearTurnRunning() error = %v", err)
	}
	if _, ok := stateMetaValue(t, store, runningTurnPrefix+"turn-1"); ok {
		t.Fatal("marker still present after clear")
	}
	if err := store.ClearTurnRunning(ctx, "turn-1"); err != nil {
		t.Fatalf("ClearTurnRunning() missing marker error = %v", err)
	}

	if err := store.MarkTurnRunning(ctx, " ", "sess-1"); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty turn id = %v, want invalid input", err)
	}
	if err := store.MarkTurnRunning(ctx, "turn-1", " "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty session id = %v, want invalid input", err)
	}
	if err := store.ClearTurnRunning(ctx, " "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty clear turn id = %v, want invalid input", err)
	}
}

func TestRecoverMarksInterruptedAndReactivates(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	history := mustAppendMessages(t, store, "sess-1",
		model.UserMessage("hello"),
		model.AssistantMessage("hi"),
	)
	if err := store.MarkTurnRunning(ctx, "turn-1", "sess-1"); err != nil {
		t.Fatalf("MarkTurnRunning() error = %v", err)
	}

	now := testBaseTime.Add(2 * time.Hour)
	recovery, err := store.Recover(ctx, now)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if !reflect.DeepEqual(recovery.InterruptedSessions, []string{"sess-1"}) {
		t.Fatalf("interrupted = %v, want [sess-1]", recovery.InterruptedSessions)
	}
	if _, ok := stateMetaValue(t, store, runningTurnPrefix+"turn-1"); ok {
		t.Fatal("recovery left the turn marker behind")
	}

	session, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if session.Status != model.SessionInterrupted {
		t.Errorf("status = %q, want interrupted", session.Status)
	}
	if session.EndReason != model.SessionEndReasonInterrupted {
		t.Errorf("end reason = %q, want %q", session.EndReason, model.SessionEndReasonInterrupted)
	}
	if session.EndedAt == nil || !session.EndedAt.Equal(now) {
		t.Errorf("ended_at = %v, want %v", session.EndedAt, now)
	}

	// A second startup must not touch an already interrupted segment.
	second, err := store.Recover(ctx, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("second Recover() error = %v", err)
	}
	if len(second.InterruptedSessions) != 0 {
		t.Errorf("second recovery interrupted = %v, want none", second.InterruptedSessions)
	}
	session, err = store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("GetSession() after second recovery error = %v", err)
	}
	if session.Status != model.SessionInterrupted {
		t.Errorf("second recovery changed status to %q", session.Status)
	}

	// History written before the crash is still readable.
	messages, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != len(history) || messages[0].Text() != "hello" {
		t.Fatalf("history after recovery = %#v", messages)
	}

	reactivated, err := store.ReactivateSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("ReactivateSession() error = %v", err)
	}
	if reactivated.ID != "sess-1" || reactivated.Status != model.SessionActive {
		t.Errorf("reactivated = id %q status %q", reactivated.ID, reactivated.Status)
	}
	if reactivated.EndedAt != nil || reactivated.EndReason != "" {
		t.Errorf("reactivated ended_at %v end_reason %q, want cleared", reactivated.EndedAt, reactivated.EndReason)
	}
	// Reopening an already active session is idempotent.
	again, err := store.ReactivateSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("ReactivateSession() active error = %v", err)
	}
	if again.ID != "sess-1" || again.Status != model.SessionActive {
		t.Errorf("second reactivate = id %q status %q", again.ID, again.Status)
	}
	messages, err = store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("Messages() after reactivation error = %v", err)
	}
	if len(messages) != len(history) {
		t.Errorf("reactivation changed history length %d -> %d", len(history), len(messages))
	}
}

func TestRecoverFollowsCompressedSegment(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	tail := mustAppendMessages(t, store, "sess-1",
		model.UserMessage("recent goal"),
		model.AssistantMessage("recent reply"),
	)

	// The turn starts in the parent, then compaction replaces it mid-turn.
	if err := store.MarkTurnRunning(ctx, "turn-1", "sess-1"); err != nil {
		t.Fatalf("MarkTurnRunning() error = %v", err)
	}
	if _, err := store.CompactSession(ctx, "sess-1", compressedChild("sess-1"), tail); err != nil {
		t.Fatalf("CompactSession() error = %v", err)
	}

	recovery, err := store.Recover(ctx, testBaseTime.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if !reflect.DeepEqual(recovery.InterruptedSessions, []string{"sess-2"}) {
		t.Fatalf("interrupted = %v, want [sess-2]", recovery.InterruptedSessions)
	}
	parent, err := store.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("GetSession(parent) error = %v", err)
	}
	if parent.Status != model.SessionEnded || parent.EndReason != model.SessionEndReasonCompressed {
		t.Errorf("parent status = %q reason = %q, want ended/compressed", parent.Status, parent.EndReason)
	}
	child, err := store.GetSession(ctx, "sess-2")
	if err != nil {
		t.Fatalf("GetSession(child) error = %v", err)
	}
	if child.Status != model.SessionInterrupted {
		t.Errorf("child status = %q, want interrupted", child.Status)
	}
}

func TestRecoverMarksInterruptedCronRuns(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("job-1", "nightly", testBaseTime))
	finished := model.CronRun{ID: "run-done", JobID: "job-1", StartedAt: testBaseTime, Status: model.CronRunRunning}
	if claimed, err := store.ClaimCronRun(ctx, "job-1", testBaseTime, testBaseTime.Add(time.Minute), finished); err != nil || !claimed {
		t.Fatalf("ClaimCronRun(finished) = %v, %v", claimed, err)
	}
	running := model.CronRun{ID: "run-running", JobID: "job-1", StartedAt: testBaseTime.Add(time.Minute), Status: model.CronRunRunning}
	if claimed, err := store.ClaimCronRun(ctx, "job-1", testBaseTime.Add(time.Minute), testBaseTime.Add(2*time.Minute), running); err != nil || !claimed {
		t.Fatalf("ClaimCronRun(running) = %v, %v", claimed, err)
	}
	if _, err := store.FinishCronRun(ctx, "run-done", model.CronRunSuccess, "ok", "", "", testBaseTime); err != nil {
		t.Fatalf("FinishCronRun() error = %v", err)
	}

	now := testBaseTime.Add(2 * time.Hour)
	recovery, err := store.Recover(ctx, now)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if !reflect.DeepEqual(recovery.InterruptedCronRuns, []string{"run-running"}) {
		t.Fatalf("interrupted cron runs = %v, want [run-running]", recovery.InterruptedCronRuns)
	}
	runs, err := store.CronRuns(ctx, "job-1", 10)
	if err != nil {
		t.Fatalf("CronRuns() error = %v", err)
	}
	statusByID := make(map[string]model.CronRun, len(runs))
	for _, run := range runs {
		statusByID[run.ID] = run
	}
	interrupted := statusByID["run-running"]
	if interrupted.Status != model.CronRunInterrupted {
		t.Errorf("running run status = %q, want interrupted", interrupted.Status)
	}
	if interrupted.EndedAt == nil || !interrupted.EndedAt.Equal(now) {
		t.Errorf("interrupted ended_at = %v, want %v", interrupted.EndedAt, now)
	}
	if interrupted.Error != "run interrupted by an unclean shutdown" {
		t.Errorf("interrupted error = %q", interrupted.Error)
	}
	if done := statusByID["run-done"]; done.Status != model.CronRunSuccess || done.Output != "ok" {
		t.Errorf("finished run changed to %+v", done)
	}

	second, err := store.Recover(ctx, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("second Recover() error = %v", err)
	}
	if len(second.InterruptedCronRuns) != 0 {
		t.Errorf("second recovery interrupted = %v, want none", second.InterruptedCronRuns)
	}
}

func TestRecoverClearsMarkersForMissingSessions(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.MarkTurnRunning(ctx, "turn-1", "missing"); err != nil {
		t.Fatalf("MarkTurnRunning() error = %v", err)
	}
	recovery, err := store.Recover(ctx, testBaseTime)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if len(recovery.InterruptedSessions) != 0 {
		t.Errorf("interrupted = %v, want none", recovery.InterruptedSessions)
	}
	if _, ok := stateMetaValue(t, store, runningTurnPrefix+"turn-1"); ok {
		t.Fatal("marker for a missing session was not cleared")
	}
}

func TestReactivateRejectsEndedSession(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	tail := mustAppendMessages(t, store, "sess-1", model.UserMessage("recent goal"))
	if _, err := store.CompactSession(ctx, "sess-1", compressedChild("sess-1"), tail); err != nil {
		t.Fatalf("CompactSession() error = %v", err)
	}
	if _, err := store.ReactivateSession(ctx, "sess-1"); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("reactivate ended = %v, want conflict", err)
	}
	if _, err := store.ReactivateSession(ctx, "missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("reactivate missing = %v, want not found", err)
	}
	if _, err := store.ReactivateSession(ctx, " "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("reactivate empty = %v, want invalid input", err)
	}
}

func TestCheckpointTruncatesWALAndCloseLeavesNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	ctx := context.Background()
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	if err := store.MarkTurnRunning(ctx, "turn-1", "sess-1"); err != nil {
		t.Fatalf("MarkTurnRunning() error = %v", err)
	}
	if err := store.Checkpoint(ctx); err != nil {
		t.Fatalf("Checkpoint() error = %v", err)
	}
	if size := fileSize(t, path+"-wal"); size != 0 {
		t.Errorf("WAL size after checkpoint = %d, want 0", size)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if size := fileSize(t, path+"-wal"); size != 0 {
		t.Errorf("WAL size after close = %d, want 0", size)
	}
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Size()
}
