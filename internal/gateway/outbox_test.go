package gateway

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shelton/internal/model"
)

func testQueuedEnvelope(t *testing.T, key string) Envelope {
	t.Helper()
	eventID, err := NewEventID()
	if err != nil {
		t.Fatalf("NewEventID: %v", err)
	}
	bindingID, err := NewBindingID()
	if err != nil {
		t.Fatalf("NewBindingID: %v", err)
	}
	principalID, err := NewPrincipalID()
	if err != nil {
		t.Fatalf("NewPrincipalID: %v", err)
	}
	envelope := Envelope{
		EventID:        eventID,
		IdempotencyKey: key,
		Direction:      DirectionOutbound,
		Kind:           KindMessage,
		Origin: Origin{
			Channel:           "local",
			ChannelKind:       ChannelLocal,
			Account:           "cli",
			Peer:              "default",
			PlatformMessageID: "turn-1",
			ReceivedAt:        time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		},
		Principal: Principal{
			ID:         principalID,
			Kind:       PrincipalLocalOwner,
			Channel:    "local",
			ExternalID: "cli",
			Trust:      TrustTrustedLocal,
			Scopes:     []string{},
			Status:     PrincipalActive,
		},
		Target: Target{
			BindingID:    bindingID,
			SessionKey:   "local:cli:default",
			AgentProfile: "default",
			Delivery:     DeliveryTarget{Channel: "local", Peer: "default"},
		},
		Content:      Content{Text: "hello", Metadata: json.RawMessage(`{"ok":true}`)},
		Capabilities: Capabilities{MaxTextLength: 4096},
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("outbound envelope: %v", err)
	}
	return envelope
}

// fakeOutboxStore implements the OutboxStore contract in memory so worker tests
// can observe lease, retry and transition behaviour without SQLite timing.
type fakeOutboxStore struct {
	mu          sync.Mutex
	rows        map[string]model.GatewayOutbox
	order       []string
	transitions []model.GatewayOutboxTransition
}

func newFakeOutboxStore() *fakeOutboxStore {
	return &fakeOutboxStore{rows: make(map[string]model.GatewayOutbox)}
}

func (f *fakeOutboxStore) CreateGatewayOutbox(_ context.Context, outbox model.GatewayOutbox, capacity int) (model.GatewayOutbox, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if outbox.Status != model.GatewayOutboxPending {
		return model.GatewayOutbox{}, false, model.NewError(model.CodeInvalidInput, "fake_outbox", "must start pending")
	}
	if err := outbox.Validate(); err != nil {
		return model.GatewayOutbox{}, false, err
	}
	active := 0
	for _, id := range f.order {
		row := f.rows[id]
		if row.IdempotencyKey == outbox.IdempotencyKey {
			return row, true, nil
		}
		if !model.GatewayOutboxTerminal(row.Status) {
			active++
		}
	}
	if capacity > 0 && active >= capacity {
		return model.GatewayOutbox{}, false, model.NewError(model.CodeQueueFull, "fake_outbox", "outbox is full")
	}
	f.rows[outbox.ID] = outbox
	f.order = append(f.order, outbox.ID)
	return outbox, false, nil
}

func (f *fakeOutboxStore) GatewayOutbox(_ context.Context, id string) (model.GatewayOutbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return model.GatewayOutbox{}, model.NewError(model.CodeNotFound, "fake_outbox", "not found")
	}
	return row, nil
}

func (f *fakeOutboxStore) GatewayOutboxByIdempotencyKey(_ context.Context, key string) (model.GatewayOutbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.order {
		if f.rows[id].IdempotencyKey == key {
			return f.rows[id], nil
		}
	}
	return model.GatewayOutbox{}, model.NewError(model.CodeNotFound, "fake_outbox", "not found")
}

func (f *fakeOutboxStore) GatewayOutboxDepth(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var depth int64
	for _, id := range f.order {
		if !model.GatewayOutboxTerminal(f.rows[id].Status) {
			depth++
		}
	}
	return depth, nil
}

