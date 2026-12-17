package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"shelton/internal/ctxmgr"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/prompt"
	"shelton/internal/provider"
)

type compactor struct {
	runner *Runner
}

func newCompactor(runner *Runner) *compactor {
	return &compactor{runner: runner}
}

// prepareHistory loads a session history and makes it safe to append a user
// message. Valid histories ending in a user message or tool results are
// interrupted turns; a synthetic assistant notice closes them. Corrupt
// histories are repaired in memory and logged.
func (c *compactor) prepareHistory(ctx context.Context, sessionID, turnID string) ([]model.Message, error) {
	r := c.runner
	_ = r

	history, err := c.runner.store.Messages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if len(history) == 0 {
		return history, nil
	}

	rawValid := true
	if err := model.ValidateSequence(history); err != nil {
		rawValid = false
		repaired, issues := model.Repair(history)
		attrs := []any{
			observability.Component("agent"),
			observability.SessionID(sessionID),
			observability.TurnID(turnID),
			slog.Int("issues", len(issues)),
			observability.Err(err),
		}
		if len(issues) > 0 {
			attrs = append(attrs, slog.String("first_issue", issues[0].Reason))
		}
		c.runner.logger.Warn("repaired session history", attrs...)
		if repairedErr := model.ValidateSequence(repaired); repairedErr != nil {
			return nil, model.WrapError(model.CodeInvalidSequence, "agent.history", repairedErr)
		}
		history = repaired
	}
	if len(history) == 0 {
		return history, nil
	}

	switch history[len(history)-1].Role {
	case model.RoleUser, model.RoleTool:
		notice := model.AssistantMessage(interruptedTurnNotice)
		if rawValid {
			stored, err := c.runner.store.AppendMessage(ctx, sessionID, notice)
			if err != nil {
				return nil, err
			}
			history = append(history, stored)
		} else {
			// Repairs are not rewritten into storage in M0. Keep the request
			// valid without appending a notice that would not pair with the
			// persisted (corrupt) sequence.
			history = append(history, notice)
		}
		if err := model.ValidateSequence(history); err != nil {
			return nil, model.WrapError(model.CodeInvalidSequence, "agent.history", err)
		}
	}

	return history, nil
}

// compact summarizes the middle of a history and atomically starts a child
// segment. A provider failure falls back to a deterministic summary; only
// cancellation aborts. The caller owns the turn guard and applies the returned
// session/history/snapshot to its local turn state.
func (c *compactor) compact(ctx context.Context, reason string, parent model.Session, turnID string, history []model.Message) (compactionOutcome, error) {
	r := c.runner
	_ = r

	plan, err := ctxmgr.PlanCompaction(history, c.runner.protectLastN)
	if err != nil {
		return compactionOutcome{}, err
	}
	if plan.Empty() {
		return compactionOutcome{}, nil
	}
	if err := ctx.Err(); err != nil {
		return compactionOutcome{}, model.WrapError(model.CodeCanceled, "agent.compact", err)
	}

	summaryTarget := c.summaryTargetOrDefault()
	summaryText, summaryFallback, summaryUsage, summaryLatency, err := c.summarize(ctx, summaryTarget, c.summarySafeMessages(plan.Middle))
	if err != nil {
		return compactionOutcome{}, err
	}
	// From here on a failure still reports the summary usage that was already
	// recorded, so the caller's turn budget accounts for it even though the
	// segment switch did not complete.
	outcome := compactionOutcome{}
	if summaryUsage.InputTokens > 0 || summaryUsage.OutputTokens > 0 {
		summaryUsage.CostUSD = summaryTarget.Info.EstimateCost(summaryUsage)
		if err := c.runner.journal.recordUsage(ctx,
			agentUsageRecord(parent.ID, summaryTarget, summaryUsage, summaryLatency)); err != nil {
			return compactionOutcome{}, err
		}
		outcome.usage = summaryUsage
		outcome.usageTarget = summaryTarget
	}

	now := time.Now().UTC()
	childID, err := newSessionID()
	if err != nil {
		return outcome, err
	}
	child := model.Session{
		ID:              childID,
		ConversationID:  parent.ConversationID,
		ParentSessionID: parent.ID,
		Source:          parent.Source,
		Model:           c.runner.target.Model,
		Status:          model.SessionActive,
		StartedAt:       now,
		Metadata: map[string]string{
			model.SessionMetadataContextSummary:         summaryText,
			model.SessionMetadataCompressedFrom:         parent.ID,
			model.SessionMetadataCacheInvalidatedAt:     strconv.FormatInt(now.Unix(), 10),
			model.SessionMetadataCacheInvalidationCause: reason,
		},
	}
	childSnapshot, err := c.runner.buildSnapshot(ctx, summaryText, "", false)
	if err != nil {
		return outcome, err
	}
	encoded, err := childSnapshot.Encode()
	if err != nil {
		return outcome, err
	}
	child.PromptSnapshot = encoded

	storedTail, err := c.runner.store.CompactSession(ctx, parent.ID, child, plan.Tail)
	if err != nil {
		return outcome, err
	}
	c.runner.cacheSnapshot(child.ID, childSnapshot)
	c.runner.adoptTurn(parent.ID, child.ID, turnID)

	c.runner.logger.Info("compacted conversation",
		observability.Component("agent"),
		observability.SessionID(parent.ID),
		observability.TurnID(turnID),
		slog.String("new_session", child.ID),
		slog.String("reason", reason),
		slog.Int("summarized_messages", len(plan.Middle)),
		slog.Bool("summary_fallback", summaryFallback))
	c.emitCompressedEvent(ctx, parent, child, plan, summaryFallback, reason, turnID)

	outcome.compacted = true
	outcome.session = child
	outcome.snapshot = childSnapshot
	outcome.history = storedTail
	outcome.summarized = len(plan.Middle)
	outcome.fallback = summaryFallback
	return outcome, nil
}

