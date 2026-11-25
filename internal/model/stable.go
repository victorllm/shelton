package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// MarshalStable serializes v with encoding/json, which emits struct fields in
// declaration order and sorts map keys. Callers must not iterate maps to build
// JSON by hand when stable output matters (prompt caching, hashes, storage).
func MarshalStable(v any) ([]byte, error) {
	return json.Marshal(v)
}

// MarshalStable serializes a message using MarshalStable.
func (m Message) MarshalStable() ([]byte, error) {
	return MarshalStable(m)
}

// CanonicalJSON re-encodes raw JSON with sorted object keys and compact
// whitespace. Numbers are preserved via json.Number rather than float64.
func CanonicalJSON(raw []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, WrapErrorf(CodeInvalidInput, "json.canonicalize", err, "decode JSON")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, NewError(CodeInvalidInput, "json.canonicalize", "multiple JSON values are not supported")
		}
		return nil, WrapErrorf(CodeInvalidInput, "json.canonicalize", err, "decode trailing JSON")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, WrapErrorf(CodeInvalidInput, "json.canonicalize", err, "encode JSON")
	}
	return encoded, nil
}

// CanonicalizeArguments returns canonical JSON for a tool call's arguments.
// It is useful before storing or hashing provider responses.
func (c ToolCall) CanonicalizeArguments() (json.RawMessage, error) {
	if len(c.Arguments) == 0 {
		return nil, NewError(CodeInvalidMessage, "tool_call.canonicalize", fmt.Sprintf("tool call %s has no arguments", c.ID))
	}
	raw, err := CanonicalJSON(c.Arguments)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}
