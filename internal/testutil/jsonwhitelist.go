// Package testutil provides small assertions shared by tests.
package testutil

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// DecodeJSONMap decodes one JSON object for field assertions.
func DecodeJSONMap(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(payload, &object); err != nil {
		t.Fatalf("decode JSON object: %v\n%s", err, payload)
	}
	return object
}

// AssertAllowedFields decodes payload as one JSON object and fails when any
// top-level key is not in allowed. It returns the decoded object for further
// assertions.
func AssertAllowedFields(t *testing.T, payload []byte, allowed ...string) map[string]any {
	t.Helper()
	object := DecodeJSONMap(t, payload)
	AssertObjectAllowedFields(t, object, allowed...)
	return object
}

// AssertObjectAllowedFields checks top-level keys of an already decoded object.
func AssertObjectAllowedFields(t *testing.T, object map[string]any, allowed ...string) {
	t.Helper()
	set := make(map[string]struct{}, len(allowed))
	for _, field := range allowed {
		set[field] = struct{}{}
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		if _, ok := set[key]; !ok {
			keys = append(keys, key)
		}
	}
	if len(keys) > 0 {
		sort.Strings(keys)
		t.Fatalf("public JSON exposes unexpected field(s) %v; allowed=%v object=%v",
			keys, allowed, object)
	}
}

// AssertNoFields fails if any forbidden top-level key is present.
func AssertNoFields(t *testing.T, payload []byte, forbidden ...string) {
	t.Helper()
	AssertObjectNoFields(t, DecodeJSONMap(t, payload), forbidden...)
}

// AssertObjectNoFields checks an already decoded object for forbidden keys.
func AssertObjectNoFields(t *testing.T, object map[string]any, forbidden ...string) {
	t.Helper()
	for _, field := range forbidden {
		if _, ok := object[field]; ok {
			t.Fatalf("public JSON exposes forbidden internal field %q: %v", field, object)
		}
	}
}

// AssertNoFieldSubstrings fails if payload contains any quoted forbidden key.
func AssertNoFieldSubstrings(t *testing.T, payload []byte, forbidden ...string) {
	t.Helper()
	body := string(payload)
	for _, field := range forbidden {
		if strings.Contains(body, `"`+field+`"`) {
			t.Fatalf("public JSON exposes forbidden internal field %q: %s", field, body)
		}
	}
}
