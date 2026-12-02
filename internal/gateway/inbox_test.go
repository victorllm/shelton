package gateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
)

var testInboxNow = time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC)

func testInboxEnvelope(t *testing.T) Envelope {
	t.Helper()
	envelope, err := NewInboundEnvelope(testInbound(), testPrincipal(), testBinding())
	if err != nil {
		t.Fatalf("NewInboundEnvelope: %v", err)
	}
	return envelope
}

// fakeInboxStore implements the InboxStore contract in memory so worker tests
// can observe lease and transition behaviour without SQLite timing.
type fakeInboxStore struct {
	mu          sync.Mutex
	rows        map[string]model.GatewayInbox
	order       []string
	renewErr    error
	renewCalls  int
	transitions []model.GatewayInboxTransition
}

func newFakeInboxStore() *fakeInboxStore {
	return &fakeInboxStore{rows: make(map[string]model.GatewayInbox)}
}

func (f *fakeInboxStore) CreateGatewayInbox(_ context.Context, inbox model.GatewayInbox, capacity int) (model.GatewayInbox, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := inbox.Validate(); err != nil {
		return model.GatewayInbox{}, false, err
	}
	active := 0
	for _, id := range f.order {
		row := f.rows[id]
		if row.IdempotencyKey == inbox.IdempotencyKey {
			return row, true, nil
		}
		if !model.GatewayInboxTerminal(row.Status) {
			active++
		}
	}
	if capacity > 0 && active >= capacity {
		return model.GatewayInbox{}, false, model.NewError(model.CodeQueueFull, "fake_inbox", "inbox is full")
	}
	f.rows[inbox.ID] = inbox
	f.order = append(f.order, inbox.ID)
	return inbox, false, nil
}

func (f *fakeInboxStore) GatewayInbox(_ context.Context, id string) (model.GatewayInbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return model.GatewayInbox{}, model.NewError(model.CodeNotFound, "fake_inbox", "not found")
	}
	return row, nil
}

func (f *fakeInboxStore) GatewayInboxByIdempotencyKey(_ context.Context, key string) (model.GatewayInbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.order {
		if f.rows[id].IdempotencyKey == key {
			return f.rows[id], nil
		}
	}
	return model.GatewayInbox{}, model.NewError(model.CodeNotFound, "fake_inbox", "not found")
}

func (f *fakeInboxStore) GatewayInboxDepth(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var depth int64
	for _, id := range f.order {
		if !model.GatewayInboxTerminal(f.rows[id].Status) {
			depth++
		}
	}
	return depth, nil
}

func (f *fakeInboxStore) TransitionGatewayInbox(_ context.Context, id string, transition model.GatewayInboxTransition, now time.Time) (model.GatewayInbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return model.GatewayInbox{}, model.NewError(model.CodeNotFound, "fake_inbox", "not found")
	}
	if transition.LeaseOwner != "" && row.LeaseOwner != transition.LeaseOwner {
		return model.GatewayInbox{}, model.NewError(model.CodeLeaseLost, "fake_inbox", "lease lost")
	}
	if row.Status == transition.To {
		return row, nil
	}
	if row.Status != transition.From || !model.GatewayInboxTransitionAllowed(transition.From, transition.To) {
		return model.GatewayInbox{}, model.NewError(model.CodeInvalidTransition, "fake_inbox", "invalid transition")
	}
	row.Status = transition.To
	row.ErrorCode = transition.ErrorCode
	row.ErrorSummary = transition.ErrorSummary
	row.UpdatedAt = now.UTC()
	if model.GatewayInboxTerminal(transition.To) {
		row.CompletedAt = now.UTC()
		row.LeaseOwner = ""
		row.LeaseUntil = time.Time{}
	} else if transition.To == model.GatewayInboxUnknown ||
		transition.To == model.GatewayInboxQueued {
		row.LeaseOwner = ""
		row.LeaseUntil = time.Time{}
	}
	f.rows[id] = row
	f.transitions = append(f.transitions, transition)
	return row, nil
}

