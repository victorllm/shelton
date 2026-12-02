package webhook

import (
	"bytes"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/observability"
)

type inboundPayload struct {
	MessageID string `json:"message_id"`
	Text      string `json:"text"`
	UserID    string `json:"user_id,omitempty"`
	UserName  string `json:"user_name,omitempty"`
}

type statusResponse struct {
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (a *Adapter) handleInbound(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, statusResponse{Error: "method not allowed"})
		return
	}
	if contentType := strings.TrimSpace(r.Header.Get("Content-Type")); contentType == "" {
		writeJSON(w, http.StatusUnsupportedMediaType, statusResponse{Error: "content type must be application/json"})
		return
	} else if mediaType, _, err := mime.ParseMediaType(contentType); err != nil || mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, statusResponse{Error: "content type must be application/json"})
		return
	}
	if r.ContentLength > a.maxBody {
		writeJSON(w, http.StatusRequestEntityTooLarge, statusResponse{Error: "request body is too large"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, a.maxBody+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, statusResponse{Error: "could not read request body"})
		return
	}
	if int64(len(body)) > a.maxBody {
		writeJSON(w, http.StatusRequestEntityTooLarge, statusResponse{Error: "request body is too large"})
		return
	}

	now := a.now().UTC()
	if !a.verifySignature(r.Header.Get(TimestampHeader), r.URL.RequestURI(),
		r.Header.Get(SignatureHeader), body, now) {
		writeJSON(w, http.StatusUnauthorized, statusResponse{Error: "invalid signature"})
		return
	}
	// Authenticate before revealing whether a configured route exists.
	route, ok := a.byPath[r.URL.Path]
	if !ok {
		writeJSON(w, http.StatusNotFound, statusResponse{Error: "unknown webhook route"})
		return
	}

	payload, err := decodePayload(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, statusResponse{Error: err.Error()})
		return
	}
	event, err := buildEvent(route, payload, now)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, statusResponse{Error: err.Error()})
		return
	}
	sink, ok := a.currentSink()
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, statusResponse{Error: "webhook adapter is stopping"})
		return
	}

	dedupeKey := route.Path + "\x00" + event.MessageID
	if a.dedupe.Seen(dedupeKey, now) {
		writeJSON(w, http.StatusAccepted, statusResponse{Status: "accepted"})
		return
	}
	if err := observability.Protect(a.logger, "gateway.webhook", func() error {
		// A control-plane sink reports whether the event was durably accepted,
		// so the sender can retry after a 5xx. Legacy sinks keep the v1
		// best-effort behavior.
		if resultSink, ok := sink.(gateway.InboundResultSink); ok {
			return resultSink.DeliverResult(r.Context(), event)
		}
		sink.Deliver(r.Context(), event)
		return nil
	}); err != nil {
		// The request was not processed, so release the idempotency key and
		// let the sender retry after a 500.
		a.dedupe.Forget(dedupeKey)
		writeJSON(w, http.StatusInternalServerError, statusResponse{Error: "could not process the webhook"})
		return
	}
	writeJSON(w, http.StatusAccepted, statusResponse{Status: "accepted"})
}

func (a *Adapter) verifySignature(timestamp, requestURI, header string, body []byte, now time.Time) bool {
	timestamp = strings.TrimSpace(timestamp)
	if timestamp == "" || header == "" {
		return false
	}
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	window := int64(a.window / time.Second)
	if window < 1 {
		window = 1
	}
	skew := now.Unix() - unix
	if skew > window || skew < -window {
		return false
	}
	got, ok := decodeSignature(header)
	if !ok {
		return false
	}
	expected := signature(a.secret, timestamp, requestURI, body)
	return hmac.Equal(expected, got)
}

func decodePayload(body []byte) (inboundPayload, error) {
	var payload inboundPayload
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return inboundPayload{}, errors.New("request body must be one JSON object")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return inboundPayload{}, errors.New("request body must contain one JSON object")
	}
	return payload, nil
}

func buildEvent(route compiledRoute, payload inboundPayload, now time.Time) (gateway.MessageEvent, error) {
	messageID := strings.TrimSpace(payload.MessageID)
	if !validMessageID(messageID) {
		return gateway.MessageEvent{}, errors.New("message_id is required, printable and at most 256 bytes")
	}
	text := strings.TrimSpace(payload.Text)
	if text == "" {
		return gateway.MessageEvent{}, errors.New("text is required")
	}
	userID := route.UserID
	if override := strings.TrimSpace(payload.UserID); override != "" {
		if !validIdentity(override) {
			return gateway.MessageEvent{}, errors.New("user_id must be printable and at most 128 bytes")
		}
		userID = override
	}
	if userID == "" {
		userID = PlatformName
	}
	userName := route.UserName
	if override := strings.TrimSpace(payload.UserName); override != "" {
		if !validIdentity(override) {
			return gateway.MessageEvent{}, errors.New("user_name must be printable and at most 128 bytes")
		}
		userName = override
	}
	return gateway.MessageEvent{
		Platform:   gateway.PlatformWebhook,
		ChatType:   route.ChatType,
		ChatID:     route.ChatID,
		ThreadID:   route.ThreadID,
		UserID:     userID,
		UserName:   userName,
		MessageID:  messageID,
		Text:       text,
		ReceivedAt: now,
	}, nil
}

func writeJSON(w http.ResponseWriter, status int, value statusResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
