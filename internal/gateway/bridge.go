package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// bridgeDeliveredLimit bounds the per-session message-id set.
	bridgeDeliveredLimit = 500
	bridgeSendTimeout    = 2 * time.Minute
)

type bridge struct {
	key    string
	stream EventStream

	mu        sync.Mutex
	queueMode bool
	delivered map[string]bool
	order     []string
	chatID    string
	threadID  string
	sessionID string
	closed    bool
}

func newBridge(key string, stream EventStream) *bridge {
	return &bridge{
		key:       key,
		stream:    stream,
		delivered: make(map[string]bool),
	}
}

func (b *bridge) queue() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.queueMode
}

func (b *bridge) setQueue(enabled bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queueMode = enabled
}

func (b *bridge) updateRoute(chatID, threadID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.chatID = chatID
	b.threadID = threadID
}

func (b *bridge) route() (string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.chatID, b.threadID
}

func (b *bridge) setSessionID(sessionID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sessionID = sessionID
}

func (b *bridge) seed(messages []Message) {
	for _, message := range messages {
		if message.Role == "assistant" {
			b.remember(message.ID)
		}
	}
}

// remember records a delivered message id. It returns true when the id was not
// seen before, so the caller can skip duplicate delivery.
func (b *bridge) remember(id string) bool {
	if strings.TrimSpace(id) == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.delivered[id] {
		return false
	}
	b.delivered[id] = true
	b.order = append(b.order, id)
	for len(b.order) > bridgeDeliveredLimit {
		oldest := b.order[0]
		b.order = b.order[1:]
		if b.delivered[oldest] {
			delete(b.delivered, oldest)
		}
	}
	return true
}

func (b *bridge) isClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

func (b *bridge) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.mu.Unlock()
	if b.stream != nil {
		b.stream.Close()
	}
}

func (r *Router) ensureBridge(ctx context.Context, key, chatID, threadID string) (*bridge, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, model.NewError(model.CodeConflict, "gateway.router", "gateway is shutting down")
	}
	if existing := r.bridges[key]; existing != nil {
		r.mu.Unlock()
		return existing, nil
	}
	r.mu.Unlock()

	stream, err := r.runtime.Subscribe(r.baseCtx, key)
	if err != nil {
		return nil, err
	}
	item := newBridge(key, stream)
	item.updateRoute(chatID, threadID)
	// Seed known assistant ids so a newly attached gateway does not replay
	// history into the chat.
	if page, err := r.runtime.Messages(r.baseCtx, key, 200); err == nil {
		item.seed(page.Messages)
		item.setSessionID(page.SessionID)
	} else {
		r.logger.Warn("could not seed gateway history",
			observability.Component("gateway.router"),
			slog.String("session_key", key),
			observability.Err(err))
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		item.close()
		return nil, model.NewError(model.CodeConflict, "gateway.router", "gateway is shutting down")
	}
	if existing := r.bridges[key]; existing != nil {
		r.mu.Unlock()
		item.close()
		return existing, nil
	}
	r.bridges[key] = item
	r.mu.Unlock()

	go r.consume(item)
	return item, nil
}

func (r *Router) dropBridge(key string) {
	r.mu.Lock()
	item := r.bridges[key]
	delete(r.bridges, key)
	r.mu.Unlock()
	if item != nil {
		item.close()
	}
}

func (r *Router) removeBridge(item *bridge) {
	r.mu.Lock()
	if r.bridges[item.key] == item {
		delete(r.bridges, item.key)
	}
	r.mu.Unlock()
	item.close()
}

func (r *Router) consume(item *bridge) {
	defer r.removeBridge(item)
	events := item.stream.Events()
	for {
		select {
		case <-r.baseCtx.Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			if item.isClosed() {
				return
			}
			r.handleSessionEvent(item, event)
		}
	}
}

func (r *Router) handleSessionEvent(item *bridge, event model.Event) {
	switch event.Type {
	case model.EventTurnFinished:
		r.deliverTurn(item, event)
	case model.EventApprovalRequested:
		r.deliverApproval(item, event)
	case model.EventSessionError:
		if text := eventErrorText(event); text != "" {
			r.sendBridgeText(item, "The session reported an error: "+text, false)
		}
	case model.EventApprovalResolved:
		// Command handlers reply directly; timeout resolutions stay silent.
	}
}