func (f *fakeInboxStore) ClaimGatewayInbox(_ context.Context, owner string, now time.Time, lease time.Duration) (model.GatewayInbox, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	best := ""
	for _, id := range f.order {
		row := f.rows[id]
		if row.Status != model.GatewayInboxQueued {
			continue
		}
		if best == "" {
			best = id
			continue
		}
		current := f.rows[best]
		if row.Priority > current.Priority ||
			(row.Priority == current.Priority && row.ReceivedAt.Before(current.ReceivedAt)) ||
			(row.Priority == current.Priority && row.ReceivedAt.Equal(current.ReceivedAt) && row.ID < current.ID) {
			best = id
		}
	}
	if best == "" {
		return model.GatewayInbox{}, false, nil
	}
	row := f.rows[best]
	row.Status = model.GatewayInboxDispatched
	row.LeaseOwner = owner
	row.LeaseUntil = now.UTC().Add(lease)
	row.Attempts++
	row.UpdatedAt = now.UTC()
	f.rows[best] = row
	return row, true, nil
}

func (f *fakeInboxStore) RenewGatewayInboxLease(_ context.Context, id, owner string, now time.Time, lease time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renewCalls++
	if f.renewErr != nil {
		return f.renewErr
	}
	row, ok := f.rows[id]
	if !ok {
		return model.NewError(model.CodeNotFound, "fake_inbox", "not found")
	}
	if row.LeaseOwner != owner ||
		(row.Status != model.GatewayInboxDispatched && row.Status != model.GatewayInboxRunning) {
		return model.NewError(model.CodeLeaseLost, "fake_inbox", "lease lost")
	}
	row.LeaseUntil = now.UTC().Add(lease)
	row.UpdatedAt = now.UTC()
	f.rows[id] = row
	return nil
}

func (f *fakeInboxStore) RecoverGatewayInbox(context.Context, time.Time, time.Duration) (model.GatewayInboxRecovery, error) {
	return model.GatewayInboxRecovery{}, nil
}

func (f *fakeInboxStore) ExpireGatewayInboxLeases(context.Context, time.Time) (int64, error) {
	return 0, nil
}

func (f *fakeInboxStore) status(t *testing.T, id string) model.GatewayInbox {
	t.Helper()
	row, err := f.GatewayInbox(context.Background(), id)
	if err != nil {
		t.Fatalf("load inbox %s: %v", id, err)
	}
	return row
}

func newTestInboxManager(t *testing.T, store InboxStore, options InboxManagerOptions) *InboxManager {
	t.Helper()
	options.Store = store
	options.Now = func() time.Time { return testInboxNow }
	manager, err := NewInboxManager(options)
	if err != nil {
		t.Fatalf("NewInboxManager: %v", err)
	}
	return manager
}

func enqueueQueued(t *testing.T, manager *InboxManager, envelope Envelope, priority int) model.GatewayInbox {
	t.Helper()
	ctx := context.Background()
	item, duplicate, err := manager.Enqueue(ctx, envelope, priority)
	if err != nil || duplicate {
		t.Fatalf("enqueue duplicate=%v err=%v", duplicate, err)
	}
	for _, target := range [][2]string{
		{model.GatewayInboxReceived, model.GatewayInboxAdmitted},
		{model.GatewayInboxAdmitted, model.GatewayInboxQueued},
	} {
		if _, err := manager.Transition(ctx, item.ID, target[0], target[1], "", "", ""); err != nil {
			t.Fatalf("transition %s -> %s: %v", target[0], target[1], err)
		}
	}
	return item
}

