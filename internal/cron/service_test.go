package cron

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

var serviceTestBase = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

func newServiceForTest(t *testing.T) (*Service, *sqlite.Store, *time.Time) {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("sqlite.Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("store.Close() error = %v", err)
		}
	})
	now := serviceTestBase
	service, err := NewService(ServiceOptions{
		Store: store,
		Now:   func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	return service, store, &now
}

func TestServiceCreateAndGet(t *testing.T) {
	service, _, _ := newServiceForTest(t)
	ctx := context.Background()
	workdir := t.TempDir()

	job, err := service.Create(ctx, CreateRequest{
		Name:         "  nightly report  ",
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "  every 2h  ",
		Timezone:     " UTC ",
		Prompt:       "  summarize the day  ",
		Skills:       []string{"alpha", " beta ", "alpha", ""},
		Workdir:      workdir,
		Delivery:     &model.CronDelivery{Platform: " telegram ", ChatID: " 42 ", ThreadID: " 7 "},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if !strings.HasPrefix(job.ID, "job_") {
		t.Errorf("id = %q, want job_ prefix", job.ID)
	}
	if job.Name != "nightly report" || job.Prompt != "summarize the day" {
		t.Errorf("job text = name %q prompt %q", job.Name, job.Prompt)
	}
	if job.ScheduleKind != model.CronScheduleEvery || job.ScheduleExpr != "every 2h" {
		t.Errorf("schedule = %q %q", job.ScheduleKind, job.ScheduleExpr)
	}
	if job.Timezone != "UTC" {
		t.Errorf("timezone = %q", job.Timezone)
	}
	if want := serviceTestBase.Add(2 * time.Hour); !job.NextRunAt.Equal(want) {
		t.Errorf("next = %v, want %v", job.NextRunAt, want)
	}
	if job.Paused {
		t.Error("new job is paused")
	}
	if !job.CreatedAt.Equal(serviceTestBase) || !job.UpdatedAt.Equal(serviceTestBase) {
		t.Errorf("timestamps = %v / %v", job.CreatedAt, job.UpdatedAt)
	}
	if strings.Join(job.Skills, ",") != "alpha,beta" {
		t.Errorf("skills = %v", job.Skills)
	}
	if job.Workdir != filepath.Clean(workdir) {
		t.Errorf("workdir = %q", job.Workdir)
	}
	if job.Delivery == nil || job.Delivery.Platform != "telegram" ||
		job.Delivery.ChatID != "42" || job.Delivery.ThreadID != "7" {
		t.Errorf("delivery = %+v", job.Delivery)
	}

	byID, err := service.Get(ctx, job.ID)
	if err != nil {
		t.Fatalf("Get(id) error = %v", err)
	}
	if byID.ID != job.ID || byID.Prompt != job.Prompt {
		t.Errorf("Get(id) = %+v", byID)
	}
	byName, err := service.Get(ctx, "nightly report")
	if err != nil {
		t.Fatalf("Get(name) error = %v", err)
	}
	if byName.ID != job.ID {
		t.Errorf("Get(name) = %q, want %q", byName.ID, job.ID)
	}
	jobs, err := service.List(ctx)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != job.ID {
		t.Fatalf("List() = %+v", jobs)
	}
}

func TestServiceScriptJob(t *testing.T) {
	service, _, _ := newServiceForTest(t)
	job, err := service.Create(context.Background(), CreateRequest{
		Name:         "watchdog",
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 5m",
		Script:       "  echo alive  ",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if job.Script != "echo alive" || job.Prompt != "" {
		t.Errorf("script job = %+v", job)
	}
}

func TestServicePausedOneShotInPast(t *testing.T) {
	service, _, _ := newServiceForTest(t)
	job, err := service.Create(context.Background(), CreateRequest{
		Name:         "paused one shot",
		ScheduleKind: model.CronScheduleAt,
		ScheduleExpr: "2026-01-01T09:00:00Z",
		Prompt:       "task",
		Paused:       true,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if !job.Paused || !job.NextRunAt.IsZero() {
		t.Fatalf("paused job = %+v", job)
	}
}

func TestServiceCreateValidation(t *testing.T) {
	workdirFile := filepath.Join(t.TempDir(), "file")
	if err := writeTestFile(workdirFile); err != nil {
		t.Fatalf("write workdir file: %v", err)
	}

	tests := []struct {
		name    string
		mutate  func(*CreateRequest)
		wantErr model.ErrorCode
	}{
		{name: "empty name", mutate: func(r *CreateRequest) { r.Name = "  " }, wantErr: model.CodeInvalidInput},
		{name: "long name", mutate: func(r *CreateRequest) { r.Name = strings.Repeat("n", maxJobNameRunes+1) }, wantErr: model.CodeInvalidInput},
		{name: "control in name", mutate: func(r *CreateRequest) { r.Name = "bad\x00name" }, wantErr: model.CodeInvalidInput},
		{name: "no prompt or script", mutate: func(r *CreateRequest) { r.Prompt = "" }, wantErr: model.CodeInvalidInput},
		{name: "prompt and script", mutate: func(r *CreateRequest) { r.Script = "echo hi" }, wantErr: model.CodeInvalidInput},
		{name: "long prompt", mutate: func(r *CreateRequest) {
			r.Prompt = strings.Repeat("p", maxJobPrompt+1)
		}, wantErr: model.CodeInvalidInput},
		{name: "long script", mutate: func(r *CreateRequest) {
			r.Prompt = ""
			r.Script = strings.Repeat("s", maxJobScript+1)
		}, wantErr: model.CodeInvalidInput},
		{name: "bad schedule", mutate: func(r *CreateRequest) { r.ScheduleExpr = "bad" }, wantErr: model.CodeInvalidInput},
		{name: "past one shot", mutate: func(r *CreateRequest) {
			r.ScheduleKind = model.CronScheduleAt
			r.ScheduleExpr = "2026-01-01T09:00:00Z"
		}, wantErr: model.CodeInvalidInput},
		{name: "one shot at now", mutate: func(r *CreateRequest) {
			r.ScheduleKind = model.CronScheduleAt
			r.ScheduleExpr = "2026-01-01T10:00:00Z"
		}, wantErr: model.CodeInvalidInput},
		{name: "invalid skill", mutate: func(r *CreateRequest) { r.Skills = []string{"../escape"} }, wantErr: model.CodeInvalidInput},
		{name: "too many skills", mutate: func(r *CreateRequest) {
			r.Skills = make([]string, maxJobSkills+1)
			for index := range r.Skills {
				r.Skills[index] = "skill" + string(rune('a'+index))
			}
		}, wantErr: model.CodeInvalidInput},
		{name: "relative workdir", mutate: func(r *CreateRequest) { r.Workdir = "relative/dir" }, wantErr: model.CodeInvalidInput},
		{name: "missing workdir", mutate: func(r *CreateRequest) {
			r.Workdir = filepath.Join(t.TempDir(), "missing")
		}, wantErr: model.CodeInvalidInput},
		{name: "workdir is a file", mutate: func(r *CreateRequest) { r.Workdir = workdirFile }, wantErr: model.CodeInvalidInput},
		{name: "delivery without platform", mutate: func(r *CreateRequest) {
			r.Delivery = &model.CronDelivery{Platform: " ", ChatID: "42"}
		}, wantErr: model.CodeInvalidMessage},
		{name: "delivery without chat", mutate: func(r *CreateRequest) {
			r.Delivery = &model.CronDelivery{Platform: "telegram", ChatID: " "}
		}, wantErr: model.CodeInvalidMessage},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			service, _, _ := newServiceForTest(t)
			request := CreateRequest{
				Name:         "job " + test.name,
				ScheduleKind: model.CronScheduleEvery,
				ScheduleExpr: "every 1h",
				Prompt:       "task",
			}
			test.mutate(&request)
			_, err := service.Create(context.Background(), request)
			if !model.IsCode(err, test.wantErr) {
				t.Fatalf("Create() error = %v, want code %s", err, test.wantErr)
			}
		})
	}
}

func TestServiceDuplicateName(t *testing.T) {
	service, _, _ := newServiceForTest(t)
	request := CreateRequest{
		Name:         "duplicate",
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h",
		Prompt:       "task",
	}
	if _, err := service.Create(context.Background(), request); err != nil {
		t.Fatalf("first Create() error = %v", err)
	}
	if _, err := service.Create(context.Background(), request); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("duplicate Create() error = %v, want conflict", err)
	}
	jobs, err := service.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("List() = %+v, want one job", jobs)
	}
}

func TestServicePauseResumeRunNowDelete(t *testing.T) {
	service, store, now := newServiceForTest(t)
	ctx := context.Background()
	job, err := service.Create(ctx, CreateRequest{
		Name:         "maintenance",
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h",
		Prompt:       "task",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	paused, err := service.Pause(ctx, job.Name)
	if err != nil {
		t.Fatalf("Pause() error = %v", err)
	}
	if !paused.Paused || !paused.NextRunAt.IsZero() {
		t.Fatalf("paused = %+v", paused)
	}
	if again, err := service.Pause(ctx, job.ID); err != nil || !again.Paused {
		t.Fatalf("idempotent Pause() = %+v, %v", again, err)
	}

	// Resuming schedules from the current time, not the old due time.
	*now = serviceTestBase.Add(30 * time.Minute)
	resumed, err := service.Resume(ctx, job.ID)
	if err != nil {
		t.Fatalf("Resume() error = %v", err)
	}
	if resumed.Paused {
		t.Error("Resume() kept the job paused")
	}
	if want := now.Add(time.Hour); !resumed.NextRunAt.Equal(want) {
		t.Errorf("resumed next = %v, want %v", resumed.NextRunAt, want)
	}
	if again, err := service.Resume(ctx, job.ID); err != nil || again.Paused {
		t.Fatalf("idempotent Resume() = %+v, %v", again, err)
	}

	// RunNow makes a paused job due and leaves it active.
	if _, err := service.Pause(ctx, job.ID); err != nil {
		t.Fatalf("Pause() before RunNow error = %v", err)
	}
	due, err := service.RunNow(ctx, job.ID)
	if err != nil {
		t.Fatalf("RunNow() error = %v", err)
	}
	if due.Paused {
		t.Error("RunNow() left the job paused")
	}
	if !due.NextRunAt.Equal(*now) {
		t.Errorf("RunNow() next = %v, want %v", due.NextRunAt, *now)
	}

	// A claimed run is visible through the service, and deleting the job keeps
	// the run history in the store for audit.
	run := model.CronRun{
		ID: "run-1", JobID: due.ID, StartedAt: *now, Status: model.CronRunRunning,
	}
	if claimed, err := store.ClaimCronRun(ctx, due.ID, due.NextRunAt, now.Add(time.Hour), run); err != nil || !claimed {
		t.Fatalf("ClaimCronRun() = %v, %v", claimed, err)
	}
	runs, err := service.Runs(ctx, due.Name, 10)
	if err != nil {
		t.Fatalf("Runs() error = %v", err)
	}
	if len(runs) != 1 || runs[0].ID != "run-1" {
		t.Fatalf("Runs() = %+v", runs)
	}

	deleted, err := service.Delete(ctx, due.ID)
	if err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if deleted.ID != due.ID {
		t.Errorf("Delete() = %+v", deleted)
	}
	if _, err := service.Get(ctx, due.ID); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("Get(deleted) error = %v, want not found", err)
	}
	if _, err := service.Delete(ctx, due.ID); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("second Delete() error = %v, want not found", err)
	}
	retained, err := store.CronRuns(ctx, due.ID, 10)
	if err != nil {
		t.Fatalf("store.CronRuns() error = %v", err)
	}
	if len(retained) != 1 || retained[0].ID != "run-1" {
		t.Errorf("run history after delete = %+v", retained)
	}
}

func TestServiceResumeExhaustedOneShot(t *testing.T) {
	service, _, now := newServiceForTest(t)
	ctx := context.Background()
	job, err := service.Create(ctx, CreateRequest{
		Name:         "one shot",
		ScheduleKind: model.CronScheduleAt,
		ScheduleExpr: "2026-01-01T11:00:00Z",
		Prompt:       "task",
		Paused:       true,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	*now = serviceTestBase.Add(2 * time.Hour)
	if _, err := service.Resume(ctx, job.ID); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("Resume() error = %v, want conflict", err)
	}
}

func TestServiceCreateErrors(t *testing.T) {
	if _, err := NewService(ServiceOptions{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("NewService(nil store) error = %v", err)
	}
	service, _, _ := newServiceForTest(t)
	if _, err := service.Create(nil, CreateRequest{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("Create(nil ctx) error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Create(ctx, CreateRequest{
		Name: "canceled", ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h", Prompt: "task",
	}); !model.IsCode(err, model.CodeCanceled) {
		t.Errorf("Create(canceled ctx) error = %v", err)
	}
	if _, err := service.Get(context.Background(), " "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("Get(empty) error = %v", err)
	}
	if _, err := service.Get(context.Background(), "missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("Get(missing) error = %v", err)
	}
}

func TestServiceNewIDFailure(t *testing.T) {
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("sqlite.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	service, err := NewService(ServiceOptions{
		Store: store,
		Now:   func() time.Time { return serviceTestBase },
		NewID: func() (string, error) { return "", errors.New("entropy unavailable") },
	})
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	_, err = service.Create(context.Background(), CreateRequest{
		Name: "no id", ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h", Prompt: "task",
	})
	if !model.IsCode(err, model.CodeInternal) {
		t.Fatalf("Create() error = %v, want internal", err)
	}
}

func writeTestFile(path string) error {
	return os.WriteFile(path, []byte("x"), 0o600)
}
