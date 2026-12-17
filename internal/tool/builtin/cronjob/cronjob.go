// Package cronjob exposes cron management to the agent. The scheduler still
// owns execution; this tool only validates and persists job definitions.
// Scripts and workdirs are intentionally not exposed: script creation requires
// an explicit user action (design.md §14.4), and an agent-chosen workdir would
// widen its filesystem boundary.
package cronjob

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"shelton/internal/cron"
	"shelton/internal/model"
	"shelton/internal/tool"
)

// Structured error codes are stable so the model can correct calls.
const (
	CodeInvalidArguments tool.ErrorCode = "CRON_INVALID_ARGUMENTS"
	CodeJobNotFound      tool.ErrorCode = "CRON_JOB_NOT_FOUND"
	CodeJobExists        tool.ErrorCode = "CRON_JOB_EXISTS"
	CodeCronIO           tool.ErrorCode = "CRON_IO_ERROR"
)

const schema = `{
	"type": "object",
	"properties": {
		"action": {
			"type": "string",
			"enum": ["create", "list", "show", "pause", "resume", "run", "delete", "runs"],
			"description": "create adds a job; list/show inspect; pause/resume/delete manage; run triggers on the next scheduler tick; runs lists history."
		},
		"name": {
			"type": "string",
			"description": "Human-readable job name for create; must be unique."
		},
		"job": {
			"type": "string",
			"description": "Existing job id or name for show/pause/resume/run/delete/runs."
		},
		"schedule_kind": {
			"type": "string",
			"enum": ["cron", "every", "at"],
			"description": "cron uses five fields (minute hour day month weekday); every uses \"every 2h\" or \"every 1d at 09:00\"; at uses RFC3339."
		},
		"schedule_expr": {
			"type": "string",
			"description": "Schedule expression matching schedule_kind."
		},
		"timezone": {
			"type": "string",
			"description": "IANA timezone for cron/every schedules; defaults to the host local timezone."
		},
		"prompt": {
			"type": "string",
			"description": "Task instruction executed by the agent in a fresh session."
		},
		"skills": {
			"type": "array",
			"items": {"type": "string"},
			"description": "Skill names whose bodies are injected before the task."
		},
		"delivery": {
			"type": "object",
			"description": "Optional gateway delivery target. Without it the result stays in cron run history.",
			"properties": {
				"platform": {"type": "string", "description": "telegram or webhook."},
				"chat_id": {"type": "string"},
				"thread_id": {"type": "string"}
			},
			"required": ["platform", "chat_id"],
			"additionalProperties": false
		},
		"limit": {
			"type": "integer",
			"minimum": 1,
			"maximum": 100,
			"description": "Number of runs to return for action=runs; defaults to 10."
		}
	},
	"required": ["action"],
	"additionalProperties": false
}`

// Manager is the cron management surface used by the tool.
type Manager interface {
	Create(ctx context.Context, request cron.CreateRequest) (model.CronJob, error)
	List(ctx context.Context) ([]model.CronJob, error)
	Get(ctx context.Context, ref string) (model.CronJob, error)
	Pause(ctx context.Context, ref string) (model.CronJob, error)
	Resume(ctx context.Context, ref string) (model.CronJob, error)
	RunNow(ctx context.Context, ref string) (model.CronJob, error)
	Delete(ctx context.Context, ref string) (model.CronJob, error)
	Runs(ctx context.Context, ref string, limit int) ([]model.CronRun, error)
}

// Options configures the cronjob tool.
type Options struct {
	Manager Manager
}

// Register adds the cronjob tool to a registry.
func Register(registry *tool.Registry, options Options) error {
	if registry == nil {
		return errors.New("cronjob: registry is nil")
	}
	if options.Manager == nil {
		return errors.New("cronjob: manager is nil")
	}
	return registry.Register(&cronTool{manager: options.Manager})
}

type cronTool struct {
	manager Manager
}

// Name implements tool.Tool.
func (*cronTool) Name() string { return "cronjob" }

// Description implements tool.Tool.
func (*cronTool) Description() string {
	return "Manage scheduled cron jobs in this profile. create validates a cron/every/at schedule and a prompt; " +
		"the job then runs in a fresh session with skills injected and cron management disabled. " +
		"list/show/pause/resume/delete manage jobs, run makes one due immediately, and runs returns recent history. " +
		"Script jobs and workdirs can only be created from the CLI."
}

// Schema implements tool.Tool.
func (*cronTool) Schema() json.RawMessage { return json.RawMessage(schema) }

// Toolset implements tool.Tool.
func (*cronTool) Toolset() string { return "agent" }

// IsAvailable implements tool.Tool.
func (t *cronTool) IsAvailable(context.Context) bool {
	return t != nil && t.manager != nil
}

