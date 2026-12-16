// Package session owns per-session turn serialization. A SessionActor accepts
// user messages, runs at most one turn at a time, and cancels the running turn
// on interrupt. It deliberately owns no conversation history: the Runner and
// Store remain the source of truth so a restarted runtime can resume.
package session

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/observability"
)

// State is the actor's observable lifecycle state.
type State string

const (
	StateIdle        State = "idle"
	StateRunning     State = "running"
	StateCompressing State = "compressing"
	StateClosing     State = "closing"
)

// DefaultMailboxSize bounds queued user messages for one session.
const DefaultMailboxSize = 16

// Runner runs one agent turn. The actor serializes calls so the Runner's own
// per-session guard is a second line of defense, not the primary one.
type Runner interface {
	RunTurn(ctx context.Context, input agent.TurnInput) (agent.TurnResult, error)
}

// Compactor is implemented by runners that support manual compaction.
type Compactor interface {
	Compact(ctx context.Context, sessionID string) (agent.CompactResult, error)
}

// ReasonCompactor is implemented by runners that can label why a segment was
// compacted. The actor falls back to Compactor when it is absent.
type ReasonCompactor interface {
	CompactWithReason(ctx context.Context, sessionID, reason string) (agent.CompactResult, error)
}

// Options configures an Actor. SessionID is required; Runner is required.
type Options struct {
	SessionID string
	// Key identifies the session for logs and future SessionManager lookups.
	// It defaults to SessionID.
	Key string
	// Runner executes turns.
	Runner Runner
	// QueueWhenRunning leaves the current turn running and queues new messages.
	// The default (false) interrupts the current turn, matching design.md §4.2.
	QueueWhenRunning bool
	// MailboxSize bounds queued messages. Zero means DefaultMailboxSize.
	MailboxSize int
	Logger      *slog.Logger
	// QueueStore optionally persists queued submissions across restarts.
	QueueStore QueueStore
}

// Outcome is one finished turn. Err is the error returned by the runner.
type Outcome struct {
	Turn agent.TurnResult
	Err  error
}

// Actor serializes turns for one session segment. It is safe for concurrent
// use; Submit and Interrupt may be called from different goroutines.
// submission is one queued user message. Attachments are opaque content
// parts; the Runner resolves them after the actor hands the turn over.
type submission struct {
	ID          string
	Text        string
	Attachments []model.ContentPart
	Versions    agent.AuditVersions
}

type Actor struct {
	runner      Runner
	queueStore  QueueStore
	key         string
	logger      *slog.Logger
	mailboxSize int

	ctx    context.Context
	cancel context.CancelFunc

	wake     chan struct{}
	runDone  chan struct{}
	fwdDone  chan struct{}
	outcomes chan Outcome

	mu            sync.Mutex
	sessionID     string
	state         State
	queue         []submission
	queueMode     bool
	closed        bool
	turnCancel    context.CancelFunc
	compactReason string
	compactCancel context.CancelFunc

	outcomeMu      sync.Mutex
	pendingOutcome []Outcome
	outcomeReady   chan struct{}
}

// New validates options and starts the actor's dispatch goroutines. Call Close
// when the session is no longer served so a running turn is canceled and no
// goroutine is leaked.
func New(options Options) (*Actor, error) {
	sessionID := strings.TrimSpace(options.SessionID)
	if sessionID == "" {
		return nil, model.NewError(model.CodeInvalidInput, "session.new", "session id is empty")
	}
	if options.Runner == nil {
		return nil, model.NewError(model.CodeInvalidInput, "session.new", "runner is nil")
	}
	key := strings.TrimSpace(options.Key)
	if key == "" {
		key = sessionID
	}
	mailboxSize := options.MailboxSize
	if mailboxSize <= 0 {
		mailboxSize = DefaultMailboxSize
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	actor := &Actor{
		runner:       options.Runner,
		key:          key,
		logger:       logger,
		mailboxSize:  mailboxSize,
		queueStore:   options.QueueStore,
		ctx:          ctx,
		cancel:       cancel,
		sessionID:    sessionID,
		state:        StateIdle,
		queueMode:    options.QueueWhenRunning,
		wake:         make(chan struct{}, 1),
		runDone:      make(chan struct{}),
		fwdDone:      make(chan struct{}),
		outcomes:     make(chan Outcome),
		outcomeReady: make(chan struct{}, 1),
	}
	go actor.run()
	go actor.forwardOutcomes()
	return actor, nil
}

// SessionID returns the currently active session segment. Compression can
// replace it during a turn, so callers should re-read it after each outcome.
func (a *Actor) SessionID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionID
}

// Key returns the actor's session key.
func (a *Actor) Key() string { return a.key }

