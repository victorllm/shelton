package gateway

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
)

type recordingSubagentSink struct {
	mu        sync.Mutex
	calls     int
	batchIDs  []string
	texts     []string
	delivered bool
	errs      []error
}

func (s *recordingSubagentSink) DeliverSubagentNotice(_ context.Context, notice SubagentNotice) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.batchIDs = append(s.batchIDs, notice.BatchID)
	s.texts = append(s.texts, notice.Text)
	if len(s.errs) >= s.calls {
		if err := s.errs[s.calls-1]; err != nil {
			return false, err
		}
	}
	return s.delivered, nil
}

func (s *recordingSubagentSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func subagentSystemPrincipal() Principal {
	return Principal{
		ID:         "gwp_0123456789abcdef0123456789abcdef",
		Kind:       PrincipalSystem,
		Channel:    "subagent",
		ExternalID: "subagent",
		Trust:      TrustService,
		Scopes:     []string{},
		Status:     PrincipalActive,
	}
}

func subagentParentBinding(principalID, parentKey string) Binding {
	return Binding{
		ID:           "gwb_0123456789abcdef0123456789abcdef",
		Channel:      "subagent",
		PeerID:       parentKey,
		PrincipalID:  principalID,
		SessionKey:   parentKey,
		AgentProfile: "default",
		Mode:         BindingIsolated,
		Status:       BindingActive,
	}
}

type subagentOriginFixture struct {
	router     *SubagentOriginRouter
	inbox      *InboxManager
	inboxStore *fakeInboxStore
	outbox     *fakeOutboxStore
	principals *recordingPrincipalResolver
	bindings   *recordingBindingResolver
	sink       *recordingSubagentSink
}

func newSubagentOriginFixture(t *testing.T) *subagentOriginFixture {
	t.Helper()
	principal := subagentSystemPrincipal()
	principals := &recordingPrincipalResolver{principal: principal}
	bindings := &recordingBindingResolver{
		binding: subagentParentBinding(principal.ID, "local:cli:default"),
	}
	inboxStore := newFakeInboxStore()
	inbox := newTestInboxManager(t, inboxStore, InboxManagerOptions{})
	outboxStore := newFakeOutboxStore()
	outbox, err := NewOutboxManager(OutboxManagerOptions{Store: outboxStore})
	if err != nil {
		t.Fatalf("NewOutboxManager: %v", err)
	}
	sink := &recordingSubagentSink{delivered: true}
	router, err := NewSubagentOriginRouter(SubagentOriginRouterOptions{
		Channel:    "subagent",
		ExternalID: "subagent",
		Principals: principals,
		Bindings:   bindings,
		Inbox:      inbox,
		Outbox:     outbox,
		Sink:       sink,
		Now: func() time.Time {
			return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
		},
	})
	if err != nil {
		t.Fatalf("NewSubagentOriginRouter: %v", err)
	}
	return &subagentOriginFixture{
		router:     router,
		inbox:      inbox,
		inboxStore: inboxStore,
		outbox:     outboxStore,
		principals: principals,
		bindings:   bindings,
		sink:       sink,
	}
}

func subagentTestNotice() SubagentNotice {
	return SubagentNotice{
		BatchID:          "batch-1",
		ParentSessionID:  "sess_parent",
		ParentSessionKey: "local:cli:default",
		CompletedAt:      time.Date(2026, 12, 2, 11, 59, 58, 500_000_000, time.UTC),
		Text:             "[subagent completion] batch batch-1 finished: 1 done, 0 failed, 0 cancelled, 0 unknown",
	}
}

func TestSubagentOriginDeliversNoticeThroughInbox(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)

	delivered, err := fixture.router.DeliverNotice(context.Background(), subagentTestNotice())
	if err != nil {
		t.Fatalf("DeliverNotice: %v", err)
	}
	if !delivered {
		t.Fatal("DeliverNotice delivered = false")
	}
	if fixture.principals.calls != 1 {
		t.Fatalf("principal calls = %d", fixture.principals.calls)
	}
	if fixture.principals.claims.AuthKind != AuthInternal ||
		fixture.principals.claims.Channel != "subagent" ||
		fixture.principals.claims.ExternalID != "subagent" {
		t.Fatalf("claims = %+v", fixture.principals.claims)
	}
	if fixture.principals.origin.ChannelKind != ChannelInternal ||
		fixture.principals.origin.Channel != "subagent" ||
		fixture.principals.origin.Peer != "local:cli:default" ||
		fixture.principals.origin.PlatformMessageID != "batch-1" {
		t.Fatalf("origin = %+v", fixture.principals.origin)
	}
	if !fixture.principals.origin.ReceivedAt.Equal(
		time.Date(2026, 12, 2, 11, 59, 58, 0, time.UTC)) {
		t.Fatalf("received_at = %v, want truncated UTC second", fixture.principals.origin.ReceivedAt)
	}
	if fixture.sink.count() != 1 {
		t.Fatalf("sink calls = %d", fixture.sink.count())
	}
	if fixture.sink.texts[0] != subagentTestNotice().Text {
		t.Fatalf("sink text = %q", fixture.sink.texts[0])
	}

	fixture.inboxStore.mu.Lock()
	defer fixture.inboxStore.mu.Unlock()
	if len(fixture.inboxStore.rows) != 1 {
		t.Fatalf("inbox rows = %d, want 1", len(fixture.inboxStore.rows))
	}
	for _, row := range fixture.inboxStore.rows {
		if row.Status != model.GatewayInboxCompleted {
			t.Fatalf("inbox status = %s, want completed", row.Status)
		}
		if row.Kind != string(KindSubagentEvent) {
			t.Fatalf("inbox kind = %q", row.Kind)
		}
		if row.Priority != InboxPriorityBulk {
			t.Fatalf("inbox priority = %d, want %d", row.Priority, InboxPriorityBulk)
		}
		if row.SessionKey != "local:cli:default" ||
			row.BindingID != "gwb_0123456789abcdef0123456789abcdef" {
			t.Fatalf("inbox routing = %+v", row)
		}
	}
}

