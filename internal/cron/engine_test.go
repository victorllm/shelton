package cron

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

// fakeEngineStore is an in-memory EngineStore. It mimics the atomic claim
// contract: a run is inserted only when expectedNext still matches.
type fakeEngineStore struct {
	mu       sync.Mutex
	jobs     map[string]model.CronJob
	order    []string
	runs     map[string]model.CronRun
	runOrder []string
}

func newFakeEngineStore() *fakeEngineStore {
	return &fakeEngineStore{
		jobs: make(map[string]model.CronJob),
		runs: make(map[string]model.CronRun),
	}
}

func (f *fakeEngineStore) addJob(job model.CronJob) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.jobs[job.ID]; !exists {
		f.order = append(f.order, job.ID)
	}
	f.jobs[job.ID] = job
}

func (f *fakeEngineStore) snapshotJob(id string) model.CronJob {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.jobs[id]
}

func (f *fakeEngineStore) runsFor(jobID string) []model.CronRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	var runs []model.CronRun
	for _, id := range f.runOrder {
		run := f.runs[id]
		if run.JobID == jobID {
			runs = append(runs, cloneRun(run))
		}
	}
	return runs
}

func cloneRun(run model.CronRun) model.CronRun {
	if run.EndedAt != nil {
		ended := *run.EndedAt
		run.EndedAt = &ended
	}
	return run
}

func (f *fakeEngineStore) ListCronJobs(context.Context) ([]model.CronJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	jobs := make([]model.CronJob, 0, len(f.order))
	for _, id := range f.order {
		jobs = append(jobs, f.jobs[id])
	}
	return jobs, nil
}

func (f *fakeEngineStore) ListDueCronJobs(_ context.Context, now time.Time, limit int) ([]model.CronJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var due []model.CronJob
	for _, id := range f.order {
		job := f.jobs[id]
		if job.Paused || job.NextRunAt.IsZero() || job.NextRunAt.After(now) {
			continue
		}
		due = append(due, job)
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].NextRunAt.Equal(due[j].NextRunAt) {
			return due[i].NextRunAt.Before(due[j].NextRunAt)
		}
		return due[i].ID < due[j].ID
	})
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	return due, nil
}

func (f *fakeEngineStore) SetCronJobNextRun(_ context.Context, id string, next time.Time, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job, ok := f.jobs[id]
	if !ok {
		return false, nil
	}
	job.NextRunAt = next
	job.UpdatedAt = now
	f.jobs[id] = job
	return true, nil
}

func (f *fakeEngineStore) ClaimCronRun(_ context.Context, jobID string, expectedNext, next time.Time, run model.CronRun) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job, ok := f.jobs[jobID]
	if !ok || job.Paused || !job.NextRunAt.Equal(expectedNext) {
		return false, nil
	}
	job.NextRunAt = next
	f.jobs[jobID] = job
	f.runs[run.ID] = cloneRun(run)
	f.runOrder = append(f.runOrder, run.ID)
	return true, nil
}

func (f *fakeEngineStore) FinishCronRun(_ context.Context, runID string, status model.CronRunStatus, output, runErr, sessionID string, endedAt time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, ok := f.runs[runID]
	if !ok || run.Status != model.CronRunRunning {
		return false, nil
	}
	run.Status = status
	run.Output = output
	run.Error = runErr
	run.SessionID = sessionID
	ended := endedAt
	run.EndedAt = &ended
	f.runs[runID] = run
	return true, nil
}

func (f *fakeEngineStore) SetCronJobResult(_ context.Context, jobID string, lastRunAt time.Time, status string, lastError string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job, ok := f.jobs[jobID]
	if !ok {
		return false, nil
	}
	job.LastRunAt = lastRunAt
	job.LastStatus = status
	job.LastError = lastError
	job.UpdatedAt = now
	f.jobs[jobID] = job
	return true, nil
}

type recordingExecutor struct {
	mu      sync.Mutex
	calls   []model.CronJob
	started chan model.CronJob
	release <-chan struct{}
	run     func(context.Context, model.CronJob, string) (Execution, error)
}

