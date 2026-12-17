package cronjob

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"shelton/internal/cron"
	"shelton/internal/model"
	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
)

type fakeManager struct {
	createRequest cron.CreateRequest
	createErr     error
	createJob     model.CronJob

	listJobs []model.CronJob
	listErr  error

	getRef string
	getJob model.CronJob
	getErr error

	action    string
	actionRef string
	actionJob model.CronJob
	actionErr error

	runsRef   string
	runsLimit int
	runs      []model.CronRun
	runsErr   error
}

func (f *fakeManager) Create(_ context.Context, request cron.CreateRequest) (model.CronJob, error) {
	f.createRequest = request
	return f.createJob, f.createErr
}

func (f *fakeManager) List(context.Context) ([]model.CronJob, error) {
	return f.listJobs, f.listErr
}

func (f *fakeManager) Get(_ context.Context, ref string) (model.CronJob, error) {
	f.getRef = ref
	return f.getJob, f.getErr
}

func (f *fakeManager) Pause(_ context.Context, ref string) (model.CronJob, error) {
	f.action, f.actionRef = "pause", ref
	return f.actionJob, f.actionErr
}

func (f *fakeManager) Resume(_ context.Context, ref string) (model.CronJob, error) {
	f.action, f.actionRef = "resume", ref
	return f.actionJob, f.actionErr
}

func (f *fakeManager) RunNow(_ context.Context, ref string) (model.CronJob, error) {
	f.action, f.actionRef = "run", ref
	return f.actionJob, f.actionErr
}

func (f *fakeManager) Delete(_ context.Context, ref string) (model.CronJob, error) {
	f.action, f.actionRef = "delete", ref
	return f.actionJob, f.actionErr
}

func (f *fakeManager) Runs(_ context.Context, ref string, limit int) ([]model.CronRun, error) {
	f.runsRef, f.runsLimit = ref, limit
	return f.runs, f.runsErr
}

