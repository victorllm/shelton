package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
)

const (
	testCronJobID = "job_0123456789abcdef01234567"
	testCronRunID = "run_0123456789abcdef01234567"
)

func testCronResultJob(id string) model.CronJob {
	return model.CronJob{
		ID:           id,
		Name:         "nightly report",
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h",
		Prompt:       "summarize the day",
		Delivery: &model.CronDelivery{
			Platform: "telegram",
			ChatID:   "42",
			ThreadID: "7",
		},
	}
}

func testCronResultRun(jobID, runID string, ended time.Time) model.CronRun {
	return model.CronRun{
		ID:        runID,
		JobID:     jobID,
		Status:    model.CronRunSuccess,
		Output:    "report",
		SessionID: "sess-1",
		EndedAt:   &ended,
	}
}

func TestCronInternalDelivererEnqueuesOutbox(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	defer func() { _ = runtime.Close() }()
	ctx := context.Background()

	deliverer, err := newCronInternalDeliverer(runtime)
	if err != nil {
		t.Fatalf("newCronInternalDeliverer() error = %v", err)
	}
	ended := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	job := testCronResultJob(testCronJobID)
	run := testCronResultRun(testCronJobID, testCronRunID, ended)
	if err := deliverer.DeliverRun(ctx, job, run, "nightly report body"); err != nil {
		t.Fatalf("DeliverRun() error = %v", err)
	}

	key := "cron:" + testCronJobID + ":" + testCronRunID + ":delivery"
	first, err := runtime.store.GatewayOutboxByIdempotencyKey(ctx, key)
	if err != nil {
		t.Fatalf("GatewayOutboxByIdempotencyKey() error = %v", err)
	}
	if first.Channel != "telegram" || first.PeerID != "42" || first.ThreadID != "7" {
		t.Errorf("outbox target = %+v", first)
	}
	if first.SessionKey != "cron:"+testCronJobID || first.BindingID == "" {
		t.Errorf("outbox binding = %+v", first)
	}

	principal, err := runtime.store.GatewayPrincipalByChannelExternalID(ctx, "cron", "scheduler")
	if err != nil {
		t.Fatalf("principal lookup error = %v", err)
	}
	if principal.Kind != string(gateway.PrincipalSystem) ||
		principal.Trust != string(gateway.TrustService) || len(principal.Scopes) != 0 {
		t.Errorf("system principal = %+v", principal)
	}
	binding, err := runtime.store.GatewayBindingByRoute(ctx, "cron", "", testCronJobID, "")
	if err != nil {
		t.Fatalf("binding lookup error = %v", err)
	}
	if binding.PrincipalID != principal.ID || binding.SessionKey != "cron:"+testCronJobID ||
		binding.Status != model.GatewayBindingActive {
		t.Errorf("binding = %+v", binding)
	}

	// A duplicate completion (for example live delivery followed by startup
	// recovery) resolves to the same outbox row.
	if err := deliverer.DeliverRun(ctx, job, run, "nightly report body"); err != nil {
		t.Fatalf("second DeliverRun() error = %v", err)
	}
	second, err := runtime.store.GatewayOutboxByIdempotencyKey(ctx, key)
	if err != nil {
		t.Fatalf("second outbox lookup error = %v", err)
	}
	if second.ID != first.ID {
		t.Errorf("duplicate delivery created outbox %q, want %q", second.ID, first.ID)
	}

	// The legacy interface has no run identity and must not be used.
	if err := deliverer.Deliver(ctx, "telegram", "42", "", "text"); err == nil {
		t.Fatal("Deliver() succeeded, want an error")
	}
}

func TestCronInternalDelivererSkipsNilDelivery(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	defer func() { _ = runtime.Close() }()

	deliverer, err := newCronInternalDeliverer(runtime)
	if err != nil {
		t.Fatalf("newCronInternalDeliverer() error = %v", err)
	}
	job := testCronResultJob(testCronJobID)
	job.Delivery = nil
	ended := time.Now().UTC()
	if err := deliverer.DeliverRun(context.Background(), job,
		testCronResultRun(testCronJobID, testCronRunID, ended), "text"); err != nil {
		t.Fatalf("DeliverRun() error = %v", err)
	}
	counts, err := runtime.store.GatewayOutboxCounts(context.Background())
	if err != nil {
		t.Fatalf("GatewayOutboxCounts() error = %v", err)
	}
	for status, count := range counts {
		if count != 0 {
			t.Fatalf("outbox status %q count = %d, want 0", status, count)
		}
	}
}

func createFinishedCronRun(t *testing.T, runtime *Runtime, job model.CronJob, runID string,
	status model.CronRunStatus, ended time.Time,
) {
	t.Helper()
	ctx := context.Background()
	job.Name = "job " + job.ID
	job.CreatedAt = ended.Add(-time.Hour)
	job.UpdatedAt = job.CreatedAt
	job.NextRunAt = ended.Add(-time.Minute)
	if err := runtime.store.CreateCronJob(ctx, job); err != nil {
		t.Fatalf("CreateCronJob(%s) error = %v", job.ID, err)
	}
	claim := model.CronRun{
		ID: runID, JobID: job.ID, StartedAt: job.NextRunAt, Status: model.CronRunRunning,
	}
	claimed, err := runtime.store.ClaimCronRun(ctx, job.ID, job.NextRunAt,
		job.NextRunAt.Add(time.Hour), claim)
	if err != nil || !claimed {
		t.Fatalf("ClaimCronRun(%s) = %v, %v", runID, claimed, err)
	}
	if _, err := runtime.store.FinishCronRun(ctx, runID, status, "recovered output", "",
		"sess-1", ended); err != nil {
		t.Fatalf("FinishCronRun(%s) error = %v", runID, err)
	}
}

