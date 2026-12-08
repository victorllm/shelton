// Package subagent runs delegated child agents in isolated sessions. A parent
// delegates one or more tasks, receives a handle immediately, and receives one
// ordered summary as a completion notice on its next turn (design.md §15).
package subagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// MaxBatchTasks bounds one delegate_task call.
	MaxBatchTasks = 10
	// MaxGoalRunes bounds one task goal.
	MaxGoalRunes = 4_000
	// MaxContextRunes bounds one task context.
	MaxContextRunes = 20_000

	defaultMaxConcurrent = 3
	maxResultRunes       = 8_000
	maxNoticeRunes       = 20_000
	taskQueueBuffer      = 1_024
	persistTimeout       = 10 * time.Second
)

// Task is one delegated goal.
type Task struct {
	Goal    string `json:"goal"`
	Context string `json:"context,omitempty"`
}

// Request is one delegate_task call. ParentSessionID identifies the segment
// that initiated the call; it is used to inherit the parent model. ParentModel
// is an optional resolved model override from the caller.
type Request struct {
	ParentConversationID string
	ParentSessionID      string
	ParentModel          string
	// InheritedTools is the parent's frozen tool snapshot. The executor
	// intersects it with the subagent exclusion list.
	InheritedTools []string
	Tasks          []Task
	// TreeBudget is the parent turn's shared budget, when available.
	TreeBudget *agent.BudgetTree
}

// SubmittedJob is the handle returned to the parent for one task.
type SubmittedJob struct {
	ID        string               `json:"id"`
	TaskIndex int                  `json:"task_index"`
	Status    model.SubagentStatus `json:"status"`
}

// Submission is the immediate result of Delegate.
type Submission struct {
	BatchID string         `json:"batch_id"`
	Jobs    []SubmittedJob `json:"jobs"`
}

// Executor runs one isolated child turn. The manager owns persistence and
// cancellation; the executor only creates the child conversation/session,
// runs the turn and returns its final text.
type ExecutorRequest struct {
	JobID                string
	BatchID              string
	TaskIndex            int
	ParentConversationID string
	ParentSessionID      string
	Model                string
	InheritedTools       []string
	Goal                 string
	Context              string
	TreeBudget           *agent.BudgetTree
}

// Execution is one child turn's outcome.
type Execution struct {
	Summary             string
	ChildConversationID string
}

// Executor runs a child agent.
type Executor interface {
	Execute(ctx context.Context, request ExecutorRequest) (Execution, error)
}

// Store is the persistence subset used by the manager.
type Store interface {
	CreateSubagentJobs(ctx context.Context, jobs []model.SubagentJob) error
	StartSubagentJob(ctx context.Context, id string) (bool, error)
	FinishSubagentJob(ctx context.Context, id string, status model.SubagentStatus,
		resultText, childConversationID string, completedAt time.Time) (bool, error)
	CancelQueuedSubagentJobs(ctx context.Context, parentConversationID string, now time.Time) ([]string, error)
	PendingSubagentBatch(ctx context.Context, parentConversationID string) ([]model.SubagentJob, error)
	SessionConversationID(ctx context.Context, sessionID string) (string, error)
	DeliverSubagentBatch(ctx context.Context, batchID, sessionID string,
		messages []model.Message, deliveredAt time.Time) (bool, error)
}

// Options configures a Manager. Zero values select three concurrent children
// and time.Now.
type Options struct {
	Store    Store
	Executor Executor
	Logger   *slog.Logger
	// Notices optionally routes completion notices through the gateway control
	// plane. Nil selects the direct SQLite delivery path.
	Notices NoticeDeliverer
	// MaxConcurrent caps running child turns across all parents.
	MaxConcurrent int
	// TreeTokenLimit and TreeCostLimit bound one delegated batch's shared tree.
	// Zero disables that dimension.
	TreeTokenLimit int
	TreeCostLimit  float64
	Now            func() time.Time
}

