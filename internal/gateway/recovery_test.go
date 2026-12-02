package gateway

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

var testRecoveryNow = time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)

type fakeRecoveryStore struct {
	mu sync.Mutex

	calls []string

	inboxRecovery     model.GatewayInboxRecovery
	outboxRecovery    model.GatewayOutboxRecovery
	inboxRecoveryErr  error
	outboxRecoveryErr error

	inboxLeasesExpired  int64
	outboxLeasesExpired int64
	inboxLeaseErr       error
	outboxLeaseErr      error

	unknownInbox  []model.GatewayInbox
	unknownOutbox []model.GatewayOutbox
	inboxListErr  error
	outboxListErr error

	inboxPruned  int64
	outboxPruned int64
	eventsPruned int64
	pruneErr     error

	pruneInboxArgs  []time.Time
	pruneOutboxArgs []time.Time
	pruneEventArgs  struct {
		before  time.Time
		maxRows int
	}
}

func (f *fakeRecoveryStore) record(name string) {
	f.calls = append(f.calls, name)
}

func (f *fakeRecoveryStore) RecoverGatewayInbox(context.Context, time.Time, time.Duration) (model.GatewayInboxRecovery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("recover_inbox")
	return f.inboxRecovery, f.inboxRecoveryErr
}

func (f *fakeRecoveryStore) RecoverGatewayOutbox(context.Context, time.Time) (model.GatewayOutboxRecovery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("recover_outbox")
	return f.outboxRecovery, f.outboxRecoveryErr
}

func (f *fakeRecoveryStore) ExpireGatewayInboxLeases(context.Context, time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("expire_inbox")
	return f.inboxLeasesExpired, f.inboxLeaseErr
}

func (f *fakeRecoveryStore) ExpireGatewayOutboxLeases(context.Context, time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("expire_outbox")
	return f.outboxLeasesExpired, f.outboxLeaseErr
}

func (f *fakeRecoveryStore) GatewayInboxUnknown(context.Context, int) ([]model.GatewayInbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("list_inbox_unknown")
	return f.unknownInbox, f.inboxListErr
}

func (f *fakeRecoveryStore) GatewayOutboxUnknown(context.Context, int) ([]model.GatewayOutbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("list_outbox_unknown")
	return f.unknownOutbox, f.outboxListErr
}

func (f *fakeRecoveryStore) PruneGatewayInbox(_ context.Context, terminalBefore, unknownBefore time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("prune_inbox")
	f.pruneInboxArgs = []time.Time{terminalBefore, unknownBefore}
	return f.inboxPruned, f.pruneErr
}

func (f *fakeRecoveryStore) PruneGatewayOutbox(_ context.Context, sentBefore, terminalBefore time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("prune_outbox")
	f.pruneOutboxArgs = []time.Time{sentBefore, terminalBefore}
	return f.outboxPruned, f.pruneErr
}

func (f *fakeRecoveryStore) PruneGatewayEvents(_ context.Context, before time.Time, maxRows int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("prune_events")
	f.pruneEventArgs.before = before
	f.pruneEventArgs.maxRows = maxRows
	return f.eventsPruned, f.pruneErr
}

func (f *fakeRecoveryStore) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

type fakeInboxTransitioner struct {
	mu      sync.Mutex
	calls   []model.GatewayInboxTransition
	ids     []string
	errByID map[string]error
}

func (f *fakeInboxTransitioner) Transition(_ context.Context, id, from, to, owner, code, summary string) (model.GatewayInbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errByID[id]; err != nil {
		return model.GatewayInbox{}, err
	}
	f.calls = append(f.calls, model.GatewayInboxTransition{
		From: from, To: to, LeaseOwner: owner, ErrorCode: code, ErrorSummary: summary,
	})
	f.ids = append(f.ids, id)
	return model.GatewayInbox{ID: id, Status: to}, nil
}

type fakeInboxReconciler struct {
	decisions map[string]InboxReconciliation
	errByID   map[string]error
	calls     int
}

func (f *fakeInboxReconciler) ReconcileUnknownInbox(_ context.Context, item model.GatewayInbox) (InboxReconciliation, error) {
	f.calls++
	if err := f.errByID[item.ID]; err != nil {
		return InboxReconciliation{}, err
	}
	return f.decisions[item.ID], nil
}

type fakeOutboxReplayer struct {
	mu      sync.Mutex
	calls   []string
	err     error
	created bool
}

