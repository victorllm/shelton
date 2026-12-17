package agent

import (
	"context"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/prompt"
)

// snapshotFor returns the session's frozen prompt snapshot. It first reuses an
// in-memory snapshot, then a persisted one compatible with the current model,
// and only then assembles and persists a new prompt. The session turn guard
// serializes same-session callers, so a rebuild cannot race another turn.
func (r *Runner) snapshotFor(ctx context.Context, sessionID string) (prompt.Snapshot, error) {
	snapshot, ok := r.promptCache.get(sessionID)
	if ok {
		return snapshot, nil
	}

	if store, ok := r.store.(PromptSnapshotStore); ok {
		raw, err := store.SessionPromptSnapshot(ctx, sessionID)
		if err != nil {
			return prompt.Snapshot{}, err
		}
		if len(raw) > 0 {
			persisted, err := prompt.DecodeSnapshot(raw)
			switch {
			case err != nil:
				r.logger.Warn("discard invalid prompt snapshot",
					observability.Component("agent"),
					observability.SessionID(sessionID),
					observability.Err(err))
			case r.snapshotCompatible(persisted):
				r.cacheSnapshot(sessionID, persisted)
				return persisted, nil
			default:
				r.logger.Info("rebuild prompt snapshot for changed model",
					observability.Component("agent"),
					observability.SessionID(sessionID))
			}
		}
	}

	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return prompt.Snapshot{}, err
	}
	summary := ""
	if session.Metadata != nil {
		summary = session.Metadata[model.SessionMetadataContextSummary]
	}
	if err := ctx.Err(); err != nil {
		return prompt.Snapshot{}, model.WrapError(model.CodeCanceled, "agent.prompt", err)
	}
	_, canPersist := r.store.(PromptSnapshotStore)
	built, err := r.buildSnapshot(ctx, summary, sessionID, canPersist)
	if err != nil {
		return prompt.Snapshot{}, err
	}
	r.cacheSnapshot(sessionID, built)
	return built, nil
}

// buildSnapshot assembles a prompt from the current memory and skills
// providers. A non-empty summary is rendered in the context_summary block and
// makes the snapshot incompatible with any earlier one. When persistID is
// non-empty the snapshot is stored for that session; compression builds the
// child snapshot before inserting the child row and persists it in that row.
func (r *Runner) buildSnapshot(ctx context.Context, summary, persistID string, persist bool) (prompt.Snapshot, error) {
	memorySnapshot := ""
	if r.memory != nil {
		text, memoryErr := r.memory.MemorySnapshot()
		if memoryErr != nil {
			return prompt.Snapshot{}, model.WrapError(model.CodeInternal,
				"agent.prompt.memory", memoryErr)
		}
		memorySnapshot = text
	}
	skillsIndex := ""
	if r.skills != nil {
		text, skillsErr := r.skills.SkillsIndex()
		if skillsErr != nil {
			return prompt.Snapshot{}, model.WrapError(model.CodeInternal,
				"agent.prompt.skills", skillsErr)
		}
		skillsIndex = text
	}
	built, err := r.prompt.Build(prompt.BuildOptions{
		Model:          r.promptModel,
		Tools:          r.toolDefinitions,
		Workspace:      r.workspace,
		Home:           r.home,
		MemorySnapshot: memorySnapshot,
		SkillsIndex:    skillsIndex,
		ContextSummary: summary,
	})
	if err != nil {
		return prompt.Snapshot{}, err
	}
	if persist {
		store, ok := r.store.(PromptSnapshotStore)
		if !ok {
			return prompt.Snapshot{}, model.NewError(model.CodeInternal, "agent.prompt",
				"store does not support prompt snapshots")
		}
		encoded, err := built.Encode()
		if err != nil {
			return prompt.Snapshot{}, err
		}
		if err := store.SetSessionPromptSnapshot(ctx, persistID, encoded); err != nil {
			return prompt.Snapshot{}, err
		}
	}
	return built, nil
}

func (r *Runner) snapshotCompatible(snapshot prompt.Snapshot) bool {
	return snapshot.Model == r.promptModel.ID &&
		snapshot.ContextWindow == r.promptModel.ContextWindow &&
		snapshot.MaxOutputTokens == r.promptModel.MaxOutputTokens
}

func (r *Runner) cacheSnapshot(sessionID string, snapshot prompt.Snapshot) {
	r.promptCache.put(sessionID, snapshot)
}
