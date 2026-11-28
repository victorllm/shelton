package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/prompt"
	"shelton/internal/provider"
)

const (
	// DefaultMaxIterations is the default number of model calls allowed in one
	// turn. M0 has no tools, so a normal turn completes in one call.
	DefaultMaxIterations = 200

	interruptedTurnNotice = "The previous turn was interrupted before it completed."
)

// Store is the persistence subset used by the agent loop. It is declared here
// by the consumer so implementations stay replaceable in tests.
type Store interface {
	AppendMessage(ctx context.Context, sessionID string, message model.Message) (model.Message, error)
	AppendMessages(ctx context.Context, sessionID string, messages []model.Message) ([]model.Message, error)
	Messages(ctx context.Context, sessionID string) ([]model.Message, error)
	AddSessionUsage(ctx context.Context, sessionID string, usage model.Usage) error
}

// PromptSnapshotStore is the optional persistence used to freeze a session's
// system prompt across turns and process restarts. A store that does not
// implement it still runs; its prompts are only frozen in memory.
type PromptSnapshotStore interface {
	SessionPromptSnapshot(ctx context.Context, sessionID string) (json.RawMessage, error)
	SetSessionPromptSnapshot(ctx context.Context, sessionID string, snapshot json.RawMessage) error
}

// MemorySnapshotProvider supplies the bounded memory block for a new session
// prompt. It is consulted only when a new prompt snapshot is assembled, never
// when a compatible persisted snapshot is resumed, so the system prompt stays
// frozen for the lifetime of a session.
type MemorySnapshotProvider interface {
	MemorySnapshot() (string, error)
}

// SkillsIndexProvider supplies the budgeted L0 skills index for a new session
// prompt. Like memory, it is consulted only when a new snapshot is assembled
// so the index stays frozen for the lifetime of a session; skills created
// during a session appear in the next new session.
type SkillsIndexProvider interface {
	SkillsIndex() (string, error)
}

// TurnStatus is the terminal state of one turn. A session is idle before the
// turn starts and returns to idle after any terminal state.
type TurnStatus string

const (
	TurnStatusCompleted      TurnStatus = "completed"
	TurnStatusCanceled       TurnStatus = "canceled"
	TurnStatusBudgetExceeded TurnStatus = "budget_exceeded"
	TurnStatusFailed         TurnStatus = "failed"
)

// Valid reports whether s is a terminal turn state.
func (s TurnStatus) Valid() bool {
	switch s {
	case TurnStatusCompleted, TurnStatusCanceled, TurnStatusBudgetExceeded, TurnStatusFailed:
		return true
	default:
		return false
	}
}

// TurnInput is one user turn.
type TurnInput struct {
	SessionID string
	Text      string
}

// TurnResult is the outcome of one turn. Message is the final assistant
// message (or the budget summary) that was persisted.
type TurnResult struct {
	TurnID     string
	SessionID  string
	Status     TurnStatus
	Message    model.Message
	Usage      model.Usage
	Iterations int
}

// EventSink receives normalized agent events. Implementations must not block
// the turn; a bounded fan-out such as event.Bus is the production choice.
type EventSink interface {
	Emit(ctx context.Context, event model.Event)
}

// Options configures a Runner. Zero values select defaults from the target
// model metadata.
type Options struct {
	// MaxIterations caps provider calls in one turn. Zero means
	// DefaultMaxIterations.
	MaxIterations int
	// MaxTokens is the max output requested per model call. Zero means the
	// model's MaxOutputTokens.
	MaxTokens int
	// Temperature is passed through to provider requests when set.
	Temperature *float64
	// Logger receives turn lifecycle logs. Defaults to slog.Default.
	Logger *slog.Logger
	// EventSink receives turn, model and streaming events. Nil disables events.
	EventSink EventSink
	// Workspace enables project context discovery (.shelton.md, AGENTS.md,
	// CLAUDE.md, ...). Empty disables it; relative paths resolve against the
	// process working directory.
	Workspace string
	// Home enables loading <Home>/SOUL.md into the identity block. Empty
	// disables it.
	Home string
	// Memory supplies MEMORY.md and USER.md for new session prompts. Nil
	// disables the memory layer.
	Memory MemorySnapshotProvider
	// Skills supplies the budgeted skills index for new session prompts. Nil
	// disables the skills layer.
	Skills SkillsIndexProvider
}