func executeTool(t *testing.T, manager Manager, arguments string) (tool.Result, failurePayload, successPayload) {
	t.Helper()
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := Register(registry, Options{Manager: manager}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	set, err := registry.Freeze(context.Background(), "agent")
	if err != nil {
		t.Fatalf("Freeze() error = %v", err)
	}
	if len(set.Names()) != 1 || set.Names()[0] != "cronjob" {
		t.Fatalf("frozen names = %v", set.Names())
	}
	result, err := set.Execute(context.Background(), tool.Call{
		ID: "call-1", Name: "cronjob", Arguments: json.RawMessage(arguments),
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.CallID != "call-1" || result.Name != "cronjob" {
		t.Fatalf("result identity = %+v", result)
	}
	var failure failurePayload
	if err := json.Unmarshal([]byte(result.Content), &failure); err != nil {
		t.Fatalf("decode failure payload: %v (%s)", err, result.Content)
	}
	var success successPayload
	if err := json.Unmarshal([]byte(result.Content), &success); err != nil {
		t.Fatalf("decode success payload: %v (%s)", err, result.Content)
	}
	isFailure := failure.Code != ""
	switch {
	case isFailure && success.OK:
		t.Fatalf("result is both success and failure: %s", result.Content)
	case isFailure && !result.IsError:
		t.Fatalf("failure result is not marked as an error: %s", result.Content)
	case !isFailure && !success.OK:
		t.Fatalf("success result has ok=false: %s", result.Content)
	case !isFailure && result.IsError:
		t.Fatalf("success result is marked as an error: %s", result.Content)
	}
	return result, failure, success
}

func TestRegisterValidation(t *testing.T) {
	if err := Register(nil, Options{Manager: &fakeManager{}}); err == nil {
		t.Fatal("Register(nil registry) succeeded")
	}
	if err := Register(tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()}), Options{}); err == nil {
		t.Fatal("Register(nil manager) succeeded")
	}
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := Register(registry, Options{Manager: &fakeManager{}}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if err := Register(registry, Options{Manager: &fakeManager{}}); err == nil {
		t.Fatal("duplicate Register() succeeded")
	}
}

func TestCreateArguments(t *testing.T) {
	manager := &fakeManager{createJob: model.CronJob{
		ID: "job-1", Name: "nightly", ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 2h", Prompt: "summarize", Script: "echo secret",
		Delivery:  &model.CronDelivery{Platform: "telegram", ChatID: "42"},
		NextRunAt: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
	}}
	_, _, success := executeTool(t, manager, `{
		"action": "create",
		"name": "nightly",
		"schedule_kind": "every",
		"schedule_expr": "every 2h",
		"timezone": "UTC",
		"prompt": "summarize",
		"skills": ["alpha", "beta"],
		"delivery": {"platform": "telegram", "chat_id": "42", "thread_id": "7"}
	}`)
	if !success.OK || success.Action != "create" || success.Job == nil {
		t.Fatalf("success payload = %+v", success)
	}
	request := manager.createRequest
	if request.Name != "nightly" || request.ScheduleKind != model.CronScheduleEvery ||
		request.ScheduleExpr != "every 2h" || request.Timezone != "UTC" ||
		request.Prompt != "summarize" || strings.Join(request.Skills, ",") != "alpha,beta" {
		t.Fatalf("create request = %+v", request)
	}
	if request.Delivery == nil || request.Delivery.Platform != "telegram" ||
		request.Delivery.ChatID != "42" || request.Delivery.ThreadID != "7" {
		t.Fatalf("create delivery = %+v", request.Delivery)
	}
	payload := success.Job
	if !payload.Script {
		t.Error("script job payload does not report script mode")
	}
	if strings.Contains(successPayloadText(t, success), "echo secret") {
		t.Error("tool result leaked script contents")
	}
	if payload.NextRunAt != "2026-01-01T12:00:00Z" {
		t.Errorf("next_run_at = %q", payload.NextRunAt)
	}
	if payload.Delivery == nil || payload.Delivery.Platform != "telegram" {
		t.Errorf("payload delivery = %+v", payload.Delivery)
	}
}

func successPayloadText(t *testing.T, success successPayload) string {
	t.Helper()
	encoded, err := model.MarshalStable(success)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return string(encoded)
}

func TestCreateValidation(t *testing.T) {
	tests := []struct {
		name      string
		arguments string
		wantCode  tool.ErrorCode
	}{
		// The registry rejects malformed or schema-invalid arguments before the
		// tool runs, so those keep the generic code.
		{name: "bad json", arguments: `{`, wantCode: tool.CodeInvalidArguments},
		{name: "missing action", arguments: `{}`, wantCode: tool.CodeInvalidArguments},
		{name: "unknown action", arguments: `{"action":"explode"}`, wantCode: tool.CodeInvalidArguments},
		{name: "uppercase action", arguments: `{"action":"Create"}`, wantCode: tool.CodeInvalidArguments},

		// Tool-level combinations that the schema permits use cron codes.
		{name: "create with job", arguments: `{"action":"create","job":"job-1","schedule_kind":"every","schedule_expr":"every 1h","prompt":"x"}`, wantCode: CodeInvalidArguments},
		{name: "missing schedule kind", arguments: `{"action":"create","schedule_expr":"every 1h","prompt":"x"}`, wantCode: CodeInvalidArguments},
		{name: "missing schedule expr", arguments: `{"action":"create","schedule_kind":"every","prompt":"x"}`, wantCode: CodeInvalidArguments},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			_, failure, success := executeTool(t, &fakeManager{}, test.arguments)
			if success.OK || failure.OK {
				t.Fatalf("payload = %+v / %+v, want failure", failure, success)
			}
			if failure.Code != test.wantCode {
				t.Errorf("code = %q, want %q", failure.Code, test.wantCode)
			}
		})
	}
}

func TestManagerErrorMapping(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code tool.ErrorCode
	}{
		{name: "not found", err: model.NewError(model.CodeNotFound, "test", "missing job"), code: CodeJobNotFound},
		{name: "conflict", err: model.NewError(model.CodeConflict, "test", "job exists"), code: CodeJobExists},
		{name: "invalid", err: model.NewError(model.CodeInvalidInput, "test", "bad schedule"), code: CodeInvalidArguments},
		{name: "store", err: model.NewError(model.CodeStore, "test", "disk"), code: CodeCronIO},
		{name: "plain", err: errors.New("boom"), code: CodeCronIO},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			manager := &fakeManager{actionErr: test.err}
			_, failure, _ := executeTool(t, manager, `{"action":"pause","job":"job-1"}`)
			if failure.OK || failure.Code != test.code || failure.Action != "pause" {
				t.Fatalf("failure = %+v, want code %q", failure, test.code)
			}
		})
	}
}