func (f *fakeOutboxStore) GatewayOutboxCounts(_ context.Context) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	counts := map[string]int64{}
	for _, id := range f.order {
		counts[f.rows[id].Status]++
	}
	return counts, nil
}

func (f *fakeOutboxStore) ClaimGatewayOutbox(_ context.Context, owner string, now time.Time, lease time.Duration) (model.GatewayOutbox, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now = now.UTC()
	for _, id := range f.order {
		row := f.rows[id]
		if row.Status == model.GatewayOutboxRetryWait &&
			!row.NextAttemptAt.IsZero() && !row.NextAttemptAt.After(now) {
			row.Status = model.GatewayOutboxPending
			row.UpdatedAt = now
			f.rows[id] = row
		}
	}
	best := ""
	for _, id := range f.order {
		row := f.rows[id]
		if row.Status != model.GatewayOutboxPending {
			continue
		}
		if best == "" {
			best = id
			continue
		}
		current := f.rows[best]
		if row.Priority > current.Priority ||
			(row.Priority == current.Priority &&
				(row.CreatedAt.Before(current.CreatedAt) ||
					(row.CreatedAt.Equal(current.CreatedAt) && row.ID < current.ID))) {
			best = id
		}
	}
	if best == "" {
		return model.GatewayOutbox{}, false, nil
	}
	row := f.rows[best]
	row.Status = model.GatewayOutboxSending
	row.LeaseOwner = owner
	row.LeaseUntil = now.Add(lease)
	row.Attempts++
	row.NextAttemptAt = time.Time{}
	row.UpdatedAt = now
	f.rows[best] = row
	return row, true, nil
}

func (f *fakeOutboxStore) RenewGatewayOutboxLease(_ context.Context, id, owner string, now time.Time, lease time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return model.NewError(model.CodeNotFound, "fake_outbox", "not found")
	}
	if row.Status != model.GatewayOutboxSending || row.LeaseOwner != owner {
		return model.NewError(model.CodeLeaseLost, "fake_outbox", "lease lost")
	}
	row.LeaseUntil = now.UTC().Add(lease)
	f.rows[id] = row
	return nil
}

func (f *fakeOutboxStore) TransitionGatewayOutbox(_ context.Context, id string, transition model.GatewayOutboxTransition, now time.Time) (model.GatewayOutbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return model.GatewayOutbox{}, model.NewError(model.CodeNotFound, "fake_outbox", "not found")
	}
	if transition.LeaseOwner != "" && row.LeaseOwner != transition.LeaseOwner {
		return model.GatewayOutbox{}, model.NewError(model.CodeLeaseLost, "fake_outbox", "lease lost")
	}
	if row.Status == transition.To {
		return row, nil
	}
	if row.Status != transition.From || !model.GatewayOutboxTransitionAllowed(transition.From, transition.To) {
		return model.GatewayOutbox{}, model.NewError(model.CodeInvalidTransition, "fake_outbox", "invalid transition")
	}
	row.Status = transition.To
	row.UpdatedAt = now.UTC()
	row.LeaseUntil = transition.LeaseUntil
	row.NextAttemptAt = transition.NextAttemptAt
	row.ErrorCode = transition.ErrorCode
	row.ErrorSummary = transition.ErrorSummary
	if transition.Receipt != nil {
		row.Receipt = transition.Receipt
	}
	switch {
	case model.GatewayOutboxTerminal(transition.To):
		row.LeaseOwner = ""
		row.LeaseUntil = time.Time{}
		if transition.To == model.GatewayOutboxSent {
			row.SentAt = now.UTC()
		}
	case transition.To == model.GatewayOutboxUnknown,
		transition.To == model.GatewayOutboxRetryWait,
		transition.To == model.GatewayOutboxPending:
		row.LeaseOwner = ""
		row.LeaseUntil = time.Time{}
	}
	f.rows[id] = row
	f.transitions = append(f.transitions, transition)
	return row, nil
}