// Manager owns the process-wide child worker pool and the completion notices
// that are delivered to parent conversations.
type Manager struct {
	store          Store
	executor       Executor
	logger         *slog.Logger
	now            func() time.Time
	notices        NoticeDeliverer
	treeTokenLimit int
	treeCostLimit  float64

	ctx    context.Context
	cancel context.CancelFunc
	tasks  chan *work
	// workers tracks the fixed worker pool. A worker only leaves the loop after
	// finishing its current job, so Close waits for in-flight children here.
	workers sync.WaitGroup

	mu      sync.Mutex
	batches map[string]*batchState
	closed  bool
	closeCh chan struct{}
}

type batchState struct {
	parentConversationID string
	cancel               context.CancelFunc
	pending              int
	tree                 *agent.BudgetTree
}

type work struct {
	job             model.SubagentJob
	ctx             context.Context
	parentSessionID string
	model           string
	inheritedTools  []string
	tree            *agent.BudgetTree
}

// NewManager validates dependencies and starts the worker pool.
func NewManager(options Options) (*Manager, error) {
	if options.Store == nil {
		return nil, model.NewError(model.CodeInvalidInput, "subagent.new", "store is nil")
	}
	if options.Executor == nil {
		return nil, model.NewError(model.CodeInvalidInput, "subagent.new", "executor is nil")
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	maxConcurrent := options.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = defaultMaxConcurrent
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	notices := options.Notices
	if notices == nil {
		notices = StoreNoticeDeliverer{Store: options.Store, Now: now}
	}
	ctx, cancel := context.WithCancel(context.Background())
	manager := &Manager{
		store:    options.Store,
		executor: options.Executor,
		logger:   logger,
		now:      now,
		notices:  notices,
		ctx:      ctx,
		cancel:   cancel,
		tasks:    make(chan *work, taskQueueBuffer),
		batches:  make(map[string]*batchState),
		closeCh:  make(chan struct{}),
	}
	manager.workers.Add(maxConcurrent)
	for i := 0; i < maxConcurrent; i++ {
		go manager.worker()
	}
	return manager, nil
}

// Delegate validates a task batch, persists every job, and queues the jobs for
// background execution. It returns before any child turn runs.
func (m *Manager) Delegate(ctx context.Context, request Request) (Submission, error) {
	if ctx == nil {
		return Submission{}, model.NewError(model.CodeInvalidInput, "subagent.delegate", "context is nil")
	}
	if m == nil {
		return Submission{}, model.NewError(model.CodeInvalidInput, "subagent.delegate", "manager is nil")
	}
	if err := ctx.Err(); err != nil {
		return Submission{}, model.WrapError(model.CodeCanceled, "subagent.delegate", err)
	}
	parentConversationID := strings.TrimSpace(request.ParentConversationID)
	if parentConversationID == "" {
		return Submission{}, model.NewError(model.CodeInvalidInput, "subagent.delegate",
			"parent conversation id is empty")
	}
	tasks, err := validateTasks(request.Tasks)
	if err != nil {
		return Submission{}, err
	}
	parentSessionID := strings.TrimSpace(request.ParentSessionID)
	parentModel := strings.TrimSpace(request.ParentModel)
	inheritedTools := append([]string(nil), request.InheritedTools...)

	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return Submission{}, model.NewError(model.CodeConflict, "subagent.delegate", "manager is shutting down")
	}

	batchID, err := newID("batch")
	if err != nil {
		return Submission{}, err
	}
	now := m.now().UTC()
	jobs := make([]model.SubagentJob, len(tasks))
	submission := Submission{BatchID: batchID, Jobs: make([]SubmittedJob, len(tasks))}
	for i, task := range tasks {
		jobID, err := newID("job")
		if err != nil {
			return Submission{}, err
		}
		jobs[i] = model.SubagentJob{
			ID:                   jobID,
			ParentConversationID: parentConversationID,
			BatchID:              batchID,
			TaskIndex:            i,
			Goal:                 task.Goal,
			Context:              task.Context,
			Status:               model.SubagentQueued,
			CreatedAt:            now,
		}
		submission.Jobs[i] = SubmittedJob{ID: jobID, TaskIndex: i, Status: model.SubagentQueued}
	}
	if err := m.store.CreateSubagentJobs(ctx, jobs); err != nil {
		return Submission{}, err
	}

	batchCtx, batchCancel := context.WithCancel(m.ctx)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		batchCancel()
		m.cancelQueued(parentConversationID)
		return Submission{}, model.NewError(model.CodeConflict, "subagent.delegate", "manager is shutting down")
	}
	tree := request.TreeBudget
	if tree == nil {
		tree = agent.NewBudgetTree(m.treeTokenLimit, m.treeCostLimit)
	}
	m.batches[batchID] = &batchState{
		parentConversationID: parentConversationID,
		cancel:               batchCancel,
		pending:              len(jobs),
		tree:                 tree,
	}
	m.mu.Unlock()

	for _, job := range jobs {
		select {
		case m.tasks <- &work{
			job:             job,
			ctx:             batchCtx,
			parentSessionID: parentSessionID,
			model:           parentModel,
			inheritedTools:  inheritedTools,
			tree:            tree,
		}:
		case <-m.ctx.Done():
			batchCancel()
			m.cancelQueued(parentConversationID)
			return Submission{}, model.NewError(model.CodeCanceled, "subagent.delegate", "manager is shutting down")
		default:
			batchCancel()
			m.cancelQueued(parentConversationID)
			return Submission{}, model.NewError(model.CodeConflict, "subagent.delegate",
				"delegation queue is full; wait for running children to finish")
		}
	}
	m.logger.Info("subagent batch delegated",
		observability.Component("subagent"),
		observability.SessionID(parentSessionID),
		slog.String("batch_id", batchID),
		slog.String("parent_conversation_id", parentConversationID),
		slog.Int("tasks", len(jobs)))
	return submission, nil
}