func (r *recordingExecutor) Execute(ctx context.Context, job model.CronJob, runID string) (Execution, error) {
	r.mu.Lock()
	r.calls = append(r.calls, job)
	r.mu.Unlock()
	if r.started != nil {
		select {
		case r.started <- job:
		default:
		}
	}
	if r.release != nil {
		select {
		case <-r.release:
		case <-ctx.Done():
			return Execution{}, ctx.Err()
		}
	}
	if r.run != nil {
		return r.run(ctx, job, runID)
	}
	return Execution{SessionID: "sess-" + runID, Output: "done"}, nil
}

func (r *recordingExecutor) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

type deliveryCall struct {
	platform string
	chatID   string
	threadID string
	text     string
}

type recordingDeliverer struct {
	mu    sync.Mutex
	calls []deliveryCall
	err   error
}

func (d *recordingDeliverer) Deliver(_ context.Context, platform, chatID, threadID, text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, deliveryCall{platform: platform, chatID: chatID, threadID: threadID, text: text})
	return d.err
}

func (d *recordingDeliverer) snapshot() []deliveryCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]deliveryCall(nil), d.calls...)
}

var engineTestBase = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// testClock lets a test advance scheduler time while executions hold the
// clock without racing the race detector.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Set(value time.Time) {
	c.mu.Lock()
	c.now = value
	c.mu.Unlock()
}

func newEngineForTest(t *testing.T, store EngineStore, executor Executor, options ...func(*EngineOptions)) *Engine {
	t.Helper()
	opts := EngineOptions{
		Store:       store,
		Executor:    executor,
		MaxParallel: 2,
		Timeout:     time.Minute,
		Grace:       time.Hour,
		Tick:        time.Second,
		Now:         func() time.Time { return engineTestBase },
	}
	for _, option := range options {
		option(&opts)
	}
	engine, err := NewEngine(opts)
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}
	return engine
}

func dueJob(id string, next time.Time) model.CronJob {
	return model.CronJob{
		ID:           id,
		Name:         id,
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1m",
		Prompt:       "task",
		NextRunAt:    next,
		CreatedAt:    engineTestBase,
		UpdatedAt:    engineTestBase,
	}
}

func waitInflight(t *testing.T, engine *Engine) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		engine.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cron executions")
	}
}

func waitStarted(t *testing.T, started <-chan model.CronJob) model.CronJob {
	t.Helper()
	select {
	case job := <-started:
		return job
	case <-time.After(2 * time.Second):
		t.Fatal("cron run did not start")
		return model.CronJob{}
	}
}

func TestEngineRunsDueJob(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	job := dueJob("job-1", engineTestBase)
	store.addJob(job)
	executor := &recordingExecutor{}
	engine := newEngineForTest(t, store, executor)

	engine.tick(context.Background())
	waitInflight(t, engine)

	if calls := executor.callCount(); calls != 1 {
		t.Fatalf("executor calls = %d, want 1", calls)
	}
	runs := store.runsFor(job.ID)
	if len(runs) != 1 {
		t.Fatalf("runs = %v, want one", runs)
	}
	run := runs[0]
	if run.Status != model.CronRunSuccess || run.Output != "done" || !strings.HasPrefix(run.SessionID, "sess-") {
		t.Fatalf("run = %+v, want successful output", run)
	}
	if run.EndedAt == nil || !run.EndedAt.Equal(engineTestBase) {
		t.Errorf("run ended_at = %v, want %v", run.EndedAt, engineTestBase)
	}

	updated := store.snapshotJob(job.ID)
	if want := engineTestBase.Add(time.Minute); !updated.NextRunAt.Equal(want) {
		t.Errorf("next_run_at = %v, want %v", updated.NextRunAt, want)
	}
	if updated.LastStatus != string(model.CronRunSuccess) || !updated.LastRunAt.Equal(engineTestBase) {
		t.Errorf("last result = %q at %v", updated.LastStatus, updated.LastRunAt)
	}
}

func TestEngineZeroGraceToleratesTickJitter(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	store.addJob(dueJob("job-1", engineTestBase.Add(-time.Second)))
	executor := &recordingExecutor{}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.Grace = 0
	})

	engine.tick(context.Background())
	waitInflight(t, engine)

	if calls := executor.callCount(); calls != 1 {
		t.Fatalf("executor calls = %d, want one on-time run", calls)
	}
	runs := store.runsFor("job-1")
	if len(runs) != 1 || runs[0].Status != model.CronRunSuccess {
		t.Fatalf("runs = %+v, want success", runs)
	}
}