func TestSubagentOriginReplayDoesNotDuplicate(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)

	for i := 0; i < 2; i++ {
		delivered, err := fixture.router.DeliverNotice(context.Background(), subagentTestNotice())
		if err != nil {
			t.Fatalf("DeliverNotice #%d: %v", i+1, err)
		}
		if i == 0 && !delivered {
			t.Fatal("first delivery = false")
		}
		if i == 1 && delivered {
			t.Fatal("replay reported a fresh delivery")
		}
	}
	if fixture.sink.count() != 1 {
		t.Fatalf("sink calls = %d, want 1", fixture.sink.count())
	}
	fixture.inboxStore.mu.Lock()
	defer fixture.inboxStore.mu.Unlock()
	if len(fixture.inboxStore.rows) != 1 {
		t.Fatalf("inbox rows = %d, want 1", len(fixture.inboxStore.rows))
	}
}

func TestSubagentOriginSinkFailureBecomesUnknownAndRetries(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)
	fixture.sink.errs = []error{
		context.DeadlineExceeded, nil,
	}

	if _, err := fixture.router.DeliverNotice(context.Background(), subagentTestNotice()); err == nil {
		t.Fatal("first DeliverNotice succeeded, want error")
	}
	fixture.inboxStore.mu.Lock()
	if len(fixture.inboxStore.rows) != 1 {
		fixture.inboxStore.mu.Unlock()
		t.Fatalf("inbox rows = %d, want 1", len(fixture.inboxStore.rows))
	}
	var rowID string
	for id, row := range fixture.inboxStore.rows {
		rowID = id
		if row.Status != model.GatewayInboxUnknown {
			fixture.inboxStore.mu.Unlock()
			t.Fatalf("inbox status = %s, want unknown", row.Status)
		}
		if row.ErrorCode != "sink_error" {
			fixture.inboxStore.mu.Unlock()
			t.Fatalf("last error code = %q", row.ErrorCode)
		}
	}
	fixture.inboxStore.mu.Unlock()

	delivered, err := fixture.router.DeliverNotice(context.Background(), subagentTestNotice())
	if err != nil {
		t.Fatalf("retry DeliverNotice: %v", err)
	}
	if !delivered {
		t.Fatal("retry delivered = false")
	}
	if fixture.sink.count() != 2 {
		t.Fatalf("sink calls = %d, want 2", fixture.sink.count())
	}
	fixture.inboxStore.mu.Lock()
	defer fixture.inboxStore.mu.Unlock()
	row := fixture.inboxStore.rows[rowID]
	if row.Status != "completed" {
		t.Fatalf("inbox status = %s, want completed", row.Status)
	}
}