func validateTasks(tasks []Task) ([]Task, error) {
	if len(tasks) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "subagent.delegate", "no tasks were provided")
	}
	if len(tasks) > MaxBatchTasks {
		return nil, model.NewError(model.CodeInvalidInput, "subagent.delegate",
			fmt.Sprintf("at most %d tasks can be delegated at once", MaxBatchTasks))
	}
	out := make([]Task, len(tasks))
	for i, task := range tasks {
		goal := strings.TrimSpace(task.Goal)
		contextText := strings.TrimSpace(task.Context)
		if goal == "" {
			return nil, model.NewError(model.CodeInvalidInput, "subagent.delegate",
				fmt.Sprintf("task %d has an empty goal", i))
		}
		if utf8.RuneCountInString(goal) > MaxGoalRunes {
			return nil, model.NewError(model.CodeInvalidInput, "subagent.delegate",
				fmt.Sprintf("task %d goal exceeds %d characters", i, MaxGoalRunes))
		}
		if utf8.RuneCountInString(contextText) > MaxContextRunes {
			return nil, model.NewError(model.CodeInvalidInput, "subagent.delegate",
				fmt.Sprintf("task %d context exceeds %d characters", i, MaxContextRunes))
		}
		out[i] = Task{Goal: goal, Context: contextText}
	}
	return out, nil
}

func (m *Manager) worker() {
	defer m.workers.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case task := <-m.tasks:
			if task == nil {
				return
			}
			m.run(task)
		}
	}
}

