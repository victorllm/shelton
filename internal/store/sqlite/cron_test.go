package sqlite

import (
	"context"
	"reflect"
	"testing"
	"time"

	"shelton/internal/model"
)

func cronTestJob(id, name string, next time.Time) model.CronJob {
	return model.CronJob{
		ID:           id,
		Name:         name,
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1m",
		Prompt:       "task",
		NextRunAt:    next,
		CreatedAt:    testBaseTime,
		UpdatedAt:    testBaseTime,
	}
}

func mustCreateCronJob(t *testing.T, store *Store, job model.CronJob) {
	t.Helper()
	if err := store.CreateCronJob(context.Background(), job); err != nil {
		t.Fatalf("CreateCronJob(%s) error = %v", job.ID, err)
	}
}

func TestCronJobRoundTrip(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	job := cronTestJob("job-1", "nightly", testBaseTime.Add(time.Hour))
	job.Timezone = "UTC"
	job.Skills = []string{"alpha", "beta"}
	job.Workdir = "/tmp/work"
	job.Script = "echo hi"
	job.Prompt = ""
	job.Delivery = &model.CronDelivery{Platform: "telegram", ChatID: "42", ThreadID: "7"}
	job.Paused = true
	job.NextRunAt = time.Time{}
	job.LastRunAt = testBaseTime.Add(-time.Hour)
	job.LastStatus = string(model.CronRunSuccess)
	job.LastError = ""
	mustCreateCronJob(t, store, job)

	loaded, err := store.GetCronJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetCronJob() error = %v", err)
	}
	if !reflect.DeepEqual(loaded.Skills, job.Skills) {
		t.Errorf("skills = %v, want %v", loaded.Skills, job.Skills)
	}
	if loaded.Delivery == nil || !reflect.DeepEqual(*loaded.Delivery, *job.Delivery) {
		t.Errorf("delivery = %+v, want %+v", loaded.Delivery, job.Delivery)
	}
	if loaded.Name != job.Name || loaded.ScheduleKind != job.ScheduleKind || loaded.ScheduleExpr != job.ScheduleExpr {
		t.Errorf("identity fields = %+v", loaded)
	}
	if loaded.Timezone != "UTC" || loaded.Workdir != "/tmp/work" || loaded.Script != "echo hi" || loaded.Prompt != "" {
		t.Errorf("stored fields = %+v", loaded)
	}
	if !loaded.Paused || !loaded.NextRunAt.IsZero() {
		t.Errorf("paused state = paused %v next %v", loaded.Paused, loaded.NextRunAt)
	}
	if !loaded.LastRunAt.Equal(job.LastRunAt) || loaded.LastStatus != job.LastStatus {
		t.Errorf("last result = %v / %q", loaded.LastRunAt, loaded.LastStatus)
	}
	if !loaded.CreatedAt.Equal(testBaseTime) || !loaded.UpdatedAt.Equal(testBaseTime) {
		t.Errorf("timestamps = %v / %v", loaded.CreatedAt, loaded.UpdatedAt)
	}

	byName, err := store.GetCronJobByName(ctx, "  nightly  ")
	if err != nil {
		t.Fatalf("GetCronJobByName() error = %v", err)
	}
	if byName.ID != job.ID {
		t.Errorf("by name = %q, want %q", byName.ID, job.ID)
	}
	if _, err := store.GetCronJob(ctx, "missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("GetCronJob(missing) error = %v", err)
	}
	if _, err := store.GetCronJobByName(ctx, "missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("GetCronJobByName(missing) error = %v", err)
	}
}