type deliveryArguments struct {
	Platform string `json:"platform"`
	ChatID   string `json:"chat_id"`
	ThreadID string `json:"thread_id,omitempty"`
}

type arguments struct {
	Action       string             `json:"action"`
	Name         string             `json:"name,omitempty"`
	Job          string             `json:"job,omitempty"`
	ScheduleKind string             `json:"schedule_kind,omitempty"`
	ScheduleExpr string             `json:"schedule_expr,omitempty"`
	Timezone     string             `json:"timezone,omitempty"`
	Prompt       string             `json:"prompt,omitempty"`
	Skills       []string           `json:"skills,omitempty"`
	Delivery     *deliveryArguments `json:"delivery,omitempty"`
	Limit        int                `json:"limit,omitempty"`
}

type jobPayload struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	ScheduleKind model.CronScheduleKind `json:"schedule_kind"`
	ScheduleExpr string                 `json:"schedule_expr"`
	Timezone     string                 `json:"timezone,omitempty"`
	Prompt       string                 `json:"prompt,omitempty"`
	Skills       []string               `json:"skills,omitempty"`
	Script       bool                   `json:"script,omitempty"`
	Delivery     *model.CronDelivery    `json:"delivery,omitempty"`
	Paused       bool                   `json:"paused"`
	NextRunAt    string                 `json:"next_run_at,omitempty"`
	LastRunAt    string                 `json:"last_run_at,omitempty"`
	LastStatus   string                 `json:"last_status,omitempty"`
	LastError    string                 `json:"last_error,omitempty"`
}

type runPayload struct {
	ID        string              `json:"id"`
	RunID     string              `json:"run_id"`
	SessionID string              `json:"session_id,omitempty"`
	Status    model.CronRunStatus `json:"status"`
	StartedAt string              `json:"started_at,omitempty"`
	EndedAt   string              `json:"ended_at,omitempty"`
	Output    string              `json:"output,omitempty"`
	Error     string              `json:"error,omitempty"`
}

type successPayload struct {
	OK     bool         `json:"ok"`
	Action string       `json:"action"`
	Job    *jobPayload  `json:"job,omitempty"`
	Jobs   []jobPayload `json:"jobs"`
	Runs   []runPayload `json:"runs"`
}

type failurePayload struct {
	OK     bool           `json:"ok"`
	Action string         `json:"action,omitempty"`
	Code   tool.ErrorCode `json:"code"`
	Error  string         `json:"error"`
}

// Execute implements tool.Tool for direct callers.
func (t *cronTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return t.failure(call, "", CodeInvalidArguments, "invalid cronjob arguments")
	}
	return t.executeArguments(ctx, call, args)
}

func (t *cronTool) executeArguments(ctx context.Context, call tool.Call, args arguments) (tool.Result, error) {
	action := strings.ToLower(strings.TrimSpace(args.Action))
	switch action {
	case "create":
		return t.create(ctx, call, args)
	case "list":
		return t.list(ctx, call)
	case "show":
		return t.show(ctx, call, args)
	case "pause", "resume", "run", "delete":
		return t.manage(ctx, call, action, args)
	case "runs":
		return t.runs(ctx, call, args)
	default:
		return t.failure(call, action, CodeInvalidArguments,
			"action must be create, list, show, pause, resume, run, delete or runs")
	}
}

func (t *cronTool) create(ctx context.Context, call tool.Call, args arguments) (tool.Result, error) {
	if args.Job != "" {
		return t.failure(call, "create", CodeInvalidArguments, "create does not accept job")
	}
	if args.ScheduleKind == "" || strings.TrimSpace(args.ScheduleExpr) == "" {
		return t.failure(call, "create", CodeInvalidArguments,
			"create requires schedule_kind and schedule_expr")
	}
	request := cron.CreateRequest{
		Name:         args.Name,
		ScheduleKind: model.CronScheduleKind(strings.TrimSpace(args.ScheduleKind)),
		ScheduleExpr: args.ScheduleExpr,
		Timezone:     args.Timezone,
		Prompt:       args.Prompt,
		Skills:       args.Skills,
	}
	if args.Delivery != nil {
		request.Delivery = &model.CronDelivery{
			Platform: args.Delivery.Platform,
			ChatID:   args.Delivery.ChatID,
			ThreadID: args.Delivery.ThreadID,
		}
	}
	job, err := t.manager.Create(ctx, request)
	if err != nil {
		return t.operationFailure(call, "create", err)
	}
	payload, err := t.success(call, "create", &job)
	if err != nil {
		return tool.Result{}, err
	}
	return payload, nil
}

func (t *cronTool) list(ctx context.Context, call tool.Call) (tool.Result, error) {
	jobs, err := t.manager.List(ctx)
	if err != nil {
		return t.operationFailure(call, "list", err)
	}
	payload := successPayload{OK: true, Action: "list", Jobs: make([]jobPayload, 0, len(jobs))}
	for index := range jobs {
		payload.Jobs = append(payload.Jobs, toJobPayload(jobs[index]))
	}
	return encodeResult(call, payload)
}

