package sqlite

import (
	"context"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

func subagentTestJob(id, batch string, index int) model.SubagentJob {
	return model.SubagentJob{
		ID:                   id,
		ParentConversationID: "conv-1",
		BatchID:              batch,
		TaskIndex:            index,
		Goal:                 "task " + id,
		Status:               model.SubagentQueued,
		CreatedAt:            testBaseTime,
	}
}

func TestSubagentJobLifecycleAndDelivery(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())
	for _, id := range []string{"child-conv-0", "child-conv-1"} {
		mustCreateConversation(t, store, model.Conversation{
			ID:        id,
			Kind:      model.ConversationSubagent,
			CreatedAt: testBaseTime,
			UpdatedAt: testBaseTime,
		})
	}

	jobs := []model.SubagentJob{
		subagentTestJob("job-0", "batch-1", 0),
		subagentTestJob("job-1", "batch-1", 1),
	}
	if err := store.CreateSubagentJobs(ctx, jobs); err != nil {
		t.Fatalf("CreateSubagentJobs() error = %v", err)
	}
	if pending, err := store.PendingSubagentBatch(ctx, "conv-1"); err != nil || pending != nil {
		t.Fatalf("pending before finish = %v, %v", pending, err)
	}

	if started, err := store.StartSubagentJob(ctx, "job-0"); err != nil || !started {
		t.Fatalf("start job-0 = %v, %v", started, err)
	}
	if started, err := store.StartSubagentJob(ctx, "job-0"); err != nil || started {
		t.Fatalf("second start job-0 = %v, %v", started, err)
	}
	if finished, err := store.FinishSubagentJob(ctx, "job-0", model.SubagentDone,
		"summary zero", "child-conv-0", testBaseTime.Add(10*time.Second)); err != nil || !finished {
		t.Fatalf("finish job-0 = %v, %v", finished, err)
	}
	if pending, err := store.PendingSubagentBatch(ctx, "conv-1"); err != nil || pending != nil {
		t.Fatalf("pending with one running = %v, %v", pending, err)
	}

	if started, err := store.StartSubagentJob(ctx, "job-1"); err != nil || !started {
		t.Fatalf("start job-1 = %v, %v", started, err)
	}
	if finished, err := store.FinishSubagentJob(ctx, "job-1", model.SubagentFailed,
		"boom", "child-conv-1", testBaseTime.Add(20*time.Second)); err != nil || !finished {
		t.Fatalf("finish job-1 = %v, %v", finished, err)
	}

	pending, err := store.PendingSubagentBatch(ctx, "conv-1")
	if err != nil {
		t.Fatalf("PendingSubagentBatch() error = %v", err)
	}
	if len(pending) != 2 || pending[0].ID != "job-0" || pending[1].ID != "job-1" {
		t.Fatalf("pending order = %+v", pending)
	}
	if pending[0].ChildConversationID != "child-conv-0" || pending[1].Result != "boom" {
		t.Errorf("pending content = %+v", pending)
	}

	delivered, err := store.DeliverSubagentBatch(ctx, "batch-1", "sess-1", []model.Message{
		model.UserMessage("[subagent] done"),
		model.AssistantMessage("received"),
	}, testBaseTime.Add(time.Minute))
	if err != nil || !delivered {
		t.Fatalf("DeliverSubagentBatch() = %v, %v", delivered, err)
	}
	messages, err := store.Messages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 2 || messages[0].Role != model.RoleUser || messages[1].Role != model.RoleAssistant {
		t.Fatalf("delivered messages = %+v", messages)
	}
	if _, err := store.PendingSubagentBatch(ctx, "conv-1"); err != nil {
		t.Fatalf("pending after delivery = %v", err)
	}
	if again, err := store.DeliverSubagentBatch(ctx, "batch-1", "sess-1", []model.Message{
		model.UserMessage("duplicate"),
	}, testBaseTime.Add(2*time.Minute)); err != nil || again {
		t.Fatalf("repeat delivery = %v, %v", again, err)
	}
	messages, _ = store.Messages(ctx, "sess-1")
	if len(messages) != 2 {
		t.Errorf("repeat delivery appended messages: %d", len(messages))
	}

	if finished, err := store.FinishSubagentJob(ctx, "job-1", model.SubagentDone,
		"late", "", testBaseTime.Add(3*time.Minute)); err != nil || finished {
		t.Fatalf("late finish = %v, %v; want no-op", finished, err)
	}
}

