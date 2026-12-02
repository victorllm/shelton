package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// M5-00 freezes the Gateway control-plane contract before runtime changes. This
// test keeps the fixture aligned with design.md §26.18 until M5-01 replaces the
// generic validator with real Envelope types.

type m5Contract struct {
	Version           int              `json:"version"`
	FrozenAt          string           `json:"frozen_at"`
	Envelopes         []m5EnvelopeCase `json:"envelopes"`
	InboxTransitions  []m5Transition   `json:"inbox_transitions"`
	OutboxTransitions []m5Transition   `json:"outbox_transitions"`
	ErrorCodes        []string         `json:"error_codes"`
}

type m5EnvelopeCase struct {
	Name      string         `json:"name"`
	Valid     bool           `json:"valid"`
	WantError string         `json:"want_error"`
	Envelope  map[string]any `json:"envelope"`
}

type m5Transition struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type m5ContractError struct {
	code   string
	detail string
}

func (e *m5ContractError) Error() string { return e.code + ": " + e.detail }

func m5Invalid(format string, args ...any) error {
	return &m5ContractError{code: "GATEWAY_INVALID_ENVELOPE", detail: fmt.Sprintf(format, args...)}
}

func TestM5ContractFixture(t *testing.T) {
	path := filepath.Join("testdata", "m5", "contract.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read contract fixture: %v", err)
	}
	var contract m5Contract
	if err := json.Unmarshal(data, &contract); err != nil {
		t.Fatalf("parse contract fixture: %v", err)
	}
	if contract.Version != 1 {
		t.Fatalf("contract version = %d, want 1", contract.Version)
	}
	if _, err := time.Parse("2006-01-02", contract.FrozenAt); err != nil {
		t.Fatalf("frozen_at = %q: %v", contract.FrozenAt, err)
	}

	validDirections := map[string]bool{}
	for _, tc := range contract.Envelopes {
		if tc.Name == "" {
			t.Fatal("envelope case has empty name")
		}
		t.Run(tc.Name, func(t *testing.T) {
			err := validateM5Envelope(tc.Envelope)
			if tc.Valid {
				if err != nil {
					t.Fatalf("valid envelope rejected: %v", err)
				}
				direction, _ := tc.Envelope["direction"].(string)
				validDirections[direction] = true
				return
			}
			if err == nil {
				t.Fatal("invalid envelope accepted")
			}
			contractErr, ok := err.(*m5ContractError)
			if !ok {
				t.Fatalf("error type = %T, want *m5ContractError", err)
			}
			if tc.WantError == "" {
				t.Fatalf("invalid case has want_error %q", tc.WantError)
			}
			if contractErr.code != tc.WantError {
				t.Fatalf("error code = %q, want %q (%v)", contractErr.code, tc.WantError, err)
			}
		})
	}
	for _, direction := range []string{"inbound", "outbound", "internal"} {
		if !validDirections[direction] {
			t.Fatalf("fixture has no valid %s envelope", direction)
		}
	}

	checkM5Transitions(t, "inbox", contract.InboxTransitions, []string{
		"received->admitted",
		"received->rejected",
		"admitted->queued",
		"admitted->dispatched",
		"admitted->expired",
		"queued->dispatched",
		"queued->expired",
		"queued->cancelled",
		"dispatched->running",
		"dispatched->failed",
		"dispatched->unknown",
		"running->completed",
		"running->failed",
		"running->cancelled",
		"running->unknown",
		"unknown->completed",
		"unknown->failed",
		"unknown->cancelled",
	})
	checkM5Transitions(t, "outbox", contract.OutboxTransitions, []string{
		"pending->sending",
		"pending->cancelled",
		"sending->sent",
		"sending->retry_wait",
		"sending->failed",
		"sending->unknown",
		"retry_wait->pending",
		"retry_wait->cancelled",
		"unknown->sent",
		"unknown->failed",
		"unknown->dead",
	})

	wantCodes := []string{
		"GATEWAY_INVALID_ENVELOPE",
		"GATEWAY_UNSUPPORTED",
		"GATEWAY_UNAUTHORIZED",
		"GATEWAY_RATE_LIMITED",
		"GATEWAY_QUEUE_FULL",
		"GATEWAY_DUPLICATE",
		"GATEWAY_EXPIRED",
		"GATEWAY_INVALID_TRANSITION",
		"GATEWAY_NOT_FOUND",
		"GATEWAY_CHANNEL_UNAVAILABLE",
		"GATEWAY_DELIVERY_FAILED",
		"GATEWAY_DELIVERY_UNKNOWN",
		"GATEWAY_LEASE_LOST",
		"GATEWAY_INTERNAL",
	}
	if !slices.Equal(contract.ErrorCodes, wantCodes) {
		t.Fatalf("error codes = %v, want %v", contract.ErrorCodes, wantCodes)
	}
}

