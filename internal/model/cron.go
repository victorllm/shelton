package model

import (
	"fmt"
	"strings"
	"time"
)

// CronScheduleKind identifies how a cron job is scheduled.
type CronScheduleKind string

const (
	// CronScheduleCron is a five-field cron expression.
	CronScheduleCron CronScheduleKind = "cron"
	// CronScheduleEvery is a fixed interval such as "every 2h".
	CronScheduleEvery CronScheduleKind = "every"
	// CronScheduleAt is a one-shot RFC3339 timestamp.
	CronScheduleAt CronScheduleKind = "at"
)

// Valid reports whether kind is a supported schedule kind.
func (k CronScheduleKind) Valid() bool {
	switch k {
	case CronScheduleCron, CronScheduleEvery, CronScheduleAt:
		return true
	default:
		return false
	}
}

// CronRunStatus is the lifecycle state of one cron job run.
type CronRunStatus string

const (
	// CronRunRunning marks a run claimed by the scheduler.
	CronRunRunning CronRunStatus = "running"
	// CronRunSuccess marks a completed run.
	CronRunSuccess CronRunStatus = "success"
	// CronRunError marks a failed run.
	CronRunError CronRunStatus = "error"
	// CronRunTimeout marks a run that exceeded its timeout.
	CronRunTimeout CronRunStatus = "timeout"
	// CronRunSkippedOverlap marks a due tick skipped because the previous run
	// was still executing.
	CronRunSkippedOverlap CronRunStatus = "skipped_overlap"
	// CronRunMissed marks a due tick older than the catch-up grace window.
	CronRunMissed CronRunStatus = "missed"
	// CronRunInterrupted marks a run left running by an unclean shutdown.
	CronRunInterrupted CronRunStatus = "interrupted"
)

// Valid reports whether status is a terminal or running run state.
func (s CronRunStatus) Valid() bool {
	switch s {
	case CronRunRunning, CronRunSuccess, CronRunError, CronRunTimeout,
		CronRunSkippedOverlap, CronRunMissed, CronRunInterrupted:
		return true
	default:
		return false
	}
}

// CronDelivery is a gateway destination for cron results. An empty delivery
// keeps results only in cron_runs.
type CronDelivery struct {
	Platform string `json:"platform"`
	ChatID   string `json:"chat_id"`
	ThreadID string `json:"thread_id,omitempty"`
}

// Validate checks the minimum delivery fields.
func (d CronDelivery) Validate() error {
	if strings.TrimSpace(d.Platform) == "" {
		return NewError(CodeInvalidMessage, "cron.delivery", "delivery platform is empty")
	}
	if strings.TrimSpace(d.ChatID) == "" {
		return NewError(CodeInvalidMessage, "cron.delivery", "delivery chat id is empty")
	}
	return nil
}

// CronJob is one scheduled task. Prompt and Script are both optional, but a
// job must have one; Script mode skips the model entirely.
type CronJob struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	ScheduleKind CronScheduleKind `json:"schedule_kind"`
	ScheduleExpr string           `json:"schedule_expr"`
	Timezone     string           `json:"timezone,omitempty"`
	Prompt       string           `json:"prompt,omitempty"`
	Skills       []string         `json:"skills,omitempty"`
	Workdir      string           `json:"workdir,omitempty"`
	Script       string           `json:"script,omitempty"`
	Delivery     *CronDelivery    `json:"delivery,omitempty"`
	Paused       bool             `json:"paused"`
	// NextRunAt is zero when the job has no future run (paused or an exhausted
	// one-shot).
	NextRunAt  time.Time `json:"next_run_at,omitempty"`
	LastRunAt  time.Time `json:"last_run_at,omitempty"`
	LastStatus string    `json:"last_status,omitempty"`
	LastError  string    `json:"last_error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Validate checks the fields the scheduler relies on. Schedule parsing is
// intentionally left to internal/cron so model stays dependency-free.
func (j CronJob) Validate() error {
	if strings.TrimSpace(j.ID) == "" {
		return NewError(CodeInvalidMessage, "cron.job", "job id is empty")
	}
	if strings.TrimSpace(j.Name) == "" {
		return NewError(CodeInvalidMessage, "cron.job", "job name is empty")
	}
	if !j.ScheduleKind.Valid() {
		return NewError(CodeInvalidMessage, "cron.job", fmt.Sprintf("invalid schedule kind %q", j.ScheduleKind))
	}
	if strings.TrimSpace(j.ScheduleExpr) == "" {
		return NewError(CodeInvalidMessage, "cron.job", "schedule expression is empty")
	}
	if strings.TrimSpace(j.Prompt) == "" && strings.TrimSpace(j.Script) == "" {
		return NewError(CodeInvalidMessage, "cron.job", "job needs a prompt or script")
	}
	if j.Delivery != nil {
		if err := j.Delivery.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// CronRun is one execution attempt. Output is bounded by the executor.
type CronRun struct {
	ID        string        `json:"id"`
	JobID     string        `json:"job_id"`
	SessionID string        `json:"session_id,omitempty"`
	StartedAt time.Time     `json:"started_at"`
	EndedAt   *time.Time    `json:"ended_at,omitempty"`
	Status    CronRunStatus `json:"status"`
	Output    string        `json:"output,omitempty"`
	Error     string        `json:"error,omitempty"`
}

// Validate checks the fields the store needs.
func (r CronRun) Validate() error {
	if strings.TrimSpace(r.ID) == "" {
		return NewError(CodeInvalidMessage, "cron.run", "run id is empty")
	}
	if strings.TrimSpace(r.JobID) == "" {
		return NewError(CodeInvalidMessage, "cron.run", "run job id is empty")
	}
	if !r.Status.Valid() {
		return NewError(CodeInvalidMessage, "cron.run", fmt.Sprintf("invalid run status %q", r.Status))
	}
	return nil
}