func (f *fakeOutboxReplayer) ReplayUnknown(_ context.Context, id string) (model.GatewayOutbox, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, id)
	if f.err != nil {
		return model.GatewayOutbox{}, false, f.err
	}
	return model.GatewayOutbox{ID: "gwo_0123456789abcdef0123456789abcdef"}, f.created, nil
}

func TestRecoveryStartupOrderAndCounts(t *testing.T) {
	store := &fakeRecoveryStore{
		inboxRecovery:       model.GatewayInboxRecovery{Unknown: 2, Expired: 3},
		outboxRecovery:      model.GatewayOutboxRecovery{Unknown: 4},
		inboxLeasesExpired:  5,
		outboxLeasesExpired: 6,
		inboxPruned:         7,
		outboxPruned:        8,
		eventsPruned:        9,
	}
	coordinator := newTestRecoveryCoordinator(t, RecoveryOptions{
		Store: store,
		Now:   func() time.Time { return testRecoveryNow },
	})
	report, err := coordinator.Startup(context.Background())
	if err != nil {
		t.Fatalf("Startup: %v", err)
	}
	wantCalls := []string{
		"recover_inbox", "recover_outbox", "expire_inbox", "expire_outbox",
		"list_inbox_unknown", "list_outbox_unknown",
		"prune_inbox", "prune_outbox", "prune_events",
	}
	if got := store.callList(); !slices.Equal(got, wantCalls) {
		t.Fatalf("call order = %v, want %v", got, wantCalls)
	}
	if report.InboxUnknown != 2 || report.InboxExpired != 3 || report.OutboxUnknown != 4 ||
		report.InboxLeasesExpired != 5 || report.OutboxLeasesExpired != 6 ||
		report.InboxPruned != 7 || report.OutboxPruned != 8 || report.EventsPruned != 9 {
		t.Fatalf("unexpected report: %+v", report)
	}
	defaults := DefaultRetentionPolicy()
	wantInboxArgs := []time.Time{
		testRecoveryNow.Add(-defaults.InboxTerminal),
		testRecoveryNow.Add(-defaults.InboxUnknown),
	}
	if !slices.Equal(store.pruneInboxArgs, wantInboxArgs) {
		t.Fatalf("inbox prune args = %v, want %v", store.pruneInboxArgs, wantInboxArgs)
	}
	wantOutboxArgs := []time.Time{
		testRecoveryNow.Add(-defaults.OutboxSent),
		testRecoveryNow.Add(-defaults.OutboxTerminal),
	}
	if !slices.Equal(store.pruneOutboxArgs, wantOutboxArgs) {
		t.Fatalf("outbox prune args = %v, want %v", store.pruneOutboxArgs, wantOutboxArgs)
	}
	if store.pruneEventArgs.maxRows != defaults.EventMaxRows ||
		!store.pruneEventArgs.before.Equal(testRecoveryNow.Add(-defaults.EventAge)) {
		t.Fatalf("event prune args = %+v", store.pruneEventArgs)
	}
}

func TestRecoveryStartupAbortsWhenReclassificationFails(t *testing.T) {
	store := &fakeRecoveryStore{inboxRecoveryErr: errors.New("disk is offline")}
	coordinator := newTestRecoveryCoordinator(t, RecoveryOptions{Store: store})
	if _, err := coordinator.Startup(context.Background()); err == nil {
		t.Fatal("Startup succeeded despite inbox recovery failure")
	}
	if got := store.callList(); !slices.Equal(got, []string{"recover_inbox"}) {
		t.Fatalf("calls after failed recovery = %v", got)
	}
}

func TestRecoveryStartupLogsButDoesNotAbortOnPruneFailure(t *testing.T) {
	store := &fakeRecoveryStore{pruneErr: errors.New("locked")}
	coordinator := newTestRecoveryCoordinator(t, RecoveryOptions{Store: store})
	report, err := coordinator.Startup(context.Background())
	if err != nil {
		t.Fatalf("Startup returned error for prune failure: %v", err)
	}
	if report.Errors != 3 {
		t.Fatalf("Errors = %d, want 3", report.Errors)
	}
}