func TestListShowAndActions(t *testing.T) {
	manager := &fakeManager{
		listJobs: []model.CronJob{
			{ID: "job-1", Name: "one", ScheduleKind: model.CronScheduleCron, ScheduleExpr: "0 * * * *"},
			{ID: "job-2", Name: "two", Paused: true},
		},
		getJob:    model.CronJob{ID: "job-1", Name: "one"},
		actionJob: model.CronJob{ID: "job-1", Name: "one", Paused: true},
	}
	_, _, success := executeTool(t, manager, `{"action":"list"}`)
	if !success.OK || len(success.Jobs) != 2 || success.Jobs[0].ID != "job-1" || !success.Jobs[1].Paused {
		t.Fatalf("list payload = %+v", success)
	}
	_, _, success = executeTool(t, manager, `{"action":"show","job":"one"}`)
	if !success.OK || success.Job == nil || success.Job.ID != "job-1" || manager.getRef != "one" {
		t.Fatalf("show payload = %+v, ref = %q", success, manager.getRef)
	}

	for _, action := range []string{"pause", "resume", "run", "delete"} {
		manager.action, manager.actionRef = "", ""
		_, _, success := executeTool(t, manager, `{"action":"`+action+`","job":"job-1"}`)
		if !success.OK || success.Action != action || manager.action != action || manager.actionRef != "job-1" {
			t.Fatalf("%s payload = %+v, manager = %q %q", action, success, manager.action, manager.actionRef)
		}
	}
}

func TestRuns(t *testing.T) {
	ended := time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC)
	manager := &fakeManager{
		runs: []model.CronRun{{
			ID: "run-1", JobID: "job-1", SessionID: "sess-1", Status: model.CronRunSuccess,
			StartedAt: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), EndedAt: &ended,
			Output: "ok",
		}},
	}
	_, _, success := executeTool(t, manager, `{"action":"runs","job":"job-1"}`)
	if !success.OK || len(success.Runs) != 1 || success.Runs[0].RunID != "run-1" {
		t.Fatalf("runs payload = %+v", success)
	}
	if manager.runsRef != "job-1" || manager.runsLimit != 10 {
		t.Fatalf("runs call = ref %q limit %d", manager.runsRef, manager.runsLimit)
	}
	if success.Runs[0].StartedAt != "2026-01-01T10:00:00Z" || success.Runs[0].EndedAt != "2026-01-01T10:05:00Z" {
		t.Fatalf("run times = %+v", success.Runs[0])
	}

	_, _, _ = executeTool(t, manager, `{"action":"runs","job":"job-1","limit":3}`)
	if manager.runsLimit != 3 {
		t.Fatalf("explicit limit = %d, want 3", manager.runsLimit)
	}
}

func TestEmptyListMarshalsArray(t *testing.T) {
	result, _, _ := executeTool(t, &fakeManager{}, `{"action":"list"}`)
	if !strings.Contains(result.Content, `"jobs":[]`) {
		t.Errorf("empty list content = %s", result.Content)
	}
	result, _, _ = executeTool(t, &fakeManager{}, `{"action":"runs","job":"job-1"}`)
	if !strings.Contains(result.Content, `"runs":[]`) {
		t.Errorf("empty runs content = %s", result.Content)
	}
}

func TestCanceledContext(t *testing.T) {
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := Register(registry, Options{Manager: &fakeManager{}}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	set, err := registry.Freeze(context.Background(), "agent")
	if err != nil {
		t.Fatalf("Freeze() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := set.Execute(ctx, tool.Call{
		ID: "call-1", Name: "cronjob", Arguments: json.RawMessage(`{"action":"list"}`),
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute(canceled) error = %v, want context.Canceled", err)
	}
}
