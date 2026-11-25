package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMarshalStableMapOrder(t *testing.T) {
	first := Message{
		Role:    RoleAssistant,
		Content: []ContentPart{TextPart("hello")},
		Extras: map[string]json.RawMessage{
			"z": json.RawMessage(`{"b":2,"a":1}`),
			"a": json.RawMessage(`true`),
		},
	}
	second := Message{
		Role:    RoleAssistant,
		Content: []ContentPart{TextPart("hello")},
		Extras: map[string]json.RawMessage{
			"a": json.RawMessage(`true`),
			"z": json.RawMessage(`{"b":2,"a":1}`),
		},
	}
	firstJSON, err := first.MarshalStable()
	if err != nil {
		t.Fatal(err)
	}
	secondJSON, err := second.MarshalStable()
	if err != nil {
		t.Fatal(err)
	}
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("unstable serialization:\n%s\n%s", firstJSON, secondJSON)
	}
	thirdJSON, err := first.MarshalStable()
	if err != nil {
		t.Fatal(err)
	}
	if string(firstJSON) != string(thirdJSON) {
		t.Fatal("serialization is not repeatable")
	}
	if !json.Valid(firstJSON) {
		t.Fatalf("invalid JSON: %s", firstJSON)
	}
}

func TestCanonicalJSON(t *testing.T) {
	raw := []byte(` { "z" : 2, "a" : { "b" : 1, "a" : 2 } } `)
	got, err := CanonicalJSON(raw)
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	if string(got) != `{"a":{"a":2,"b":1},"z":2}` {
		t.Fatalf("CanonicalJSON = %s", got)
	}

	large := []byte(`{"n":12345678901234567890}`)
	got, err = CanonicalJSON(large)
	if err != nil {
		t.Fatalf("CanonicalJSON large: %v", err)
	}
	if string(got) != string(large) {
		t.Fatalf("number was not preserved: %s", got)
	}

	if _, err := CanonicalJSON([]byte(`{bad`)); err == nil {
		t.Fatal("CanonicalJSON accepted invalid JSON")
	}
	if _, err := CanonicalJSON([]byte(`1 2`)); err == nil {
		t.Fatal("CanonicalJSON accepted multiple values")
	}
}

func TestToolCallCanonicalizeArguments(t *testing.T) {
	call := ToolCall{ID: "call-1", Name: "terminal", Arguments: json.RawMessage(` { "b" : 2, "a" : 1 } `)}
	got, err := call.CanonicalizeArguments()
	if err != nil {
		t.Fatalf("CanonicalizeArguments: %v", err)
	}
	if string(got) != `{"a":1,"b":2}` {
		t.Fatalf("canonical arguments = %s", got)
	}
	if _, err := (ToolCall{ID: "call-1"}).CanonicalizeArguments(); err == nil {
		t.Fatal("empty arguments canonicalized")
	}
}

func TestSerializeSessionAndEvent(t *testing.T) {
	session := Session{
		ID:             "sess-1",
		ConversationID: "conv-1",
		Source:         SourceCLI,
		Status:         SessionActive,
		Metadata:       map[string]string{"b": "2", "a": "1"},
	}
	first, err := MarshalStable(session)
	if err != nil {
		t.Fatal(err)
	}
	session.Metadata = map[string]string{"a": "1", "b": "2"}
	second, err := MarshalStable(session)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("session serialization unstable:\n%s\n%s", first, second)
	}
	if !strings.Contains(string(first), "conversation_id") {
		t.Fatalf("session JSON = %s", first)
	}
	event := Event{Type: EventTurnStarted, Data: json.RawMessage(`{"b":2,"a":1}`)}
	if _, err := MarshalStable(event); err != nil {
		t.Fatalf("event marshal: %v", err)
	}
}