func TestEngineMissedOutsideGrace(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	job := dueJob("job-1", engineTestBase.Add(-2*time.Hour))
	store.addJob(job)
	executor := &recordingExecutor{}
	engine := newEngineForTest(t, store, executor)

	engine.tick(context.Background())

	if calls := executor.callCount(); calls != 0 {
		t.Fatalf("executor calls = %d, want none for a missed run", calls)
	}
	runs := store.runsFor(job.ID)
	if len(runs) != 1 {
		t.Fatalf("runs = %v, want one missed record", runs)
	}
	if runs[0].Status != model.CronRunMissed || !runs[0].StartedAt.Equal(job.NextRunAt) {
		t.Fatalf("missed run = %+v", runs[0])
	}
	if !strings.Contains(runs[0].Error, "outside the") {
		t.Errorf("missed error = %q", runs[0].Error)
	}
	if got := store.snapshotJob(job.ID).NextRunAt; !got.Equal(engineTestBase.Add(time.Minute)) {
		t.Errorf("next_run_at = %v, want one following occurrence", got)
	}
}

func TestEngineCatchesUpWithinGraceOnce(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	store.addJob(dueJob("job-1", engineTestBase.Add(-5*time.Minute)))
	executor := &recordingExecutor{}
	engine := newEngineForTest(t, store, executor)

	engine.tick(context.Background())
	waitInflight(t, engine)

	if calls := executor.callCount(); calls != 1 {
		t.Fatalf("executor calls = %d, want one catch-up", calls)
	}
	runs := store.runsFor("job-1")
	if len(runs) != 1 || runs[0].Status != model.CronRunSuccess {
		t.Fatalf("runs = %+v, want one success", runs)
	}
}

func TestEngineSkipsOverlap(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	job := dueJob("job-1", engineTestBase)
	store.addJob(job)
	release := make(chan struct{})
	started := make(chan model.CronJob, 4)
	executor := &recordingExecutor{release: release, started: started}
	clock := &testClock{now: engineTestBase}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.Now = clock.Now
	})

	engine.tick(context.Background())
	waitStarted(t, started)

	clock.Set(engineTestBase.Add(61 * time.Second))
	engine.tick(context.Background())

	if calls := executor.callCount(); calls != 1 {
		t.Fatalf("executor calls = %d, want the overlapping tick skipped", calls)
	}
	runs := store.runsFor(job.ID)
	if len(runs) != 2 {
		t.Fatalf("runs = %+v, want running + skipped_overlap", runs)
	}
	if runs[0].Status != model.CronRunRunning {
		t.Errorf("first run status = %q, want running", runs[0].Status)
	}
	overlap := runs[1]
	if overlap.Status != model.CronRunSkippedOverlap || !strings.Contains(overlap.Error, "still active") {
		t.Fatalf("overlap run = %+v", overlap)
	}
	if want := engineTestBase.Add(2*time.Minute + time.Second); !store.snapshotJob(job.ID).NextRunAt.Equal(want) {
		t.Errorf("next_run_at = %v, want %v", store.snapshotJob(job.ID).NextRunAt, want)
	}

	close(release)
	waitInflight(t, engine)
	runs = store.runsFor(job.ID)
	if runs[0].Status != model.CronRunSuccess {
		t.Errorf("first run final status = %q, want success", runs[0].Status)
	}
}