func TestCreateCronJobValidationAndUniqueName(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	invalid := cronTestJob("job-1", "one", testBaseTime)
	invalid.Prompt = ""
	if err := store.CreateCronJob(ctx, invalid); !model.IsCode(err, model.CodeInvalidMessage) {
		t.Fatalf("invalid job error = %v, want invalid message", err)
	}

	mustCreateCronJob(t, store, cronTestJob("job-1", "one", testBaseTime))
	duplicate := cronTestJob("job-2", "one", testBaseTime)
	if err := store.CreateCronJob(ctx, duplicate); !model.IsCode(err, model.CodeStore) {
		t.Fatalf("duplicate name error = %v, want store error", err)
	}
	jobs, err := store.ListCronJobs(ctx)
	if err != nil {
		t.Fatalf("ListCronJobs() error = %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != "job-1" {
		t.Fatalf("jobs = %+v", jobs)
	}
}

func TestListDueCronJobs(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("future", "future", testBaseTime.Add(time.Minute)))
	mustCreateCronJob(t, store, cronTestJob("due-late", "due-late", testBaseTime))
	mustCreateCronJob(t, store, cronTestJob("due-early", "due-early", testBaseTime.Add(-time.Minute)))
	paused := cronTestJob("paused", "paused", testBaseTime)
	paused.Paused = true
	mustCreateCronJob(t, store, paused)

	due, err := store.ListDueCronJobs(ctx, testBaseTime, 10)
	if err != nil {
		t.Fatalf("ListDueCronJobs() error = %v", err)
	}
	if len(due) != 2 || due[0].ID != "due-early" || due[1].ID != "due-late" {
		t.Fatalf("due = %+v", due)
	}
	limited, err := store.ListDueCronJobs(ctx, testBaseTime, 1)
	if err != nil {
		t.Fatalf("ListDueCronJobs(limit) error = %v", err)
	}
	if len(limited) != 1 || limited[0].ID != "due-early" {
		t.Fatalf("limited due = %+v", limited)
	}
}

func TestSetCronJobPausedAndNextRun(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("job-1", "one", testBaseTime.Add(time.Hour)))

	updated, err := store.SetCronJobPaused(ctx, "job-1", true, testBaseTime.Add(2*time.Hour), testBaseTime)
	if err != nil {
		t.Fatalf("pause error = %v", err)
	}
	if !updated {
		t.Fatal("pause reported no update")
	}
	job, _ := store.GetCronJob(ctx, "job-1")
	if !job.Paused || !job.NextRunAt.IsZero() {
		t.Fatalf("paused job = %+v", job)
	}

	if _, err := store.SetCronJobPaused(ctx, "job-1", false, testBaseTime.Add(2*time.Hour), testBaseTime); err != nil {
		t.Fatalf("resume error = %v", err)
	}
	job, _ = store.GetCronJob(ctx, "job-1")
	if job.Paused || !job.NextRunAt.Equal(testBaseTime.Add(2*time.Hour)) {
		t.Fatalf("resumed job = %+v", job)
	}

	if _, err := store.SetCronJobNextRun(ctx, "job-1", time.Time{}, testBaseTime); err != nil {
		t.Fatalf("clear next error = %v", err)
	}
	job, _ = store.GetCronJob(ctx, "job-1")
	if !job.NextRunAt.IsZero() || job.Paused {
		t.Fatalf("cleared next job = %+v", job)
	}

	if updated, err := store.SetCronJobPaused(ctx, "job-1", true, time.Time{}, testBaseTime); err != nil || !updated {
		t.Fatalf("second pause = %v, %v", updated, err)
	}
	if _, err := store.SetCronJobPaused(ctx, "missing", true, time.Time{}, testBaseTime); err != nil {
		t.Fatalf("pause missing error = %v", err)
	} else if updated, _ := store.SetCronJobPaused(ctx, "missing", true, time.Time{}, testBaseTime); updated {
		t.Error("pause missing reported an update")
	}
	if _, err := store.SetCronJobPaused(ctx, " ", true, time.Time{}, testBaseTime); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty pause id error = %v", err)
	}
	if _, err := store.SetCronJobNextRun(ctx, " ", time.Time{}, testBaseTime); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty next id error = %v", err)
	}
}

func TestScheduleCronJobNow(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	job := cronTestJob("job-1", "one", testBaseTime.Add(time.Hour))
	job.Paused = true
	job.NextRunAt = time.Time{}
	mustCreateCronJob(t, store, job)

	updated, err := store.ScheduleCronJobNow(ctx, "job-1", testBaseTime)
	if err != nil || !updated {
		t.Fatalf("ScheduleCronJobNow() = %v, %v", updated, err)
	}
	loaded, _ := store.GetCronJob(ctx, "job-1")
	if loaded.Paused || !loaded.NextRunAt.Equal(testBaseTime) {
		t.Fatalf("scheduled job = %+v", loaded)
	}
	if updated, err := store.ScheduleCronJobNow(ctx, "missing", testBaseTime); err != nil || updated {
		t.Errorf("ScheduleCronJobNow(missing) = %v, %v", updated, err)
	}
	if _, err := store.ScheduleCronJobNow(ctx, " ", testBaseTime); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty id error = %v", err)
	}
}

