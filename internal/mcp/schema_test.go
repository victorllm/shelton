package mcp

import (
	"encoding/json"
	"testing"
)

func decodeSchema(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode normalized schema: %v\n%s", err, raw)
	}
	return value
}

func objectAt(t *testing.T, value any, path string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, want object", path, value)
	}
	return object
}

func TestNormalizeToolSchemaDefaultsEmpty(t *testing.T) {
	for _, raw := range []string{"", "null", "  "} {
		normalized, err := normalizeToolSchema(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("normalize %q: %v", raw, err)
		}
		schema := decodeSchema(t, normalized)
		if schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Fatalf("default schema = %v", schema)
		}
	}
}

func TestNormalizeToolSchemaClosesNestedObjects(t *testing.T) {
	normalized, err := normalizeToolSchema(json.RawMessage(`{
		"type":"object",
		"properties":{
			"nested":{"properties":{"value":{"type":"string"}}},
			"list":{"type":"array","items":{"properties":{"x":{"type":"number"}}}},
			"choice":{"anyOf":[{"type":"object","properties":{"a":{"type":"string"}}}]}
		},
		"additionalProperties":true
	}`))
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	root := decodeSchema(t, normalized)
	if root["additionalProperties"] != false {
		t.Fatalf("root additionalProperties = %v", root["additionalProperties"])
	}
	properties := objectAt(t, root["properties"], "properties")
	nested := objectAt(t, properties["nested"], "nested")
	if nested["additionalProperties"] != false {
		t.Fatalf("nested = %v", nested)
	}
	list := objectAt(t, properties["list"], "list")
	items := objectAt(t, list["items"], "items")
	if items["additionalProperties"] != false {
		t.Fatalf("array items = %v", items)
	}
	choice := objectAt(t, properties["choice"], "choice")
	anyOf := choice["anyOf"].([]any)
	first := objectAt(t, anyOf[0], "anyOf[0]")
	if first["additionalProperties"] != false {
		t.Fatalf("anyOf branch = %v", first)
	}
}

func TestNormalizeToolSchemaAddsRootObjectType(t *testing.T) {
	normalized, err := normalizeToolSchema(json.RawMessage(`{"properties":{"x":{"type":"string"}}}`))
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	root := decodeSchema(t, normalized)
	if root["type"] != "object" {
		t.Fatalf("root type = %v, want object", root["type"])
	}
}

func TestNormalizeToolSchemaRejectsUnsupportedShapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"root string", `{"type":"string"}`},
		{"root union", `{"type":["object","null"]}`},
		{"root missing type but empty", `{}`},
		{"properties not object", `{"type":"object","properties":[]}`},
		{"property not object", `{"type":"object","properties":{"x":"string"}}`},
		{"array without items", `{"type":"object","properties":{"x":{"type":"array"}}}`},
		{"items not object", `{"type":"object","properties":{"x":{"type":"array","items":true}}}`},
		{"invalid json", `{"type":`},
		{"multiple values", `{} {}`},
		{"anyOf not array", `{"type":"object","anyOf":{}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizeToolSchema(json.RawMessage(tc.raw)); err == nil {
				t.Fatalf("normalize(%s) succeeded, want error", tc.raw)
			}
		})
	}
}
