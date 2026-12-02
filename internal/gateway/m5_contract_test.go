package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// M5-00 froze the Gateway control-plane contract before runtime changes. This
// test keeps the fixture aligned with design.md §26.18 and drives the real
// Envelope decoder/validator added in M5-01.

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

	validDirections := map[Direction]bool{}
	for _, tc := range contract.Envelopes {
		if tc.Name == "" {
			t.Fatal("envelope case has empty name")
		}
		t.Run(tc.Name, func(t *testing.T) {
			raw, err := json.Marshal(tc.Envelope)
			if err != nil {
				t.Fatalf("marshal fixture envelope: %v", err)
			}
			var envelope Envelope
			decodeErr := json.Unmarshal(raw, &envelope)
			if decodeErr == nil {
				decodeErr = envelope.Validate()
			}
			if tc.Valid {
				if decodeErr != nil {
					t.Fatalf("valid envelope rejected: %v", decodeErr)
				}
				validDirections[envelope.Direction] = true
				return
			}
			if decodeErr == nil {
				t.Fatal("invalid envelope accepted")
			}
			if tc.WantError == "" {
				t.Fatalf("invalid case has want_error %q", tc.WantError)
			}
			if got := string(CodeOf(decodeErr)); got != tc.WantError {
				t.Fatalf("error code = %q, want %q (%v)", got, tc.WantError, decodeErr)
			}
		})
	}
	for _, direction := range []Direction{DirectionInbound, DirectionOutbound, DirectionInternal} {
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