func TestClaimCronRun(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	job := cronTestJob("job-1", "one", testBaseTime)
	mustCreateCronJob(t, store, job)
	next := testBaseTime.Add(time.Minute)
	run := model.CronRun{
		ID: "run-1", JobID: "job-1", StartedAt: testBaseTime, Status: model.CronRunRunning,
	}
	claimed, err := store.ClaimCronRun(ctx, "job-1", testBaseTime, next, run)
	if err != nil || !claimed {
		t.Fatalf("ClaimCronRun() = %v, %v", claimed, err)
	}
	loaded, _ := store.GetCronJob(ctx, "job-1")
	if !loaded.NextRunAt.Equal(next) {
		t.Errorf("next_run_at = %v, want %v", loaded.NextRunAt, next)
	}
	runs, err := store.CronRuns(ctx, "job-1", 10)
	if err != nil {
		t.Fatalf("CronRuns() error = %v", err)
	}
	if len(runs) != 1 || runs[0].Status != model.CronRunRunning || !runs[0].StartedAt.Equal(testBaseTime) {
		t.Fatalf("runs = %+v", runs)
	}

	// The same tick cannot be claimed twice.
	second := model.CronRun{
		ID: "run-2", JobID: "job-1", StartedAt: testBaseTime, Status: model.CronRunRunning,
	}
	if claimed, err := store.ClaimCronRun(ctx, "job-1", testBaseTime, next, second); err != nil || claimed {
		t.Fatalf("stale ClaimCronRun() = %v, %v, want false", claimed, err)
	}
	if claimed, err := store.ClaimCronRun(ctx, "job-1", next, next.Add(time.Minute), second); err != nil || !claimed {
		t.Fatalf("next ClaimCronRun() = %v, %v", claimed, err)
	}
	if runs, _ := store.CronRuns(ctx, "job-1", 10); len(runs) != 2 {
		t.Errorf("runs after second claim = %+v", runs)
	}

	paused := cronTestJob("paused", "paused", testBaseTime)
	paused.Paused = true
	mustCreateCronJob(t, store, paused)
	pausedRun := model.CronRun{ID: "run-p", JobID: "paused", StartedAt: testBaseTime, Status: model.CronRunRunning}
	if claimed, err := store.ClaimCronRun(ctx, "paused", testBaseTime, next, pausedRun); err != nil || claimed {
		t.Errorf("paused claim = %v, %v, want false", claimed, err)
	}

	if _, err := store.ClaimCronRun(ctx, "job-1", time.Time{}, next, second); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("zero expected error = %v", err)
	}
	mismatched := model.CronRun{ID: "run-3", JobID: "other", StartedAt: testBaseTime, Status: model.CronRunRunning}
	if _, err := store.ClaimCronRun(ctx, "job-1", next, next, mismatched); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("mismatched job error = %v", err)
	}
	badStatus := model.CronRun{ID: "run-4", JobID: "job-1", StartedAt: testBaseTime, Status: "bogus"}
	if _, err := store.ClaimCronRun(ctx, "job-1", next, next, badStatus); !model.IsCode(err, model.CodeInvalidMessage) {
		t.Errorf("bad status error = %v", err)
	}
}

