package subagent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

type fakeStore struct {
	mu       sync.Mutex
	jobs     map[string]*model.SubagentJob
	order    []string
	delivers int
	sessions map[string]string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		jobs:     make(map[string]*model.SubagentJob),
		sessions: map[string]string{"sess-parent": "parent-conv", "sess-other": "other-conv"},
	}
}

func (s *fakeStore) CreateSubagentJobs(_ context.Context, jobs []model.SubagentJob) error {
	if len(jobs) == 0 {
		return errors.New("empty jobs")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, job := range jobs {
		if err := job.Validate(); err != nil {
			return err
		}
		copied := job
		s.jobs[job.ID] = &copied
		s.order = append(s.order, job.ID)
	}
	return nil
}

func (s *fakeStore) StartSubagentJob(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return false, fmt.Errorf("job %s not found", id)
	}
	if job.Status != model.SubagentQueued {
		return false, nil
	}
	job.Status = model.SubagentRunning
	return true, nil
}

func (s *fakeStore) FinishSubagentJob(_ context.Context, id string, status model.SubagentStatus,
	resultText, childConversationID string, completedAt time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return false, fmt.Errorf("job %s not found", id)
	}
	if job.Status != model.SubagentRunning {
		return false, nil
	}
	job.Status = status
	job.Result = resultText
	job.ChildConversationID = childConversationID
	ended := completedAt
	job.CompletedAt = &ended
	return true, nil
}

func (s *fakeStore) CancelQueuedSubagentJobs(_ context.Context, parentConversationID string, now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, id := range s.order {
		job := s.jobs[id]
		if job.ParentConversationID != parentConversationID || job.Status != model.SubagentQueued {
			continue
		}
		job.Status = model.SubagentCancelled
		job.Result = "cancelled before start"
		ended := now
		job.CompletedAt = &ended
		ids = append(ids, id)
	}
	return ids, nil
}

func (s *fakeStore) PendingSubagentBatch(_ context.Context, parentConversationID string) ([]model.SubagentJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batches := make(map[string][]*model.SubagentJob)
	for _, id := range s.order {
		job := s.jobs[id]
		if job.ParentConversationID != parentConversationID || job.DeliveredAt != nil {
			continue
		}
		batches[job.BatchID] = append(batches[job.BatchID], job)
	}
	var ready []*model.SubagentJob
	readyBatch := ""
	var readyAt time.Time
	for batchID, jobs := range batches {
		allTerminal := true
		for _, job := range jobs {
			if !job.Status.Terminal() {
				allTerminal = false
				break
			}
		}
		if !allTerminal {
			continue
		}
		created := jobs[0].CreatedAt
		if ready == nil || created.Before(readyAt) || (created.Equal(readyAt) && batchID < readyBatch) {
			ready = jobs
			readyAt = created
			readyBatch = batchID
		}
	}
	if ready == nil {
		return nil, nil
	}
	out := make([]model.SubagentJob, len(ready))
	for i, job := range ready {
		out[i] = *job
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TaskIndex < out[j].TaskIndex })
	return out, nil
}

func (s *fakeStore) SessionConversationID(_ context.Context, sessionID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conversationID, ok := s.sessions[sessionID]
	if !ok {
		return "", fmt.Errorf("session %s not found", sessionID)
	}
	return conversationID, nil
}

func (s *fakeStore) DeliverSubagentBatch(_ context.Context, batchID, sessionID string,
	messages []model.Message, deliveredAt time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conversationID := s.sessions[sessionID]
	var batch []*model.SubagentJob
	for _, id := range s.order {
		job := s.jobs[id]
		if job.BatchID != batchID {
			continue
		}
		if job.ParentConversationID != conversationID {
			return false, fmt.Errorf("wrong conversation")
		}
		if job.DeliveredAt != nil || !job.Status.Terminal() {
			return false, nil
		}
		batch = append(batch, job)
	}
	if len(batch) == 0 {
		return false, fmt.Errorf("batch %s not found", batchID)
	}
	for _, job := range batch {
		stamp := deliveredAt
		job.DeliveredAt = &stamp
	}
	s.delivers++
	return true, nil
}

func (s *fakeStore) snapshot() []model.SubagentJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.SubagentJob, 0, len(s.jobs))
	for _, id := range s.order {
		out = append(out, *s.jobs[id])
	}
	return out
}

func (s *fakeStore) deliverCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.delivers
}

type fakeExecutor struct {
	mu       sync.Mutex
	running  int
	peak     int
	started  chan ExecutorRequest
	release  chan struct{}
	block    bool
	canceled int
}

func newBlockingExecutor() *fakeExecutor {
	return &fakeExecutor{
		started: make(chan ExecutorRequest, 64),
		release: make(chan struct{}),
		block:   true,
	}
}

func (e *fakeExecutor) Execute(ctx context.Context, request ExecutorRequest) (Execution, error) {
	e.mu.Lock()
	e.running++
	if e.running > e.peak {
		e.peak = e.running
	}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.running--
		e.mu.Unlock()
	}()
	e.started <- request
	if e.block {
		select {
		case <-e.release:
		case <-ctx.Done():
			e.mu.Lock()
			e.canceled++
			e.mu.Unlock()
			return Execution{}, ctx.Err()
		}
	}
	return Execution{
		Summary:             fmt.Sprintf("summary for task %d: %s", request.TaskIndex, request.Goal),
		ChildConversationID: "child-" + request.JobID,
	}, nil
}

