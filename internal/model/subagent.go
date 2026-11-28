package model

import (
	"fmt"
	"strings"
	"time"
)

// SubagentStatus is the lifecycle state of one delegated child task.
type SubagentStatus string

const (
	// SubagentQueued is a job accepted by the parent but not yet running.
	SubagentQueued SubagentStatus = "queued"
	// SubagentRunning marks a job whose child turn is active.
	SubagentRunning SubagentStatus = "running"
	// SubagentDone marks a job that produced a summary.
	SubagentDone SubagentStatus = "done"
	// SubagentFailed marks a job whose child turn failed.
	SubagentFailed SubagentStatus = "failed"
	// SubagentCancelled marks a job cancelled by the parent or shutdown.
	SubagentCancelled SubagentStatus = "cancelled"
	// SubagentUnknown marks a job left unsettled by an unclean shutdown.
	SubagentUnknown SubagentStatus = "unknown"
)

// Valid reports whether s is a defined job state.
func (s SubagentStatus) Valid() bool {
	switch s {
	case SubagentQueued, SubagentRunning, SubagentDone, SubagentFailed,
		SubagentCancelled, SubagentUnknown:
		return true
	default:
		return false
	}
}

// Terminal reports whether no further transition is expected.
func (s SubagentStatus) Terminal() bool {
	switch s {
	case SubagentDone, SubagentFailed, SubagentCancelled, SubagentUnknown:
		return true
	default:
		return false
	}
}

// SubagentJob is one delegated task and its eventual result. A batch is the
// set of jobs sharing BatchID; TaskIndex preserves the parent's input order.
type SubagentJob struct {
	ID                   string         `json:"id"`
	ParentConversationID string         `json:"parent_conversation_id"`
	BatchID              string         `json:"batch_id"`
	TaskIndex            int            `json:"task_index"`
	ChildConversationID  string         `json:"child_conversation_id,omitempty"`
	Goal                 string         `json:"goal"`
	Context              string         `json:"context,omitempty"`
	Status               SubagentStatus `json:"status"`
	Result               string         `json:"result,omitempty"`
	CreatedAt            time.Time      `json:"created_at"`
	CompletedAt          *time.Time     `json:"completed_at,omitempty"`
	DeliveredAt          *time.Time     `json:"delivered_at,omitempty"`
}

// Validate checks the fields the store and manager rely on.
func (j SubagentJob) Validate() error {
	if strings.TrimSpace(j.ID) == "" {
		return NewError(CodeInvalidMessage, "subagent.job", "job id is empty")
	}
	if strings.TrimSpace(j.ParentConversationID) == "" {
		return NewError(CodeInvalidMessage, "subagent.job", "parent conversation id is empty")
	}
	if strings.TrimSpace(j.BatchID) == "" {
		return NewError(CodeInvalidMessage, "subagent.job", "batch id is empty")
	}
	if j.TaskIndex < 0 {
		return NewError(CodeInvalidMessage, "subagent.job", "task index must be non-negative")
	}
	if strings.TrimSpace(j.Goal) == "" {
		return NewError(CodeInvalidMessage, "subagent.job", "goal is empty")
	}
	if !j.Status.Valid() {
		return NewError(CodeInvalidMessage, "subagent.job", fmt.Sprintf("invalid status %q", j.Status))
	}
	if j.CompletedAt != nil && j.CompletedAt.Before(j.CreatedAt) {
		return NewError(CodeInvalidMessage, "subagent.job", "completed_at precedes created_at")
	}
	return nil
}
