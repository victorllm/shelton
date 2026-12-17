package agent

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"shelton/internal/model"
	"shelton/internal/provider"
)

// budgetEventData is the stable payload of budget events. It intentionally
// carries only limits and consumption, never prompts, replies or tool
// arguments.
type budgetEventData struct {
	Dimension string  `json:"dimension"`
	Used      float64 `json:"used,omitempty"`
	Limit     float64 `json:"limit,omitempty"`
	Percent   int     `json:"percent,omitempty"`
}

// turnBudget tracks one turn's token consumption and the conversation's cost
// consumption. It is owned by the turn goroutine; counters crossed by the
// runner are atomic.
type turnBudget struct {
	maxTokens int
	maxCost   float64
	tokens    int
	cost      float64
	tree      *BudgetTree

	tokenWarned       bool
	costWarned        bool
	costUnknownWarned bool
}

func (b *turnBudget) add(usage model.Usage) {
	b.tokens += usage.Total()
	b.cost += usage.CostUSD
	if b.tree != nil {
		b.tree.Add(usage)
	}
}

// exceeded reports the dimension that is at or over its limit. Token takes
// precedence when both cross at the same observation point.
func (b *turnBudget) exceeded() (string, float64, float64, bool) {
	if b.maxTokens > 0 && b.tokens >= b.maxTokens {
		return "tokens", float64(b.tokens), float64(b.maxTokens), true
	}
	if b.maxCost > 0 && b.cost >= b.maxCost {
		return "cost", b.cost, b.maxCost, true
	}
	if b.tree != nil {
		return b.tree.Exceeded()
	}
	return "", 0, 0, false
}

// warning reports the next dimension that crossed 80% and has not warned this
// turn. Each dimension warns at most once per turn.
func (b *turnBudget) warning() (string, float64, float64, bool) {
	if b.maxTokens > 0 && !b.tokenWarned && b.tokens*5 >= b.maxTokens*4 {
		b.tokenWarned = true
		return "tokens", float64(b.tokens), float64(b.maxTokens), true
	}
	if b.maxCost > 0 && !b.costWarned && b.cost*5 >= b.maxCost*4 {
		b.costWarned = true
		return "cost", b.cost, b.maxCost, true
	}
	return "", 0, 0, false
}

func budgetPercent(used, limit float64) int {
	if limit <= 0 {
		return 0
	}
	return int(used * 100 / limit)
}

func budgetSummaryFor(dimension string, used, limit float64) string {
	if dimension == "tokens" {
		return fmt.Sprintf(
			"The turn reached its token budget after using %d of %d tokens before a final answer was produced. Pending work is unfinished.",
			int(used), int(limit))
	}
	return fmt.Sprintf(
		"The conversation reached its cost budget after using %s of %s USD before a final answer was produced. Pending work is unfinished.",
		strconv.FormatFloat(used, 'f', 4, 64), strconv.FormatFloat(limit, 'f', 4, 64))
}

func (r *Runner) emitBudgetEvent(ctx context.Context, eventType model.EventType, session model.Session, turnID string, data budgetEventData) {
	raw, err := model.MarshalStable(data)
	if err != nil {
		return
	}
	r.journal.emitEvent(ctx, model.Event{
		Type:           eventType,
		At:             time.Now().UTC(),
		SessionID:      session.ID,
		ConversationID: session.ConversationID,
		TurnID:         turnID,
		Data:           raw,
	})
}

func (r *Runner) emitBudgetWarnings(ctx context.Context, budget *turnBudget, session model.Session, turnID string) {
	for {
		dimension, used, limit, ok := budget.warning()
		if !ok {
			return
		}
		if r.budgetCounters != nil {
			r.budgetCounters.warnings.Add(1)
		}
		r.emitBudgetEvent(ctx, model.EventBudgetWarning, session, turnID, budgetEventData{
			Dimension: dimension,
			Used:      used,
			Limit:     limit,
			Percent:   budgetPercent(used, limit),
		})
	}
}

// noteCostUnknown warns once per turn when the cost cap is enabled but the
// target has no pricing, because then the cost cap cannot be trusted. Token
// protection remains active.
func (r *Runner) noteCostUnknown(ctx context.Context, budget *turnBudget, session model.Session, turnID string, target provider.Target, usage model.Usage) {
	if r.maxConversationCostUSD <= 0 || budget.costUnknownWarned {
		return
	}
	if usage.Total() <= 0 || target.Info.Pricing != nil {
		return
	}
	budget.costUnknownWarned = true
	if r.budgetCounters != nil {
		r.budgetCounters.costUnknown.Add(1)
	}
	r.emitBudgetEvent(ctx, model.EventBudgetCostUnknown, session, turnID, budgetEventData{
		Dimension: "cost",
	})
}

// finishBudget closes a turn that reached a budget. When assistant is set it
// is a tool-call response whose tools must not run: the assistant message and
// one CANCELED result per call are persisted first, keeping the history valid.
// The returned status reuses the iteration-budget state, so no schema changes
// are needed.
func (r *Runner) finishBudget(ctx context.Context, result TurnResult, session model.Session, turnID, queueID string,
	assistant *model.Message, dimension string, used, limit float64) (TurnResult, error) {
	if assistant != nil {
		if _, err := r.store.AppendMessage(ctx, session.ID, *assistant); err != nil {
			return turnFailure(result, err)
		}
		toolMessages := make([]model.Message, 0, len(assistant.ToolCalls))
		for _, call := range assistant.ToolCalls {
			toolMessages = append(toolMessages, interruptedToolResult(call).Message())
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), toolResultPersistTimeout)
		_, persistErr := r.store.AppendMessages(persistCtx, session.ID, toolMessages)
		cancel()
		if persistErr != nil {
			return turnFailure(result, persistErr)
		}
	}
	summary := model.AssistantMessage(budgetSummaryFor(dimension, used, limit))
	stored, err := r.journal.appendFinalMessage(ctx, queueID, session.ID, summary,
		TurnStatusBudgetExceeded, "", "")
	if err != nil {
		return turnFailure(result, err)
	}
	if r.budgetCounters != nil {
		r.budgetCounters.exceeded.Add(1)
	}
	r.emitBudgetEvent(ctx, model.EventBudgetExceeded, session, turnID, budgetEventData{
		Dimension: dimension,
		Used:      used,
		Limit:     limit,
		Percent:   budgetPercent(used, limit),
	})
	result.Status = TurnStatusBudgetExceeded
	result.Message = stored
	return result, nil
}
