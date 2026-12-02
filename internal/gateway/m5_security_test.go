package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/command"
	"shelton/internal/model"
	"shelton/internal/security"
)

// TestM5SecurityCorpus exercises every threat listed in design.md §26.13 for
// the gateway control plane: forged principals, replay, cross-session
// approvals, queue flooding, attachment escapes, outbox leaks and malicious
// Channel return values. Each subtest asserts the structured rejection and,
// where relevant, that the refused operation had no side effect.
func TestM5SecurityCorpus(t *testing.T) {
	t.Run("forged principal", testM5ForgedPrincipal)
	t.Run("replay", testM5Replay)
	t.Run("cross-session approval", testM5CrossSessionApproval)
	t.Run("queue flood", testM5QueueFlood)
	t.Run("attachment escape", testM5AttachmentEscape)
	t.Run("outbox leak", testM5OutboxLeak)
	t.Run("malicious channel", testM5MaliciousChannel)
}

// testM5ForgedPrincipal verifies that identity comes only from the verified
// Principal and Binding, never from payload claims.
func testM5ForgedPrincipal(t *testing.T) {
	const attacker = "attacker-controlled"

	inbound := testInbound()
	inbound.Claims.ExternalID = attacker
	inbound.Claims.DisplayName = attacker
	envelope, err := NewInboundEnvelope(inbound, testPrincipal(), testBinding())
	if err != nil {
		t.Fatalf("NewInboundEnvelope: %v", err)
	}
	if envelope.Principal.ID != testPrincipal().ID ||
		envelope.Principal.ExternalID != testPrincipal().ExternalID {
		t.Fatalf("envelope adopted claimed identity: %+v", envelope.Principal)
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	if strings.Contains(string(raw), attacker) {
		t.Fatalf("claimed identity leaked into the envelope: %s", raw)
	}

	// A principal verified for another channel cannot adopt local events.
	if _, err := NewInboundEnvelope(testInbound(), testTelegramPrincipal(), testBinding()); !IsCode(err, ErrorCodeUnauthorized) {
		t.Fatalf("cross-channel principal error = %v, want GATEWAY_UNAUTHORIZED", err)
	}
	// An isolated binding belongs to exactly one principal.
	foreignBinding := testBinding()
	foreignBinding.PrincipalID = testTelegramPrincipal().ID
	if _, err := NewInboundEnvelope(testInbound(), testPrincipal(), foreignBinding); !IsCode(err, ErrorCodeUnauthorized) {
		t.Fatalf("foreign binding error = %v, want GATEWAY_UNAUTHORIZED", err)
	}
}

// testM5Replay verifies that redelivery is idempotent in both queue
// directions.
func testM5Replay(t *testing.T) {
	ctx := context.Background()
	now := func() time.Time { return testInboxNow }

	inboxStore := newFakeInboxStore()
	inbox, err := NewInboxManager(InboxManagerOptions{Store: inboxStore, Now: now})
	if err != nil {
		t.Fatalf("NewInboxManager: %v", err)
	}
	envelope := testInboxEnvelope(t)
	first, duplicate, err := inbox.Enqueue(ctx, envelope, InboxPriorityMessage)
	if err != nil || duplicate {
		t.Fatalf("first enqueue = (%+v, %v, %v)", first, duplicate, err)
	}
	replayed, duplicate, err := inbox.Enqueue(ctx, envelope, InboxPriorityMessage)
	if err != nil {
		t.Fatalf("replayed enqueue: %v", err)
	}
	if !duplicate || replayed.ID != first.ID {
		t.Fatalf("replayed enqueue = (%+v, %v), want canonical row %s", replayed, duplicate, first.ID)
	}
	depth, err := inbox.Depth(ctx)
	if err != nil || depth != 1 {
		t.Fatalf("inbox depth after replay = %d, %v; want 1", depth, err)
	}

	outboxStore := newFakeOutboxStore()
	outbox := testOutboxManager(t, outboxStore)
	outbound := testQueuedEnvelope(t, "replay-outbound")
	outsFirst, duplicate, err := outbox.EnqueueEnvelope(ctx, outbound)
	if err != nil || duplicate {
		t.Fatalf("first outbound enqueue = (%+v, %v, %v)", outsFirst, duplicate, err)
	}
	outsReplayed, duplicate, err := outbox.EnqueueEnvelope(ctx, outbound)
	if err != nil {
		t.Fatalf("replayed outbound enqueue: %v", err)
	}
	if !duplicate || outsReplayed.ID != outsFirst.ID {
		t.Fatalf("replayed outbound enqueue = (%+v, %v), want canonical row %s",
			outsReplayed, duplicate, outsFirst.ID)
	}
	counts, err := outboxStore.GatewayOutboxCounts(ctx)
	if err != nil {
		t.Fatalf("outbox counts: %v", err)
	}
	if counts[model.GatewayOutboxPending] != 1 {
		t.Fatalf("outbox counts after replay = %+v, want one pending row", counts)
	}
}

// testM5CrossSessionApproval verifies that an approval id bound to another
// session or principal is refused before the Broker is ever consulted.
func testM5CrossSessionApproval(t *testing.T) {
	gate := &fakeApprovalGate{pending: []CommandApproval{
		{
			ID:          "foreign-approval",
			SessionKey:  testTelegramBinding().SessionKey,
			PrincipalID: testTelegramPrincipal().ID,
			ToolName:    "terminal",
		},
		{
			ID:          "local-approval",
			SessionKey:  testBinding().SessionKey,
			PrincipalID: testPrincipal().ID,
			ToolName:    "terminal",
		},
	}}
	service := newTestCommandService(t, CommandServiceOptions{Approvals: gate})
	ctx := context.Background()

	foreign, err := service.Execute(ctx, testLocalRequest(t, "/approve foreign-approval once"))
	if err != nil {
		t.Fatalf("foreign approval: %v", err)
	}
	if foreign.Outcome != CommandOutcomeRejected ||
		foreign.Rejection != CommandRejectionUnauthorized ||
		foreign.ErrorCode != ErrorCodeUnauthorized {
		t.Fatalf("foreign approval result = %+v", foreign)
	}
	localIDFromOtherChannel, err := service.Execute(ctx, testTelegramRequest(t, "/deny local-approval"))
	if err != nil {
		t.Fatalf("cross-channel approval: %v", err)
	}
	if localIDFromOtherChannel.Rejection != CommandRejectionUnauthorized {
		t.Fatalf("cross-channel approval result = %+v", localIDFromOtherChannel)
	}
	if len(gate.resolves) != 0 {
		t.Fatalf("Broker was consulted for a foreign approval: %+v", gate.resolves)
	}

	resolved, err := service.Execute(ctx, testLocalRequest(t, "/approve local-approval session"))
	if err != nil || resolved.Outcome != CommandOutcomeHandled {
		t.Fatalf("local approval = %+v, %v", resolved, err)
	}
	if len(gate.resolves) != 1 {
		t.Fatalf("Broker resolves = %+v, want the bound approval only", gate.resolves)
	}
	if call := gate.resolves[0]; call.sessionKey != testBinding().SessionKey ||
		call.principalID != testPrincipal().ID || call.approvalID != "local-approval" {
		t.Fatalf("Broker was not called with the bound identity: %+v", call)
	}
}

// testM5QueueFlood verifies the two admission backstops: per-principal inbound
// rate limiting with a structured retry hint, and the durable inbox capacity.
func testM5QueueFlood(t *testing.T) {
	ctx := context.Background()
	frozen := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	limiter, err := NewInboundRateLimiter(InboundRateLimiterOptions{
		PrincipalPerMinute: 1,
		ChannelPerMinute:   60,
		PrincipalBurst:     1,
		ChannelBurst:       15,
		Now:                func() time.Time { return frozen },
	})
	if err != nil {
		t.Fatalf("NewInboundRateLimiter: %v", err)
	}
	handlers := &recordingCommandHandlers{}
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers: handlers.handlers(command.NameStatus),
		Limiter:  limiter,
	})

	first, err := service.Execute(ctx, testLocalRequest(t, "hello"))
	if err != nil || first.Outcome != CommandOutcomeMessage {
		t.Fatalf("first message = %+v, %v", first, err)
	}
	flooded, err := service.Execute(ctx, testLocalRequest(t, "hello again"))
	if err != nil {
		t.Fatalf("flooded message: %v", err)
	}
	if flooded.Outcome != CommandOutcomeRejected ||
		flooded.Rejection != CommandRejectionRateLimited ||
		flooded.ErrorCode != ErrorCodeRateLimited {
		t.Fatalf("flooded message result = %+v", flooded)
	}
	if flooded.RetryAfter <= 0 || !strings.Contains(flooded.Text, "Too many messages") {
		t.Fatalf("flooded message retry = %v / %q", flooded.RetryAfter, flooded.Text)
	}
	// Approvals and commands must remain reachable during a message flood.
	status, err := service.Execute(ctx, testLocalRequest(t, "/status"))
	if err != nil || status.Outcome != CommandOutcomeHandled {
		t.Fatalf("status during flood = %+v, %v", status, err)
	}
	if handlers.count() != 1 {
		t.Fatalf("command handler calls = %d, want 1", handlers.count())
	}
	stats := limiter.Stats()
	if stats.Allowed != 1 || stats.DeniedPrincipal != 1 {
		t.Fatalf("limiter stats = %+v, want one allowed and one denied", stats)
	}

	// The durable inbox refuses new work once its non-terminal capacity is
	// reached, so a limiter bypass cannot grow the queue without bound.
	store := newFakeInboxStore()
	manager, err := NewInboxManager(InboxManagerOptions{
		Store:    store,
		Capacity: 1,
		Now:      func() time.Time { return testInboxNow },
	})
	if err != nil {
		t.Fatalf("NewInboxManager: %v", err)
	}
	if _, _, err := manager.Enqueue(ctx, testInboxEnvelope(t), InboxPriorityMessage); err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	if _, _, err := manager.Enqueue(ctx, m5InboundEnvelope(t, "turn-2"), InboxPriorityMessage); !IsCode(err, ErrorCodeQueueFull) {
		t.Fatalf("full inbox error = %v, want GATEWAY_QUEUE_FULL", err)
	}
}

