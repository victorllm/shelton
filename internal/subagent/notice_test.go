package subagent

import (
	"context"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

type recordingNoticeDeliverer struct {
	notices []BatchNotice
	result  bool
	err     error
}

func (r *recordingNoticeDeliverer) DeliverNotice(_ context.Context, notice BatchNotice) (bool, error) {
	r.notices = append(r.notices, notice)
	return r.result, r.err
}

func seedFinishedJobs(t *testing.T, store *fakeStore, conversationID, batchID string, goals []string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	jobs := make([]model.SubagentJob, len(goals))
	for i, goal := range goals {
		jobs[i] = model.SubagentJob{
			ID:                   batchID + "-job-" + goal,
			ParentConversationID: conversationID,
			BatchID:              batchID,
			TaskIndex:            i,
			Goal:                 goal,
			Status:               model.SubagentDone,
			Result:               "result for " + goal,
			CreatedAt:            now,
		}
	}
	if err := store.CreateSubagentJobs(ctx, jobs); err != nil {
		t.Fatalf("CreateSubagentJobs: %v", err)
	}
}

func TestManagerUsesConfiguredNoticeDeliverer(t *testing.T) {
	store := newFakeStore()
	seedFinishedJobs(t, store, "parent-conv", "batch-1",
		[]string{"alpha", "bravo", "charlie"})
	notices := &recordingNoticeDeliverer{result: true}
	manager, err := NewManager(Options{
		Store: store, Executor: newBlockingExecutor(),
		Notices: notices,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Close(ctx)
	})

	delivered, err := manager.DeliverPending(context.Background(), "sess-parent")
	if err != nil || !delivered {
		t.Fatalf("DeliverPending = %v, %v", delivered, err)
	}
	if len(notices.notices) != 1 {
		t.Fatalf("deliverer calls = %d, want 1", len(notices.notices))
	}
	notice := notices.notices[0]
	if notice.BatchID != "batch-1" || notice.ParentSessionID != "sess-parent" {
		t.Fatalf("notice = %+v", notice)
	}
	alpha := strings.Index(notice.Text, "alpha")
	bravo := strings.Index(notice.Text, "bravo")
	charlie := strings.Index(notice.Text, "charlie")
	if !(alpha >= 0 && alpha < bravo && bravo < charlie) {
		t.Fatalf("notice is not ordered by task_index: %q", notice.Text)
	}
	if !strings.Contains(notice.Text, "[subagent completion] batch batch-1") {
		t.Fatalf("notice header = %q", notice.Text)
	}
	// The custom deliverer owns persistence; the direct SQLite path must not run.
	if store.deliverCount() != 0 {
		t.Fatalf("direct deliveries = %d, want 0", store.deliverCount())
	}
}

func TestStoreNoticeDelivererIsIdempotent(t *testing.T) {
	store := newFakeStore()
	seedFinishedJobs(t, store, "parent-conv", "batch-1", []string{"alpha"})
	deliverer := StoreNoticeDeliverer{Store: store}

	delivered, err := deliverer.DeliverNotice(context.Background(), BatchNotice{
		BatchID:         "batch-1",
		ParentSessionID: "sess-parent",
		Text:            "summary",
	})
	if err != nil || !delivered {
		t.Fatalf("first DeliverNotice = %v, %v", delivered, err)
	}
	again, err := deliverer.DeliverNotice(context.Background(), BatchNotice{
		BatchID:         "batch-1",
		ParentSessionID: "sess-parent",
		Text:            "summary",
	})
	if err != nil || again {
		t.Fatalf("second DeliverNotice = %v, %v", again, err)
	}
	if store.deliverCount() != 1 {
		t.Fatalf("direct deliveries = %d, want 1", store.deliverCount())
	}
	for _, job := range store.snapshot() {
		if job.DeliveredAt == nil {
			t.Fatalf("job %s not marked delivered", job.ID)
		}
	}
}

func TestStoreNoticeDelivererRejectsInvalidNotice(t *testing.T) {
	store := newFakeStore()
	deliverer := StoreNoticeDeliverer{Store: store}
	tests := []BatchNotice{
		{BatchID: "", ParentSessionID: "sess-parent"},
		{BatchID: "batch-1", ParentSessionID: ""},
	}
	for i, notice := range tests {
		if _, err := deliverer.DeliverNotice(context.Background(), notice); err == nil {
			t.Fatalf("case %d: DeliverNotice succeeded, want error", i)
		}
	}
}

func TestNoticeMessages(t *testing.T) {
	messages, err := NoticeMessages("batch-1", "summary text")
	if err != nil {
		t.Fatalf("NoticeMessages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(messages))
	}
	if messages[0].Role != model.RoleUser || messages[0].Text() != "summary text" {
		t.Fatalf("user message = %+v", messages[0])
	}
	raw, ok := messages[0].Extras["subagent_batch"]
	if !ok || !strings.Contains(string(raw), `"batch_id":"batch-1"`) {
		t.Fatalf("subagent_batch marker = %s", raw)
	}
	if messages[1].Role != model.RoleAssistant {
		t.Fatalf("confirmation role = %s", messages[1].Role)
	}
	if _, err := NoticeMessages("", "text"); err == nil {
		t.Fatal("NoticeMessages with an empty batch id succeeded")
	}
}