func (r *Router) deliverTurn(item *bridge, event model.Event) {
	switch event.Status {
	case "completed":
		var page Messages
		var err error
		if strings.TrimSpace(event.SessionID) != "" {
			page, err = r.runtime.MessagesForSession(r.baseCtx, event.SessionID, defaultMessagePage)
		} else {
			page, err = r.runtime.Messages(r.baseCtx, item.key, defaultMessagePage)
		}
		if err != nil {
			r.logWarn(item, "could not read the finished turn", err)
			return
		}
		for _, message := range page.Messages {
			if message.Role != "assistant" {
				continue
			}
			if !item.remember(message.ID) {
				continue
			}
			if message.HasToolCalls || strings.TrimSpace(message.Text) == "" {
				continue
			}
			text, attachments := parseOutboundMedia(message.Text, r.mediaRoots, r.imageBytes, r.documentBytes)
			if strings.TrimSpace(text) == "" && len(attachments) == 0 {
				continue
			}
			chatID, threadID := item.route()
			ctx, cancel := context.WithTimeout(r.baseCtx, bridgeSendTimeout)
			err := r.delivery.Send(ctx, OutboundMessage{
				ChatID:      chatID,
				ThreadID:    threadID,
				Text:        text,
				Markdown:    true,
				Attachments: attachments,
			})
			cancel()
			if err != nil {
				r.logWarn(item, "could not deliver the assistant reply", err)
			}
		}
	case "failed", "budget_exceeded":
		text := eventErrorText(event)
		if text == "" {
			text = "The turn failed."
		}
		r.sendBridgeText(item, text, false)
	case "canceled":
		// A stopped turn keeps its tool results in history but has no final
		// assistant reply worth sending.
	}
}

type approvalRequestedData struct {
	ApprovalID string   `json:"approval_id"`
	Command    string   `json:"command"`
	Risk       string   `json:"risk"`
	Reasons    []string `json:"reasons"`
}

func (r *Router) deliverApproval(item *bridge, event model.Event) {
	var data approvalRequestedData
	if len(event.Data) == 0 || json.Unmarshal(event.Data, &data) != nil || data.ApprovalID == "" {
		r.logWarn(item, "could not decode approval request event", nil)
		return
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Approval required for %s", event.ToolName)
	if data.Risk != "" {
		fmt.Fprintf(&out, " (risk: %s)", data.Risk)
	}
	out.WriteString(":\n")
	if command := truncateRunes(strings.TrimSpace(data.Command), 1500); command != "" {
		out.WriteString(command)
		out.WriteString("\n")
	}
	if len(data.Reasons) > 0 {
		out.WriteString("Reasons: ")
		out.WriteString(strings.Join(data.Reasons, ", "))
		out.WriteString("\n")
	}
	fmt.Fprintf(&out, "\nApprove: /approve %s [once|session|always]\nDeny: /deny %s", data.ApprovalID, data.ApprovalID)
	r.sendBridgeText(item, out.String(), false)
}

func (r *Router) sendBridgeText(item *bridge, text string, markdown bool) {
	chatID, threadID := item.route()
	if chatID == "" || strings.TrimSpace(text) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(r.baseCtx, bridgeSendTimeout)
	defer cancel()
	err := r.delivery.Send(ctx, OutboundMessage{
		ChatID:   chatID,
		ThreadID: threadID,
		Text:     text,
		Markdown: markdown,
	})
	if err != nil {
		r.logWarn(item, "could not deliver a gateway message", err)
	}
}

func (r *Router) logWarn(item *bridge, message string, err error) {
	attrs := []any{
		observability.Component("gateway.router"),
		slog.String("session_key", item.key),
	}
	if err != nil {
		attrs = append(attrs, observability.Err(err))
	}
	r.logger.Warn(message, attrs...)
}

func eventErrorText(event model.Event) string {
	if event.Error == nil {
		return ""
	}
	if message := strings.TrimSpace(event.Error.Message); message != "" {
		return "Error: " + message
	}
	return "Error: " + event.Error.Error()
}