func (m *Manager) run(task *work) {
	if task.ctx.Err() != nil {
		m.cancelQueued(task.job.ParentConversationID)
		m.finishBatchTask(task.job.BatchID)
		return
	}
	started, err := m.store.StartSubagentJob(context.Background(), task.job.ID)
	if err != nil {
		m.logger.Error("start subagent job",
			observability.Component("subagent"),
			slog.String("job_id", task.job.ID),
			observability.Err(err))
		m.finishBatchTask(task.job.BatchID)
		return
	}
	if !started {
		// Cancelled before a worker reached it.
		m.finishBatchTask(task.job.BatchID)
		return
	}

	execution, runErr := m.executor.Execute(task.ctx, ExecutorRequest{
		JobID:                task.job.ID,
		BatchID:              task.job.BatchID,
		TaskIndex:            task.job.TaskIndex,
		ParentConversationID: task.job.ParentConversationID,
		ParentSessionID:      task.parentSessionID,
		Model:                task.model,
		InheritedTools:       append([]string(nil), task.inheritedTools...),
		Goal:                 task.job.Goal,
		Context:              task.job.Context,
		TreeBudget:           task.tree,
	})

	status, resultText := outcome(task.ctx, execution, runErr)
	childConversationID := execution.ChildConversationID
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(task.ctx), persistTimeout)
	finished, finishErr := m.store.FinishSubagentJob(persistCtx, task.job.ID, status,
		resultText, childConversationID, m.now().UTC())
	cancel()
	if finishErr != nil {
		m.logger.Error("finish subagent job",
			observability.Component("subagent"),
			slog.String("job_id", task.job.ID),
			slog.String("batch_id", task.job.BatchID),
			observability.Err(finishErr))
	} else if !finished {
		m.logger.Debug("subagent job was already terminal",
			observability.Component("subagent"),
			slog.String("job_id", task.job.ID),
			slog.String("status", string(status)))
	}
	m.logger.Info("subagent job finished",
		observability.Component("subagent"),
		slog.String("job_id", task.job.ID),
		slog.String("batch_id", task.job.BatchID),
		slog.String("status", string(status)))
	m.finishBatchTask(task.job.BatchID)
}

func outcome(ctx context.Context, execution Execution, runErr error) (model.SubagentStatus, string) {
	if ctx.Err() != nil || errors.Is(runErr, context.Canceled) {
		text := "cancelled"
		if runErr != nil {
			text = "cancelled: " + runErr.Error()
		}
		return model.SubagentCancelled, truncate(observability.RedactString(text), maxResultRunes)
	}
	if runErr != nil {
		return model.SubagentFailed, truncate(
			observability.RedactString("failed: "+runErr.Error()), maxResultRunes)
	}
	summary := strings.TrimSpace(execution.Summary)
	if summary == "" {
		summary = "(child agent returned no summary)"
	}
	return model.SubagentDone, truncate(observability.RedactString(summary), maxResultRunes)
}

func (m *Manager) finishBatchTask(batchID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.batches[batchID]
	if !ok {
		return
	}
	state.pending--
	if state.pending <= 0 {
		state.cancel()
		delete(m.batches, batchID)
	}
}

// HasUnfinishedForParent reports whether any queued, running or otherwise
// unfinished batch is still attached to the parent conversation. The runtime
// uses it to avoid evicting a session actor while its child agents can still
// deliver a completion notice.
func (m *Manager) HasUnfinishedForParent(parentConversationID string) bool {
	parentConversationID = strings.TrimSpace(parentConversationID)
	if m == nil || parentConversationID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, state := range m.batches {
		if state.parentConversationID == parentConversationID && state.pending > 0 {
			return true
		}
	}
	return false
}