func TestSubagentOriginDeliversCrashLeftUnknownRow(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)

	_, item, err := fixture.router.enqueueNotice(context.Background(),
		subagentTestNotice(), "test.seed")
	if err != nil {
		t.Fatalf("enqueueNotice: %v", err)
	}
	item, err = fixture.router.advanceToRunning(context.Background(), item, "test.seed")
	if err != nil {
		t.Fatalf("advance to running: %v", err)
	}
	if _, err := fixture.inbox.Transition(context.Background(), item.ID,
		model.GatewayInboxRunning, model.GatewayInboxUnknown, "", "recovery_unknown", ""); err != nil {
		t.Fatalf("recover to unknown: %v", err)
	}

	delivered, err := fixture.router.DeliverNotice(context.Background(), subagentTestNotice())
	if err != nil {
		t.Fatalf("DeliverNotice: %v", err)
	}
	if !delivered {
		t.Fatal("DeliverNotice delivered = false")
	}
	if fixture.sink.count() != 1 {
		t.Fatalf("sink calls = %d, want 1", fixture.sink.count())
	}
	row := fixture.inboxStore.status(t, item.ID)
	if row.Status != model.GatewayInboxCompleted {
		t.Fatalf("inbox status = %s, want completed", row.Status)
	}
}

func TestSubagentOriginRejectsTerminalInboxRow(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)

	_, item, err := fixture.router.enqueueNotice(context.Background(),
		subagentTestNotice(), "test.seed")
	if err != nil {
		t.Fatalf("enqueueNotice: %v", err)
	}
	if _, err := fixture.inbox.Transition(context.Background(), item.ID,
		model.GatewayInboxReceived, model.GatewayInboxRejected, "", "policy", ""); err != nil {
		t.Fatalf("reject: %v", err)
	}
	_, err = fixture.router.DeliverNotice(context.Background(), subagentTestNotice())
	if CodeOf(err) != ErrorCodeInvalidTransition {
		t.Fatalf("DeliverNotice error = %v, want invalid transition", err)
	}
	if fixture.sink.count() != 0 {
		t.Fatalf("sink calls = %d, want 0", fixture.sink.count())
	}
}

func TestSubagentOriginRequiresSystemPrincipal(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)
	principal := testPrincipal()
	principal.Channel = "subagent"
	fixture.principals.principal = principal

	if _, err := fixture.router.DeliverNotice(context.Background(), subagentTestNotice()); CodeOf(err) != ErrorCodeUnauthorized {
		t.Fatalf("DeliverNotice error = %v, want unauthorized", err)
	}
	fixture.inboxStore.mu.Lock()
	defer fixture.inboxStore.mu.Unlock()
	if len(fixture.inboxStore.rows) != 0 {
		t.Fatalf("inbox rows = %d, want 0", len(fixture.inboxStore.rows))
	}
}