func (f *fakeOutboxStore) RecoverGatewayOutbox(_ context.Context, now time.Time) (model.GatewayOutboxRecovery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var recovery model.GatewayOutboxRecovery
	for _, id := range f.order {
		row := f.rows[id]
		if row.Status != model.GatewayOutboxSending {
			continue
		}
		row.Status = model.GatewayOutboxUnknown
		row.LeaseOwner = ""
		row.LeaseUntil = time.Time{}
		row.ErrorCode = "recovery_unknown"
		row.UpdatedAt = now.UTC()
		f.rows[id] = row
		recovery.Unknown++
	}
	return recovery, nil
}

func (f *fakeOutboxStore) ExpireGatewayOutboxLeases(_ context.Context, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var expired int64
	for _, id := range f.order {
		row := f.rows[id]
		if row.Status != model.GatewayOutboxSending || row.LeaseUntil.IsZero() ||
			row.LeaseUntil.After(now) {
			continue
		}
		row.Status = model.GatewayOutboxUnknown
		row.LeaseOwner = ""
		row.LeaseUntil = time.Time{}
		row.ErrorCode = "lease_expired"
		row.UpdatedAt = now.UTC()
		f.rows[id] = row
		expired++
	}
	return expired, nil
}

func (f *fakeOutboxStore) transitionLog() []model.GatewayOutboxTransition {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.GatewayOutboxTransition(nil), f.transitions...)
}

type fakeOutboxSender struct {
	mu      sync.Mutex
	sends   int
	fn      func(context.Context, Envelope) (Receipt, error)
	health  Health
	started chan struct{}
}

func (s *fakeOutboxSender) Send(ctx context.Context, envelope Envelope) (Receipt, error) {
	s.mu.Lock()
	s.sends++
	fn := s.fn
	started := s.started
	s.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if fn != nil {
		return fn(ctx, envelope)
	}
	return Receipt{MessageIDs: []string{"m1"}}, nil
}

func (s *fakeOutboxSender) Health() Health {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.health.Status == "" {
		return Health{Status: HealthHealthy}
	}
	return s.health
}

func (s *fakeOutboxSender) setHealth(health Health) {
	s.mu.Lock()
	s.health = health
	s.mu.Unlock()
}

func (s *fakeOutboxSender) sendCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sends
}

func testOutboxManager(t *testing.T, store OutboxStore) *OutboxManager {
	t.Helper()
	manager, err := NewOutboxManager(OutboxManagerOptions{
		Store:       store,
		MaxAttempts: 2,
		BackoffBase: 10 * time.Millisecond,
		BackoffCap:  50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOutboxManager: %v", err)
	}
	return manager
}

func testSenderResolver(sender OutboxSender) OutboxSenderResolver {
	return OutboxSenderResolverFunc(func(channel string) (OutboxSender, bool) {
		if channel == "local" {
			return sender, true
		}
		return nil, false
	})
}

func startOutboxWorker(t *testing.T, manager *OutboxManager, sender OutboxSender) {
	t.Helper()
	worker, err := NewOutboxWorker(OutboxWorkerOptions{
		Manager:       manager,
		Senders:       testSenderResolver(sender),
		Owner:         "worker-test",
		PollInterval:  5 * time.Millisecond,
		RenewInterval: 100 * time.Millisecond,
		SendTimeout:   2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewOutboxWorker: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("outbox worker did not stop")
		}
	})
}