func TestEngineGlobalParallelLimit(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	store.addJob(dueJob("job-a", engineTestBase))
	store.addJob(dueJob("job-b", engineTestBase))
	release := make(chan struct{})
	started := make(chan model.CronJob, 4)
	executor := &recordingExecutor{release: release, started: started}
	clock := &testClock{now: engineTestBase}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.MaxParallel = 1
		options.Now = clock.Now
	})

	engine.tick(context.Background())
	first := waitStarted(t, started)
	if first.ID != "job-a" {
		t.Fatalf("first job = %q, want job-a", first.ID)
	}
	if calls := executor.callCount(); calls != 1 {
		t.Fatalf("executor calls = %d, want global limit to defer job-b", calls)
	}

	close(release)
	waitInflight(t, engine)
	clock.Set(engineTestBase.Add(time.Second))
	engine.tick(context.Background())
	if second := waitStarted(t, started); second.ID != "job-b" {
		t.Fatalf("second job = %q, want job-b", second.ID)
	}
	waitInflight(t, engine)

	for _, id := range []string{"job-a", "job-b"} {
		runs := store.runsFor(id)
		if len(runs) != 1 || runs[0].Status != model.CronRunSuccess {
			t.Errorf("%s runs = %+v, want one success", id, runs)
		}
	}
}

func TestEngineTimeout(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	store.addJob(dueJob("job-1", engineTestBase))
	executor := &recordingExecutor{run: func(ctx context.Context, _ model.CronJob, _ string) (Execution, error) {
		<-ctx.Done()
		return Execution{}, ctx.Err()
	}}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.Timeout = 20 * time.Millisecond
	})

	engine.tick(context.Background())
	waitInflight(t, engine)

	runs := store.runsFor("job-1")
	if len(runs) != 1 || runs[0].Status != model.CronRunTimeout {
		t.Fatalf("runs = %+v, want timeout", runs)
	}
	if !strings.Contains(runs[0].Error, "timed out after 20ms") {
		t.Errorf("timeout error = %q", runs[0].Error)
	}
}

func TestEngineTruncatesOutput(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	store.addJob(dueJob("job-1", engineTestBase))
	executor := &recordingExecutor{run: func(context.Context, model.CronJob, string) (Execution, error) {
		return Execution{Output: strings.Repeat("x", maxRunOutputRunes+10)}, nil
	}}
	engine := newEngineForTest(t, store, executor)

	engine.tick(context.Background())
	waitInflight(t, engine)

	runs := store.runsFor("job-1")
	if len(runs) != 1 {
		t.Fatalf("runs = %v", runs)
	}
	if !strings.HasSuffix(runs[0].Output, "\n...[truncated]...") {
		t.Fatalf("output was not truncated: tail %q", runs[0].Output[len(runs[0].Output)-30:])
	}
	if runes := []rune(runs[0].Output); len(runes) != maxRunOutputRunes+len([]rune("\n...[truncated]...")) {
		t.Errorf("output runes = %d", len(runes))
	}
}

func TestEngineDeliversResult(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	job := dueJob("job-1", engineTestBase)
	job.Delivery = &model.CronDelivery{Platform: "telegram", ChatID: "42", ThreadID: "7"}
	store.addJob(job)
	executor := &recordingExecutor{run: func(context.Context, model.CronJob, string) (Execution, error) {
		return Execution{Output: "report"}, nil
	}}
	deliverer := &recordingDeliverer{}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.Deliverer = deliverer
	})

	engine.tick(context.Background())
	waitInflight(t, engine)

	calls := deliverer.snapshot()
	if len(calls) != 1 {
		t.Fatalf("delivery calls = %v, want one", calls)
	}
	if calls[0].platform != "telegram" || calls[0].chatID != "42" || calls[0].threadID != "7" {
		t.Errorf("delivery target = %+v", calls[0])
	}
	if calls[0].text != "report" {
		t.Errorf("delivery text = %q, want report", calls[0].text)
	}
}

func TestEngineDeliveryIncludesFailure(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	job := dueJob("job-1", engineTestBase)
	job.Delivery = &model.CronDelivery{Platform: "webhook", ChatID: "ci"}
	store.addJob(job)
	executor := &recordingExecutor{run: func(context.Context, model.CronJob, string) (Execution, error) {
		return Execution{Output: "partial"}, fmt.Errorf("boom")
	}}
	deliverer := &recordingDeliverer{}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.Deliverer = deliverer
	})

	engine.tick(context.Background())
	waitInflight(t, engine)

	calls := deliverer.snapshot()
	if len(calls) != 1 {
		t.Fatalf("delivery calls = %v", calls)
	}
	if !strings.Contains(calls[0].text, "partial") || !strings.Contains(calls[0].text, "boom") ||
		!strings.Contains(calls[0].text, "error") {
		t.Errorf("delivery text = %q, want output and failure", calls[0].text)
	}
}