func TestSubagentOriginRejectsBindingForAnotherSession(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)
	fixture.bindings.binding = subagentParentBinding(
		subagentSystemPrincipal().ID, "telegram:dm:42")

	_, err := fixture.router.DeliverNotice(context.Background(), subagentTestNotice())
	if CodeOf(err) != ErrorCodeUnauthorized {
		t.Fatalf("DeliverNotice error = %v, want unauthorized", err)
	}
	if fixture.sink.count() != 0 {
		t.Fatalf("sink calls = %d, want 0", fixture.sink.count())
	}
}

func TestSubagentOriginRejectsInvalidNotices(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*SubagentNotice)
	}{
		{"empty batch", func(n *SubagentNotice) { n.BatchID = "" }},
		{"batch with control character", func(n *SubagentNotice) { n.BatchID = "batch\x01id" }},
		{"empty parent session", func(n *SubagentNotice) { n.ParentSessionID = "" }},
		{"invalid parent key", func(n *SubagentNotice) { n.ParentSessionKey = "novalue" }},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fixture := newSubagentOriginFixture(t)
			notice := subagentTestNotice()
			test.mutate(&notice)
			if _, err := fixture.router.DeliverNotice(context.Background(), notice); err == nil {
				t.Fatal("DeliverNotice succeeded, want error")
			}
			if fixture.sink.count() != 0 {
				t.Fatalf("sink calls = %d, want 0", fixture.sink.count())
			}
		})
	}
}

func TestSubagentOriginSanitizesAndTruncatesNoticeText(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)

	notice := subagentTestNotice()
	notice.Text = "a\x00b\tkeep\n" + string([]byte{0xff})
	if _, err := fixture.router.DeliverNotice(context.Background(), notice); err != nil {
		t.Fatalf("DeliverNotice: %v", err)
	}
	if got := fixture.sink.texts[0]; got != "ab\tkeep\n�" {
		t.Fatalf("sanitized text = %q", got)
	}

	notice = subagentTestNotice()
	notice.BatchID = "batch-2"
	notice.Text = strings.Repeat("é", internalMaxTextBytes)
	if _, err := fixture.router.DeliverNotice(context.Background(), notice); err != nil {
		t.Fatalf("DeliverNotice oversized: %v", err)
	}
	text := fixture.sink.texts[1]
	if len(text) > internalMaxTextBytes {
		t.Fatalf("text bytes = %d, want <= %d", len(text), internalMaxTextBytes)
	}
	if !strings.HasSuffix(text, internalTextTruncatedMarker) {
		t.Fatal("truncated text lacks the marker")
	}
	if !utf8.ValidString(text) {
		t.Fatal("truncated text is not valid UTF-8")
	}
}

func TestSubagentOriginEnqueuesExternalResult(t *testing.T) {
	t.Parallel()
	fixture := newSubagentOriginFixture(t)

	result := SubagentResult{
		BatchID:          "batch-1",
		ParentSessionKey: "local:cli:default",
		CompletedAt:      time.Date(2026, 12, 2, 11, 59, 58, 500_000_000, time.UTC),
		Text:             "batch summary",
		Delivery:         DeliveryTarget{Channel: "telegram", Peer: "42", Thread: "7"},
	}
	envelope, outboxID, err := fixture.router.EnqueueResult(context.Background(), result)
	if err != nil {
		t.Fatalf("EnqueueResult: %v", err)
	}
	if !strings.HasPrefix(outboxID, "gwo_") {
		t.Fatalf("outbox id = %q", outboxID)
	}
	if envelope.Direction != DirectionOutbound || envelope.Kind != KindSubagentEvent {
		t.Fatalf("direction/kind = %s/%s", envelope.Direction, envelope.Kind)
	}
	if envelope.IdempotencyKey != "subagent:batch-1:delivery" {
		t.Fatalf("idempotency key = %q", envelope.IdempotencyKey)
	}
	if envelope.Target.SessionKey != "local:cli:default" ||
		envelope.Target.Delivery != result.Delivery {
		t.Fatalf("target = %+v", envelope.Target)
	}
	fixture.outbox.mu.Lock()
	if len(fixture.outbox.rows) != 1 {
		fixture.outbox.mu.Unlock()
		t.Fatalf("outbox rows = %d, want 1", len(fixture.outbox.rows))
	}
	row := fixture.outbox.rows[outboxID]
	if row.Channel != "telegram" || row.PeerID != "42" || row.ThreadID != "7" {
		fixture.outbox.mu.Unlock()
		t.Fatalf("outbox target = %+v", row)
	}
	fixture.outbox.mu.Unlock()

	_, second, err := fixture.router.EnqueueResult(context.Background(), result)
	if err != nil {
		t.Fatalf("EnqueueResult duplicate: %v", err)
	}
	if second != outboxID {
		t.Fatalf("duplicate outbox id = %q, want %q", second, outboxID)
	}
}