func waitOutboxStatus(t *testing.T, manager *OutboxManager, id, status string) model.GatewayOutbox {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		row, err := manager.Get(context.Background(), id)
		if err == nil && row.Status == status {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("outbox %s did not reach %q (last status %q, err %v)", id, status, row.Status, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestOutboxManagerEnqueueIsIdempotent(t *testing.T) {
	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	envelope := testQueuedEnvelope(t, "dedupe-outbound")
	first, duplicate, err := manager.EnqueueEnvelope(context.Background(), envelope)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if duplicate || first.Status != model.GatewayOutboxPending {
		t.Fatalf("first = %+v duplicate = %v", first, duplicate)
	}
	second, duplicate, err := manager.EnqueueEnvelope(context.Background(), envelope)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !duplicate || second.ID != first.ID {
		t.Fatalf("replay = %+v duplicate = %v, want %s", second, duplicate, first.ID)
	}
	depth, err := manager.Depth(context.Background())
	if err != nil || depth != 1 {
		t.Fatalf("depth = %d err = %v, want 1", depth, err)
	}
	if id, err := manager.Enqueue(context.Background(), envelope); err != nil || id != first.ID {
		t.Fatalf("OutboundDelivery.Enqueue = %q err=%v, want %s", id, err, first.ID)
	}

	// Inbound envelopes and nil stores are rejected.
	if _, _, err := manager.EnqueueEnvelope(context.Background(), testInboxEnvelope(t)); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("inbound enqueue error = %v, want invalid envelope", err)
	}
	if _, err := NewOutboxManager(OutboxManagerOptions{}); err == nil {
		t.Fatal("manager without a store should fail")
	}
}

func TestOutboxRetryDelayBounds(t *testing.T) {
	manager, err := NewOutboxManager(OutboxManagerOptions{Store: newFakeOutboxStore()})
	if err != nil {
		t.Fatalf("NewOutboxManager: %v", err)
	}
	tests := []struct {
		attempts   int
		retryAfter time.Duration
		want       time.Duration
	}{
		{1, 0, time.Second},
		{2, 0, 2 * time.Second},
		{4, 0, 8 * time.Second},
		{20, 0, 5 * time.Minute},
		{1, 30 * time.Second, 30 * time.Second},
		{1, 20 * time.Minute, 15 * time.Minute},
	}
	for _, test := range tests {
		if got := manager.RetryDelay(test.attempts, test.retryAfter); got != test.want {
			t.Errorf("RetryDelay(%d, %s) = %s, want %s",
				test.attempts, test.retryAfter, got, test.want)
		}
	}
}

func TestOutboxWorkerSendsAndRecordsReceipt(t *testing.T) {
	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	sender := &fakeOutboxSender{fn: func(context.Context, Envelope) (Receipt, error) {
		return Receipt{MessageIDs: []string{"m1", "m2"}}, nil
	}}
	startOutboxWorker(t, manager, sender)

	row, _, err := manager.EnqueueEnvelope(context.Background(), testQueuedEnvelope(t, "outbound-1"))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	sent := waitOutboxStatus(t, manager, row.ID, model.GatewayOutboxSent)
	if sender.sendCount() != 1 {
		t.Fatalf("sends = %d, want 1", sender.sendCount())
	}
	if sent.SentAt.IsZero() || string(sent.Receipt) != `{"message_ids":["m1","m2"]}` {
		t.Fatalf("sent = %+v", sent)
	}
	counts, err := manager.Counts(context.Background())
	if err != nil || counts[model.GatewayOutboxSent] != 1 {
		t.Fatalf("counts = %v err = %v", counts, err)
	}
}

func TestOutboxWorkerRetriesAndDeadLetters(t *testing.T) {
	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	sender := &fakeOutboxSender{fn: func(context.Context, Envelope) (Receipt, error) {
		return Receipt{}, NewChannelError(ChannelErrorRetryable, "network down", nil)
	}}
	startOutboxWorker(t, manager, sender)

	row, _, err := manager.EnqueueEnvelope(context.Background(), testQueuedEnvelope(t, "outbound-dead"))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	dead := waitOutboxStatus(t, manager, row.ID, model.GatewayOutboxDead)
	if dead.Attempts != 2 || sender.sendCount() != 2 {
		t.Fatalf("dead = %+v sends = %d, want attempts/sends 2", dead, sender.sendCount())
	}
	if dead.ErrorCode != "max_attempts" {
		t.Fatalf("error code = %q, want max_attempts", dead.ErrorCode)
	}
	var sawRetry bool
	for _, transition := range store.transitionLog() {
		if transition.To == model.GatewayOutboxRetryWait {
			sawRetry = true
			if transition.ErrorCode != "retryable" {
				t.Fatalf("retry code = %q", transition.ErrorCode)
			}
		}
	}
	if !sawRetry {
		t.Fatal("retry_wait transition was never recorded")
	}
}

func TestOutboxWorkerRateLimitHonorsRetryAfter(t *testing.T) {
	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	var calls atomic.Int32
	sender := &fakeOutboxSender{fn: func(context.Context, Envelope) (Receipt, error) {
		if calls.Add(1) == 1 {
			return Receipt{}, &ChannelError{
				Kind:            ChannelErrorRateLimited,
				Message:         "slow down",
				RetryAfterDelay: 120 * time.Millisecond,
			}
		}
		return Receipt{MessageIDs: []string{"m2"}}, nil
	}}
	startOutboxWorker(t, manager, sender)

	row, _, err := manager.EnqueueEnvelope(context.Background(), testQueuedEnvelope(t, "outbound-rate"))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	sent := waitOutboxStatus(t, manager, row.ID, model.GatewayOutboxSent)
	if sent.Attempts != 2 || sender.sendCount() != 2 {
		t.Fatalf("sent = %+v sends = %d, want attempts/sends 2", sent, sender.sendCount())
	}
	var retry model.GatewayOutboxTransition
	for _, transition := range store.transitionLog() {
		if transition.To == model.GatewayOutboxRetryWait {
			retry = transition
		}
	}
	if retry.ErrorCode != "rate_limited" {
		t.Fatalf("retry = %+v, want rate_limited", retry)
	}
	if retry.NextAttemptAt.Before(row.CreatedAt.Add(100 * time.Millisecond)) {
		t.Fatalf("retry scheduled at %s, before Retry-After from %s",
			retry.NextAttemptAt, row.CreatedAt)
	}
}

func TestOutboxWorkerPermanentFailureAndUnknown(t *testing.T) {
	t.Run("permanent", func(t *testing.T) {
		store := newFakeOutboxStore()
		manager := testOutboxManager(t, store)
		sender := &fakeOutboxSender{fn: func(context.Context, Envelope) (Receipt, error) {
			return Receipt{}, NewChannelError(ChannelErrorPermanent, "chat was deleted", nil)
		}}
		startOutboxWorker(t, manager, sender)
		row, _, err := manager.EnqueueEnvelope(context.Background(), testQueuedEnvelope(t, "outbound-permanent"))
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		failed := waitOutboxStatus(t, manager, row.ID, model.GatewayOutboxFailed)
		if failed.ErrorCode != "permanent" || sender.sendCount() != 1 {
			t.Fatalf("failed = %+v sends = %d", failed, sender.sendCount())
		}
	})

	t.Run("unknown", func(t *testing.T) {
		store := newFakeOutboxStore()
		manager := testOutboxManager(t, store)
		sender := &fakeOutboxSender{fn: func(context.Context, Envelope) (Receipt, error) {
			return Receipt{}, NewChannelError(ChannelErrorUnknown, "connection reset after write", nil)
		}}
		startOutboxWorker(t, manager, sender)
		row, _, err := manager.EnqueueEnvelope(context.Background(), testQueuedEnvelope(t, "outbound-unknown"))
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		unknown := waitOutboxStatus(t, manager, row.ID, model.GatewayOutboxUnknown)
		if sender.sendCount() != 1 {
			t.Fatalf("sends = %d, want 1 (unknown is never retried automatically)", sender.sendCount())
		}
		resolved, err := manager.ResolveUnknown(context.Background(), unknown.ID,
			model.GatewayOutboxSent, Receipt{MessageIDs: []string{"m7"}}, "")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if resolved.Status != model.GatewayOutboxSent ||
			string(resolved.Receipt) != `{"message_ids":["m7"]}` {
			t.Fatalf("resolved = %+v", resolved)
		}
		if _, err := manager.ResolveUnknown(context.Background(), unknown.ID,
			model.GatewayOutboxPending, Receipt{}, ""); !IsCode(err, ErrorCodeInvalidTransition) {
			t.Fatalf("resolve to pending error = %v, want invalid transition", err)
		}
	})
}

func TestOutboxWorkerChannelUnavailableDegrades(t *testing.T) {
	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	sender := &fakeOutboxSender{}
	sender.setHealth(Health{Status: HealthUnavailable, Detail: "telegram is offline",
		RetryAfter: 20 * time.Millisecond})
	startOutboxWorker(t, manager, sender)

	row, _, err := manager.EnqueueEnvelope(context.Background(), testQueuedEnvelope(t, "outbound-offline"))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	waiting := waitOutboxStatus(t, manager, row.ID, model.GatewayOutboxRetryWait)
	if waiting.ErrorCode != "channel_unavailable" {
		t.Fatalf("waiting = %+v", waiting)
	}
	if sender.sendCount() != 0 {
		t.Fatalf("sends = %d, want 0 while the channel is unavailable", sender.sendCount())
	}
	sender.setHealth(Health{Status: HealthHealthy})
	sent := waitOutboxStatus(t, manager, row.ID, model.GatewayOutboxSent)
	if sent.Attempts != 2 || sender.sendCount() != 1 {
		t.Fatalf("sent = %+v sends = %d", sent, sender.sendCount())
	}
}

func TestOutboxWorkerShutdownMarksUnknown(t *testing.T) {
	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	started := make(chan struct{}, 1)
	sender := &fakeOutboxSender{
		started: started,
		fn: func(ctx context.Context, _ Envelope) (Receipt, error) {
			<-ctx.Done()
			return Receipt{}, ctx.Err()
		},
	}
	worker, err := NewOutboxWorker(OutboxWorkerOptions{
		Manager:       manager,
		Senders:       testSenderResolver(sender),
		Owner:         "worker-test",
		PollInterval:  5 * time.Millisecond,
		RenewInterval: 100 * time.Millisecond,
		SendTimeout:   10 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewOutboxWorker: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("outbox worker did not stop")
		}
	}()

	row, _, err := manager.EnqueueEnvelope(context.Background(), testQueuedEnvelope(t, "outbound-shutdown"))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("sender was never called")
	}
	cancel()
	unknown := waitOutboxStatus(t, manager, row.ID, model.GatewayOutboxUnknown)
	if unknown.ErrorCode != "worker_stopped" {
		t.Fatalf("unknown = %+v, want worker_stopped", unknown)
	}
}

func TestOutboxWorkerDuplicateEnqueueSendsOnce(t *testing.T) {
	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	sender := &fakeOutboxSender{}
	startOutboxWorker(t, manager, sender)
	envelope := testQueuedEnvelope(t, "outbound-duplicate")
	first, _, err := manager.EnqueueEnvelope(context.Background(), envelope)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if _, _, err := manager.EnqueueEnvelope(context.Background(), envelope); err != nil {
		t.Fatalf("replay: %v", err)
	}
	waitOutboxStatus(t, manager, first.ID, model.GatewayOutboxSent)
	time.Sleep(50 * time.Millisecond)
	if sender.sendCount() != 1 {
		t.Fatalf("sends = %d, want 1 for one logical message", sender.sendCount())
	}
}

func TestOutboxWorkerRejectsCorruptPayload(t *testing.T) {
	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	sender := &fakeOutboxSender{}
	startOutboxWorker(t, manager, sender)

	now := time.Now().UTC().Truncate(time.Second)
	record := model.GatewayOutbox{
		ID:             testGatewayRecordID("gwo_", 'a'),
		IdempotencyKey: "corrupt-payload",
		EventID:        testGatewayRecordID("gwe_", 'a'),
		Channel:        "local",
		PeerID:         "default",
		BindingID:      testGatewayRecordID("gwb_", 'a'),
		SessionKey:     "local:cli:default",
		Payload:        []byte(`{"unexpected":true}`),
		Status:         model.GatewayOutboxPending,
		MaxAttempts:    8,
		Receipt:        []byte("{}"),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if _, _, err := store.CreateGatewayOutbox(context.Background(), record, 0); err != nil {
		t.Fatalf("seed corrupt row: %v", err)
	}
	failed := waitOutboxStatus(t, manager, record.ID, model.GatewayOutboxFailed)
	if failed.ErrorCode != "invalid_payload" || sender.sendCount() != 0 {
		t.Fatalf("failed = %+v sends = %d", failed, sender.sendCount())
	}
}

func testGatewayRecordID(prefix string, fill byte) string {
	id := prefix
	for i := 0; i < 32; i++ {
		id += string(fill)
	}
	return id
}