func validateM5Envelope(envelope map[string]any) error {
	if envelope == nil {
		return m5Invalid("envelope is missing")
	}
	eventID, err := m5String(envelope, "event_id")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(eventID, "gwe_") || len(eventID) > 64 {
		return m5Invalid("event_id = %q", eventID)
	}
	idempotencyKey, err := m5String(envelope, "idempotency_key")
	if err != nil {
		return err
	}
	if idempotencyKey == "" || len(idempotencyKey) > 256 {
		return m5Invalid("idempotency_key length = %d", len(idempotencyKey))
	}
	direction, err := m5Enum(envelope, "direction", "inbound", "outbound", "internal")
	if err != nil {
		return err
	}
	if _, err := m5Enum(envelope, "kind",
		"message", "command", "approval_request", "approval_decision",
		"job_event", "subagent_event", "system_event"); err != nil {
		return err
	}

	origin, err := m5Map(envelope, "origin")
	if err != nil {
		return err
	}
	if _, err := m5BoundedString(origin, "channel", 1, 64); err != nil {
		return err
	}
	if _, err := m5Enum(origin, "channel_kind", "external", "local", "internal"); err != nil {
		return err
	}
	for _, key := range []string{"account", "thread"} {
		if _, err := m5BoundedString(origin, key, 0, 256); err != nil {
			return err
		}
	}
	if _, err := m5BoundedString(origin, "peer", 1, 256); err != nil {
		return err
	}
	if _, err := m5BoundedString(origin, "platform_message_id", 1, 256); err != nil {
		return err
	}
	receivedAt, err := m5String(origin, "received_at")
	if err != nil {
		return err
	}
	parsed, err := time.Parse(time.RFC3339, receivedAt)
	if err != nil {
		return m5Invalid("received_at = %q: %v", receivedAt, err)
	}
	if _, offset := parsed.Zone(); offset != 0 {
		return m5Invalid("received_at must be UTC: %q", receivedAt)
	}

	principal, err := m5Map(envelope, "principal")
	if err != nil {
		return err
	}
	principalID, err := m5String(principal, "principal_id")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(principalID, "gwp_") || len(principalID) > 64 {
		return m5Invalid("principal_id = %q", principalID)
	}
	if _, err := m5Enum(principal, "kind", "local_owner", "external_user", "service", "system"); err != nil {
		return err
	}
	if _, err := m5Enum(principal, "trust", "trusted_local", "paired", "allowlisted", "service", "untrusted"); err != nil {
		return err
	}
	scopes, err := m5Slice(principal, "scopes")
	if err != nil {
		return err
	}
	if len(scopes) > 32 {
		return m5Invalid("scopes count = %d", len(scopes))
	}
	for i, value := range scopes {
		scope, ok := value.(string)
		if !ok {
			return m5Invalid("scopes[%d] is not a string", i)
		}
		if len(scope) > 128 || !m5ValidScope(scope) {
			return m5Invalid("scopes[%d] = %q", i, scope)
		}
	}

	target, err := m5Map(envelope, "target")
	if err != nil {
		return err
	}
	bindingID, err := m5String(target, "binding_id")
	if err != nil {
		return err
	}
	if bindingID != "" && !strings.HasPrefix(bindingID, "gwb_") {
		return m5Invalid("binding_id = %q", bindingID)
	}
	if direction != "internal" && bindingID == "" {
		return m5Invalid("binding_id is required for %s", direction)
	}
	if _, err := m5BoundedString(target, "session_key", 1, 256); err != nil {
		return err
	}
	if _, err := m5BoundedString(target, "agent_profile", 1, 128); err != nil {
		return err
	}
	delivery, err := m5Map(target, "delivery")
	if err != nil {
		return err
	}
	if _, err := m5BoundedString(delivery, "channel", 1, 64); err != nil {
		return err
	}
	for _, key := range []string{"peer", "thread"} {
		if _, err := m5BoundedString(delivery, key, 0, 256); err != nil {
			return err
		}
	}

	content, err := m5Map(envelope, "content")
	if err != nil {
		return err
	}
	text, err := m5String(content, "text")
	if err != nil {
		return err
	}
	if len(text) > 64*1024 {
		return m5Invalid("content.text length = %d", len(text))
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return m5Invalid("content.text is not valid UTF-8 or contains NUL")
	}
	if _, err := m5BoundedString(content, "reply_to", 0, 256); err != nil {
		return err
	}
	attachments, err := m5Slice(content, "attachments")
	if err != nil {
		return err
	}
	if len(attachments) > 16 {
		return m5Invalid("attachments count = %d", len(attachments))
	}
	for i, value := range attachments {
		attachment, ok := value.(map[string]any)
		if !ok {
			return m5Invalid("attachments[%d] is not an object", i)
		}
		kind, err := m5BoundedString(attachment, "kind", 1, 32)
		if err != nil {
			return m5Invalid("attachments[%d]: %v", i, err)
		}
		if kind != "image" && kind != "file" && kind != "audio" && kind != "video" {
			return m5Invalid("attachments[%d].kind = %q", i, kind)
		}
		if _, err := m5BoundedString(attachment, "ref", 1, 1024); err != nil {
			return m5Invalid("attachments[%d]: %v", i, err)
		}
	}
	metadata, err := m5Map(content, "metadata")
	if err != nil {
		return err
	}
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return m5Invalid("metadata: %v", err)
	}
	if len(metadataJSON) > 16*1024 {
		return m5Invalid("metadata size = %d", len(metadataJSON))
	}

	capabilities, err := m5Map(envelope, "capabilities")
	if err != nil {
		return err
	}
	for _, key := range []string{"approval", "streaming", "media", "threads", "commands"} {
		if _, err := m5Bool(capabilities, key); err != nil {
			return err
		}
	}
	maxText, err := m5Number(capabilities, "max_text_length")
	if err != nil {
		return err
	}
	if maxText < 1 || maxText > 1_000_000 {
		return m5Invalid("max_text_length = %v", maxText)
	}

	if trace, ok := envelope["trace"]; ok {
		if _, ok := trace.(map[string]any); !ok {
			return m5Invalid("trace is not an object")
		}
	}
	if rawRef, ok := envelope["raw_ref"]; ok {
		value, ok := rawRef.(string)
		if !ok || len(value) > 1024 {
			return m5Invalid("raw_ref is invalid")
		}
	}

	serialized, err := json.Marshal(envelope)
	if err != nil {
		return m5Invalid("envelope serialization: %v", err)
	}
	if len(serialized) > 256*1024 {
		return m5Invalid("envelope size = %d", len(serialized))
	}
	return nil
}