// AgentRunner is the design.md name for Runner.
type AgentRunner = Runner

// Runner executes platform-independent conversation turns.
type Runner struct {
	store         Store
	target        provider.Target
	prompt        *prompt.Builder
	promptModel   provider.ModelInfo
	maxIterations int
	maxTokens     int
	temperature   *float64
	logger        *slog.Logger
	eventSink     EventSink
	workspace     string
	home          string
	memory        MemorySnapshotProvider
	skills        SkillsIndexProvider

	mu     sync.Mutex
	active map[string]string

	promptMu  sync.Mutex
	snapshots map[string]prompt.Snapshot
}

// NewRunner validates dependencies and returns a Runner. The same Runner may
// service multiple sessions concurrently; each session permits one active turn.
func NewRunner(store Store, target provider.Target, options Options) (*Runner, error) {
	if store == nil {
		return nil, model.NewError(model.CodeInvalidInput, "agent.new_runner", "store is nil")
	}
	if target.Provider == nil {
		return nil, model.NewError(model.CodeInvalidInput, "agent.new_runner", "provider is nil")
	}
	if strings.TrimSpace(target.Model) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "agent.new_runner", "model is empty")
	}
	if err := target.Info.Validate(); err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "agent.new_runner", err,
			"model %q metadata", target.Info.ID)
	}

	maxIterations := options.MaxIterations
	if maxIterations == 0 {
		maxIterations = DefaultMaxIterations
	}
	if maxIterations < 0 {
		return nil, model.NewError(model.CodeInvalidInput, "agent.new_runner",
			"max iterations must be positive")
	}

	maxTokens := options.MaxTokens
	if maxTokens == 0 {
		maxTokens = target.Info.MaxOutputTokens
	}
	if maxTokens < 0 {
		return nil, model.NewError(model.CodeInvalidInput, "agent.new_runner",
			"max tokens must be non-negative")
	}
	if maxTokens > target.Info.MaxOutputTokens {
		return nil, model.NewError(model.CodeInvalidInput, "agent.new_runner",
			fmt.Sprintf("max tokens %d exceeds model %q output limit %d",
				maxTokens, target.Info.ID, target.Info.MaxOutputTokens))
	}

	var temperature *float64
	if options.Temperature != nil {
		value := *options.Temperature
		if value < 0 || value > 2 {
			return nil, model.NewError(model.CodeInvalidInput, "agent.new_runner",
				"temperature must be between 0 and 2")
		}
		temperature = &value
	}

	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	promptModel := target.Info
	promptModel.MaxOutputTokens = maxTokens

	return &Runner{
		store:         store,
		target:        target,
		prompt:        prompt.NewBuilder(),
		promptModel:   promptModel,
		maxIterations: maxIterations,
		maxTokens:     maxTokens,
		temperature:   temperature,
		logger:        logger,
		eventSink:     options.EventSink,
		workspace:     options.Workspace,
		home:          options.Home,
		memory:        options.Memory,
		skills:        options.Skills,
		active:        make(map[string]string),
		snapshots:     make(map[string]prompt.Snapshot),
	}, nil
}

// snapshotFor returns the session's frozen prompt snapshot. It first reuses an
// in-memory snapshot, then a persisted one compatible with the current model,
// and only then assembles and persists a new prompt. The session turn guard
// serializes same-session callers, so a rebuild cannot race another turn.
func (r *Runner) snapshotFor(ctx context.Context, sessionID string) (prompt.Snapshot, error) {
	r.promptMu.Lock()
	snapshot, ok := r.snapshots[sessionID]
	r.promptMu.Unlock()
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
		Workspace:      r.workspace,
		Home:           r.home,
		MemorySnapshot: memorySnapshot,
		SkillsIndex:    skillsIndex,
	})
	if err != nil {
		return prompt.Snapshot{}, err
	}
	if store, ok := r.store.(PromptSnapshotStore); ok {
		encoded, err := built.Encode()
		if err != nil {
			return prompt.Snapshot{}, err
		}
		if err := store.SetSessionPromptSnapshot(ctx, sessionID, encoded); err != nil {
			return prompt.Snapshot{}, err
		}
	}
	r.cacheSnapshot(sessionID, built)
	return built, nil
}