// State returns the current lifecycle state.
func (a *Actor) State() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

// QueueMode reports whether new messages queue instead of interrupting.
func (a *Actor) QueueMode() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queueMode
}

// SetQueueMode switches the running-turn policy. The actor applies it to the
// next submitted message.
func (a *Actor) SetQueueMode(enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.queueMode = enabled
}

// Pending reports the number of queued messages, excluding the running turn.
func (a *Actor) Pending() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.queue)
}

// Submit queues one user message. When a turn is running and queue mode is
// disabled, the running turn is canceled first. Submit never waits for the
// turn to finish; outcomes arrive on Outcomes.
func (a *Actor) Submit(ctx context.Context, text string) error {
	_, err := a.submit(ctx, text, nil, true, "")
	return err
}

// SubmitQueued queues one user message without canceling a running turn,
// regardless of queue mode. It backs the CLI's explicit /queue command.
func (a *Actor) SubmitQueued(ctx context.Context, text string) error {
	_, err := a.submit(ctx, text, nil, false, "")
	return err
}

// SubmitContent submits text plus opaque attachment parts. Text may be empty
// when at least one attachment is present.
func (a *Actor) SubmitContent(ctx context.Context, text string, attachments []model.ContentPart) error {
	_, err := a.submit(ctx, text, attachments, true, "")
	return err
}

// SubmitQueuedContent queues text plus attachments without canceling a
// running turn.
func (a *Actor) SubmitQueuedContent(ctx context.Context, text string, attachments []model.ContentPart) error {
	_, err := a.submit(ctx, text, attachments, false, "")
	return err
}

// SubmitPreparedContent submits a message whose durable session_queue row was
// already inserted atomically with its delivery record. The actor uses the
// supplied queue id instead of enqueueing a second row.
func (a *Actor) SubmitPreparedContent(ctx context.Context, queueID, text string,
	attachments []model.ContentPart,
) error {
	_, err := a.submit(ctx, text, attachments, true, queueID)
	return err
}

func (a *Actor) submit(ctx context.Context, text string, attachments []model.ContentPart,
	honorInterrupt bool, queueID string,
) (string, error) {
	if ctx == nil {
		return "", model.NewError(model.CodeInvalidInput, "session.submit", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return "", model.WrapError(model.CodeCanceled, "session.submit", err)
	}
	text = strings.TrimSpace(text)
	if text == "" && len(attachments) == 0 {
		return "", model.NewError(model.CodeInvalidInput, "session.submit", "user text is empty")
	}
	for index := range attachments {
		if err := attachments[index].Validate(); err != nil {
			return "", model.WrapErrorf(model.CodeInvalidInput, "session.submit", err,
				"attachment %d", index+1)
		}
	}

	if a.queueStore != nil && strings.TrimSpace(queueID) == "" {
		id, err := a.queueStore.Enqueue(ctx, text, attachments)
		if err != nil {
			return "", err
		}
		queueID = id
	}

	a.mu.Lock()
	// A user turn wins over background compaction: cancel the detached
	// compaction and queue this message. Manual compaction still rejects.
	backgroundCompaction := a.state == StateCompressing &&
		a.compactReason == "background" && a.compactCancel != nil
	var cancelCompaction context.CancelFunc
	if backgroundCompaction {
		cancelCompaction = a.compactCancel
		a.compactCancel = nil
	}
	switch {
	case a.closed:
		a.mu.Unlock()
		a.cancelQueued(queueID)
		return "", model.NewError(model.CodeConflict, "session.submit", "session is closing")
	case a.state == StateCompressing && !backgroundCompaction:
		a.mu.Unlock()
		a.cancelQueued(queueID)
		return "", model.NewError(model.CodeConflict, "session.submit", "session is compacting")
	case len(a.queue) >= a.mailboxSize:
		a.mu.Unlock()
		a.cancelQueued(queueID)
		return "", model.NewError(model.CodeConflict, "session.submit",
			fmt.Sprintf("session mailbox is full (%d messages)", a.mailboxSize))
	}
	a.queue = append(a.queue, submission{
		ID: queueID, Text: text, Attachments: append([]model.ContentPart(nil), attachments...),
		Versions: agent.AuditVersionsFromContext(ctx),
	})
	running := a.state == StateRunning
	interrupt := honorInterrupt && running && !a.queueMode && a.turnCancel != nil
	cancelTurn := a.turnCancel
	a.mu.Unlock()

	if cancelCompaction != nil {
		cancelCompaction()
	}
	if interrupt {
		cancelTurn()
	}
	select {
	case a.wake <- struct{}{}:
	default:
	}
	return queueID, nil
}

// Interrupt cancels the running turn, if any, and reports whether a turn was
// active. Queued messages are left in place; they run after the canceled turn
// finishes cleaning up.
func (a *Actor) Interrupt() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != StateRunning || a.turnCancel == nil {
		return false
	}
	a.turnCancel()
	return true
}