func m5ValidScope(scope string) bool {
	for _, prefix := range []string{"session:", "toolset:", "approval:", "delivery:"} {
		if strings.HasPrefix(scope, prefix) && len(scope) > len(prefix) {
			return true
		}
	}
	return false
}

func m5String(m map[string]any, key string) (string, error) {
	value, ok := m[key]
	if !ok {
		return "", m5Invalid("%s is missing", key)
	}
	text, ok := value.(string)
	if !ok {
		return "", m5Invalid("%s is not a string", key)
	}
	return text, nil
}

func m5BoundedString(m map[string]any, key string, min, max int) (string, error) {
	text, err := m5String(m, key)
	if err != nil {
		return "", err
	}
	if len(text) < min || len(text) > max {
		return "", m5Invalid("%s length = %d", key, len(text))
	}
	return text, nil
}

func m5Enum(m map[string]any, key string, allowed ...string) (string, error) {
	value, err := m5String(m, key)
	if err != nil {
		return "", err
	}
	if !slices.Contains(allowed, value) {
		return "", m5Invalid("%s = %q", key, value)
	}
	return value, nil
}

func m5Map(m map[string]any, key string) (map[string]any, error) {
	value, ok := m[key]
	if !ok {
		return nil, m5Invalid("%s is missing", key)
	}
	nested, ok := value.(map[string]any)
	if !ok {
		return nil, m5Invalid("%s is not an object", key)
	}
	return nested, nil
}

func m5Slice(m map[string]any, key string) ([]any, error) {
	value, ok := m[key]
	if !ok {
		return nil, m5Invalid("%s is missing", key)
	}
	items, ok := value.([]any)
	if !ok {
		return nil, m5Invalid("%s is not an array", key)
	}
	return items, nil
}

func m5Bool(m map[string]any, key string) (bool, error) {
	value, ok := m[key]
	if !ok {
		return false, m5Invalid("%s is missing", key)
	}
	flag, ok := value.(bool)
	if !ok {
		return false, m5Invalid("%s is not a boolean", key)
	}
	return flag, nil
}

func m5Number(m map[string]any, key string) (float64, error) {
	value, ok := m[key]
	if !ok {
		return 0, m5Invalid("%s is missing", key)
	}
	number, ok := value.(float64)
	if !ok {
		return 0, m5Invalid("%s is not a number", key)
	}
	return number, nil
}

func checkM5Transitions(t *testing.T, name string, got []m5Transition, want []string) {
	t.Helper()
	seen := make(map[string]bool, len(got))
	for _, transition := range got {
		key := transition.From + "->" + transition.To
		if transition.From == "" || transition.To == "" {
			t.Fatalf("%s transition has empty state: %+v", name, transition)
		}
		if seen[key] {
			t.Fatalf("%s transition %q is duplicated", name, key)
		}
		seen[key] = true
	}
	if len(seen) != len(want) {
		t.Fatalf("%s transitions = %d, want %d", name, len(seen), len(want))
	}
	for _, key := range want {
		if !seen[key] {
			t.Fatalf("%s transition %q is missing", name, key)
		}
	}
}