func TestFinishCronRunAndSetResult(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("job-1", "one", testBaseTime))
	run := model.CronRun{ID: "run-1", JobID: "job-1", StartedAt: testBaseTime, Status: model.CronRunRunning}
	if claimed, err := store.ClaimCronRun(ctx, "job-1", testBaseTime, testBaseTime.Add(time.Minute), run); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	ended := testBaseTime.Add(30 * time.Second)
	updated, err := store.FinishCronRun(ctx, "run-1", model.CronRunSuccess, "output", "", "sess-1", ended)
	if err != nil || !updated {
		t.Fatalf("FinishCronRun() = %v, %v", updated, err)
	}
	runs, _ := store.CronRuns(ctx, "job-1", 10)
	if len(runs) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	if runs[0].Status != model.CronRunSuccess || runs[0].Output != "output" ||
		runs[0].SessionID != "sess-1" || runs[0].EndedAt == nil || !runs[0].EndedAt.Equal(ended) {
		t.Fatalf("finished run = %+v", runs[0])
	}
	if updated, err := store.FinishCronRun(ctx, "run-1", model.CronRunError, "", "again", "", ended); err != nil || updated {
		t.Errorf("second FinishCronRun() = %v, %v, want false", updated, err)
	}
	if _, err := store.FinishCronRun(ctx, "run-1", model.CronRunRunning, "", "", "", ended); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("running finish error = %v", err)
	}
	if updated, err := store.FinishCronRun(ctx, "missing", model.CronRunSuccess, "", "", "", ended); err != nil || updated {
		t.Errorf("missing finish = %v, %v", updated, err)
	}

	if updated, err := store.SetCronJobResult(ctx, "job-1", testBaseTime, string(model.CronRunSuccess), "", ended); err != nil || !updated {
		t.Fatalf("SetCronJobResult() = %v, %v", updated, err)
	}
	loaded, _ := store.GetCronJob(ctx, "job-1")
	if loaded.LastStatus != string(model.CronRunSuccess) || !loaded.LastRunAt.Equal(testBaseTime) {
		t.Errorf("last result = %+v", loaded)
	}
	if updated, err := store.SetCronJobResult(ctx, "missing", testBaseTime, "success", "", ended); err != nil || updated {
		t.Errorf("missing result = %v, %v", updated, err)
	}
}

func TestRecoverableCronRuns(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("job-1", "one", testBaseTime))

	claim := func(runID string, expectedNext, next time.Time) {
		t.Helper()
		run := model.CronRun{
			ID: runID, JobID: "job-1", StartedAt: expectedNext, Status: model.CronRunRunning,
		}
		claimed, err := store.ClaimCronRun(ctx, "job-1", expectedNext, next, run)
		if err != nil || !claimed {
			t.Fatalf("claim %s = %v, %v", runID, claimed, err)
		}
	}
	finish := func(runID string, status model.CronRunStatus, ended time.Time) {
		t.Helper()
		updated, err := store.FinishCronRun(ctx, runID, status, "output", "", "sess-1", ended)
		if err != nil || !updated {
			t.Fatalf("finish %s = %v, %v", runID, updated, err)
		}
	}

	claim("run-1", testBaseTime, testBaseTime.Add(time.Minute))
	finish("run-1", model.CronRunSuccess, testBaseTime.Add(10*time.Second))
	claim("run-2", testBaseTime.Add(time.Minute), testBaseTime.Add(2*time.Minute))
	finish("run-2", model.CronRunError, testBaseTime.Add(70*time.Second))
	claim("run-3", testBaseTime.Add(2*time.Minute), testBaseTime.Add(3*time.Minute))
	finish("run-3", model.CronRunTimeout, testBaseTime.Add(130*time.Second))
	claim("run-4", testBaseTime.Add(3*time.Minute), testBaseTime.Add(4*time.Minute))
	claim("run-5", testBaseTime.Add(4*time.Minute), testBaseTime.Add(5*time.Minute))
	finish("run-5", model.CronRunSuccess, testBaseTime.Add(-time.Hour))
	claim("run-6", testBaseTime.Add(5*time.Minute), testBaseTime.Add(6*time.Minute))
	finish("run-6", model.CronRunSkippedOverlap, testBaseTime.Add(6*time.Minute))

	runs, err := store.RecoverableCronRuns(ctx, testBaseTime, 10)
	if err != nil {
		t.Fatalf("RecoverableCronRuns() error = %v", err)
	}
	want := []string{"run-3", "run-2", "run-1"}
	if len(runs) != len(want) {
		t.Fatalf("runs = %+v, want %v", runs, want)
	}
	for i, id := range want {
		if runs[i].ID != id {
			t.Errorf("runs[%d] = %q, want %q", i, runs[i].ID, id)
		}
	}

	limited, err := store.RecoverableCronRuns(ctx, testBaseTime, 2)
	if err != nil || len(limited) != 2 || limited[0].ID != "run-3" || limited[1].ID != "run-2" {
		t.Fatalf("limited runs = %+v, %v", limited, err)
	}

	windowed, err := store.RecoverableCronRuns(ctx, testBaseTime.Add(70*time.Second), 10)
	if err != nil || len(windowed) != 2 || windowed[0].ID != "run-3" || windowed[1].ID != "run-2" {
		t.Fatalf("windowed runs = %+v, %v", windowed, err)
	}

	none, err := store.RecoverableCronRuns(ctx, testBaseTime.Add(time.Hour), 10)
	if err != nil || len(none) != 0 {
		t.Fatalf("future window runs = %+v, %v", none, err)
	}
}