func TestRecoverCronDeliveriesIdempotent(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	defer func() { _ = runtime.Close() }()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	deliverer, err := newCronInternalDeliverer(runtime)
	if err != nil {
		t.Fatalf("newCronInternalDeliverer() error = %v", err)
	}

	deliveredJob := testCronResultJob(testCronJobID)
	createFinishedCronRun(t, runtime, deliveredJob, testCronRunID, model.CronRunSuccess,
		now.Add(-time.Minute))

	noDeliveryJob := testCronResultJob("job_111111111111111111111111")
	noDeliveryJob.Delivery = nil
	createFinishedCronRun(t, runtime, noDeliveryJob, "run_111111111111111111111111",
		model.CronRunSuccess, now.Add(-time.Minute))

	skippedJob := testCronResultJob("job_222222222222222222222222")
	createFinishedCronRun(t, runtime, skippedJob, "run_222222222222222222222222",
		model.CronRunSkippedOverlap, now.Add(-time.Minute))

	if err := recoverCronDeliveries(ctx, runtime, deliverer); err != nil {
		t.Fatalf("recoverCronDeliveries() error = %v", err)
	}
	key := "cron:" + testCronJobID + ":" + testCronRunID + ":delivery"
	first, err := runtime.store.GatewayOutboxByIdempotencyKey(ctx, key)
	if err != nil {
		t.Fatalf("recovered outbox lookup error = %v", err)
	}
	if first.PeerID != "42" || first.ThreadID != "7" || first.Channel != "telegram" {
		t.Errorf("recovered outbox = %+v", first)
	}

	if _, err := runtime.store.GatewayOutboxByIdempotencyKey(ctx,
		"cron:"+noDeliveryJob.ID+":run_111111111111111111111111:delivery"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("no-delivery job outbox lookup error = %v, want not found", err)
	}
	if _, err := runtime.store.GatewayOutboxByIdempotencyKey(ctx,
		"cron:"+skippedJob.ID+":run_222222222222222222222222:delivery"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("skipped run outbox lookup error = %v, want not found", err)
	}

	if err := recoverCronDeliveries(ctx, runtime, deliverer); err != nil {
		t.Fatalf("second recoverCronDeliveries() error = %v", err)
	}
	second, err := runtime.store.GatewayOutboxByIdempotencyKey(ctx, key)
	if err != nil {
		t.Fatalf("second recovered outbox lookup error = %v", err)
	}
	if second.ID != first.ID {
		t.Errorf("recovery created outbox %q, want canonical %q", second.ID, first.ID)
	}
}

type recordingOutboxSender struct {
	mu        sync.Mutex
	envelopes []gateway.Envelope
	done      chan struct{}
}

func newRecordingOutboxSender() *recordingOutboxSender {
	return &recordingOutboxSender{done: make(chan struct{}, 1)}
}

func (s *recordingOutboxSender) Send(_ context.Context, envelope gateway.Envelope) (gateway.Receipt, error) {
	s.mu.Lock()
	s.envelopes = append(s.envelopes, envelope)
	s.mu.Unlock()
	select {
	case s.done <- struct{}{}:
	default:
	}
	return gateway.Receipt{MessageIDs: []string{"platform-1"}}, nil
}

func (s *recordingOutboxSender) snapshot() []gateway.Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]gateway.Envelope(nil), s.envelopes...)
}

func TestStartOutboxSendsCronResult(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	defer func() { _ = runtime.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	deliverer, err := newCronInternalDeliverer(runtime)
	if err != nil {
		t.Fatalf("newCronInternalDeliverer() error = %v", err)
	}
	ended := time.Now().UTC()
	if err := deliverer.DeliverRun(ctx, testCronResultJob(testCronJobID),
		testCronResultRun(testCronJobID, testCronRunID, ended), "report body"); err != nil {
		t.Fatalf("DeliverRun() error = %v", err)
	}

	sender := newRecordingOutboxSender()
	senders := gateway.OutboxSenderResolverFunc(func(channel string) (gateway.OutboxSender, bool) {
		if channel == "telegram" {
			return sender, true
		}
		return nil, false
	})
	outbox, err := startOutbox(ctx, runtime, senders)
	if err != nil {
		t.Fatalf("startOutbox() error = %v", err)
	}
	defer func() {
		if err := stopOutbox(outbox); err != nil {
			t.Errorf("stopOutbox() error = %v", err)
		}
	}()

	select {
	case <-sender.done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for outbox send")
	}
	envelopes := sender.snapshot()
	if len(envelopes) != 1 {
		t.Fatalf("sent envelopes = %d, want 1", len(envelopes))
	}
	envelope := envelopes[0]
	if envelope.Kind != gateway.KindJobEvent ||
		envelope.Target.Delivery.Channel != "telegram" ||
		envelope.Target.Delivery.Peer != "42" ||
		envelope.Target.Delivery.Thread != "7" {
		t.Errorf("sent envelope = %+v", envelope)
	}
	if envelope.Content.Text != "report body" {
		t.Errorf("sent text = %q", envelope.Content.Text)
	}
	if envelope.Principal.Kind != gateway.PrincipalSystem {
		t.Errorf("sent principal = %+v", envelope.Principal)
	}

	key := "cron:" + testCronJobID + ":" + testCronRunID + ":delivery"
	deadline := time.Now().Add(5 * time.Second)
	for {
		row, err := runtime.store.GatewayOutboxByIdempotencyKey(ctx, key)
		if err != nil {
			t.Fatalf("outbox lookup error = %v", err)
		}
		if row.Status == model.GatewayOutboxSent {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("outbox status = %q, want sent", row.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
