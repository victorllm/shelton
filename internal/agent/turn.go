package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider"
)

type turnRun struct {
	runner *Runner
	input  TurnInput
}

func newTurnRun(runner *Runner, input TurnInput) *turnRun {
	return &turnRun{runner: runner, input: input}
}

// RunTurn appends one user message, calls the provider, and persists the final
// assistant message. A turn belongs to exactly one session; concurrent turns on
// the same session fail with CodeConflict. Cancellation after the user message
// is persisted leaves a recoverable history: the next turn appends a synthetic
// interruption notice before the new user message.
func (t *turnRun) run(ctx context.Context) (result TurnResult, err error) {
	r := t.runner
	input := t.input
	if ctx != nil {
		ctx = WithAuditVersions(ctx, AuditVersions{ConfigRevision: input.ConfigRevision,
			ToolSnapshotVersion: input.ToolSnapshotVersion, RuntimeStartedAt: input.RuntimeStartedAt})
	}
	if ctx == nil {
		return TurnResult{}, model.NewError(model.CodeInvalidInput, "agent.turn", "context is nil")
	}
	sessionID := strings.TrimSpace(input.SessionID)
	if sessionID == "" {
		return TurnResult{}, model.NewError(model.CodeInvalidInput, "agent.turn", "session id is empty")
	}
	hasAttachments := len(input.Attachments) > 0
	if strings.TrimSpace(input.Text) == "" && !hasAttachments {
		return TurnResult{}, model.NewError(model.CodeInvalidInput, "agent.turn", "user text is empty")
	}
	if hasAttachments {
		if r.attachments == nil {
			return TurnResult{}, model.NewError(model.CodeUnavailable, "agent.turn",
				"attachments are not configured")
		}
		for index, part := range input.Attachments {
			if err := part.Validate(); err != nil {
				return TurnResult{}, model.WrapErrorf(model.CodeInvalidInput, "agent.turn", err,
					"attachment %d", index+1)
			}
			if part.Type == model.ContentImage && !r.target.Info.SupportsVision {
				return TurnResult{}, model.NewError(model.CodeInvalidInput, "agent.turn",
					"the selected model does not support image input")
			}
		}
	}

	turnID, release, err := r.beginTurn(sessionID)
	if err != nil {
		return TurnResult{}, err
	}
	result = TurnResult{
		TurnID:    turnID,
		SessionID: sessionID,
		Status:    TurnStatusFailed,
	}
	if r.metrics != nil {
		started := time.Now()
		source := r.metricsSource
		if source == "" {
			source = "runtime"
		}
		defer func() {
			status := string(result.Status)
			if status == "" {
				status = "unknown"
			}
			r.metrics.ObserveTurn(source, status, time.Since(started))
		}()
	}
	newEvent := func(eventType model.EventType) model.Event {
		return model.Event{
			Type:      eventType,
			At:        time.Now().UTC(),
			SessionID: sessionID,
			TurnID:    turnID,
		}
	}
	defer func() {
		if value := recover(); value != nil {
			panicErr := observability.Recover(value, r.logger, "agent")
			result = TurnResult{
				TurnID:    turnID,
				SessionID: sessionID,
				Status:    TurnStatusFailed,
			}
			err = model.WrapError(model.CodeInternal, "agent.turn", panicErr)
		}
		r.journal.logTurn(result, err)
		// Emit while the per-session turn guard is still held so a following
		// turn cannot publish turn.started before this turn.finished.
		usage := result.Usage
		finished := newEvent(model.EventTurnFinished)
		finished.Status = string(result.Status)
		finished.Usage = &usage
		finished.Error = eventError(err)
		r.journal.completeTurnDelivery(ctx, input.QueueID, result, err)
		r.journal.emitEvent(ctx, finished)
		release()
	}()

	r.journal.emitEvent(ctx, newEvent(model.EventTurnStarted))

	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return turnFailure(result, err)
	}
	if session.Status != model.SessionActive {
		return turnFailure(result, model.NewError(model.CodeConflict, "agent.turn",
			fmt.Sprintf("session %q is not active", sessionID)))
	}
	budget := &turnBudget{
		maxTokens: r.maxTokensPerTurn,
		maxCost:   r.maxConversationCostUSD,
		tree:      r.budgetTree,
	}
	if budget.maxCost > 0 {
		// The cost cap is per conversation, so the baseline includes every
		// earlier turn and every compacted segment. A read failure fails the
		// turn: without the baseline the cap could be silently bypassed.
		baseline, usageErr := r.conversationUsage.ConversationUsage(ctx, session.ConversationID)
		if usageErr != nil {
			return turnFailure(result, usageErr)
		}
		budget.cost = baseline.CostUSD
	}
	tree := r.budgetTree
	if tree == nil {
		tree = NewBudgetTree(r.maxTokensPerTurn, r.maxConversationCostUSD)
	}
	tree.SetCost(budget.cost)
	budget.tree = tree
	ctx = WithBudgetTree(ctx, tree)
	history, err := r.compactor.prepareHistory(ctx, sessionID, turnID)
	if err != nil {
		return turnFailure(result, err)
	}
	if r.notices != nil {
		delivered, noticeErr := r.notices.DeliverPending(ctx, sessionID)
		switch {
		case noticeErr != nil && (ctx.Err() != nil || model.IsCode(noticeErr, model.CodeCanceled)):
			return turnFailure(result, noticeErr)
		case noticeErr != nil:
			// A background notice is best-effort; the turn still runs and the
			// undelivered batch is retried at the next turn.
			r.logger.Warn("background notice delivery failed",
				observability.Component("agent"),
				observability.SessionID(sessionID),
				observability.TurnID(turnID),
				observability.Err(noticeErr))
		case delivered:
			history, err = r.store.Messages(ctx, sessionID)
			if err != nil {
				return turnFailure(result, err)
			}
		}
	}
	snapshot, err := r.snapshotFor(ctx, sessionID)
	if err != nil {
		return turnFailure(result, err)
	}

	userMessage := model.UserMessage(input.Text)
	if hasAttachments {
		parts := make([]model.ContentPart, 0, 1+len(input.Attachments))
		if strings.TrimSpace(input.Text) != "" {
			parts = append(parts, model.TextPart(input.Text))
		}
		parts = append(parts, input.Attachments...)
		userMessage = model.UserContentMessage(parts)
	}
	nextHistory := append(append([]model.Message(nil), history...), userMessage)
	if err := model.ValidateSequence(nextHistory); err != nil {
		return turnFailure(result, model.WrapError(model.CodeInvalidSequence, "agent.history", err))
	}
	storedUser, err := r.store.AppendMessage(ctx, sessionID, userMessage)
	if err != nil {
		return turnFailure(result, err)
	}
	history = append(history, storedUser)

	var totalUsage model.Usage
	iterations := 0
	for iterations < r.maxIterations {
		if err := ctx.Err(); err != nil {
			return turnFailure(result, model.WrapError(model.CodeCanceled, "agent.turn", err))
		}
		if dimension, used, limit, over := budget.exceeded(); over {
			return r.finishBudget(ctx, result, session, turnID, input.QueueID, nil, dimension, used, limit)
		}
		iterations++
		result.Iterations = iterations

		requestHistory := r.compactor.microCompact(ctx, history, session, turnID)
		if r.compactor.shouldCompact(snapshot, requestHistory) {
			outcome, compactErr := r.compactor.compact(ctx, compactionReasonPreflight, session, turnID, history)
			if outcome.usage.Total() > 0 {
				// A compaction summary is a model call and counts against the
				// turn budget even when the segment switch later failed.
				totalUsage.Add(outcome.usage)
				result.Usage = totalUsage
				budget.add(outcome.usage)
				r.noteCostUnknown(ctx, budget, session, turnID, outcome.usageTarget, outcome.usage)
				r.emitBudgetWarnings(ctx, budget, session, turnID)
			}
			switch {
			case compactErr != nil && (ctx.Err() != nil || model.IsCode(compactErr, model.CodeCanceled)):
				return turnFailure(result, compactErr)
			case compactErr != nil:
				// Compression is best-effort at this point: the request may
				// still fit, and failing here would lose a recoverable turn.
				r.logger.Warn("preflight compaction failed",
					observability.Component("agent"),
					observability.SessionID(sessionID),
					observability.TurnID(turnID),
					observability.Err(compactErr))
			case outcome.compacted:
				session = outcome.session
				sessionID = session.ID
				history = outcome.history
				snapshot = outcome.snapshot
				result.SessionID = sessionID
				requestHistory = r.compactor.microCompact(ctx, history, session, turnID)
			}
		}
		// Compaction may have crossed the budget with its summary call; stop
		// before spending another model call.
		if dimension, used, limit, over := budget.exceeded(); over {
			return r.finishBudget(ctx, result, session, turnID, input.QueueID, nil, dimension, used, limit)
		}
		requestEstimate := r.compactor.estimateRequest(snapshot, requestHistory)
		providerHistory, err := r.providerHistory(ctx, requestHistory, r.target.Info.SupportsVision)
		if err != nil {
			return turnFailure(result, err)
		}

		request := provider.Request{
			Model:       r.target.Model,
			System:      snapshot.ProviderBlocks(),
			Messages:    providerHistory,
			Tools:       r.toolDefinitions,
			Temperature: cloneTemperature(r.temperature),
			MaxTokens:   r.maxTokens,
			CacheKey:    snapshot.ContentHash,
		}
		r.journal.emitEvent(ctx, newEvent(model.EventModelStarted))
		modelStarted := time.Now()
		events, err := r.target.Provider.Stream(ctx, request)
		if err != nil {
			if r.metrics != nil {
				r.metrics.ObserveProvider(r.target.ProviderName, "error", time.Since(modelStarted))
			}
			return turnFailure(result, err)
		}
		response, err := provider.CollectWithHandler(ctx, events, func(event provider.Event) {
			switch event.Type {
			case provider.EventTextDelta:
				if event.Text == "" {
					return
				}
				delta := newEvent(model.EventModelDelta)
				delta.Text = event.Text
				r.journal.emitEvent(ctx, delta)
			case provider.EventReasoningDelta:
				if event.Text == "" {
					return
				}
				delta := newEvent(model.EventModelReasoning)
				delta.Text = event.Text
				r.journal.emitEvent(ctx, delta)
			case provider.EventUsage:
				if event.Usage == nil {
					return
				}
				usage := *event.Usage
				usageEvent := newEvent(model.EventModelUsage)
				usageEvent.Usage = &usage
				r.journal.emitEvent(ctx, usageEvent)
			}
		})
		if err != nil {
			if r.metrics != nil {
				status := "error"
				if ctx.Err() != nil || model.IsCode(err, model.CodeCanceled) {
					status = "canceled"
				}
				r.metrics.ObserveProvider(r.target.ProviderName, status, time.Since(modelStarted))
			}
			return turnFailure(result, err)
		}
		latency := time.Since(modelStarted)
		servedBy := r.responseTarget(response)
		if r.metrics != nil {
			r.metrics.ObserveProvider(servedBy.ProviderName, "ok", latency)
		}
		response.Usage.CostUSD = servedBy.Info.EstimateCost(response.Usage)
		totalUsage.Add(response.Usage)
		result.Usage = totalUsage
		if r.calibrator != nil {
			r.calibrator.Observe(requestEstimate, response.Usage.InputTokens)
		}
		if err := r.journal.recordUsage(ctx, agentUsageRecord(sessionID, servedBy, response.Usage, latency)); err != nil {
			return turnFailure(result, err)
		}
		budget.add(response.Usage)
		r.noteCostUnknown(ctx, budget, session, turnID, servedBy, response.Usage)
		r.emitBudgetWarnings(ctx, budget, session, turnID)

		if !response.Message.HasToolCalls() {
			// A final answer completes even when this call crossed the budget;
			// the cap only prevents further model calls and tool executions.
			stored, err := r.journal.appendFinalMessage(ctx, input.QueueID, sessionID, response.Message,
				TurnStatusCompleted, "", "")
			if err != nil {
				return turnFailure(result, err)
			}
			result.Status = TurnStatusCompleted
			result.Message = stored
			return result, nil
		}

		// The response requested tools but the budget was already crossed by
		// this call. Persist the assistant request with CANCELED results so
		// the history stays valid, then close the turn without running tools.
		if dimension, used, limit, over := budget.exceeded(); over {
			return r.finishBudget(ctx, result, session, turnID, input.QueueID, &response.Message, dimension, used, limit)
		}

		// Persist the complete assistant tool-call message before executing so
		// a crash leaves a recoverable (repairable) history rather than losing
		// the model's request.
		storedAssistant, err := r.store.AppendMessage(ctx, sessionID, response.Message)
		if err != nil {
			return turnFailure(result, err)
		}
		history = append(history, storedAssistant)

		toolResults, toolCancelErr := r.toolExec.executeToolCalls(ctx, session, turnID, response.Message.ToolCalls)
		toolMessages := make([]model.Message, 0, len(toolResults))
		for _, toolResult := range toolResults {
			toolMessages = append(toolMessages, toolResult.Message())
		}
		// Interrupted turns keep completed tool results and mark unfinished
		// calls interrupted. Persist with a fresh bounded context so a canceled
		// turn context cannot prevent that final write.
		persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), toolResultPersistTimeout)
		storedTools, persistErr := r.store.AppendMessages(persistCtx, sessionID, toolMessages)
		cancelPersist()
		if persistErr != nil {
			return turnFailure(result, persistErr)
		}
		history = append(history, storedTools...)
		if toolCancelErr != nil {
			return turnFailure(result, model.WrapError(model.CodeCanceled, "agent.tools", toolCancelErr))
		}

		if iterations >= r.maxIterations {
			summary := model.AssistantMessage(budgetSummary(iterations))
			storedSummary, err := r.journal.appendFinalMessage(ctx, input.QueueID, sessionID, summary,
				TurnStatusBudgetExceeded, "", "")
			if err != nil {
				return turnFailure(result, err)
			}
			result.Status = TurnStatusBudgetExceeded
			result.Message = storedSummary
			return result, nil
		}
	}

	return turnFailure(result, model.NewError(model.CodeInternal, "agent.turn",
		"iteration budget exhausted without a response"))
}