type deliveryRunCall struct {
	job  model.CronJob
	run  model.CronRun
	text string
}

type recordingRunDeliverer struct {
	calls []deliveryRunCall
}

func (d *recordingRunDeliverer) Deliver(_ context.Context, _, _, _, _ string) error {
	return fmt.Errorf("legacy Deliver must not be used when RunDeliverer is available")
}

func (d *recordingRunDeliverer) DeliverRun(_ context.Context, job model.CronJob, run model.CronRun, text string) error {
	d.calls = append(d.calls, deliveryRunCall{job: job, run: run, text: text})
	return nil
}

func TestEngineDeliversRunIdentity(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	job := dueJob("job-1", engineTestBase)
	job.Delivery = &model.CronDelivery{Platform: "telegram", ChatID: "42", ThreadID: "7"}
	store.addJob(job)
	executor := &recordingExecutor{run: func(context.Context, model.CronJob, string) (Execution, error) {
		return Execution{SessionID: "sess-1", Output: "report"}, nil
	}}
	deliverer := &recordingRunDeliverer{}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.Deliverer = deliverer
	})

	engine.tick(context.Background())
	waitInflight(t, engine)

	if len(deliverer.calls) != 1 {
		t.Fatalf("delivery calls = %d, want 1", len(deliverer.calls))
	}
	call := deliverer.calls[0]
	runs := store.runsFor("job-1")
	if len(runs) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	if call.run.ID != runs[0].ID {
		t.Errorf("delivered run id = %q, want %q", call.run.ID, runs[0].ID)
	}
	if call.run.Status != model.CronRunSuccess || call.run.SessionID != "sess-1" ||
		call.run.Output != "report" || call.run.EndedAt == nil {
		t.Errorf("delivered run = %+v", call.run)
	}
	if call.job.ID != job.ID || call.job.Delivery == nil ||
		call.job.Delivery.Platform != "telegram" {
		t.Errorf("delivered job = %+v", call.job)
	}
	if call.text != "report" {
		t.Errorf("delivery text = %q", call.text)
	}
}

func TestEngineRunDelivererIncludesFailure(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	job := dueJob("job-1", engineTestBase)
	job.Delivery = &model.CronDelivery{Platform: "webhook", ChatID: "ci"}
	store.addJob(job)
	executor := &recordingExecutor{run: func(context.Context, model.CronJob, string) (Execution, error) {
		return Execution{Output: "partial"}, fmt.Errorf("boom")
	}}
	deliverer := &recordingRunDeliverer{}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.Deliverer = deliverer
	})

	engine.tick(context.Background())
	waitInflight(t, engine)

	if len(deliverer.calls) != 1 {
		t.Fatalf("delivery calls = %d, want 1", len(deliverer.calls))
	}
	call := deliverer.calls[0]
	if call.run.Status != model.CronRunError || call.run.Error == "" {
		t.Errorf("delivered run = %+v", call.run)
	}
	if !strings.Contains(call.text, "partial") || !strings.Contains(call.text, "boom") {
		t.Errorf("delivery text = %q", call.text)
	}
}