// testM5AttachmentEscape verifies that attachment references cannot name host
// paths, escape a media root, or resolve to sensitive files.
func testM5AttachmentEscape(t *testing.T) {
	ctx := context.Background()

	for _, ref := range []string{
		"/etc/passwd",
		"~/.ssh/id_rsa",
		`C:\Windows\win.ini`,
		`..\escape.txt`,
		"../escape.txt",
		"a/../../escape.txt",
	} {
		inbound := testInbound()
		inbound.Content.Attachments = []ContentAttachment{{
			Kind: ContentAttachmentFile,
			Ref:  ref,
		}}
		if err := inbound.Validate(); !IsCode(err, ErrorCodeInvalidEnvelope) {
			t.Errorf("attachment ref %q error = %v, want GATEWAY_INVALID_ENVELOPE", ref, err)
		}
	}
	rawRef := testInbound()
	rawRef.RawRef = "/etc/passwd"
	if err := rawRef.Validate(); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("absolute raw_ref error = %v, want GATEWAY_INVALID_ENVELOPE", err)
	}

	root := t.TempDir()
	for name, body := range map[string]string{
		"photo.jpg":   "jpeg-bytes",
		"secrets.txt": "not-a-real-secret",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	guard, err := security.NewPathGuard(root, nil)
	if err != nil {
		t.Fatalf("NewPathGuard: %v", err)
	}
	adapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	channel, err := NewPlatformChannel(PlatformChannelOptions{
		Adapter:    adapter,
		AuthKind:   AuthPairing,
		MediaRoots: []*security.PathGuard{guard},
		Logger:     channelTestLogger(),
	})
	if err != nil {
		t.Fatalf("NewPlatformChannel: %v", err)
	}

	good := m5OutboundEnvelope(t, "telegram", []ContentAttachment{{
		Kind: ContentAttachmentImage,
		Ref:  "photo.jpg",
	}})
	if _, err := channel.Send(ctx, good); err != nil {
		t.Fatalf("send contained attachment: %v", err)
	}
	sent := adapter.sentMessages()
	if len(sent) != 1 || len(sent[0].Attachments) != 1 ||
		sent[0].Attachments[0].Path != filepath.Join(root, "photo.jpg") {
		t.Fatalf("resolved attachment = %+v", sent)
	}

	for _, ref := range []string{"secrets.txt", "missing.jpg"} {
		envelope := m5OutboundEnvelope(t, "telegram", []ContentAttachment{{
			Kind: ContentAttachmentFile,
			Ref:  ref,
		}})
		_, err := channel.Send(ctx, envelope)
		var channelErr *ChannelError
		if !errors.As(err, &channelErr) || channelErr.Kind != ChannelErrorPermanent {
			t.Fatalf("attachment %q error = %v, want a permanent channel error", ref, err)
		}
		if strings.Contains(err.Error(), ref) || strings.Contains(err.Error(), root) {
			t.Fatalf("attachment error leaked a path: %v", err)
		}
	}
	if len(adapter.sentMessages()) != 1 {
		t.Fatalf("adapter sent %d messages, want only the contained attachment",
			len(adapter.sentMessages()))
	}

	escape := m5OutboundEnvelopeUnvalidated(t, "telegram", []ContentAttachment{{
		Kind: ContentAttachmentFile,
		Ref:  "../outside.txt",
	}})
	if _, err := channel.Send(ctx, escape); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("escaping attachment error = %v, want GATEWAY_INVALID_ENVELOPE", err)
	}
	if len(adapter.sentMessages()) != 1 {
		t.Fatalf("adapter sent an escaping attachment")
	}
}