func (r *Runner) snapshotCompatible(snapshot prompt.Snapshot) bool {
	return snapshot.Model == r.promptModel.ID &&
		snapshot.ContextWindow == r.promptModel.ContextWindow &&
		snapshot.MaxOutputTokens == r.promptModel.MaxOutputTokens
}

func (r *Runner) cacheSnapshot(sessionID string, snapshot prompt.Snapshot) {
	r.promptMu.Lock()
	defer r.promptMu.Unlock()
	r.snapshots[sessionID] = snapshot
}

// RunTurn appends one user message, calls the provider, and persists the final
// assistant message. A turn belongs to exactly one session; concurrent turns on
// the same session fail with CodeConflict. Cancellation after the user message
// is persisted leaves a recoverable history: the next turn appends a synthetic
// interruption notice before the new user message.
func (r *Runner) RunTurn(ctx context.Context, input TurnInput) (result TurnResult, err error) {
	if ctx == nil {
		return TurnResult{}, model.NewError(model.CodeInvalidInput, "agent.turn", "context is nil")
	}
	sessionID := strings.TrimSpace(input.SessionID)
	if sessionID == "" {
		return TurnResult{}, model.NewError(model.CodeInvalidInput, "agent.turn", "session id is empty")
	}
	if strings.TrimSpace(input.Text) == "" {
		return TurnResult{}, model.NewError(model.CodeInvalidInput, "agent.turn", "user text is empty")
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
		r.logTurn(result, err)
		// Emit while the per-session turn guard is still held so a following
		// turn cannot publish turn.started before this turn.finished.
		usage := result.Usage
		finished := newEvent(model.EventTurnFinished)
		finished.Status = string(result.Status)
		finished.Usage = &usage
		finished.Error = eventError(err)
		r.emitEvent(ctx, finished)
		release()
	}()

	r.emitEvent(ctx, newEvent(model.EventTurnStarted))

	history, err := r.prepareHistory(ctx, sessionID, turnID)
	if err != nil {
		return turnFailure(result, err)
	}
	snapshot, err := r.snapshotFor(ctx, sessionID)
	if err != nil {
		return turnFailure(result, err)
	}

	userMessage := model.UserMessage(input.Text)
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
		iterations++
		result.Iterations = iterations

		request := provider.Request{
			Model:       r.target.Model,
			System:      snapshot.ProviderBlocks(),
			Messages:    append([]model.Message(nil), history...),
			Temperature: cloneTemperature(r.temperature),
			MaxTokens:   r.maxTokens,
			CacheKey:    snapshot.ContentHash,
		}
		r.emitEvent(ctx, newEvent(model.EventModelStarted))
		events, err := r.target.Provider.Stream(ctx, request)
		if err != nil {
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
				r.emitEvent(ctx, delta)
			case provider.EventReasoningDelta:
				if event.Text == "" {
					return
				}
				delta := newEvent(model.EventModelReasoning)
				delta.Text = event.Text
				r.emitEvent(ctx, delta)
			case provider.EventUsage:
				if event.Usage == nil {
					return
				}
				usage := *event.Usage
				usageEvent := newEvent(model.EventModelUsage)
				usageEvent.Usage = &usage
				r.emitEvent(ctx, usageEvent)
			}
		})
		if err != nil {
			return turnFailure(result, err)
		}
		totalUsage.Add(response.Usage)
		result.Usage = totalUsage
		if err := r.store.AddSessionUsage(ctx, sessionID, response.Usage); err != nil {
			return turnFailure(result, err)
		}

		if !response.Message.HasToolCalls() {
			stored, err := r.store.AppendMessage(ctx, sessionID, response.Message)
			if err != nil {
				return turnFailure(result, err)
			}
			result.Status = TurnStatusCompleted
			result.Message = stored
			return result, nil
		}

		// M0 never executes tools. A non-compliant provider may still return
		// tool calls; persist the call and structured unavailable results as one
		// atomic block so the stored history remains valid.
		batch := make([]model.Message, 0, 1+len(response.Message.ToolCalls))
		batch = append(batch, response.Message)
		batch = append(batch, unavailableToolResults(response.Message.ToolCalls)...)
		storedBatch, err := r.store.AppendMessages(ctx, sessionID, batch)
		if err != nil {
			return turnFailure(result, err)
		}
		history = append(history, storedBatch...)

		if iterations >= r.maxIterations {
			summary := model.AssistantMessage(budgetSummary(iterations))
			storedSummary, err := r.store.AppendMessage(ctx, sessionID, summary)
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

// prepareHistory loads a session history and makes it safe to append a user
// message. Valid histories ending in a user message or tool results are
// interrupted turns; a synthetic assistant notice closes them. Corrupt
// histories are repaired in memory and logged.
func (r *Runner) prepareHistory(ctx context.Context, sessionID, turnID string) ([]model.Message, error) {
	history, err := r.store.Messages(ctx, sessionID)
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
		r.logger.Warn("repaired session history", attrs...)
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
			stored, err := r.store.AppendMessage(ctx, sessionID, notice)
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

func (r *Runner) beginTurn(sessionID string) (string, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if activeTurn, ok := r.active[sessionID]; ok {
		return "", nil, model.NewError(model.CodeConflict, "agent.turn",
			fmt.Sprintf("session %q already has an active turn (%s)", sessionID, activeTurn))
	}

	turnID := newTurnID()
	r.active[sessionID] = turnID
	release := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.active[sessionID] == turnID {
			delete(r.active, sessionID)
		}
	}
	return turnID, release, nil
}

func (r *Runner) emitEvent(ctx context.Context, event model.Event) {
	if r.eventSink == nil {
		return
	}
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	r.eventSink.Emit(ctx, event)
}

// eventError copies only the safe, structured fields of a turn error. The
// wrapped error text is intentionally omitted from events; callers already
// receive the typed error from RunTurn and logs apply their own handling.
func eventError(err error) *model.Error {
	if err == nil {
		return nil
	}
	var typed *model.Error
	if errors.As(err, &typed) {
		return &model.Error{
			Code:      typed.Code,
			Op:        typed.Op,
			Message:   typed.Message,
			Retryable: typed.Retryable,
		}
	}
	return &model.Error{
		Code:    model.CodeInternal,
		Op:      "agent.turn",
		Message: "turn failed",
	}
}

func (r *Runner) logTurn(result TurnResult, err error) {
	attrs := []any{
		observability.Component("agent"),
		observability.SessionID(result.SessionID),
		observability.TurnID(result.TurnID),
		slog.String("status", string(result.Status)),
		slog.Int("iterations", result.Iterations),
		slog.Int("input_tokens", result.Usage.InputTokens),
		slog.Int("output_tokens", result.Usage.OutputTokens),
	}
	switch {
	case err == nil:
		r.logger.Info("turn finished", attrs...)
	case model.IsCode(err, model.CodeCanceled):
		attrs = append(attrs, observability.Err(err))
		r.logger.Info("turn canceled", attrs...)
	default:
		attrs = append(attrs, observability.Err(err))
		r.logger.Warn("turn failed", attrs...)
	}
}

func turnFailure(result TurnResult, err error) (TurnResult, error) {
	if errors.Is(err, context.Canceled) && model.CodeOf(err) == model.CodeUnknown {
		err = model.WrapError(model.CodeCanceled, "agent.turn", err)
	}
	if model.IsCode(err, model.CodeCanceled) {
		result.Status = TurnStatusCanceled
	} else {
		result.Status = TurnStatusFailed
	}
	return result, err
}

func unavailableToolResults(calls []model.ToolCall) []model.Message {
	const content = `{"error":"tool execution is not available in this build","code":"tool_unavailable"}`
	messages := make([]model.Message, 0, len(calls))
	for _, call := range calls {
		messages = append(messages, model.ToolResult{
			CallID:  call.ID,
			Name:    call.Name,
			Content: content,
			IsError: true,
		}.Message())
	}
	return messages
}

func budgetSummary(iterations int) string {
	return fmt.Sprintf("The turn reached its iteration limit after %d model calls before a final answer was produced. Pending work is unfinished.", iterations)
}

func cloneTemperature(value *float64) *float64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

var turnSequence atomic.Uint64

func newTurnID() string {
	return fmt.Sprintf("turn-%d", turnSequence.Add(1))
}