func TestPruneCronRunsKeepsRunningAndLatestResult(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("job-1", "one", testBaseTime))
	mustCreateCronJob(t, store, cronTestJob("job-2", "two", testBaseTime))

	claim := func(jobID, runID string, expectedNext, next, started time.Time, status model.CronRunStatus) {
		t.Helper()
		run := model.CronRun{ID: runID, JobID: jobID, StartedAt: started, Status: status}
		claimed, err := store.ClaimCronRun(ctx, jobID, expectedNext, next, run)
		if err != nil || !claimed {
			t.Fatalf("claim %s = %v, %v", runID, claimed, err)
		}
	}
	finish := func(runID string, status model.CronRunStatus, ended time.Time) {
		t.Helper()
		updated, err := store.FinishCronRun(ctx, runID, status, "out", "", "sess", ended)
		if err != nil || !updated {
			t.Fatalf("finish %s = %v, %v", runID, updated, err)
		}
	}

	// job-1: two old terminal runs, one old running run, and a recent result.
	claim("job-1", "run-4", testBaseTime, testBaseTime.Add(time.Minute),
		testBaseTime.AddDate(0, 0, -1), model.CronRunRunning)
	claim("job-1", "run-2", testBaseTime.Add(time.Minute), testBaseTime.Add(2*time.Minute),
		testBaseTime.AddDate(0, 0, -9), model.CronRunRunning)
	claim("job-1", "run-1", testBaseTime.Add(2*time.Minute), testBaseTime.Add(3*time.Minute),
		testBaseTime.AddDate(0, 0, -10), model.CronRunRunning)
	claim("job-1", "run-3", testBaseTime.Add(3*time.Minute), testBaseTime.Add(4*time.Minute),
		testBaseTime.AddDate(0, 0, -11), model.CronRunRunning)
	finish("run-4", model.CronRunSuccess, testBaseTime.AddDate(0, 0, -1))
	finish("run-2", model.CronRunSuccess, testBaseTime.AddDate(0, 0, -9))
	finish("run-1", model.CronRunSuccess, testBaseTime.AddDate(0, 0, -10))

	// job-2: a missed tick without ended_at is older than the kept latest
	// result, so only the missed tick is eligible.
	claim("job-2", "run-6", testBaseTime, testBaseTime.Add(time.Minute),
		testBaseTime.AddDate(0, 0, -9), model.CronRunMissed)
	claim("job-2", "run-5", testBaseTime.Add(time.Minute), testBaseTime.Add(2*time.Minute),
		testBaseTime.AddDate(0, 0, -8), model.CronRunRunning)
	finish("run-5", model.CronRunSuccess, testBaseTime.AddDate(0, 0, -8))

	cutoff := testBaseTime.AddDate(0, 0, -5)
	total := 0
	for {
		deleted, err := store.PruneCronRuns(ctx, cutoff, 1)
		if err != nil {
			t.Fatalf("PruneCronRuns() error = %v", err)
		}
		total += deleted
		if deleted == 0 {
			break
		}
	}
	if total != 3 {
		t.Fatalf("pruned %d runs, want 3", total)
	}

	runs, err := store.CronRuns(ctx, "job-1", 10)
	if err != nil {
		t.Fatalf("CronRuns(job-1) error = %v", err)
	}
	if len(runs) != 2 || runs[0].ID != "run-4" || runs[1].ID != "run-3" {
		t.Fatalf("job-1 runs = %+v, want run-4 and running run-3", runs)
	}
	runs, err = store.CronRuns(ctx, "job-2", 10)
	if err != nil {
		t.Fatalf("CronRuns(job-2) error = %v", err)
	}
	if len(runs) != 1 || runs[0].ID != "run-5" {
		t.Fatalf("job-2 runs = %+v, want latest result run-5", runs)
	}
	if _, err := store.GetCronJob(ctx, "job-1"); err != nil {
		t.Fatalf("cron job was removed: %v", err)
	}

	if _, err := store.PruneCronRuns(ctx, time.Time{}, 10); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("zero cutoff error = %v, want invalid input", err)
	}
}

