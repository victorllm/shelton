package tool

import (
	"encoding/json"
	"testing"
)

func compileTestSchema(t testing.TB, raw string) any {
	t.Helper()
	schema, _, err := compileSchema(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("compileSchema() error = %v", err)
	}
	return schema
}

func TestValidateArgumentsSchemaFeatures(t *testing.T) {
	tests := []struct {
		name   string
		schema string
		args   string
		valid  bool
	}{
		{
			name:   "union null",
			schema: `{"type":"object","properties":{"value":{"type":["string","null"]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":null}`,
			valid:  true,
		},
		{
			name:   "union mismatch",
			schema: `{"type":"object","properties":{"value":{"type":["string","null"]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":42}`,
		},
		{
			name:   "const object",
			schema: `{"type":"object","properties":{"value":{"const":{"mode":"fast"}}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":{"mode":"fast"}}`,
			valid:  true,
		},
		{
			name:   "const object mismatch",
			schema: `{"type":"object","properties":{"value":{"const":{"mode":"fast"}}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":{"mode":"slow"}}`,
		},
		{
			name:   "const numeric equality",
			schema: `{"type":"object","properties":{"value":{"const":1}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":1.0}`,
			valid:  true,
		},
		{
			name:   "enum object",
			schema: `{"type":"object","properties":{"value":{"enum":[{"a":1}]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":{"a":1}}`,
			valid:  true,
		},
		{
			name:   "anyOf match",
			schema: `{"type":"object","properties":{"value":{"anyOf":[{"type":"string"},{"type":"integer"}]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":3}`,
			valid:  true,
		},
		{
			name:   "anyOf mismatch",
			schema: `{"type":"object","properties":{"value":{"anyOf":[{"type":"string"},{"type":"integer"}]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":true}`,
		},
		{
			name:   "oneOf single match",
			schema: `{"type":"object","properties":{"value":{"oneOf":[{"type":"string"},{"type":"integer"}]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":3}`,
			valid:  true,
		},
		{
			name:   "oneOf multiple matches",
			schema: `{"type":"object","properties":{"value":{"oneOf":[{"type":"integer"},{"type":"number"}]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":3}`,
		},
		{
			name:   "not forbids value",
			schema: `{"type":"object","properties":{"value":{"type":"integer","not":{"const":1}}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":1}`,
		},
		{
			name:   "not allows value",
			schema: `{"type":"object","properties":{"value":{"type":"integer","not":{"const":1}}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":2}`,
			valid:  true,
		},
		{
			name:   "allOf valid",
			schema: `{"type":"object","properties":{"value":{"type":"number","allOf":[{"type":"number","minimum":1},{"type":"number","maximum":10}]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":5}`,
			valid:  true,
		},
		{
			name:   "allOf out of range",
			schema: `{"type":"object","properties":{"value":{"type":"number","allOf":[{"type":"number","minimum":1},{"type":"number","maximum":10}]}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":11}`,
		},
		{
			name:   "unique numbers",
			schema: `{"type":"object","properties":{"value":{"type":"array","items":{"type":"number"},"uniqueItems":true}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":[1,1.0]}`,
		},
		{
			name:   "min properties",
			schema: `{"type":"object","properties":{"value":{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":false,"minProperties":1}},"required":["value"],"additionalProperties":false}`,
			args:   `{"value":{}}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			schema := compileTestSchema(t, test.schema)
			err := validateArguments(schema, json.RawMessage(test.args))
			if test.valid && err != nil {
				t.Fatalf("validateArguments(%s) = %v, want success", test.args, err)
			}
			if !test.valid && err == nil {
				t.Fatalf("validateArguments(%s) = nil, want error", test.args)
			}
		})
	}
}

func FuzzValidateArgumentsDoesNotPanic(f *testing.F) {
	const schemaJSON = `{
		"type": "object",
		"properties": {
			"message": {"type": "string"},
			"count": {"type": "integer", "minimum": 0},
			"tags": {"type": "array", "items": {"type": "string"}, "uniqueItems": true},
			"mode": {"enum": ["a", "b", {"nested": true}]},
			"config": {
				"type": "object",
				"properties": {"enabled": {"type": "boolean"}},
				"additionalProperties": false
			}
		},
		"additionalProperties": false
	}`
	schema := compileTestSchema(f, schemaJSON)
	for _, seed := range []string{
		`{}`,
		`{"message":"hi","count":1,"tags":["a"],"mode":"a"}`,
		`{`,
		`{"count":1e999999999}`,
		`{"config":{"enabled":true}}`,
		`null`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, args []byte) {
		_ = validateArguments(schema, json.RawMessage(args))
	})
}