// SwapRunner replaces the runner while the actor is idle and has no queued
// messages. The session segment, queue mode and history are unchanged; the
// next turn uses the new runner. Callers serialise live-session mutations
// outside the actor so a submission cannot land on the old runner.
func (a *Actor) SwapRunner(runner Runner) error {
	if runner == nil {
		return model.NewError(model.CodeInvalidInput, "session.swap_runner", "runner is nil")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.closed:
		return model.NewError(model.CodeConflict, "session.swap_runner", "session is closing")
	case a.state != StateIdle || len(a.queue) > 0:
		return model.NewError(model.CodeConflict, "session.swap_runner",
			"cannot switch the runner while a turn is running or queued")
	}
	a.runner = runner
	return nil
}

// Compact compacts the current segment. It is only allowed while idle and with
// no queued messages, so it cannot race a user turn.
func (a *Actor) Compact(ctx context.Context) (agent.CompactResult, error) {
	return a.CompactWithReason(ctx, "manual")
}

// CompactWithReason is Compact with an explicit reason ("manual" or
// "background") passed to runners that support it.
func (a *Actor) CompactWithReason(ctx context.Context, reason string) (agent.CompactResult, error) {
	if ctx == nil {
		return agent.CompactResult{}, model.NewError(model.CodeInvalidInput, "session.compact", "context is nil")
	}
	if strings.TrimSpace(reason) == "" {
		reason = "manual"
	}

	a.mu.Lock()
	switch {
	case a.closed:
		a.mu.Unlock()
		return agent.CompactResult{}, model.NewError(model.CodeConflict, "session.compact", "session is closing")
	case a.state != StateIdle || len(a.queue) > 0:
		a.mu.Unlock()
		return agent.CompactResult{}, model.NewError(model.CodeConflict, "session.compact",
			"cannot compact while a turn is running or queued")
	}
	compactor, ok := a.runner.(Compactor)
	if !ok {
		a.mu.Unlock()
		return agent.CompactResult{}, model.NewError(model.CodeUnavailable, "session.compact",
			"runner does not support compaction")
	}
	a.state = StateCompressing
	compactCtx, compactCancel := context.WithCancel(ctx)
	a.compactReason = reason
	a.compactCancel = compactCancel
	sessionID := a.sessionID
	a.mu.Unlock()

	var result agent.CompactResult
	var err error
	if reasoned, ok := a.runner.(ReasonCompactor); ok {
		result, err = reasoned.CompactWithReason(compactCtx, sessionID, reason)
	} else {
		result, err = compactor.Compact(compactCtx, sessionID)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	compactCancel()
	a.compactReason = ""
	a.compactCancel = nil
	if a.state == StateCompressing {
		a.state = StateIdle
	}
	if result.SessionID != "" {
		a.sessionID = result.SessionID
	}
	return result, err
}

// Outcomes returns the stream of finished turns. The channel closes after
// Close. Consumers must drain it or Close may wait for the forwarder only.
func (a *Actor) Outcomes() <-chan Outcome { return a.outcomes }

// Close cancels the running turn, drops queued messages without running them,
// and waits for the actor to stop. It is idempotent.
func (a *Actor) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
	} else {
		a.closed = true
		a.state = StateClosing
		if a.turnCancel != nil {
			a.turnCancel()
		}
		a.cancel()
		a.mu.Unlock()
	}

	select {
	case <-a.runDone:
	case <-ctx.Done():
		return model.WrapError(model.CodeCanceled, "session.close", ctx.Err())
	}
	select {
	case <-a.fwdDone:
	case <-ctx.Done():
		return model.WrapError(model.CodeCanceled, "session.close", ctx.Err())
	}
	return nil
}