func TestSubagentOriginEnqueueResultRequiresOutboxAndDelivery(t *testing.T) {
	t.Parallel()
	principal := subagentSystemPrincipal()
	principals := &recordingPrincipalResolver{principal: principal}
	bindings := &recordingBindingResolver{
		binding: subagentParentBinding(principal.ID, "local:cli:default"),
	}
	inboxStore := newFakeInboxStore()
	inbox := newTestInboxManager(t, inboxStore, InboxManagerOptions{})
	router, err := NewSubagentOriginRouter(SubagentOriginRouterOptions{
		Channel:    "subagent",
		ExternalID: "subagent",
		Principals: principals,
		Bindings:   bindings,
		Inbox:      inbox,
		Sink:       &recordingSubagentSink{delivered: true},
	})
	if err != nil {
		t.Fatalf("NewSubagentOriginRouter: %v", err)
	}
	result := SubagentResult{
		BatchID:          "batch-1",
		ParentSessionKey: "local:cli:default",
		Text:             "summary",
		Delivery:         DeliveryTarget{Channel: "telegram", Peer: "42"},
	}
	if _, _, err := router.EnqueueResult(context.Background(), result); err == nil {
		t.Fatal("EnqueueResult without outbox succeeded, want error")
	}
}

func TestNewSubagentOriginRouterValidation(t *testing.T) {
	t.Parallel()
	principals := &recordingPrincipalResolver{principal: subagentSystemPrincipal()}
	bindings := &recordingBindingResolver{}
	inbox := newTestInboxManager(t, newFakeInboxStore(), InboxManagerOptions{})
	base := SubagentOriginRouterOptions{
		Channel:    "subagent",
		ExternalID: "subagent",
		Principals: principals,
		Bindings:   bindings,
		Inbox:      inbox,
		Sink:       &recordingSubagentSink{},
	}
	tests := []struct {
		name   string
		mutate func(*SubagentOriginRouterOptions)
	}{
		{"missing channel", func(o *SubagentOriginRouterOptions) { o.Channel = "" }},
		{"bad channel", func(o *SubagentOriginRouterOptions) { o.Channel = "Subagent" }},
		{"missing external id", func(o *SubagentOriginRouterOptions) { o.ExternalID = "" }},
		{"missing principals", func(o *SubagentOriginRouterOptions) { o.Principals = nil }},
		{"missing bindings", func(o *SubagentOriginRouterOptions) { o.Bindings = nil }},
		{"missing inbox", func(o *SubagentOriginRouterOptions) { o.Inbox = nil }},
		{"missing sink", func(o *SubagentOriginRouterOptions) { o.Sink = nil }},
		{"bad agent profile", func(o *SubagentOriginRouterOptions) { o.AgentProfile = "bad\x00profile" }},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options := base
			test.mutate(&options)
			if _, err := NewSubagentOriginRouter(options); err == nil {
				t.Fatal("NewSubagentOriginRouter succeeded, want error")
			}
		})
	}
	if _, err := NewSubagentOriginRouter(base); err != nil {
		t.Fatalf("valid options: %v", err)
	}
}