// testM5OutboxLeak verifies that secrets cannot enter persisted queue rows
// through metadata or a channel error summary.
func testM5OutboxLeak(t *testing.T) {
	ctx := context.Background()
	const secret = "supersecretvalue123"

	store := newFakeOutboxStore()
	manager := testOutboxManager(t, store)
	envelope := testQueuedEnvelope(t, "leak-metadata")
	envelope.Content.Metadata = json.RawMessage(`{"api_key":"` + secret + `"}`)
	if err := envelope.Validate(); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("sensitive metadata error = %v, want GATEWAY_INVALID_ENVELOPE", err)
	}
	if _, _, err := manager.EnqueueEnvelope(ctx, envelope); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("enqueue with sensitive metadata error = %v", err)
	}
	counts, err := store.GatewayOutboxCounts(ctx)
	if err != nil {
		t.Fatalf("outbox counts: %v", err)
	}
	if len(counts) != 0 {
		t.Fatalf("sensitive envelope reached the store: %+v", counts)
	}

	store = newFakeOutboxStore()
	manager = testOutboxManager(t, store)
	sender := &fakeOutboxSender{fn: func(context.Context, Envelope) (Receipt, error) {
		return Receipt{}, NewChannelError(ChannelErrorPermanent,
			"send failed: api_key="+secret, nil)
	}}
	startOutboxWorker(t, manager, sender)
	id, err := manager.Enqueue(ctx, testQueuedEnvelope(t, "leak-error"))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	row := waitOutboxStatus(t, manager, id, model.GatewayOutboxFailed)
	if strings.Contains(row.ErrorSummary, secret) {
		t.Fatalf("outbox error summary leaked the secret: %q", row.ErrorSummary)
	}
	if !strings.Contains(row.ErrorSummary, "[REDACTED]") {
		t.Fatalf("outbox error summary was not redacted: %q", row.ErrorSummary)
	}
}

