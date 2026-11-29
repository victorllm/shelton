package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

const defaultToolSchema = `{"type":"object","properties":{},"additionalProperties":false}`

// normalizeToolSchema closes every object in an MCP input schema so it can be
// registered in Shelton's strict tool registry. Object schemas that omit
// additionalProperties are common in MCP; leaving them open would let the
// model send fields the server did not declare, so missing or true values are
// converted to false. Unsupported shapes (non-object roots, malformed
// properties, arrays without object items) are rejected here.
func normalizeToolSchema(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return json.RawMessage(defaultToolSchema), nil
	}
	value, err := decodeSchemaValue(raw)
	if err != nil {
		return nil, fmt.Errorf("decode input schema: %w", err)
	}
	root, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("input schema root must be an object")
	}
	if err := closeSchemaObjects(root, "schema", true); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("encode normalized input schema: %w", err)
	}
	return encoded, nil
}

func decodeSchemaValue(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values")
		}
		return nil, err
	}
	return value, nil
}

func closeSchemaObjects(schema map[string]any, path string, root bool) error {
	types, err := schemaTypes(schema, path)
	if err != nil {
		return err
	}
	object := containsString(types, "object")
	if len(types) == 0 {
		object = hasAny(schema, "properties", "required", "additionalProperties", "minProperties", "maxProperties")
	}
	if root {
		if !object || (len(types) != 0 && (len(types) != 1 || types[0] != "object")) {
			return fmt.Errorf("input schema root must declare type object")
		}
		if len(types) == 0 {
			schema["type"] = "object"
		}
	}
	if object {
		properties, ok := schema["properties"]
		if ok {
			propertiesMap, ok := properties.(map[string]any)
			if !ok {
				return fmt.Errorf("%s.properties must be an object", path)
			}
			for name, child := range propertiesMap {
				childSchema, ok := child.(map[string]any)
				if !ok {
					return fmt.Errorf("%s.properties.%s must be an object", path, name)
				}
				if err := closeSchemaObjects(childSchema, path+".properties."+name, false); err != nil {
					return err
				}
			}
		}
		schema["additionalProperties"] = false
	}

	if containsString(types, "array") {
		items, ok := schema["items"]
		if !ok {
			return fmt.Errorf("%s.items is required for array schemas", path)
		}
		itemSchema, ok := items.(map[string]any)
		if !ok {
			return fmt.Errorf("%s.items must be an object", path)
		}
		if err := closeSchemaObjects(itemSchema, path+".items", false); err != nil {
			return err
		}
	}

	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		raw, ok := schema[key]
		if !ok {
			continue
		}
		values, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("%s.%s must be an array", path, key)
		}
		for index, child := range values {
			childSchema, ok := child.(map[string]any)
			if !ok {
				return fmt.Errorf("%s.%s[%d] must be an object", path, key, index)
			}
			if err := closeSchemaObjects(childSchema, fmt.Sprintf("%s.%s[%d]", path, key, index), false); err != nil {
				return err
			}
		}
	}
	if raw, ok := schema["not"]; ok {
		childSchema, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s.not must be an object", path)
		}
		if err := closeSchemaObjects(childSchema, path+".not", false); err != nil {
			return err
		}
	}
	return nil
}

func schemaTypes(schema map[string]any, path string) ([]string, error) {
	raw, ok := schema["type"]
	if !ok {
		return nil, nil
	}
	switch value := raw.(type) {
	case string:
		return []string{value}, nil
	case []any:
		types := make([]string, 0, len(value))
		for _, item := range value {
			name, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s.type must contain strings", path)
			}
			types = append(types, name)
		}
		return types, nil
	default:
		return nil, fmt.Errorf("%s.type must be a string or array of strings", path)
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func hasAny(schema map[string]any, keys ...string) bool {
	for _, key := range keys {
		if _, ok := schema[key]; ok {
			return true
		}
	}
	return false
}