func (e *fakeExecutor) peakRunning() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.peak
}

func (e *fakeExecutor) canceledCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.canceled
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func testManager(t *testing.T, store Store, executor Executor, maxConcurrent int) *Manager {
	t.Helper()
	manager, err := NewManager(Options{
		Store:         store,
		Executor:      executor,
		MaxConcurrent: maxConcurrent,
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Close(ctx)
	})
	return manager
}

func TestManagerRunsBatchWithBoundedConcurrencyAndDeliversInOrder(t *testing.T) {
	store := newFakeStore()
	executor := newBlockingExecutor()
	manager := testManager(t, store, executor, 2)

	submission, err := manager.Delegate(context.Background(), Request{
		ParentConversationID: "parent-conv",
		ParentSessionID:      "sess-parent",
		ParentModel:          "parent-model",
		Tasks: []Task{
			{Goal: "alpha"}, {Goal: "bravo"}, {Goal: "charlie"}, {Goal: "delta"},
		},
	})
	if err != nil {
		t.Fatalf("Delegate() error = %v", err)
	}
	if !strings.HasPrefix(submission.BatchID, "batch-") || len(submission.Jobs) != 4 {
		t.Fatalf("submission = %+v", submission)
	}
	for i, job := range submission.Jobs {
		if job.TaskIndex != i || job.Status != model.SubagentQueued || job.ID == "" {
			t.Errorf("job %d = %+v", i, job)
		}
	}

	waitFor(t, "two children running", func() bool { return len(executor.started) >= 2 })
	time.Sleep(100 * time.Millisecond)
	if peak := executor.peakRunning(); peak != 2 {
		t.Fatalf("peak running = %d, want 2", peak)
	}
	if len(executor.started) != 2 {
		t.Fatalf("started before release = %d, want 2", len(executor.started))
	}
	requests := []ExecutorRequest{<-executor.started, <-executor.started}
	sort.Slice(requests, func(i, j int) bool { return requests[i].TaskIndex < requests[j].TaskIndex })
	for _, request := range requests {
		if request.ParentSessionID != "sess-parent" || request.Model != "parent-model" {
			t.Errorf("request metadata = %+v", request)
		}
	}

	close(executor.release)
	waitFor(t, "all children done", func() bool {
		jobs := store.snapshot()
		if len(jobs) != 4 {
			return false
		}
		for _, job := range jobs {
			if job.Status != model.SubagentDone {
				return false
			}
		}
		return true
	})
	if peak := executor.peakRunning(); peak != 2 {
		t.Errorf("peak running after batch = %d, want 2", peak)
	}
	for _, job := range store.snapshot() {
		if job.ChildConversationID != "child-"+job.ID {
			t.Errorf("child conversation = %q", job.ChildConversationID)
		}
		if !strings.Contains(job.Result, "summary for task") {
			t.Errorf("job result = %q", job.Result)
		}
	}

	delivered, err := manager.DeliverPending(context.Background(), "sess-parent")
	if err != nil || !delivered {
		t.Fatalf("DeliverPending() = %v, %v", delivered, err)
	}
	if store.deliverCount() != 1 {
		t.Fatalf("deliveries = %d", store.deliverCount())
	}
	again, err := manager.DeliverPending(context.Background(), "sess-parent")
	if err != nil || again {
		t.Fatalf("second DeliverPending() = %v, %v", again, err)
	}
}

func TestManagerCancelParentCancelsRunningAndQueued(t *testing.T) {
	store := newFakeStore()
	executor := newBlockingExecutor()
	manager := testManager(t, store, executor, 1)

	if _, err := manager.Delegate(context.Background(), Request{
		ParentConversationID: "parent-conv",
		ParentSessionID:      "sess-parent",
		Tasks:                []Task{{Goal: "alpha"}, {Goal: "bravo"}, {Goal: "charlie"}},
	}); err != nil {
		t.Fatalf("Delegate() error = %v", err)
	}
	waitFor(t, "first child running", func() bool { return len(executor.started) == 1 })
	manager.CancelParent("parent-conv")
	waitFor(t, "all children terminal", func() bool {
		jobs := store.snapshot()
		if len(jobs) != 3 {
			return false
		}
		for _, job := range jobs {
			if !job.Status.Terminal() {
				return false
			}
		}
		return true
	})
	for _, job := range store.snapshot() {
		if job.Status != model.SubagentCancelled {
			t.Errorf("job %d status = %s, want cancelled", job.TaskIndex, job.Status)
		}
	}
	if executor.canceledCount() != 1 {
		t.Errorf("executor cancellations = %d, want 1", executor.canceledCount())
	}

	delivered, err := manager.DeliverPending(context.Background(), "sess-parent")
	if err != nil || !delivered {
		t.Fatalf("DeliverPending() = %v, %v", delivered, err)
	}
	for _, job := range store.snapshot() {
		if job.DeliveredAt == nil {
			t.Errorf("job %d not delivered", job.TaskIndex)
		}
	}
}