func (t *cronTool) show(ctx context.Context, call tool.Call, args arguments) (tool.Result, error) {
	job, err := t.manager.Get(ctx, args.Job)
	if err != nil {
		return t.operationFailure(call, "show", err)
	}
	return t.success(call, "show", &job)
}

func (t *cronTool) manage(ctx context.Context, call tool.Call, action string, args arguments) (tool.Result, error) {
	var (
		job model.CronJob
		err error
	)
	switch action {
	case "pause":
		job, err = t.manager.Pause(ctx, args.Job)
	case "resume":
		job, err = t.manager.Resume(ctx, args.Job)
	case "run":
		job, err = t.manager.RunNow(ctx, args.Job)
	case "delete":
		job, err = t.manager.Delete(ctx, args.Job)
	}
	if err != nil {
		return t.operationFailure(call, action, err)
	}
	return t.success(call, action, &job)
}

func (t *cronTool) runs(ctx context.Context, call tool.Call, args arguments) (tool.Result, error) {
	limit := args.Limit
	if limit <= 0 {
		limit = 10
	}
	runs, err := t.manager.Runs(ctx, args.Job, limit)
	if err != nil {
		return t.operationFailure(call, "runs", err)
	}
	payload := successPayload{OK: true, Action: "runs", Runs: make([]runPayload, 0, len(runs))}
	for _, run := range runs {
		payload.Runs = append(payload.Runs, toRunPayload(run))
	}
	return encodeResult(call, payload)
}

func (t *cronTool) success(call tool.Call, action string, job *model.CronJob) (tool.Result, error) {
	payload := successPayload{OK: true, Action: action, Job: &jobPayload{}}
	if job != nil {
		converted := toJobPayload(*job)
		payload.Job = &converted
	}
	return encodeResult(call, payload)
}

func (t *cronTool) operationFailure(call tool.Call, action string, err error) (tool.Result, error) {
	code := mapErrorCode(err)
	return t.failure(call, action, code, errorMessage(err))
}

func (t *cronTool) failure(call tool.Call, action string, code tool.ErrorCode, message string) (tool.Result, error) {
	payload := failurePayload{OK: false, Action: action, Code: code, Error: message}
	return encodeResult(call, payload)
}

func toJobPayload(job model.CronJob) jobPayload {
	payload := jobPayload{
		ID:           job.ID,
		Name:         job.Name,
		ScheduleKind: job.ScheduleKind,
		ScheduleExpr: job.ScheduleExpr,
		Timezone:     job.Timezone,
		Prompt:       job.Prompt,
		Skills:       job.Skills,
		Script:       job.Script != "",
		Delivery:     job.Delivery,
		Paused:       job.Paused,
		LastStatus:   job.LastStatus,
		LastError:    job.LastError,
	}
	if !job.NextRunAt.IsZero() {
		payload.NextRunAt = formatTime(job.NextRunAt)
	}
	if !job.LastRunAt.IsZero() {
		payload.LastRunAt = formatTime(job.LastRunAt)
	}
	return payload
}

func toRunPayload(run model.CronRun) runPayload {
	payload := runPayload{
		ID:        run.JobID,
		RunID:     run.ID,
		SessionID: run.SessionID,
		Status:    run.Status,
		Output:    run.Output,
		Error:     run.Error,
	}
	if !run.StartedAt.IsZero() {
		payload.StartedAt = formatTime(run.StartedAt)
	}
	if run.EndedAt != nil {
		payload.EndedAt = formatTime(*run.EndedAt)
	}
	return payload
}

func formatTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339)
}

func encodeResult(call tool.Call, payload any) (tool.Result, error) {
	encoded, err := model.MarshalStable(payload)
	if err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeToolError, "encode cronjob result")
	}
	return tool.Result{
		CallID:  call.ID,
		Name:    call.Name,
		Content: string(encoded),
		IsError: !payloadOK(payload),
	}, nil
}

func payloadOK(payload any) bool {
	switch value := payload.(type) {
	case successPayload:
		return value.OK
	case failurePayload:
		return value.OK
	default:
		return false
	}
}

func mapErrorCode(err error) tool.ErrorCode {
	switch {
	case model.IsCode(err, model.CodeNotFound):
		return CodeJobNotFound
	case model.IsCode(err, model.CodeConflict):
		return CodeJobExists
	case model.IsCode(err, model.CodeInvalidInput):
		return CodeInvalidArguments
	default:
		return CodeCronIO
	}
}

func errorMessage(err error) string {
	var typed *model.Error
	if errors.As(err, &typed) {
		if typed.Message != "" {
			return typed.Message
		}
		return string(typed.Code)
	}
	return "cron operation failed"
}
