package ctxmgr

import (
	"fmt"

	"shelton/internal/model"
)

const (
	// DefaultProtectLastN keeps roughly the final twenty messages verbatim.
	DefaultProtectLastN = 20
	// DefaultPreflightThreshold compacts when the estimated request exceeds
	// this fraction of the context window (design.md §8.1).
	DefaultPreflightThreshold = 0.50
	// NextRequestThreshold compacts when the estimated input plus reserved
	// output would exceed this fraction of the window.
	NextRequestThreshold = 0.80
)

// ShouldCompact applies the preflight trigger. It intentionally uses the
// calibrated estimate so provider-reported usage can make the trigger earlier.
func ShouldCompact(estimated, contextWindow, maxOutput int, preflight float64) bool {
	if estimated <= 0 || contextWindow <= 0 {
		return false
	}
	if preflight <= 0 || preflight >= 1 {
		preflight = DefaultPreflightThreshold
	}
	if float64(estimated) > float64(contextWindow)*preflight {
		return true
	}
	if maxOutput > 0 && float64(estimated+maxOutput) > float64(contextWindow)*NextRequestThreshold {
		return true
	}
	return false
}

// CompactionPlan splits a valid history into the middle to summarize and the
// protected tail to copy verbatim into the next session segment.
type CompactionPlan struct {
	Middle []model.Message
	Tail   []model.Message
}

// Empty reports whether there is nothing to compress.
func (p CompactionPlan) Empty() bool { return len(p.Middle) == 0 }

// PlanCompaction protects at least the final protectLastN messages without
// splitting a turn or a tool-call/result pair. The protected tail begins at a
// user message, walking backwards from the requested boundary; both halves are
// validated independently.
//
// A history with too few messages, or a single very long turn that contains no
// earlier user boundary, produces an empty plan. Callers then continue with the
// complete history rather than risking an invalid segment.
func PlanCompaction(messages []model.Message, protectLastN int) (CompactionPlan, error) {
	if protectLastN <= 0 {
		return CompactionPlan{}, model.NewError(model.CodeInvalidInput,
			"ctxmgr.compact.plan", "protect_last_n must be positive")
	}
	if len(messages) == 0 {
		return CompactionPlan{}, nil
	}
	if err := model.ValidateSequence(messages); err != nil {
		return CompactionPlan{}, model.WrapErrorf(model.CodeInvalidSequence,
			"ctxmgr.compact.plan", err, "history")
	}

	start := len(messages) - protectLastN
	if start <= 0 {
		return CompactionPlan{}, nil
	}
	for start > 0 && messages[start].Role != model.RoleUser {
		start--
	}
	if start <= 0 {
		return CompactionPlan{}, nil
	}

	middle := append([]model.Message(nil), messages[:start]...)
	tail := append([]model.Message(nil), messages[start:]...)
	if err := model.ValidateSequence(middle); err != nil {
		return CompactionPlan{}, model.WrapErrorf(model.CodeInvalidSequence,
			"ctxmgr.compact.plan", err, "middle segment")
	}
	if err := model.ValidateSequence(tail); err != nil {
		return CompactionPlan{}, model.WrapErrorf(model.CodeInvalidSequence,
			"ctxmgr.compact.plan", err, "protected tail")
	}
	if len(middle) == 0 || len(tail) == 0 {
		return CompactionPlan{}, nil
	}
	return CompactionPlan{Middle: middle, Tail: tail}, nil
}

// ValidateCompactionPlan checks the split invariants for persisted segments.
func (p CompactionPlan) Validate() error {
	if len(p.Middle) == 0 {
		return model.NewError(model.CodeInvalidInput, "ctxmgr.compact.plan", "middle segment is empty")
	}
	if len(p.Tail) == 0 {
		return model.NewError(model.CodeInvalidInput, "ctxmgr.compact.plan", "tail segment is empty")
	}
	if err := model.ValidateSequence(p.Middle); err != nil {
		return model.WrapErrorf(model.CodeInvalidSequence, "ctxmgr.compact.plan", err, "middle segment")
	}
	if err := model.ValidateSequence(p.Tail); err != nil {
		return model.WrapErrorf(model.CodeInvalidSequence, "ctxmgr.compact.plan", err, "tail segment")
	}
	if p.Tail[0].Role != model.RoleUser {
		return model.NewError(model.CodeInvalidInput, "ctxmgr.compact.plan",
			fmt.Sprintf("tail begins with %q, want user", p.Tail[0].Role))
	}
	return nil
}