func TestRecoveryReconcilesUnknownInbox(t *testing.T) {
	items := []model.GatewayInbox{
		{ID: "gwi_0123456789abcdef0123456789abcdef", Kind: string(KindSubagentEvent), Status: model.GatewayInboxUnknown},
		{ID: "gwi_1123456789abcdef0123456789abcdef", Kind: string(KindSubagentEvent), Status: model.GatewayInboxUnknown},
		{ID: "gwi_2123456789abcdef0123456789abcdef", Kind: string(KindMessage), Status: model.GatewayInboxUnknown},
		{ID: "gwi_3123456789abcdef0123456789abcdef", Kind: string(KindMessage), Status: model.GatewayInboxUnknown},
		{ID: "gwi_4123456789abcdef0123456789abcdef", Kind: string(KindMessage), Status: model.GatewayInboxUnknown},
	}
	transitioner := &fakeInboxTransitioner{errByID: map[string]error{
		items[3].ID: NewError(ErrorCodeInvalidTransition, "test", "changed"),
	}}
	reconciler := &fakeInboxReconciler{
		decisions: map[string]InboxReconciliation{
			items[0].ID: {Resolved: true, Status: model.GatewayInboxCompleted, Code: "reconciled_delivered"},
			items[1].ID: {Resolved: false},
			items[2].ID: {Resolved: true, Status: model.GatewayInboxRunning},
			items[3].ID: {Resolved: true, Status: model.GatewayInboxCompleted},
		},
		errByID: map[string]error{items[4].ID: errors.New("lookup failed")},
	}
	store := &fakeRecoveryStore{unknownInbox: items}
	coordinator := newTestRecoveryCoordinator(t, RecoveryOptions{
		Store:           store,
		Inbox:           transitioner,
		InboxReconciler: reconciler,
	})
	report, err := coordinator.Reap(context.Background())
	if err != nil {
		t.Fatalf("Reap: %v", err)
	}
	if reconciler.calls != len(items) {
		t.Fatalf("reconciler calls = %d, want %d", reconciler.calls, len(items))
	}
	if len(transitioner.ids) != 1 || transitioner.ids[0] != items[0].ID {
		t.Fatalf("transitions = %v, want only %s", transitioner.ids, items[0].ID)
	}
	if got := transitioner.calls[0]; got.From != model.GatewayInboxUnknown ||
		got.To != model.GatewayInboxCompleted || got.ErrorCode != "reconciled_delivered" {
		t.Fatalf("unexpected transition: %+v", got)
	}
	if report.InboxReconciled != 1 || report.InboxManual != 2 || report.Errors != 2 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestRecoveryReplaysOnlyUnknownMessages(t *testing.T) {
	message := storedTestOutbox(t, "gwo_0123456789abcdef0123456789abcdef", KindMessage, "local:cli:turn-1")
	jobEvent := storedTestOutbox(t, "gwo_1123456789abcdef0123456789abcdef", KindJobEvent, "cron:job:run:delivery")
	replayRow := storedTestOutbox(t, "gwo_2123456789abcdef0123456789abcdef", KindMessage, "replay_abc")
	corrupt := model.GatewayOutbox{
		ID:             "gwo_3123456789abcdef0123456789abcdef",
		IdempotencyKey: "local:cli:turn-4",
		Payload:        []byte(`{"broken":`),
	}
	replayer := &fakeOutboxReplayer{created: true}
	store := &fakeRecoveryStore{
		unknownOutbox: []model.GatewayOutbox{message, jobEvent, replayRow, corrupt},
	}
	coordinator := newTestRecoveryCoordinator(t, RecoveryOptions{
		Store:          store,
		OutboxReplayer: replayer,
	})
	report, err := coordinator.Reap(context.Background())
	if err != nil {
		t.Fatalf("Reap: %v", err)
	}
	if !slices.Equal(replayer.calls, []string{message.ID}) {
		t.Fatalf("replay calls = %v, want only the message row", replayer.calls)
	}
	if report.OutboxReplayed != 1 || report.OutboxManual != 3 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestRecoveryTreatsAlreadyReplayedOutboxAsManual(t *testing.T) {
	message := storedTestOutbox(t, "gwo_0123456789abcdef0123456789abcdef", KindMessage, "local:cli:turn-1")
	replayer := &fakeOutboxReplayer{created: false}
	store := &fakeRecoveryStore{unknownOutbox: []model.GatewayOutbox{message}}
	coordinator := newTestRecoveryCoordinator(t, RecoveryOptions{
		Store:          store,
		OutboxReplayer: replayer,
	})
	report, err := coordinator.Reap(context.Background())
	if err != nil {
		t.Fatalf("Reap: %v", err)
	}
	if len(replayer.calls) != 1 {
		t.Fatalf("replay calls = %v", replayer.calls)
	}
	if report.OutboxReplayed != 0 || report.OutboxManual != 1 || report.Errors != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestRecoveryReapDoesNotReclassify(t *testing.T) {
	store := &fakeRecoveryStore{}
	coordinator := newTestRecoveryCoordinator(t, RecoveryOptions{Store: store})
	if _, err := coordinator.Reap(context.Background()); err != nil {
		t.Fatalf("Reap: %v", err)
	}
	got := store.callList()
	for _, call := range got {
		if strings.HasPrefix(call, "recover_") || strings.HasPrefix(call, "prune_") {
			t.Fatalf("Reap invoked %q: %v", call, got)
		}
	}
}

func TestRecoveryPruneHonorsCustomRetention(t *testing.T) {
	store := &fakeRecoveryStore{}
	coordinator := newTestRecoveryCoordinator(t, RecoveryOptions{
		Store: store,
		Now:   func() time.Time { return testRecoveryNow },
		Retention: RetentionPolicy{
			InboxTerminal:  time.Hour,
			InboxUnknown:   2 * time.Hour,
			OutboxSent:     3 * time.Hour,
			OutboxTerminal: 4 * time.Hour,
			EventAge:       5 * time.Hour,
			EventMaxRows:   123,
		},
	})
	if _, err := coordinator.Prune(context.Background()); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if want := []time.Time{testRecoveryNow.Add(-time.Hour), testRecoveryNow.Add(-2 * time.Hour)}; !slices.Equal(store.pruneInboxArgs, want) {
		t.Fatalf("inbox prune args = %v, want %v", store.pruneInboxArgs, want)
	}
	if want := []time.Time{testRecoveryNow.Add(-3 * time.Hour), testRecoveryNow.Add(-4 * time.Hour)}; !slices.Equal(store.pruneOutboxArgs, want) {
		t.Fatalf("outbox prune args = %v, want %v", store.pruneOutboxArgs, want)
	}
	if store.pruneEventArgs.maxRows != 123 ||
		!store.pruneEventArgs.before.Equal(testRecoveryNow.Add(-5*time.Hour)) {
		t.Fatalf("event prune args = %+v", store.pruneEventArgs)
	}
}

func TestNewRecoveryCoordinatorValidatesOptions(t *testing.T) {
	if _, err := NewRecoveryCoordinator(RecoveryOptions{}); err == nil {
		t.Fatal("nil store accepted")
	}
	store := &fakeRecoveryStore{}
	cases := []RecoveryOptions{
		{Store: store, QueueTimeout: -time.Second},
		{Store: store, UnknownLimit: -1},
		{Store: store, Retention: RetentionPolicy{InboxTerminal: -time.Second}},
		{Store: store, Retention: RetentionPolicy{EventMaxRows: -1}},
	}
	for i, options := range cases {
		if _, err := NewRecoveryCoordinator(options); err == nil {
			t.Fatalf("case %d: invalid options accepted", i)
		}
	}
	coordinator, err := NewRecoveryCoordinator(RecoveryOptions{Store: store, UnknownLimit: 99})
	if err != nil {
		t.Fatalf("NewRecoveryCoordinator: %v", err)
	}
	if coordinator.queueTimeout != InboxDefaultQueueTimeout ||
		coordinator.unknownLimit != 99 ||
		coordinator.retention != DefaultRetentionPolicy() {
		t.Fatalf("defaults not applied: %+v", coordinator)
	}
}

func newTestRecoveryCoordinator(t *testing.T, options RecoveryOptions) *RecoveryCoordinator {
	t.Helper()
	coordinator, err := NewRecoveryCoordinator(options)
	if err != nil {
		t.Fatalf("NewRecoveryCoordinator: %v", err)
	}
	return coordinator
}

// storedTestOutbox builds a persisted outbox row carrying a valid envelope of
// the requested kind. Non-message kinds are internal-origin envelopes without a
// user binding.
func storedTestOutbox(t *testing.T, id string, kind EnvelopeKind, key string) model.GatewayOutbox {
	t.Helper()
	envelope := testInboxEnvelope(t)
	envelope.Kind = kind
	if kind != KindMessage {
		envelope.Direction = DirectionInternal
		envelope.Origin.Channel = "cron"
		envelope.Origin.ChannelKind = ChannelInternal
		envelope.Target.BindingID = ""
	} else {
		envelope.Direction = DirectionOutbound
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("envelope is invalid: %v", err)
	}
	raw, err := model.MarshalStable(envelope)
	if err != nil {
		t.Fatalf("MarshalStable: %v", err)
	}
	return model.GatewayOutbox{
		ID:             id,
		IdempotencyKey: key,
		Payload:        raw,
		Status:         model.GatewayOutboxUnknown,
	}
}