func TestInboxManagerEnqueueIsDurableAndRejectsOutbound(t *testing.T) {
	fake := newFakeInboxStore()
	manager := newTestInboxManager(t, fake, InboxManagerOptions{Capacity: 1})
	ctx := context.Background()
	envelope := testInboxEnvelope(t)

	item, duplicate, err := manager.Enqueue(ctx, envelope, InboxPriorityMessage)
	if err != nil || duplicate {
		t.Fatalf("enqueue duplicate=%v err=%v", duplicate, err)
	}
	if item.Status != model.GatewayInboxReceived || item.EventID != envelope.EventID ||
		item.IdempotencyKey != envelope.IdempotencyKey ||
		item.SessionKey != envelope.Target.SessionKey || item.Priority != InboxPriorityMessage {
		t.Fatalf("item = %+v", item)
	}
	stored, duplicate, err := manager.Enqueue(ctx, envelope, InboxPriorityMessage)
	if err != nil || !duplicate || stored.ID != item.ID {
		t.Fatalf("replay duplicate=%v err=%v stored=%+v", duplicate, err, stored)
	}

	outbound := envelope
	outbound.Direction = DirectionOutbound
	if err := outbound.Validate(); err != nil {
		t.Fatalf("outbound fixture is invalid: %v", err)
	}
	if _, _, err := manager.Enqueue(ctx, outbound, InboxPriorityMessage); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("outbound enqueue error = %v, want invalid envelope", err)
	}

	second := testInboxEnvelope(t)
	second.EventID = "gwe_ffffffffffffffffffffffffffffffff"
	second.IdempotencyKey = "local:cli:default:turn-2"
	if _, _, err := manager.Enqueue(ctx, second, InboxPriorityMessage); !IsCode(err, ErrorCodeQueueFull) {
		t.Fatalf("capacity error = %v, want queue full", err)
	}

	if _, err := manager.Transition(ctx, item.ID, model.GatewayInboxReceived,
		model.GatewayInboxCompleted, "", "", ""); !IsCode(err, ErrorCodeInvalidTransition) {
		t.Fatalf("illegal transition error = %v, want invalid transition", err)
	}
	depth, err := manager.Depth(ctx)
	if err != nil || depth != 1 {
		t.Fatalf("depth = %d, err = %v", depth, err)
	}
}

func TestInboxPriorityForKind(t *testing.T) {
	tests := []struct {
		kind EnvelopeKind
		want int
	}{
		{KindApprovalRequest, InboxPriorityApproval},
		{KindApprovalDecision, InboxPriorityApproval},
		{KindCommand, InboxPriorityCommand},
		{KindMessage, InboxPriorityMessage},
		{KindJobEvent, InboxPriorityBulk},
		{KindSubagentEvent, InboxPriorityBulk},
		{KindSystemEvent, InboxPriorityMessage},
	}
	for _, test := range tests {
		if got := InboxPriorityForKind(test.kind); got != test.want {
			t.Errorf("priority(%s) = %d, want %d", test.kind, got, test.want)
		}
	}
}

func TestInboxWorkerExecutesExactlyOnce(t *testing.T) {
	fake := newFakeInboxStore()
	manager := newTestInboxManager(t, fake, InboxManagerOptions{Lease: time.Minute})
	item := enqueueQueued(t, manager, testInboxEnvelope(t), InboxPriorityMessage)

	var (
		mu      sync.Mutex
		handled []string
	)
	handlerDone := make(chan struct{})
	handler := InboxHandlerFunc(func(ctx context.Context, got model.GatewayInbox) error {
		mu.Lock()
		handled = append(handled, got.ID)
		mu.Unlock()
		close(handlerDone)
		return nil
	})
	worker := newTestInboxWorker(t, manager, handler, "worker-1")

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- worker.Run(ctx) }()
	select {
	case <-handlerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not run")
	}
	final := waitForInboxStatus(t, fake, item.ID, model.GatewayInboxCompleted)
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("worker run: %v", err)
	}
	mu.Lock()
	count := len(handled)
	mu.Unlock()
	if count != 1 {
		t.Fatalf("handler ran %d times, want 1", count)
	}
	if final.Attempts != 1 || final.CompletedAt.IsZero() || final.LeaseOwner != "" {
		t.Fatalf("completed row = %+v", final)
	}
	// The replay of the same envelope is still deduplicated after completion.
	if _, duplicate, err := manager.Enqueue(context.Background(), testInboxEnvelope(t), InboxPriorityMessage); err != nil || !duplicate {
		t.Fatalf("post-completion replay duplicate=%v err=%v", duplicate, err)
	}
}

