package curator

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/provider"
)

const (
	eventSuggestionCreated   = "suggestion.created"
	eventSuggestionApplied   = "suggestion.applied"
	eventSuggestionFailed    = "suggestion.apply_failed"
	eventSuggestionDismissed = "suggestion.dismissed"
	eventSuggestionRolled    = "suggestion.rolled_back"
	eventReviewCompleted     = "review.completed"
	eventReviewModelFailed   = "review.model_failed"
)

// Options configures a Service. Memories is required for apply and rollback;
// Dir or Store must be set for persistence.
type Options struct {
	Dir      string
	Store    *Store
	Memories *memory.Manager
	// Skills enumerates installed skills for stale analysis. Nil skips skill
	// suggestions.
	Skills func() ([]SkillInfo, error)
	// Transcript and Target enable the optional auxiliary model review. Both
	// must be set; otherwise review is deterministic only.
	Transcript TranscriptSource
	Target     *provider.Target
	// AutoCurate applies low-risk memory_add suggestions immediately.
	AutoCurate bool
	// StaleAfter overrides DefaultStaleAfter.
	StaleAfter time.Duration
	Logger     *slog.Logger
	Clock      func() time.Time
}

// Service coordinates usage recording, review, application and rollback.
type Service struct {
	store      *Store
	memories   *memory.Manager
	skills     func() ([]SkillInfo, error)
	transcript TranscriptSource
	target     *provider.Target
	autoCurate bool
	staleAfter time.Duration
	logger     *slog.Logger
	nowFunc    func() time.Time
	recorder   *Recorder
}

// New creates a Service. Persisted usage is loaded eagerly so Snapshot and
// Review see previous runs; a corrupt file is recorded and surfaced by the
// next Flush-style operation rather than blocking construction.
func New(options Options) (*Service, error) {
	store := options.Store
	if store == nil {
		var err error
		store, err = NewStore(options.Dir)
		if err != nil {
			return nil, err
		}
	}
	staleAfter := options.StaleAfter
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	service := &Service{
		store:      store,
		memories:   options.Memories,
		skills:     options.Skills,
		transcript: options.Transcript,
		target:     options.Target,
		autoCurate: options.AutoCurate,
		staleAfter: staleAfter,
		logger:     options.Logger,
		nowFunc:    options.Clock,
	}
	service.recorder = NewRecorder(store)
	if err := service.recorder.Load(context.Background()); err != nil {
		// Keep the empty table; the error is retained by the recorder and
		// reported by Flush/Review.
		if service.logger != nil {
			service.logger.Warn("curator usage state is unavailable",
				slog.String("component", "curator"), slog.String("error", err.Error()))
		}
	}
	return service, nil
}

// Store returns the persistence layer.
func (s *Service) Store() *Store { return s.store }

// RecordSkillUse implements skill.UsageSink.
func (s *Service) RecordSkillUse(name string, success bool, tokens int) {
	if s == nil {
		return
	}
	s.recorder.RecordSkillUse(name, success, tokens)
}

// FlushUsage persists recorded skill usage.
func (s *Service) FlushUsage(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.recorder.Flush(ctx)
}

