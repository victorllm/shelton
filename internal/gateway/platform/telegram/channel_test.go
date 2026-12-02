package telegram

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/gateway"
)

func telegramTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type telegramChannelSink struct {
	events chan gateway.Inbound
}

func (s *telegramChannelSink) Deliver(ctx context.Context, inbound gateway.Inbound) error {
	select {
	case s.events <- inbound:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newTelegramTestChannel(t *testing.T, adapter *Adapter) *gateway.PlatformChannel {
	t.Helper()
	channel, err := gateway.NewPlatformChannel(gateway.PlatformChannelOptions{
		Adapter:  adapter,
		AuthKind: gateway.AuthPairing,
		Logger:   telegramTestLogger(),
	})
	if err != nil {
		t.Fatalf("NewPlatformChannel: %v", err)
	}
	return channel
}

func TestPlatformChannelTelegramInboundAndOutbound(t *testing.T) {
	var (
		mu    sync.Mutex
		sends []sendMessagePayload
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			writeOK(w, `{"id":1,"is_bot":true,"username":"`+testBot+`"}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			var payload getUpdatesPayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload.Offset == 0 {
				writeOK(w, `[{"update_id":5,"message":{`+
					`"message_id":11,"date":1800000000,"message_thread_id":7,`+
					`"chat":{"id":100,"type":"private"},`+
					`"from":{"id":42,"username":"alice","first_name":"Alice"},`+
					`"text":"hello","reply_to_message":{"message_id":9},`+
					`"photo":[{"file_id":"photo-small","file_size":10},`+
					`{"file_id":"photo-large","file_size":20}],`+
					`"document":{"file_id":"doc-1","file_name":"report.pdf",`+
					`"mime_type":"application/pdf","file_size":30}}}]`)
				return
			}
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var payload sendMessagePayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			sends = append(sends, payload)
			mu.Unlock()
			writeOK(w, `{"message_id":88}`)
		default:
			http.NotFound(w, r)
		}
	})
	adapter, _ := newTestAdapter(t, handler)
	channel := newTelegramTestChannel(t, adapter)
	sink := &telegramChannelSink{events: make(chan gateway.Inbound, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := channel.Start(ctx, sink); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer stopCancel()
		_ = channel.Stop(stopCtx)
	}()

	var inbound gateway.Inbound
	select {
	case inbound = <-sink.events:
	case <-time.After(2 * time.Second):
		t.Fatal("no inbound event was delivered through the channel")
	}
	if inbound.Origin.Channel != "telegram" || inbound.Origin.PlatformMessageID != "11" {
		t.Errorf("origin = %+v", inbound.Origin)
	}
	if inbound.Origin.Peer != "100" || inbound.Origin.Thread != "7" {
		t.Errorf("peer/thread = %q/%q", inbound.Origin.Peer, inbound.Origin.Thread)
	}
	if inbound.Claims.ExternalID != "42" || inbound.Claims.DisplayName != "alice" ||
		inbound.Claims.AuthKind != gateway.AuthPairing {
		t.Errorf("claims = %+v", inbound.Claims)
	}
	if inbound.Content.Text != "hello" || inbound.Content.ReplyTo != "9" {
		t.Errorf("content = %+v", inbound.Content)
	}
	if len(inbound.Content.Attachments) != 2 {
		t.Fatalf("attachments = %+v", inbound.Content.Attachments)
	}
	if got := inbound.Content.Attachments[0]; got.Kind != gateway.ContentAttachmentImage ||
		got.Ref != "photo-large" || got.Size != 20 {
		t.Errorf("photo attachment = %+v", got)
	}
	if got := inbound.Content.Attachments[1]; got.Kind != gateway.ContentAttachmentFile ||
		got.Ref != "doc-1" || got.FileName != "report.pdf" {
		t.Errorf("document attachment = %+v", got)
	}
	if inbound.Capabilities.MaxTextLength != 2000 || !inbound.Capabilities.Markdown ||
		!inbound.Capabilities.Media || !inbound.Capabilities.Threads ||
		!inbound.Capabilities.Approval || !inbound.Capabilities.Commands {
		t.Errorf("capabilities = %+v", inbound.Capabilities)
	}
	if want := gateway.DeriveIdempotencyKey(inbound.Origin); inbound.IdempotencyKey != want {
		t.Errorf("idempotency key = %q, want %q", inbound.IdempotencyKey, want)
	}
	if health := channel.Health(); health.Status != gateway.HealthHealthy {
		t.Errorf("health = %+v", health)
	}

	receipt, err := channel.Send(ctx, telegramOutboundEnvelope(t))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(receipt.MessageIDs) != 1 || receipt.MessageIDs[0] != "88" {
		t.Errorf("receipt = %+v", receipt)
	}
	mu.Lock()
	sent := append([]sendMessagePayload(nil), sends...)
	mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("sendMessage calls = %d, want 1", len(sent))
	}
	if sent[0].ChatID != "100" || sent[0].Text != "reply" || sent[0].ParseMode != "Markdown" {
		t.Errorf("sendMessage payload = %+v", sent[0])
	}
	if sent[0].MessageThreadID == nil || *sent[0].MessageThreadID != 7 {
		t.Errorf("thread id = %v, want 7", sent[0].MessageThreadID)
	}
}

func telegramOutboundEnvelope(t *testing.T) gateway.Envelope {
	t.Helper()
	eventID, err := gateway.NewEventID()
	if err != nil {
		t.Fatalf("NewEventID: %v", err)
	}
	bindingID, err := gateway.NewBindingID()
	if err != nil {
		t.Fatalf("NewBindingID: %v", err)
	}
	principalID, err := gateway.NewPrincipalID()
	if err != nil {
		t.Fatalf("NewPrincipalID: %v", err)
	}
	envelope := gateway.Envelope{
		EventID:        eventID,
		IdempotencyKey: "telegram-out-1",
		Direction:      gateway.DirectionOutbound,
		Kind:           gateway.KindMessage,
		Origin: gateway.Origin{
			Channel:           "telegram",
			ChannelKind:       gateway.ChannelExternal,
			Peer:              "100",
			Thread:            "7",
			PlatformMessageID: "11",
			ReceivedAt:        time.Now().UTC(),
		},
		Principal: gateway.Principal{
			ID:          principalID,
			Kind:        gateway.PrincipalExternalUser,
			Channel:     "telegram",
			ExternalID:  "42",
			DisplayName: "alice",
			Trust:       gateway.TrustPaired,
			Scopes:      []string{},
			Status:      gateway.PrincipalActive,
			LastSeenAt:  time.Now().UTC(),
		},
		Target: gateway.Target{
			BindingID:    bindingID,
			SessionKey:   "gw:telegram:private:100:7",
			AgentProfile: "default",
			Delivery: gateway.DeliveryTarget{
				Channel: "telegram",
				Peer:    "100",
				Thread:  "7",
			},
		},
		Content: gateway.Content{
			Text:     "reply",
			Metadata: json.RawMessage("{}"),
		},
		Capabilities: gateway.Capabilities{
			MaxTextLength: 2000, Markdown: true, Media: true, Threads: true, Typing: true,
		},
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("outbound envelope is invalid: %v", err)
	}
	return envelope
}