func TestDeleteCronJobRetainsRuns(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("job-1", "one", testBaseTime))
	run := model.CronRun{ID: "run-1", JobID: "job-1", StartedAt: testBaseTime, Status: model.CronRunRunning}
	if claimed, err := store.ClaimCronRun(ctx, "job-1", testBaseTime, time.Time{}, run); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}

	deleted, err := store.DeleteCronJob(ctx, "job-1")
	if err != nil || !deleted {
		t.Fatalf("DeleteCronJob() = %v, %v", deleted, err)
	}
	if _, err := store.GetCronJob(ctx, "job-1"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("GetCronJob after delete error = %v", err)
	}
	runs, err := store.CronRuns(ctx, "job-1", 10)
	if err != nil {
		t.Fatalf("CronRuns after delete error = %v", err)
	}
	if len(runs) != 1 || runs[0].ID != "run-1" {
		t.Errorf("retained runs = %+v", runs)
	}
	if deleted, err := store.DeleteCronJob(ctx, "job-1"); err != nil || deleted {
		t.Errorf("second DeleteCronJob() = %v, %v", deleted, err)
	}
}

func TestCronRunsOrderingAndLimit(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("job-1", "one", testBaseTime))
	first := model.CronRun{ID: "run-1", JobID: "job-1", StartedAt: testBaseTime, Status: model.CronRunRunning}
	if claimed, err := store.ClaimCronRun(ctx, "job-1", testBaseTime, testBaseTime.Add(time.Minute), first); err != nil || !claimed {
		t.Fatalf("first claim = %v, %v", claimed, err)
	}
	if _, err := store.FinishCronRun(ctx, "run-1", model.CronRunSuccess, "one", "", "", testBaseTime.Add(time.Second)); err != nil {
		t.Fatalf("finish first = %v", err)
	}
	second := model.CronRun{ID: "run-2", JobID: "job-1", StartedAt: testBaseTime.Add(time.Minute), Status: model.CronRunRunning}
	if claimed, err := store.ClaimCronRun(ctx, "job-1", testBaseTime.Add(time.Minute), testBaseTime.Add(2*time.Minute), second); err != nil || !claimed {
		t.Fatalf("second claim = %v, %v", claimed, err)
	}

	runs, err := store.CronRuns(ctx, "job-1", 1)
	if err != nil {
		t.Fatalf("CronRuns(limit 1) error = %v", err)
	}
	if len(runs) != 1 || runs[0].ID != "run-2" {
		t.Fatalf("newest run = %+v", runs)
	}
	runs, _ = store.CronRuns(ctx, "job-1", 10)
	if len(runs) != 2 || runs[0].ID != "run-2" || runs[1].ID != "run-1" {
		t.Fatalf("ordered runs = %+v", runs)
	}
}

func TestCronJSONCorruption(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateCronJob(t, store, cronTestJob("job-1", "one", testBaseTime))
	for _, column := range []string{"skills", "delivery"} {
		if _, err := store.db.ExecContext(ctx,
			`UPDATE cron_jobs SET `+column+` = 'not-json' WHERE id = 'job-1'`); err != nil {
			t.Fatalf("corrupt %s: %v", column, err)
		}
		if _, err := store.GetCronJob(ctx, "job-1"); !model.IsCode(err, model.CodeStore) {
			t.Errorf("GetCronJob with corrupt %s error = %v, want store", column, err)
		}
	}
}