func (a *Actor) run() {
	defer close(a.runDone)
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-a.wake:
		}
		for {
			a.mu.Lock()
			if a.closed || len(a.queue) == 0 {
				if !a.closed {
					a.state = StateIdle
				}
				a.mu.Unlock()
				break
			}
			next := a.queue[0]
			a.queue = a.queue[1:]
			a.state = StateRunning
			turnCtx, cancel := context.WithCancel(a.ctx)
			a.turnCancel = cancel
			sessionID := a.sessionID
			runner := a.runner
			a.mu.Unlock()
			if next.ID != "" && a.queueStore != nil {
				if claimErr := a.queueStore.Claim(turnCtx, next.ID); claimErr != nil {
					cancel()
					a.mu.Lock()
					if a.closed {
						a.mu.Unlock()
						return
					}
					// The row is still queued in durable storage. Keep the
					// submission in memory at the head and retry instead of
					// silently dropping it or spinning.
					a.queue = append([]submission{next}, a.queue...)
					a.turnCancel = nil
					a.state = StateIdle
					a.mu.Unlock()
					timer := time.NewTimer(100 * time.Millisecond)
					select {
					case <-timer.C:
					case <-a.ctx.Done():
						timer.Stop()
						return
					}
					select {
					case a.wake <- struct{}{}:
					default:
					}
					break
				}
			}

			result, err := a.runTurn(turnCtx, runner, agent.TurnInput{
				SessionID: sessionID, QueueID: next.ID, Text: next.Text, Attachments: next.Attachments,
				ConfigRevision:      next.Versions.ConfigRevision,
				ToolSnapshotVersion: next.Versions.ToolSnapshotVersion,
				RuntimeStartedAt:    next.Versions.RuntimeStartedAt,
			})
			cancel()
			a.finishQueued(next, result, err)

			a.mu.Lock()
			a.turnCancel = nil
			if result.SessionID != "" {
				a.sessionID = result.SessionID
			}
			a.mu.Unlock()
			a.enqueueOutcome(Outcome{Turn: result, Err: err})
		}
	}
}

func (a *Actor) runTurn(ctx context.Context, runner Runner, input agent.TurnInput) (result agent.TurnResult, err error) {
	defer func() {
		if value := recover(); value != nil {
			panicErr := observability.Recover(value, a.logger, "session")
			result = agent.TurnResult{
				SessionID: input.SessionID,
				Status:    agent.TurnStatusFailed,
			}
			err = model.WrapError(model.CodeInternal, "session.turn", panicErr)
		}
	}()
	return runner.RunTurn(ctx, input)
}

func (a *Actor) enqueueOutcome(outcome Outcome) {
	a.outcomeMu.Lock()
	a.pendingOutcome = append(a.pendingOutcome, outcome)
	a.outcomeMu.Unlock()
	select {
	case a.outcomeReady <- struct{}{}:
	default:
	}
}

func (a *Actor) forwardOutcomes() {
	defer close(a.fwdDone)
	defer close(a.outcomes)
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-a.outcomeReady:
		}
		for {
			a.outcomeMu.Lock()
			if len(a.pendingOutcome) == 0 {
				a.outcomeMu.Unlock()
				break
			}
			outcome := a.pendingOutcome[0]
			a.pendingOutcome = a.pendingOutcome[1:]
			a.outcomeMu.Unlock()
			select {
			case a.outcomes <- outcome:
			case <-a.ctx.Done():
				return
			}
		}
	}
}

func (a *Actor) cancelQueued(id string) {
	if id == "" || a.queueStore == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.queueStore.Finish(ctx, id, model.SessionQueueCanceled, "submit_rejected", ""); err != nil {
		a.logger.Warn("could not cancel rejected queued message",
			observability.Component("session.actor"),
			observability.Err(err))
	}
}

func (a *Actor) finishQueued(next submission, result agent.TurnResult, err error) {
	if next.ID == "" || a.queueStore == nil {
		return
	}
	state := model.SessionQueueCompleted
	code := ""
	summary := ""
	switch {
	case err != nil && model.IsCode(err, model.CodeCanceled):
		state = model.SessionQueueCanceled
		code = "canceled"
		summary = err.Error()
	case err != nil:
		state = model.SessionQueueFailed
		code = string(model.CodeOf(err))
		summary = err.Error()
	}
	_ = result
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if finishErr := a.queueStore.Finish(ctx, next.ID, state, code, summary); finishErr != nil {
		a.logger.Warn("could not finish queued message",
			observability.Component("session.actor"),
			observability.Err(finishErr))
	}
}

// RestoreQueued appends durable queued messages without writing new rows. The
// runtime calls it before the actor starts its first turn.
func (a *Actor) RestoreQueued(messages []QueuedSubmission) error {
	if len(messages) == 0 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return model.NewError(model.CodeConflict, "session.queue", "session is closing")
	}
	if len(a.queue)+len(messages) > a.mailboxSize {
		return model.NewError(model.CodeConflict, "session.queue", "session mailbox is full")
	}
	for _, message := range messages {
		if strings.TrimSpace(message.Text) == "" && len(message.Attachments) == 0 {
			return model.NewError(model.CodeInvalidInput, "session.queue", "queued message is empty")
		}
		a.queue = append(a.queue, submission{
			ID: message.ID, Text: message.Text,
			Attachments: append([]model.ContentPart(nil), message.Attachments...),
		})
	}
	select {
	case a.wake <- struct{}{}:
	default:
	}
	return nil
}
