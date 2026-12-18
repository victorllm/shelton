package kernel

import (
	"context"
	"log/slog"
	"time"

	"shelton/internal/approval"
	"shelton/internal/model"
)

// TitleScheduler schedules automatic conversation title generation.
type TitleScheduler interface {
	Schedule(conversationID, sessionID, turnID string, emit func(model.Event))
}

// SubagentCanceler cancels active subagent work owned by a conversation.
type SubagentCanceler interface {
	CancelParent(conversationID string) bool
}

// SessionHooks are app-provided background callbacks invoked by the session runtime.
type SessionHooks interface {
	ScheduleBackgroundCompact(sessionKey string)
	NoteCuratorActivity(sessionID string)
}

// SessionRuntimePorts is the dependency set for a resident runtimeSession. The app
// composition root supplies concrete adapters; kernel session runtime never
// holds *app.Runtime.
type SessionRuntimePorts struct {
	Store          RuntimeStore
	Tools          ToolRuntime
	Approvals      ApprovalService
	Runner         RunnerFactory
	Events         EventSink
	Policy         PolicyAuthorizer
	Logger         *slog.Logger
	Clock          func() time.Time
	NewID          func(prefix string) (string, error)
	Titles         TitleScheduler
	Subagents      SubagentCanceler
	Hooks          SessionHooks
	ApprovalEvents *ApprovalEventRouter
}

// PendingApprovalView is the neutral pending approval projection exposed by
// kernel session state; app/localapi adapters map it to transport DTOs.
type PendingApprovalView struct {
	ID       string
	ToolName string
	Command  string
}

func PendingApprovalViews(items []approval.Request) []PendingApprovalView {
	out := make([]PendingApprovalView, 0, len(items))
	for _, item := range items {
		out = append(out, PendingApprovalView{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

var _ = context.Background
