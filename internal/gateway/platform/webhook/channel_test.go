package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/gateway"
)

type channelInboundSink struct {
	mu     sync.Mutex
	events []gateway.Inbound
	fail   bool
}

func (s *channelInboundSink) Deliver(_ context.Context, inbound gateway.Inbound) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("inbox is unavailable")
	}
	s.events = append(s.events, inbound)
	return nil
}

func (s *channelInboundSink) setFail(fail bool) {
	s.mu.Lock()
	s.fail = fail
	s.mu.Unlock()
}

func (s *channelInboundSink) snapshot() []gateway.Inbound {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]gateway.Inbound(nil), s.events...)
}

func newWebhookTestChannel(t *testing.T, adapter *Adapter) (*gateway.PlatformChannel, *channelInboundSink) {
	t.Helper()
	channel, err := gateway.NewPlatformChannel(gateway.PlatformChannelOptions{
		Adapter:  adapter,
		AuthKind: gateway.AuthHMAC,
		Logger:   testLogger(),
	})
	if err != nil {
		t.Fatalf("NewPlatformChannel: %v", err)
	}
	sink := &channelInboundSink{}
	if err := channel.Start(context.Background(), sink); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = channel.Stop(ctx)
	})
	return channel, sink
}

func TestPlatformChannelWebhookInbound(t *testing.T) {
	route := Route{
		Path:     "/hooks/build",
		ChatID:   "ci",
		ChatType: gateway.ChatGroup,
		ThreadID: "ops",
		UserID:   "deploy",
		UserName: "Deploy Bot",
	}
	adapter := newTestAdapter(t, route)
	_, sink := newWebhookTestChannel(t, adapter)

	body := []byte(`{"message_id":"m1","text":"deploy prod"}`)
	request := newSignedRequest(t, http.MethodPost, "http://"+adapter.Addr()+route.Path, body)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(response.Body)
		t.Fatalf("status = %d, body = %s", response.StatusCode, raw)
	}

	events := sink.snapshot()
	if len(events) != 1 {
		t.Fatalf("inbound events = %d, want 1", len(events))
	}
	inbound := events[0]
	if inbound.Kind != gateway.KindMessage {
		t.Errorf("kind = %q", inbound.Kind)
	}
	if inbound.Origin.Channel != "webhook" || inbound.Origin.ChannelKind != gateway.ChannelExternal {
		t.Errorf("origin channel = %q/%q", inbound.Origin.Channel, inbound.Origin.ChannelKind)
	}
	if inbound.Origin.Peer != "ci" || inbound.Origin.Thread != "ops" ||
		inbound.Origin.PlatformMessageID != "m1" {
		t.Errorf("origin = %+v", inbound.Origin)
	}
	if !inbound.Origin.ReceivedAt.Equal(inbound.Origin.ReceivedAt.UTC()) {
		t.Errorf("received_at is not UTC: %v", inbound.Origin.ReceivedAt)
	}
	if inbound.Claims.Channel != "webhook" || inbound.Claims.ExternalID != "deploy" ||
		inbound.Claims.DisplayName != "Deploy Bot" || inbound.Claims.AuthKind != gateway.AuthHMAC {
		t.Errorf("claims = %+v", inbound.Claims)
	}
	if inbound.Content.Text != "deploy prod" {
		t.Errorf("text = %q", inbound.Content.Text)
	}
	if inbound.Capabilities.MaxTextLength != 8000 || inbound.Capabilities.Markdown ||
		inbound.Capabilities.Media || !inbound.Capabilities.Threads ||
		!inbound.Capabilities.Approval || !inbound.Capabilities.Commands {
		t.Errorf("capabilities = %+v", inbound.Capabilities)
	}
	if want := gateway.DeriveIdempotencyKey(inbound.Origin); inbound.IdempotencyKey != want {
		t.Errorf("idempotency key = %q, want %q", inbound.IdempotencyKey, want)
	}
	var metadata struct {
		ChatType gateway.ChatType `json:"chat_type"`
	}
	if err := json.Unmarshal(inbound.Content.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.ChatType != gateway.ChatGroup {
		t.Errorf("chat_type = %q", metadata.ChatType)
	}
	if err := inbound.Validate(); err != nil {
		t.Errorf("inbound is invalid: %v", err)
	}
}