func TestManagerCloseCancelsRunningChild(t *testing.T) {
	store := newFakeStore()
	executor := newBlockingExecutor()
	manager, err := NewManager(Options{
		Store: store, Executor: executor, MaxConcurrent: 1,
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	if _, err := manager.Delegate(context.Background(), Request{
		ParentConversationID: "parent-conv",
		ParentSessionID:      "sess-parent",
		Tasks:                []Task{{Goal: "alpha"}},
	}); err != nil {
		t.Fatalf("Delegate() error = %v", err)
	}
	waitFor(t, "child running", func() bool { return len(executor.started) == 1 })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := manager.Close(ctx); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	jobs := store.snapshot()
	if len(jobs) != 1 || jobs[0].Status != model.SubagentCancelled {
		t.Fatalf("job after close = %+v", jobs)
	}
	if _, err := manager.Delegate(context.Background(), Request{
		ParentConversationID: "parent-conv",
		Tasks:                []Task{{Goal: "late"}},
	}); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("delegate after close error = %v, want conflict", err)
	}
	if err := manager.Close(ctx); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
}

func TestManagerRejectsInvalidTasks(t *testing.T) {
	store := newFakeStore()
	manager := testManager(t, store, &fakeExecutor{}, 1)
	ctx := context.Background()

	cases := []struct {
		name string
		req  Request
	}{
		{"empty batch", Request{ParentConversationID: "parent-conv"}},
		{"empty goal", Request{ParentConversationID: "parent-conv", Tasks: []Task{{Goal: " "}}}},
		{"too many", Request{ParentConversationID: "parent-conv",
			Tasks: make([]Task, MaxBatchTasks+1)}},
		{"goal too long", Request{ParentConversationID: "parent-conv",
			Tasks: []Task{{Goal: strings.Repeat("x", MaxGoalRunes+1)}}}},
		{"context too long", Request{ParentConversationID: "parent-conv",
			Tasks: []Task{{Goal: "ok", Context: strings.Repeat("x", MaxContextRunes+1)}}}},
		{"missing parent", Request{Tasks: []Task{{Goal: "ok"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := manager.Delegate(ctx, tc.req); !model.IsCode(err, model.CodeInvalidInput) {
				t.Fatalf("Delegate() error = %v, want invalid input", err)
			}
		})
	}
}

func TestNewManagerRequiresDependencies(t *testing.T) {
	if _, err := NewManager(Options{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("no dependencies error = %v", err)
	}
	if _, err := NewManager(Options{Store: newFakeStore()}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("missing executor error = %v", err)
	}
}

func TestBuildNoticePreservesOrderAndTruncates(t *testing.T) {
	jobs := []model.SubagentJob{
		{TaskIndex: 1, Status: model.SubagentFailed, Goal: "second", Result: "failure details"},
		{TaskIndex: 0, Status: model.SubagentDone, Goal: "first", Result: "first summary"},
	}
	notice := buildNotice(jobs)
	if !strings.Contains(notice, "1. done — first") || !strings.Contains(notice, "2. failed — second") {
		t.Fatalf("notice = %q", notice)
	}
	if strings.Index(notice, "first summary") > strings.Index(notice, "failure details") {
		t.Errorf("notice results out of order: %q", notice)
	}
	if !strings.Contains(notice, "1 done, 1 failed") {
		t.Errorf("notice counts missing: %q", notice)
	}

	big := make([]model.SubagentJob, 50)
	for i := range big {
		big[i] = model.SubagentJob{
			TaskIndex: i,
			Status:    model.SubagentDone,
			Goal:      fmt.Sprintf("goal %d", i),
			Result:    strings.Repeat("x", 1_000),
		}
	}
	if out := buildNotice(big); len([]rune(out)) > maxNoticeRunes+32 {
		t.Errorf("notice length = %d runes, want bounded", len([]rune(out)))
	}
}

func TestManagerHasUnfinishedForParent(t *testing.T) {
	store := newFakeStore()
	executor := newBlockingExecutor()
	manager := testManager(t, store, executor, 1)

	if manager.HasUnfinishedForParent("parent-conv") {
		t.Fatal("HasUnfinishedForParent() = true before Delegate")
	}
	if _, err := manager.Delegate(context.Background(), Request{
		ParentConversationID: "parent-conv",
		ParentSessionID:      "sess-parent",
		Tasks:                []Task{{Goal: "alpha"}, {Goal: "bravo"}},
	}); err != nil {
		t.Fatalf("Delegate() error = %v", err)
	}
	if !manager.HasUnfinishedForParent("parent-conv") {
		t.Fatal("HasUnfinishedForParent() = false while a batch is active")
	}
	if manager.HasUnfinishedForParent("other-conv") {
		t.Fatal("HasUnfinishedForParent(other) = true, want false")
	}

	manager.CancelParent("parent-conv")
	waitFor(t, "batch finished", func() bool {
		return !manager.HasUnfinishedForParent("parent-conv")
	})
}