func (c *compactor) summarize(ctx context.Context, target provider.Target, middle []model.Message) (string, bool, model.Usage, time.Duration, error) {
	r := c.runner
	_ = r

	maxSummary, inputBudget := c.summaryBudget(target)
	if inputBudget <= 0 || maxSummary <= 0 {
		return ctxmgr.DeterministicSummary(middle), true, model.Usage{}, 0, nil
	}
	summarizer, err := ctxmgr.NewSummarizer(ctxmgr.SummarizerOptions{
		Provider:         target.Provider,
		Model:            target.Model,
		MaxTokens:        maxSummary,
		InputTokenBudget: inputBudget,
	})
	if err != nil {
		// Configuration cannot be wrong after NewRunner validated the target;
		// degrade rather than fail the turn.
		c.runner.logger.Warn("summarizer unavailable; using deterministic summary",
			observability.Component("agent"),
			observability.Err(err))
		return ctxmgr.DeterministicSummary(middle), true, model.Usage{}, 0, nil
	}
	started := time.Now()
	result := summarizer.Summarize(ctx, middle)
	latency := time.Since(started)
	if result.Err != nil {
		if ctx.Err() != nil || model.IsCode(result.Err, model.CodeCanceled) {
			return "", false, model.Usage{}, latency, model.WrapError(model.CodeCanceled,
				"agent.compact.summary", result.Err)
		}
		c.runner.logger.Warn("summary provider failed; using deterministic summary",
			observability.Component("agent"),
			observability.Err(result.Err))
	}
	if strings.TrimSpace(result.Text) == "" {
		return ctxmgr.DeterministicSummary(middle), true, result.Usage, latency, nil
	}
	return result.Text, result.Fallback, result.Usage, latency, nil
}

// summaryTargetOrDefault returns the auxiliary summary target when configured.
func (c *compactor) summaryTargetOrDefault() provider.Target {
	r := c.runner
	_ = r

	if c.runner.summaryTarget != nil {
		return *c.runner.summaryTarget
	}
	return c.runner.target
}