// CancelParent cancels every child task owned by a parent conversation. Queued
// jobs are marked cancelled immediately; running jobs observe context
// cancellation through their executor.
func (m *Manager) CancelParent(parentConversationID string) {
	parentConversationID = strings.TrimSpace(parentConversationID)
	if m == nil || parentConversationID == "" {
		return
	}
	m.cancelQueued(parentConversationID)
	m.mu.Lock()
	var cancels []context.CancelFunc
	for _, state := range m.batches {
		if state.parentConversationID == parentConversationID {
			cancels = append(cancels, state.cancel)
		}
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if len(cancels) > 0 {
		m.logger.Info("cancelled subagent batches",
			observability.Component("subagent"),
			slog.String("parent_conversation_id", parentConversationID),
			slog.Int("batches", len(cancels)))
	}
}

func (m *Manager) cancelQueued(parentConversationID string) {
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	ids, err := m.store.CancelQueuedSubagentJobs(ctx, parentConversationID, m.now().UTC())
	if err != nil {
		m.logger.Warn("cancel queued subagent jobs",
			observability.Component("subagent"),
			slog.String("parent_conversation_id", parentConversationID),
			observability.Err(err))
		return
	}
	if len(ids) > 0 {
		m.logger.Info("cancelled queued subagent jobs",
			observability.Component("subagent"),
			slog.String("parent_conversation_id", parentConversationID),
			slog.Int("jobs", len(ids)))
	}
}

// DeliverPending implements the agent notice provider. It builds the oldest
// ready batch's ordered summary and hands it to the configured notice
// deliverer, which appends it to the parent session and marks the batch
// delivered atomically. It returns true when a notice was written.
func (m *Manager) DeliverPending(ctx context.Context, sessionID string) (bool, error) {
	if m == nil {
		return false, nil
	}
	if ctx == nil {
		return false, model.NewError(model.CodeInvalidInput, "subagent.deliver", "context is nil")
	}
	conversationID, err := m.store.SessionConversationID(ctx, sessionID)
	if err != nil {
		return false, err
	}
	jobs, err := m.store.PendingSubagentBatch(ctx, conversationID)
	if err != nil {
		return false, err
	}
	if len(jobs) == 0 {
		return false, nil
	}
	deliverer := m.notices
	if deliverer == nil {
		deliverer = StoreNoticeDeliverer{Store: m.store, Now: m.now}
	}
	delivered, err := deliverer.DeliverNotice(ctx, BatchNotice{
		BatchID:         jobs[0].BatchID,
		ParentSessionID: sessionID,
		CompletedAt:     m.now().UTC(),
		Text:            buildNotice(jobs),
	})
	if err != nil {
		return false, err
	}
	if delivered {
		m.logger.Info("subagent batch delivered",
			observability.Component("subagent"),
			observability.SessionID(sessionID),
			slog.String("batch_id", jobs[0].BatchID),
			slog.Int("jobs", len(jobs)))
	}
	return delivered, nil
}

func buildNotice(jobs []model.SubagentJob) string {
	ordered := make([]model.SubagentJob, len(jobs))
	copy(ordered, jobs)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].TaskIndex != ordered[j].TaskIndex {
			return ordered[i].TaskIndex < ordered[j].TaskIndex
		}
		return ordered[i].ID < ordered[j].ID
	})
	var builder strings.Builder
	counts := make(map[model.SubagentStatus]int)
	for _, job := range ordered {
		counts[job.Status]++
	}
	fmt.Fprintf(&builder, "[subagent completion] batch %s finished: %d done, %d failed, %d cancelled, %d unknown\n",
		ordered[0].BatchID, counts[model.SubagentDone], counts[model.SubagentFailed],
		counts[model.SubagentCancelled], counts[model.SubagentUnknown])
	for i, job := range ordered {
		fmt.Fprintf(&builder, "\n%d. %s — %s\n", i+1, job.Status, truncate(job.Goal, 200))
		resultText := strings.TrimSpace(job.Result)
		if resultText == "" {
			resultText = "(no result)"
		}
		builder.WriteString(resultText)
		builder.WriteString("\n")
	}
	return truncate(builder.String(), maxNoticeRunes)
}

// Close stops accepting work, cancels running children, marks queued jobs
// cancelled, and waits for workers until ctx expires.
func (m *Manager) Close(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "subagent.close", "context is nil")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		select {
		case <-m.closeCh:
			return nil
		case <-ctx.Done():
			return model.WrapError(model.CodeTimeout, "subagent.close", ctx.Err())
		}
	}
	m.closed = true
	parents := make(map[string]struct{})
	cancels := make([]context.CancelFunc, 0, len(m.batches))
	for _, state := range m.batches {
		parents[state.parentConversationID] = struct{}{}
		cancels = append(cancels, state.cancel)
	}
	m.mu.Unlock()

	m.cancel()
	for _, cancel := range cancels {
		cancel()
	}
	for parentConversationID := range parents {
		m.cancelQueued(parentConversationID)
	}

	wait := make(chan struct{})
	go func() {
		m.workers.Wait()
		close(m.closeCh)
		close(wait)
	}()
	select {
	case <-wait:
		return nil
	case <-ctx.Done():
		return model.WrapError(model.CodeTimeout, "subagent.close", ctx.Err())
	}
}

func truncate(value string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit]) + "\n...[truncated]..."
}

func newID(prefix string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "subagent.id", err)
	}
	return prefix + "-" + hex.EncodeToString(raw[:]), nil
}
