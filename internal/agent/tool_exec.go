package agent

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/tool"
)

// toolExecutor runs one batch of model tool calls. It never decides policy:
// tool.Set.Invoke owns PolicyEngine and ExecutionBinding.
type toolExecutor struct {
	runner *Runner
}

func newToolExecutor(runner *Runner) *toolExecutor {
	return &toolExecutor{runner: runner}
}

// executeToolCalls runs one batch of tool calls. Calls run concurrently up to
// toolParallelism unless any call names an interactive tool, in which case the
// whole batch runs serially. Results are returned in the original call order
// even when calls finish out of order. A non-nil error reports cancellation;
// the returned results then contain completed outputs plus interrupted markers
// for unfinished calls so the persisted history stays valid.
func (t *toolExecutor) executeToolCalls(ctx context.Context, session model.Session, turnID string, calls []model.ToolCall) ([]model.ToolResult, error) {
	r := t.runner
	_ = r

	if len(calls) == 0 {
		return nil, nil
	}
	if t.runner.tools == nil {
		return resultsFromMessages(unavailableToolResults(calls)), nil
	}

	serial := t.runner.toolParallelism <= 1
	for _, call := range calls {
		if t.runner.tools.Interactive(call.Name) {
			serial = true
			break
		}
	}

	results := make([]model.ToolResult, len(calls))
	execute := func(index int) {
		results[index] = t.executeToolCall(ctx, session, turnID, calls[index])
	}
	if serial {
		for index := range calls {
			execute(index)
		}
	} else {
		sem := make(chan struct{}, t.runner.toolParallelism)
		var wait sync.WaitGroup
		for index := range calls {
			index := index
			wait.Add(1)
			go func() {
				defer wait.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				execute(index)
			}()
		}
		wait.Wait()
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return results, ctxErr
	}
	return results, nil
}

func (t *toolExecutor) executeToolCall(ctx context.Context, session model.Session, turnID string, call model.ToolCall) model.ToolResult {
	r := t.runner
	_ = r

	startedAt := time.Now()
	var result model.ToolResult
	var policyResult tool.PolicyResult
	if t.runner.metrics != nil {
		defer func() {
			status := "ok"
			switch {
			case ctx.Err() != nil:
				status = "canceled"
			case result.IsError:
				status = "error"
			}
			t.runner.metrics.ObserveTool(call.Name, status, time.Since(startedAt))
		}()
	}
	t.runner.journal.emitToolEvent(ctx, model.EventToolStarted, session, turnID, call, "", "", map[string]string{
		"args_preview": t.runner.journal.toolArgumentsPreview(call),
	})

	switch {
	case ctx.Err() != nil:
		result = interruptedToolResult(call)
	case t.runner.tools == nil:
		result = model.ToolResult{
			CallID:  call.ID,
			Name:    call.Name,
			Content: `{"error":"tool execution is not available in this build","code":"tool_unavailable"}`,
			IsError: true,
		}
	default:
		toolCtx := tool.WithSession(ctx, session.ID)
		toolCtx = tool.WithResultScope(toolCtx, session.ConversationID, turnID)
		toolCtx = tool.WithAvailableTools(toolCtx, t.runner.toolNames)
		versions := AuditVersionsFromContext(ctx)
		toolCtx = tool.WithAuditVersions(toolCtx, tool.AuditVersions{
			ConfigRevision:      versions.ConfigRevision,
			ToolSnapshotVersion: versions.ToolSnapshotVersion,
		})
		var policyHolder *tool.PolicyResultHolder
		toolCtx, policyHolder = tool.WithPolicyResultHolder(toolCtx)
		executed, err := t.runner.tools.Invoke(toolCtx, call)
		policyResult = policyHolder.Get()
		switch {
		case err != nil && ctx.Err() != nil:
			result = interruptedToolResult(call)
		case err != nil:
			t.runner.logger.Warn("tool execution failed",
				observability.Component("agent"),
				observability.SessionID(session.ID),
				observability.TurnID(turnID),
				observability.ToolName(call.Name),
				observability.ToolCallID(call.ID),
				observability.Err(err))
			result = toolErrorResult(call, "tool execution failed")
		default:
			result = executed
		}
	}

	status := "ok"
	switch {
	case ctx.Err() != nil:
		status = "canceled"
	case result.IsError:
		status = "error"
	}
	duration := time.Since(startedAt)
	t.runner.journal.recordToolAudit(ctx, session, turnID, call, result, status, startedAt, policyResult)
	t.runner.logger.Debug("tool call finished",
		observability.Component("agent"),
		observability.SessionID(session.ID),
		observability.TurnID(turnID),
		observability.ToolName(call.Name),
		observability.ToolCallID(call.ID),
		slog.String("status", status),
		slog.Int64("duration_ms", duration.Milliseconds()))
	t.runner.journal.emitToolEvent(ctx, model.EventToolFinished, session, turnID, call, "", status, struct {
		DurationMS int64    `json:"duration_ms"`
		Artifacts  []string `json:"artifacts,omitempty"`
	}{
		DurationMS: duration.Milliseconds(),
		Artifacts:  result.Artifacts,
	})
	return result
}