// summaryBudget reserves enough room for the summary call itself. The caps keep
// a very large context window from producing an expensive, unbounded summary.
func (c *compactor) summaryBudget(target provider.Target) (maxSummary int, inputBudget int) {
	r := c.runner
	_ = r

	maxOutput := target.Info.MaxOutputTokens
	if c.runner.summaryTarget == nil && c.runner.maxTokens > 0 && c.runner.maxTokens < maxOutput {
		maxOutput = c.runner.maxTokens
	}
	maxSummary = target.Info.ContextWindow / 8
	if maxSummary < 256 {
		maxSummary = 256
	}
	if maxSummary > 1200 {
		maxSummary = 1200
	}
	if maxOutput > 0 && maxSummary > maxOutput {
		maxSummary = maxOutput
	}
	if maxSummary < 1 {
		maxSummary = 1
	}
	inputBudget = target.Info.ContextWindow - maxSummary - 256
	if inputBudget < 256 {
		inputBudget = 256
	}
	return maxSummary, inputBudget
}

func (c *compactor) estimateRequest(snapshot prompt.Snapshot, messages []model.Message) int {
	r := c.runner
	_ = r

	return snapshot.EstimatedTokens + ctxmgr.EstimateMessages(messages)
}

func (c *compactor) shouldCompact(snapshot prompt.Snapshot, messages []model.Message) bool {
	r := c.runner
	_ = r

	estimated := c.estimateRequest(snapshot, messages)
	if c.runner.calibrator != nil {
		estimated = c.runner.calibrator.Scale(estimated)
	}
	return ctxmgr.ShouldCompact(estimated, c.runner.promptModel.ContextWindow, c.runner.maxTokens, c.runner.preflightThreshold)
}

func (c *compactor) microCompact(ctx context.Context, history []model.Message, session model.Session, turnID string) []model.Message {
	r := c.runner
	_ = r

	if c.runner.micro == nil {
		return append([]model.Message(nil), history...)
	}
	compacted, _, err := c.runner.micro.CompactMessages(history, session.ConversationID, turnID)
	if err != nil {
		// Micro-compaction is an optimization; the full history is still a
		// valid request and the provider can decide whether it fits.
		c.runner.logger.Warn("micro-compaction failed; sending full history",
			observability.Component("agent"),
			observability.SessionID(session.ID),
			observability.TurnID(turnID),
			observability.Err(err))
		return append([]model.Message(nil), history...)
	}
	return compacted
}

func (c *compactor) emitCompressedEvent(ctx context.Context, parent, child model.Session, plan ctxmgr.CompactionPlan, fallback bool, reason, turnID string) {
	r := c.runner
	_ = r

	data, err := json.Marshal(map[string]any{
		"from_session_id":     parent.ID,
		"to_session_id":       child.ID,
		"summarized_messages": len(plan.Middle),
		"tail_messages":       len(plan.Tail),
		"summary_fallback":    fallback,
		"reason":              reason,
	})
	if err != nil {
		return
	}
	c.runner.journal.emitEvent(ctx, model.Event{
		Type:           model.EventContextCompressed,
		At:             time.Now().UTC(),
		SessionID:      child.ID,
		ConversationID: child.ConversationID,
		TurnID:         turnID,
		Text:           fmt.Sprintf("context compacted: %d messages summarized", len(plan.Middle)),
		Data:           data,
	})
}

// summarySafeMessages removes binary content before a summary request. Summary
// targets are auxiliary and may not support vision or file parts.
func (c *compactor) summarySafeMessages(messages []model.Message) []model.Message {
	r := c.runner
	_ = r

	out := make([]model.Message, len(messages))
	for i, message := range messages {
		out[i] = message
		if len(message.Content) == 0 {
			continue
		}
		parts := make([]model.ContentPart, 0, len(message.Content))
		for _, part := range message.Content {
			switch part.Type {
			case model.ContentImage:
				parts = append(parts, model.TextPart("[image omitted from summary]"))
			case model.ContentFile:
				if strings.TrimSpace(part.Name) != "" {
					parts = append(parts, model.TextPart(fmt.Sprintf("[attachment omitted from summary: %s]", part.Name)))
				} else {
					parts = append(parts, model.TextPart("[attachment omitted from summary]"))
				}
			default:
				parts = append(parts, part)
			}
		}
		out[i].Content = parts
	}
	return out
}