// testM5MaliciousChannel verifies that a compromised Channel cannot persist an
// unbounded or malformed receipt, send another channel's traffic, or send an
// inbound envelope back out.
func testM5MaliciousChannel(t *testing.T) {
	ctx := context.Background()

	receipts := map[string]Receipt{
		"too many ids": {MessageIDs: func() []string {
			ids := make([]string, maxReceiptMessageIDs+1)
			for i := range ids {
				ids[i] = "m" + strings.Repeat("0", i+1)
			}
			return ids
		}()},
		"control character": {MessageIDs: []string{"bad\nid"}},
		"oversized id": {MessageIDs: []string{
			strings.Repeat("x", maxReceiptMessageIDBytes+1),
		}},
	}
	for name, receipt := range receipts {
		t.Run(name, func(t *testing.T) {
			store := newFakeOutboxStore()
			manager := testOutboxManager(t, store)
			sender := &fakeOutboxSender{fn: func(context.Context, Envelope) (Receipt, error) {
				return receipt, nil
			}}
			startOutboxWorker(t, manager, sender)
			id, err := manager.Enqueue(ctx, testQueuedEnvelope(t, "malicious-receipt"))
			if err != nil {
				t.Fatalf("enqueue: %v", err)
			}
			row := waitOutboxStatus(t, manager, id, model.GatewayOutboxUnknown)
			if row.ErrorCode != "invalid_receipt" {
				t.Fatalf("outbox error code = %q, want invalid_receipt", row.ErrorCode)
			}
			if string(row.Receipt) != "{}" {
				t.Fatalf("malformed receipt was persisted: %s", row.Receipt)
			}
			if _, err := manager.ResolveUnknown(ctx, id, model.GatewayOutboxSent,
				Receipt{MessageIDs: []string{"bad\nid"}}, ""); !IsCode(err, ErrorCodeInvalidEnvelope) {
				t.Fatalf("ResolveUnknown accepted a malformed receipt: %v", err)
			}
			resolved, err := manager.ResolveUnknown(ctx, id, model.GatewayOutboxSent,
				Receipt{MessageIDs: []string{"ok-1"}}, "")
			if err != nil || resolved.Status != model.GatewayOutboxSent {
				t.Fatalf("valid reconciliation = %+v, %v", resolved, err)
			}
		})
	}

	adapter := &channelTestAdapter{capabilities: channelTestCapabilities()}
	channel := newChannelTestChannel(t, adapter)
	foreignTarget := m5OutboundEnvelope(t, "local", nil)
	if _, err := channel.Send(ctx, foreignTarget); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("cross-channel send error = %v, want GATEWAY_INVALID_ENVELOPE", err)
	}
	inbound, err := NewInboundEnvelope(testTelegramInbound(), testTelegramPrincipal(),
		testTelegramBinding())
	if err != nil {
		t.Fatalf("NewInboundEnvelope: %v", err)
	}
	if _, err := channel.Send(ctx, inbound); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("inbound send error = %v, want GATEWAY_INVALID_ENVELOPE", err)
	}
	if len(adapter.sentMessages()) != 0 {
		t.Fatalf("malicious send reached the adapter: %+v", adapter.sentMessages())
	}
}

func m5InboundEnvelope(t *testing.T, messageID string) Envelope {
	t.Helper()
	inbound := testInbound()
	inbound.Origin.PlatformMessageID = messageID
	envelope, err := NewInboundEnvelope(inbound, testPrincipal(), testBinding())
	if err != nil {
		t.Fatalf("NewInboundEnvelope(%q): %v", messageID, err)
	}
	return envelope
}

func m5OutboundEnvelope(t *testing.T, channel string, attachments []ContentAttachment) Envelope {
	t.Helper()
	envelope := m5OutboundEnvelopeUnvalidated(t, channel, attachments)
	if err := envelope.Validate(); err != nil {
		t.Fatalf("outbound envelope: %v", err)
	}
	return envelope
}

// m5OutboundEnvelopeUnvalidated builds an envelope whose attachment refs are
// intentionally not checked, so a test can assert that Send rejects it.
func m5OutboundEnvelopeUnvalidated(t *testing.T, channel string, attachments []ContentAttachment) Envelope {
	t.Helper()
	envelope := testQueuedEnvelope(t, "outbound-"+channel)
	envelope.Target.Delivery = DeliveryTarget{Channel: channel, Peer: "default"}
	envelope.Content.Attachments = attachments
	return envelope
}