func TestEngineRecoversMissingSchedules(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	active := dueJob("active", time.Time{})
	store.addJob(active)
	paused := dueJob("paused", engineTestBase.Add(time.Hour))
	paused.Paused = true
	store.addJob(paused)
	invalid := dueJob("invalid", time.Time{})
	invalid.ScheduleExpr = "not a schedule"
	store.addJob(invalid)
	oneShot := model.CronJob{
		ID: "one-shot", Name: "one-shot",
		ScheduleKind: model.CronScheduleAt, ScheduleExpr: "2026-01-01T11:00:00Z",
		Prompt: "task", CreatedAt: engineTestBase, UpdatedAt: engineTestBase,
	}
	store.addJob(oneShot)
	exhausted := model.CronJob{
		ID: "exhausted", Name: "exhausted",
		ScheduleKind: model.CronScheduleAt, ScheduleExpr: "2026-01-01T11:00:00Z",
		Prompt: "task", LastStatus: string(model.CronRunSuccess),
		CreatedAt: engineTestBase, UpdatedAt: engineTestBase,
	}
	store.addJob(exhausted)
	// An active one-shot with no next was claimed by a previous process; it must
	// not be re-armed after a crash because the interrupted run may have had
	// side effects.
	claimedOneShot := model.CronJob{
		ID: "claimed-one-shot", Name: "claimed-one-shot",
		ScheduleKind: model.CronScheduleAt, ScheduleExpr: "2026-01-01T10:30:00Z",
		Prompt: "task", CreatedAt: engineTestBase, UpdatedAt: engineTestBase,
	}
	store.addJob(claimedOneShot)
	existing := dueJob("existing", engineTestBase.Add(2*time.Hour))
	store.addJob(existing)
	engine := newEngineForTest(t, store, &recordingExecutor{})

	if err := engine.recoverSchedules(context.Background()); err != nil {
		t.Fatalf("recoverSchedules() error = %v", err)
	}

	if got, want := store.snapshotJob("active").NextRunAt, engineTestBase.Add(time.Minute); !got.Equal(want) {
		t.Errorf("active next = %v, want %v", got, want)
	}
	if got := store.snapshotJob("paused").NextRunAt; !got.IsZero() {
		t.Errorf("paused next = %v, want cleared", got)
	}
	if got := store.snapshotJob("invalid").NextRunAt; !got.IsZero() {
		t.Errorf("invalid next = %v, want still empty", got)
	}
	if got := store.snapshotJob("one-shot").NextRunAt; !got.IsZero() {
		t.Errorf("one-shot next = %v, want empty", got)
	}
	if got := store.snapshotJob("exhausted").NextRunAt; !got.IsZero() {
		t.Errorf("exhausted next = %v, want empty", got)
	}
	if got := store.snapshotJob("claimed-one-shot").NextRunAt; !got.IsZero() {
		t.Errorf("claimed one-shot next = %v, want empty", got)
	}
	if got := store.snapshotJob("existing").NextRunAt; !got.Equal(engineTestBase.Add(2 * time.Hour)) {
		t.Errorf("existing next changed to %v", got)
	}
}

func TestEngineDisablesInvalidSchedule(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	job := dueJob("job-1", engineTestBase)
	job.ScheduleExpr = "bad expression"
	store.addJob(job)
	executor := &recordingExecutor{}
	engine := newEngineForTest(t, store, executor)

	engine.tick(context.Background())

	if calls := executor.callCount(); calls != 0 {
		t.Errorf("executor calls = %d, want none", calls)
	}
	if got := store.snapshotJob(job.ID).NextRunAt; !got.IsZero() {
		t.Errorf("next_run_at = %v, want cleared", got)
	}
	if runs := store.runsFor(job.ID); len(runs) != 0 {
		t.Errorf("runs = %v, want none", runs)
	}
}

func TestEngineStartStop(t *testing.T) {
	t.Parallel()
	store := newFakeEngineStore()
	store.addJob(dueJob("job-1", engineTestBase))
	started := make(chan model.CronJob, 1)
	executor := &recordingExecutor{
		started: started,
		run: func(ctx context.Context, _ model.CronJob, _ string) (Execution, error) {
			<-ctx.Done()
			return Execution{}, ctx.Err()
		},
	}
	engine := newEngineForTest(t, store, executor, func(options *EngineOptions) {
		options.Tick = time.Hour
	})

	if engine.Stop(context.Background()) != nil {
		t.Fatal("Stop() before Start returned an error")
	}
	if err := engine.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	waitStarted(t, started)
	if err := engine.Start(context.Background()); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("second Start() error = %v, want conflict", err)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := engine.Stop(stopCtx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := engine.Stop(stopCtx); err != nil {
		t.Fatalf("second Stop() error = %v", err)
	}

	runs := store.runsFor("job-1")
	if len(runs) != 1 || runs[0].Status != model.CronRunError {
		t.Fatalf("runs = %+v, want canceled error run", runs)
	}
	if runs[0].Error != "run canceled" {
		t.Errorf("cancel error = %q", runs[0].Error)
	}
}