func TestPlatformChannelWebhookWithholdsAckOnSinkFailure(t *testing.T) {
	route := Route{Path: "/hooks/build", ChatID: "ci", ChatType: gateway.ChatGroup}
	adapter := newTestAdapter(t, route)
	_, sink := newWebhookTestChannel(t, adapter)
	body := []byte(`{"message_id":"m1","text":"deploy prod"}`)

	sink.setFail(true)
	response, err := http.DefaultClient.Do(newSignedRequest(t, http.MethodPost,
		"http://"+adapter.Addr()+route.Path, body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status with failing sink = %d, want 500", response.StatusCode)
	}

	sink.setFail(false)
	response, err = http.DefaultClient.Do(newSignedRequest(t, http.MethodPost,
		"http://"+adapter.Addr()+route.Path, body))
	if err != nil {
		t.Fatalf("retry POST: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("retry status = %d, want 202", response.StatusCode)
	}
	if events := sink.snapshot(); len(events) != 1 {
		t.Fatalf("inbound events = %d, want 1", len(events))
	}

	// A duplicate while the sink is healthy is acknowledged but not redelivered.
	response, err = http.DefaultClient.Do(newSignedRequest(t, http.MethodPost,
		"http://"+adapter.Addr()+route.Path, body))
	if err != nil {
		t.Fatalf("duplicate POST: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("duplicate status = %d, want 202", response.StatusCode)
	}
	if events := sink.snapshot(); len(events) != 1 {
		t.Fatalf("duplicate was redelivered: %d events", len(events))
	}
}

func channelOutboundEnvelope(t *testing.T, chatID, threadID, text string, attachments ...gateway.ContentAttachment) gateway.Envelope {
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
		IdempotencyKey: "callback-1",
		Direction:      gateway.DirectionOutbound,
		Kind:           gateway.KindMessage,
		Origin: gateway.Origin{
			Channel:           "webhook",
			ChannelKind:       gateway.ChannelExternal,
			Peer:              chatID,
			Thread:            threadID,
			PlatformMessageID: "m1",
			ReceivedAt:        time.Now().UTC(),
		},
		Principal: gateway.Principal{
			ID:      principalID,
			Kind:    gateway.PrincipalService,
			Channel: "webhook",
			Trust:   gateway.TrustService,
			Scopes:  []string{},
			Status:  gateway.PrincipalActive,
		},
		Target: gateway.Target{
			BindingID:    bindingID,
			SessionKey:   "gw:webhook:group:ci:ops",
			AgentProfile: "default",
			Delivery: gateway.DeliveryTarget{
				Channel: "webhook",
				Peer:    chatID,
				Thread:  threadID,
			},
		},
		Content: gateway.Content{
			Text:        text,
			ReplyTo:     "m1",
			Attachments: attachments,
			Metadata:    json.RawMessage("{}"),
		},
		Capabilities: gateway.Capabilities{MaxTextLength: 8000, Threads: true},
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("outbound envelope is invalid: %v", err)
	}
	return envelope
}

func TestPlatformChannelWebhookOutbound(t *testing.T) {
	var (
		mu       sync.Mutex
		received []byte
	)
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append([]byte(nil), body...)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message_id":"cb-1"}`))
	}))
	defer callback.Close()

	route := Route{
		Path:        "/hooks/build",
		ChatID:      "ci",
		ChatType:    gateway.ChatGroup,
		ThreadID:    "ops",
		CallbackURL: callback.URL + "/callback",
	}
	adapter := newTestAdapter(t, route)
	channel, _ := newWebhookTestChannel(t, adapter)

	envelope := channelOutboundEnvelope(t, "ci", "ops", "build passed")
	receipt, err := channel.Send(context.Background(), envelope)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !reflect.DeepEqual(receipt.MessageIDs, []string{"cb-1"}) {
		t.Errorf("receipt = %+v", receipt)
	}
	mu.Lock()
	body := append([]byte(nil), received...)
	mu.Unlock()
	var payload struct {
		ChatID   string `json:"chat_id"`
		ThreadID string `json:"thread_id"`
		ReplyTo  string `json:"reply_to"`
		Text     string `json:"text"`
		Markdown bool   `json:"markdown"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("callback body: %v (%s)", err, body)
	}
	if payload.ChatID != "ci" || payload.ThreadID != "ops" || payload.ReplyTo != "m1" ||
		payload.Text != "build passed" {
		t.Errorf("callback payload = %+v", payload)
	}
	// The webhook capability says Markdown is unsupported, so the channel must
	// downgrade instead of asking the callback to render it.
	if payload.Markdown {
		t.Error("callback payload requested Markdown despite capability downgrade")
	}
}

func TestPlatformChannelWebhookRejectsUnsupportedMedia(t *testing.T) {
	adapter := newTestAdapter(t)
	channel, _ := newWebhookTestChannel(t, adapter)
	envelope := channelOutboundEnvelope(t, "ci", "", "report",
		gateway.ContentAttachment{Kind: gateway.ContentAttachmentFile, Ref: "/tmp/report.pdf"})
	_, err := channel.Send(context.Background(), envelope)
	var channelErr *gateway.ChannelError
	if !errors.As(err, &channelErr) {
		t.Fatalf("error = %v, want *ChannelError", err)
	}
	if channelErr.Kind != gateway.ChannelErrorUnsupported {
		t.Errorf("kind = %q, want unsupported", channelErr.Kind)
	}
	if !strings.Contains(err.Error(), "media") {
		t.Errorf("error does not explain the capability failure: %v", err)
	}
}