func TestInboxWorkerRecordsHandlerFailure(t *testing.T) {
	fake := newFakeInboxStore()
	manager := newTestInboxManager(t, fake, InboxManagerOptions{Lease: time.Minute})
	item := enqueueQueued(t, manager, testInboxEnvelope(t), InboxPriorityMessage)

	worker := newTestInboxWorker(t, manager, InboxHandlerFunc(func(context.Context, model.GatewayInbox) error {
		return errors.New("boom\nsecond line")
	}), "worker-1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- worker.Run(ctx) }()

	final := waitForInboxStatus(t, fake, item.ID, model.GatewayInboxFailed)
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("worker run: %v", err)
	}
	if final.ErrorCode != "handler_error" {
		t.Fatalf("error code = %q, want handler_error", final.ErrorCode)
	}
	if containsControl(final.ErrorSummary) || !strings.Contains(final.ErrorSummary, "boom") {
		t.Fatalf("error summary = %q, want sanitized handler error", final.ErrorSummary)
	}
}

func TestInboxWorkerLeaseLossCancelsHandler(t *testing.T) {
	fake := newFakeInboxStore()
	fake.renewErr = model.NewError(model.CodeLeaseLost, "fake_inbox", "lease lost")
	manager := newTestInboxManager(t, fake, InboxManagerOptions{Lease: time.Minute})
	item := enqueueQueued(t, manager, testInboxEnvelope(t), InboxPriorityMessage)

	started := make(chan struct{})
	handler := InboxHandlerFunc(func(ctx context.Context, _ model.GatewayInbox) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	worker := newTestInboxWorker(t, manager, handler, "worker-1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- worker.Run(ctx) }()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not start")
	}
	final := waitForInboxStatus(t, fake, item.ID, model.GatewayInboxFailed)
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("worker run: %v", err)
	}
	if fake.renewCalls == 0 {
		t.Fatal("lease was never renewed")
	}
	if final.ErrorCode != "handler_error" {
		t.Fatalf("error code = %q, want handler_error after cancellation", final.ErrorCode)
	}
}

func TestInboxWorkerStopRecordsUnknown(t *testing.T) {
	fake := newFakeInboxStore()
	manager := newTestInboxManager(t, fake, InboxManagerOptions{Lease: time.Minute})
	item := enqueueQueued(t, manager, testInboxEnvelope(t), InboxPriorityMessage)

	started := make(chan struct{})
	handler := InboxHandlerFunc(func(ctx context.Context, _ model.GatewayInbox) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	worker := newTestInboxWorker(t, manager, handler, "worker-1")
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- worker.Run(ctx) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not start")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("worker run: %v", err)
	}
	final := waitForInboxStatus(t, fake, item.ID, model.GatewayInboxUnknown)
	if final.ErrorCode != "worker_stopped" {
		t.Fatalf("error code = %q, want worker_stopped", final.ErrorCode)
	}
}

func TestSanitizeInboxText(t *testing.T) {
	tests := []struct {
		input string
		limit int
		want  string
	}{
		{"plain", 64, "plain"},
		{"line\nbreak\x00nul", 64, "line break nul"},
		{"", 64, ""},
		{"truncate", 4, "trun"},
		{"日本語のテキスト", 8, "日本"},
		{"bad\xffutf8", 64, "bad?utf8"},
	}
	for _, test := range tests {
		got := sanitizeInboxText(test.input, test.limit)
		if got != test.want {
			t.Errorf("sanitizeInboxText(%q, %d) = %q, want %q", test.input, test.limit, got, test.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("sanitizeInboxText(%q) produced invalid UTF-8 %q", test.input, got)
		}
	}
}

func newTestInboxWorker(t *testing.T, manager *InboxManager, handler InboxHandler, owner string) *InboxWorker {
	t.Helper()
	worker, err := NewInboxWorker(InboxWorkerOptions{
		Manager:       manager,
		Handler:       handler,
		Owner:         owner,
		PollInterval:  10 * time.Millisecond,
		RenewInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewInboxWorker: %v", err)
	}
	return worker
}

func waitForInboxStatus(t *testing.T, fake *fakeInboxStore, id, want string) model.GatewayInbox {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		row := fake.status(t, id)
		if row.Status == want {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %q, want %q", row.Status, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// strings.ContainsControl is a tiny local helper to avoid importing unicode
// just for one assertion.
func containsControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