func TestSubagentJobValidationAndCancel(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	invalid := subagentTestJob("job-1", "batch-1", 0)
	invalid.Goal = " "
	if err := store.CreateSubagentJobs(ctx, []model.SubagentJob{invalid}); !model.IsCode(err, model.CodeInvalidMessage) {
		t.Fatalf("invalid job error = %v, want invalid message", err)
	}
	if err := store.CreateSubagentJobs(ctx, nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty jobs error = %v, want invalid input", err)
	}

	jobs := []model.SubagentJob{
		subagentTestJob("job-0", "batch-1", 0),
		subagentTestJob("job-1", "batch-1", 1),
	}
	if err := store.CreateSubagentJobs(ctx, jobs); err != nil {
		t.Fatalf("CreateSubagentJobs() error = %v", err)
	}
	if started, err := store.StartSubagentJob(ctx, "job-0"); err != nil || !started {
		t.Fatalf("start job-0 = %v, %v", started, err)
	}
	cancelled, err := store.CancelQueuedSubagentJobs(ctx, "conv-1", testBaseTime.Add(time.Minute))
	if err != nil {
		t.Fatalf("CancelQueuedSubagentJobs() error = %v", err)
	}
	if len(cancelled) != 1 || cancelled[0] != "job-1" {
		t.Fatalf("cancelled ids = %v", cancelled)
	}
	job1, err := store.GetSubagentJob(ctx, "job-1")
	if err != nil {
		t.Fatalf("GetSubagentJob() error = %v", err)
	}
	if job1.Status != model.SubagentCancelled || job1.CompletedAt == nil {
		t.Errorf("cancelled job = %+v", job1)
	}
	if started, err := store.StartSubagentJob(ctx, "job-1"); err != nil || started {
		t.Fatalf("start cancelled job = %v, %v", started, err)
	}
	if finished, err := store.FinishSubagentJob(ctx, "job-1", model.SubagentDone,
		"late", "", testBaseTime.Add(2*time.Minute)); err != nil || finished {
		t.Fatalf("finish cancelled job = %v, %v", finished, err)
	}
	if _, err := store.FinishSubagentJob(ctx, "job-1", model.SubagentRunning,
		"bad", "", testBaseTime); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("non-terminal finish error = %v", err)
	}
}

func TestDeliverSubagentBatchRejectsWrongConversation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	other := model.Conversation{
		ID:        "conv-2",
		Kind:      model.ConversationCLI,
		CreatedAt: testBaseTime,
		UpdatedAt: testBaseTime,
	}
	mustCreateConversation(t, store, other)
	otherSession := model.Session{
		ID:             "sess-2",
		ConversationID: "conv-2",
		Source:         model.SourceCLI,
		Status:         model.SessionActive,
		StartedAt:      testBaseTime,
	}
	mustCreateSession(t, store, otherSession)

	jobs := []model.SubagentJob{subagentTestJob("job-0", "batch-1", 0)}
	if err := store.CreateSubagentJobs(ctx, jobs); err != nil {
		t.Fatalf("CreateSubagentJobs() error = %v", err)
	}
	if _, err := store.StartSubagentJob(ctx, "job-0"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FinishSubagentJob(ctx, "job-0", model.SubagentDone,
		"summary", "", testBaseTime); err != nil {
		t.Fatal(err)
	}
	if delivered, err := store.DeliverSubagentBatch(ctx, "batch-1", "sess-2", []model.Message{
		model.UserMessage("wrong"),
	}, testBaseTime); err == nil || delivered {
		t.Fatalf("wrong conversation delivery = %v, %v", delivered, err)
	}
}

func TestRecoverMarksInterruptedSubagentJobs(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustCreateConversation(t, store, testConversation())
	mustCreateSession(t, store, testSession())

	jobs := []model.SubagentJob{
		subagentTestJob("job-0", "batch-1", 0),
		subagentTestJob("job-1", "batch-1", 1),
	}
	if err := store.CreateSubagentJobs(ctx, jobs); err != nil {
		t.Fatalf("CreateSubagentJobs() error = %v", err)
	}
	if _, err := store.StartSubagentJob(ctx, "job-0"); err != nil {
		t.Fatal(err)
	}
	recovery, err := store.Recover(ctx, testBaseTime.Add(time.Hour))
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if len(recovery.InterruptedSubagentJobs) != 2 ||
		recovery.InterruptedSubagentJobs[0] != "job-0" ||
		recovery.InterruptedSubagentJobs[1] != "job-1" {
		t.Fatalf("interrupted jobs = %v", recovery.InterruptedSubagentJobs)
	}
	pending, err := store.PendingSubagentBatch(ctx, "conv-1")
	if err != nil {
		t.Fatalf("PendingSubagentBatch() error = %v", err)
	}
	if len(pending) != 2 {
		t.Fatalf("pending after recovery = %+v", pending)
	}
	for _, job := range pending {
		if job.Status != model.SubagentUnknown || !strings.Contains(job.Result, "unclean shutdown") {
			t.Errorf("recovered job = %+v", job)
		}
	}
	second, err := store.Recover(ctx, testBaseTime.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("second Recover() error = %v", err)
	}
	if len(second.InterruptedSubagentJobs) != 0 {
		t.Errorf("second recovery marked %v", second.InterruptedSubagentJobs)
	}
}