// Snapshot reads persisted usage, suggestions and memory capacity.
func (s *Service) Snapshot(ctx context.Context) (Snapshot, error) {
	var snapshot Snapshot
	stats, err := s.store.LoadUsage(ctx)
	if err != nil {
		// A running runtime may hold newer records in memory that are not yet
		// flushed; prefer them only when the disk state is unreadable.
		stats = s.recorder.Stats()
	}
	snapshot.Skills = stats
	suggestions, err := s.store.ListSuggestions(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.Suggestions = suggestions
	for _, suggestion := range suggestions {
		if suggestion.Status == StatusPending {
			snapshot.Pending++
		}
	}
	states, err := s.memoryStates()
	if err != nil {
		return Snapshot{}, err
	}
	for _, target := range []string{targetMemory, targetUser} {
		state, ok := states[target]
		if !ok {
			continue
		}
		snapshot.Memory = append(snapshot.Memory, state.Summary)
	}
	return snapshot, nil
}

// Review runs deterministic analysis and, when configured, one auxiliary
// model review of the session's recent messages. Suggestions are always
// persisted as pending unless memory.auto_curate applies a low-risk add.
func (s *Service) Review(ctx context.Context, sessionID string) (ReviewResult, error) {
	if err := ctxErr(ctx); err != nil {
		return ReviewResult{}, err
	}
	if err := s.recorder.Flush(ctx); err != nil {
		return ReviewResult{}, err
	}
	stats, err := s.store.LoadUsage(ctx)
	if err != nil {
		return ReviewResult{}, err
	}
	states, err := s.memoryStates()
	if err != nil {
		return ReviewResult{}, err
	}
	pending, err := s.store.ListSuggestions(ctx)
	if err != nil {
		return ReviewResult{}, err
	}
	var skills []SkillInfo
	if s.skills != nil {
		skills, err = s.skills()
		if err != nil {
			return ReviewResult{}, err
		}
	}
	var memorySummaries []MemorySummary
	for _, target := range []string{targetMemory, targetUser} {
		if state, ok := states[target]; ok {
			memorySummaries = append(memorySummaries, state.Summary)
		}
	}
	candidates := Analyze(AnalysisInput{
		Now:        s.clock(),
		StaleAfter: s.staleAfter,
		Stats:      stats,
		Skills:     skills,
		Memory:     memorySummaries,
		Pending:    pending,
	})

	result := ReviewResult{}
	if s.target != nil && s.transcript != nil && strings.TrimSpace(sessionID) != "" {
		modelCandidates, modelErr := s.modelSuggestions(ctx, sessionID, states)
		if modelErr != nil {
			result.ModelError = trimRunes(cleanLine(modelErr.Error()), maxReasonRunes)
			s.audit(ctx, AuditEvent{Event: eventReviewModelFailed, Detail: result.ModelError})
		} else {
			result.ModelUsed = true
			candidates = append(candidates, modelCandidates...)
		}
	}

	added, err := s.store.AddSuggestions(ctx, candidates)
	if err != nil {
		return ReviewResult{}, err
	}
	result.Suggestions = added
	for _, suggestion := range added {
		s.auditSuggestion(ctx, eventSuggestionCreated, suggestion, false, suggestion.Reason)
	}
	if s.autoCurate {
		for index, suggestion := range added {
			if !autoApplicable(suggestion) {
				continue
			}
			updated, err := s.apply(ctx, suggestion.ID, true)
			if err != nil {
				s.auditSuggestion(ctx, eventSuggestionFailed, suggestion, true, err.Error())
				continue
			}
			result.Suggestions[index] = updated
			result.AutoApplied++
		}
	}
	s.audit(ctx, AuditEvent{
		Event:  eventReviewCompleted,
		Detail: fmt.Sprintf("added %d suggestion(s), auto-applied %d", len(result.Suggestions), result.AutoApplied),
	})
	return result, nil
}

func autoApplicable(suggestion Suggestion) bool {
	return suggestion.Kind == KindMemoryAdd &&
		utf8.RuneCountInString(suggestion.Entry) <= AutoApplyEntryRunes
}

// Apply confirms one pending memory suggestion.
func (s *Service) Apply(ctx context.Context, id string) (Suggestion, error) {
	return s.apply(ctx, id, false)
}

func (s *Service) apply(ctx context.Context, id string, auto bool) (Suggestion, error) {
	if s.memories == nil {
		return Suggestion{}, model.NewError(model.CodeUnavailable, "curator.apply",
			"memory manager is not configured")
	}
	suggestion, err := s.store.GetSuggestion(ctx, id)
	if err != nil {
		return Suggestion{}, err
	}
	if suggestion.Status != StatusPending {
		return Suggestion{}, model.NewError(model.CodeConflict, "curator.apply",
			fmt.Sprintf("suggestion %s is %s", suggestion.ID, suggestion.Status))
	}
	target := memory.Target(suggestion.Target)
	if !target.Valid() {
		return Suggestion{}, model.NewError(model.CodeInvalidInput, "curator.apply",
			fmt.Sprintf("suggestion %s has an unknown memory target", suggestion.ID))
	}
	current, err := s.memories.State(target)
	if err != nil {
		return Suggestion{}, err
	}
	backup := append([]string(nil), current.Entries...)

	switch suggestion.Kind {
	case KindMemoryAdd:
		_, err = s.memories.Add(target, suggestion.Entry)
	case KindMemoryRemove:
		_, err = s.memories.Remove(target, suggestion.Entry)
	case KindMemoryReplace:
		_, err = s.memories.Replace(target, suggestion.Entry, suggestion.NewEntry)
	default:
		return Suggestion{}, model.NewError(model.CodeInvalidInput, "curator.apply",
			fmt.Sprintf("suggestion kind %s is informational and cannot be applied", suggestion.Kind))
	}
	if err != nil {
		s.auditSuggestion(ctx, eventSuggestionFailed, suggestion, auto, err.Error())
		return Suggestion{}, err
	}

	now := s.clock().UTC()
	updated, err := s.store.UpdateSuggestion(ctx, suggestion.ID, func(current *Suggestion) error {
		if current.Status != StatusPending {
			return model.NewError(model.CodeConflict, "curator.apply",
				fmt.Sprintf("suggestion %s is %s", current.ID, current.Status))
		}
		current.Status = StatusApplied
		current.AutoApplied = auto
		current.AppliedAt = &now
		current.PreviousEntries = backup
		return nil
	})
	if err != nil {
		// The memory change succeeded but could not be recorded. Restore the
		// previous entries so an untracked change cannot remain.
		if _, restoreErr := s.memories.Restore(target, backup); restoreErr != nil && s.logger != nil {
			s.logger.Warn("curator rollback after state write failure also failed",
				slog.String("component", "curator"),
				slog.String("suggestion", suggestion.ID),
				slog.String("error", restoreErr.Error()))
		}
		s.auditSuggestion(ctx, eventSuggestionFailed, suggestion, auto, err.Error())
		return Suggestion{}, err
	}
	s.auditSuggestion(ctx, eventSuggestionApplied, updated, auto, "")
	return updated, nil
}

// Dismiss marks one pending suggestion as dismissed without changing memory.
func (s *Service) Dismiss(ctx context.Context, id string) (Suggestion, error) {
	updated, err := s.store.UpdateSuggestion(ctx, id, func(current *Suggestion) error {
		if current.Status != StatusPending {
			return model.NewError(model.CodeConflict, "curator.dismiss",
				fmt.Sprintf("suggestion %s is %s", current.ID, current.Status))
		}
		current.Status = StatusDismissed
		return nil
	})
	if err != nil {
		return Suggestion{}, err
	}
	s.auditSuggestion(ctx, eventSuggestionDismissed, updated, false, "")
	return updated, nil
}

// Rollback restores the memory file snapshot recorded when an applied
// suggestion was confirmed.
func (s *Service) Rollback(ctx context.Context, id string) (Suggestion, error) {
	if s.memories == nil {
		return Suggestion{}, model.NewError(model.CodeUnavailable, "curator.rollback",
			"memory manager is not configured")
	}
	suggestion, err := s.store.GetSuggestion(ctx, id)
	if err != nil {
		return Suggestion{}, err
	}
	if suggestion.Status != StatusApplied {
		return Suggestion{}, model.NewError(model.CodeConflict, "curator.rollback",
			fmt.Sprintf("suggestion %s is %s, not applied", suggestion.ID, suggestion.Status))
	}
	// StatusApplied is only set together with PreviousEntries, so an empty
	// snapshot is still meaningful: it restores a previously empty file.
	target := memory.Target(suggestion.Target)
	if !target.Valid() {
		return Suggestion{}, model.NewError(model.CodeInvalidInput, "curator.rollback",
			fmt.Sprintf("suggestion %s has an unknown memory target", suggestion.ID))
	}
	if _, err := s.memories.Restore(target, suggestion.PreviousEntries); err != nil {
		return Suggestion{}, err
	}
	updated, err := s.store.UpdateSuggestion(ctx, suggestion.ID, func(current *Suggestion) error {
		if current.Status != StatusApplied {
			return model.NewError(model.CodeConflict, "curator.rollback",
				fmt.Sprintf("suggestion %s is %s, not applied", current.ID, current.Status))
		}
		current.Status = StatusRolledBack
		return nil
	})
	if err != nil {
		return Suggestion{}, err
	}
	s.auditSuggestion(ctx, eventSuggestionRolled, updated, false, "")
	return updated, nil
}

// List returns every persisted suggestion.
func (s *Service) List(ctx context.Context) ([]Suggestion, error) {
	return s.store.ListSuggestions(ctx)
}

// Audit returns the newest audit events.
func (s *Service) Audit(ctx context.Context, limit int) ([]AuditEvent, error) {
	return s.store.AuditTail(ctx, limit)
}

func (s *Service) memoryStates() (map[string]memoryState, error) {
	states := make(map[string]memoryState, 2)
	if s.memories == nil {
		return states, nil
	}
	for _, target := range []memory.Target{memory.TargetMemory, memory.TargetUser} {
		state, err := s.memories.State(target)
		if err != nil {
			return nil, err
		}
		states[string(target)] = memoryState{
			Entries: append([]string(nil), state.Entries...),
			Summary: MemorySummary{
				Target:  string(target),
				Chars:   state.Usage.Chars,
				Limit:   state.Usage.Limit,
				Percent: state.Usage.Percent,
			},
		}
	}
	return states, nil
}

func (s *Service) clock() time.Time {
	if s.nowFunc != nil {
		return s.nowFunc()
	}
	return time.Now()
}

func (s *Service) auditSuggestion(ctx context.Context, event string, suggestion Suggestion, auto bool, detail string) {
	s.audit(ctx, AuditEvent{
		Event:        event,
		SuggestionID: suggestion.ID,
		Kind:         suggestion.Kind,
		Target:       suggestion.Target,
		Skill:        suggestion.Skill,
		Source:       suggestion.Source,
		Auto:         auto,
		Detail:       detail,
	})
}

func (s *Service) audit(ctx context.Context, event AuditEvent) {
	if s == nil || s.store == nil {
		return
	}
	if err := s.store.AppendAudit(ctx, event); err != nil && s.logger != nil {
		s.logger.Warn("write curator audit event",
			slog.String("component", "curator"),
			slog.String("event", event.Event),
			slog.String("error", err.Error()))
	}
}
