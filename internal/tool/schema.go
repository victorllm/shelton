package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"shelton/internal/model"
)

var knownSchemaTypes = map[string]bool{
	"object":  true,
	"array":   true,
	"string":  true,
	"number":  true,
	"integer": true,
	"boolean": true,
	"null":    true,
}

// compileSchema canonicalizes and validates a tool schema. The returned parsed
// value is used for argument validation and never mutated afterwards.
func compileSchema(raw json.RawMessage) (any, json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil, fmt.Errorf("schema is empty")
	}
	if len(raw) > DefaultMaxSchemaBytes {
		return nil, nil, fmt.Errorf("schema exceeds %d bytes", DefaultMaxSchemaBytes)
	}
	canonical, err := model.CanonicalJSON(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("schema: %w", err)
	}
	value, err := decodeJSONValue(canonical)
	if err != nil {
		return nil, nil, fmt.Errorf("schema: %w", err)
	}
	if err := checkSchema(value, "schema"); err != nil {
		return nil, nil, err
	}
	root, _ := value.(map[string]any)
	rootTypes, _ := schemaTypeNames(root, "schema")
	if len(rootTypes) != 1 || rootTypes[0] != "object" {
		return nil, nil, fmt.Errorf("schema root must declare type object")
	}
	return value, canonical, nil
}

func decodeJSONValue(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values are not supported")
		}
		return nil, err
	}
	return value, nil
}

// checkSchema validates the supported JSON Schema subset. Tool schemas must be
// closed objects (additionalProperties=false) at every object level so unknown
// model-generated fields are rejected rather than silently ignored.
func checkSchema(node any, path string) error {
	schema, ok := node.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be an object", path)
	}
	if _, ok := schema["$ref"]; ok {
		return fmt.Errorf("%s: $ref is not supported", path)
	}

	types, err := schemaTypeNames(schema, path)
	if err != nil {
		return err
	}
	isObject := containsString(types, "object") ||
		hasAnyKey(schema, "properties", "required", "additionalProperties", "minProperties", "maxProperties")
	if len(types) == 0 && !hasAnyKey(schema, "enum", "const", "anyOf", "oneOf", "allOf", "not") {
		if isObject {
			return fmt.Errorf("%s must declare type object", path)
		}
		return fmt.Errorf("%s must declare a type, enum, const or composition", path)
	}
	if isObject {
		if len(types) == 0 || !containsString(types, "object") {
			return fmt.Errorf("%s must declare type object", path)
		}
		properties, err := schemaProperties(schema, path)
		if err != nil {
			return err
		}
		required, err := schemaStringArray(schema, "required", path)
		if err != nil {
			return err
		}
		for _, name := range required {
			if _, ok := properties[name]; !ok {
				return fmt.Errorf("%s.required: property %q is not declared", path, name)
			}
		}

		additional, ok := schema["additionalProperties"]
		if !ok {
			return fmt.Errorf("%s.additionalProperties must be false", path)
		}
		allowed, ok := additional.(bool)
		if !ok || allowed {
			return fmt.Errorf("%s.additionalProperties must be false", path)
		}
		if err := checkCountKeywords(schema, path, "minProperties", "maxProperties"); err != nil {
			return err
		}
		for _, name := range sortedKeys(properties) {
			if err := checkSchema(properties[name], path+".properties."+name); err != nil {
				return err
			}
		}
	}

	if containsString(types, "array") {
		items, ok := schema["items"]
		if !ok {
			return fmt.Errorf("%s.items is required for array schemas", path)
		}
		if err := checkSchema(items, path+".items"); err != nil {
			return err
		}
		if err := checkCountKeywords(schema, path, "minItems", "maxItems"); err != nil {
			return err
		}
		if raw, ok := schema["uniqueItems"]; ok {
			if _, ok := raw.(bool); !ok {
				return fmt.Errorf("%s.uniqueItems must be a boolean", path)
			}
		}
	}

	if containsString(types, "string") {
		if err := checkCountKeywords(schema, path, "minLength", "maxLength"); err != nil {
			return err
		}
		if raw, ok := schema["pattern"]; ok {
			pattern, ok := raw.(string)
			if !ok {
				return fmt.Errorf("%s.pattern must be a string", path)
			}
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("%s.pattern is invalid: %v", path, err)
			}
		}
	}

	if containsString(types, "number") || containsString(types, "integer") {
		for _, key := range []string{"minimum", "maximum"} {
			raw, ok := schema[key]
			if !ok {
				continue
			}
			number, ok := raw.(json.Number)
			if !ok {
				return fmt.Errorf("%s.%s must be a number", path, key)
			}
			if _, err := strconv.ParseFloat(number.String(), 64); err != nil {
				return fmt.Errorf("%s.%s must be a finite number", path, key)
			}
		}
	}

	if raw, ok := schema["enum"]; ok {
		values, ok := raw.([]any)
		if !ok || len(values) == 0 {
			return fmt.Errorf("%s.enum must be a non-empty array", path)
		}
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		raw, ok := schema[key]
		if !ok {
			continue
		}
		values, ok := raw.([]any)
		if !ok || len(values) == 0 {
			return fmt.Errorf("%s.%s must be a non-empty array", path, key)
		}
		for i, value := range values {
			if err := checkSchema(value, fmt.Sprintf("%s.%s[%d]", path, key, i)); err != nil {
				return err
			}
		}
	}
	if raw, ok := schema["not"]; ok {
		if err := checkSchema(raw, path+".not"); err != nil {
			return err
		}
	}
	return nil
}

func schemaTypeNames(schema map[string]any, path string) ([]string, error) {
	raw, ok := schema["type"]
	if !ok {
		return nil, nil
	}
	switch value := raw.(type) {
	case string:
		if !knownSchemaTypes[value] {
			return nil, fmt.Errorf("%s.type %q is not supported", path, value)
		}
		return []string{value}, nil
	case []any:
		if len(value) == 0 {
			return nil, fmt.Errorf("%s.type must not be empty", path)
		}
		names := make([]string, 0, len(value))
		seen := make(map[string]bool, len(value))
		for _, item := range value {
			name, ok := item.(string)
			if !ok || !knownSchemaTypes[name] {
				return nil, fmt.Errorf("%s.type contains an unsupported value", path)
			}
			if seen[name] {
				return nil, fmt.Errorf("%s.type contains duplicate %q", path, name)
			}
			seen[name] = true
			names = append(names, name)
		}
		return names, nil
	default:
		return nil, fmt.Errorf("%s.type must be a string or array of strings", path)
	}
}

func schemaProperties(schema map[string]any, path string) (map[string]any, error) {
	raw, ok := schema["properties"]
	if !ok {
		return map[string]any{}, nil
	}
	properties, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s.properties must be an object", path)
	}
	for name := range properties {
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("%s.properties contains an empty name", path)
		}
	}
	return properties, nil
}

func schemaStringArray(schema map[string]any, key, path string) ([]string, error) {
	raw, ok := schema[key]
	if !ok {
		return nil, nil
	}
	values, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s must be an array of strings", path, key)
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		name, ok := value.(string)
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("%s.%s must contain non-empty strings", path, key)
		}
		if seen[name] {
			return nil, fmt.Errorf("%s.%s contains duplicate %q", path, key, name)
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

func checkCountKeywords(schema map[string]any, path string, keys ...string) error {
	var values [2]int64
	var present [2]bool
	for i, key := range keys {
		value, ok, err := schemaIntKeyword(schema, key, path)
		if err != nil {
			return err
		}
		values[i], present[i] = value, ok
	}
	if present[0] && present[1] && values[0] > values[1] {
		return fmt.Errorf("%s.%s must not exceed %s", path, keys[0], keys[1])
	}
	return nil
}

func schemaIntKeyword(schema map[string]any, key, path string) (int64, bool, error) {
	raw, ok := schema[key]
	if !ok {
		return 0, false, nil
	}
	number, ok := raw.(json.Number)
	if !ok {
		return 0, false, fmt.Errorf("%s.%s must be a non-negative integer", path, key)
	}
	parsed, err := strconv.ParseFloat(number.String(), 64)
	if err != nil || math.IsInf(parsed, 0) || math.IsNaN(parsed) ||
		parsed < 0 || math.Trunc(parsed) != parsed || parsed >= float64(math.MaxInt64) {
		return 0, false, fmt.Errorf("%s.%s must be a non-negative integer", path, key)
	}
	return int64(parsed), true, nil
}

func validateArguments(schema any, raw json.RawMessage) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("arguments are empty")
	}
	value, err := decodeJSONValue(raw)
	if err != nil {
		return fmt.Errorf("arguments are not valid JSON")
	}
	return validateValue(schema, value, "arguments")
}

func validateValue(schema any, value any, path string) error {
	object, ok := schema.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: invalid schema", path)
	}

	if expected, ok := object["const"]; ok && !jsonEqual(expected, value) {
		return fmt.Errorf("%s: value does not match const", path)
	}
	if allowed, ok := object["enum"].([]any); ok {
		matched := false
		for _, candidate := range allowed {
			if jsonEqual(candidate, value) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s: value is not one of the allowed values", path)
		}
	}
	if allOf, ok := object["allOf"].([]any); ok {
		for _, sub := range allOf {
			if err := validateValue(sub, value, path); err != nil {
				return err
			}
		}
	}
	if anyOf, ok := object["anyOf"].([]any); ok {
		matched := false
		for _, sub := range anyOf {
			if validateValue(sub, value, path) == nil {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s: value does not match any allowed schema", path)
		}
	}
	if oneOf, ok := object["oneOf"].([]any); ok {
		matched := 0
		for _, sub := range oneOf {
			if validateValue(sub, value, path) == nil {
				matched++
			}
		}
		if matched != 1 {
			return fmt.Errorf("%s: value must match exactly one allowed schema", path)
		}
	}
	if sub, ok := object["not"]; ok && validateValue(sub, value, path) == nil {
		return fmt.Errorf("%s: value matches a forbidden schema", path)
	}

	types, err := schemaTypeNames(object, path)
	if err != nil {
		return err
	}
	if len(types) == 0 {
		// A schema without a type is fully described by const/enum/composition.
		return nil
	}
	matched := false
	for _, name := range types {
		if valueHasType(value, name) {
			matched = true
			break
		}
	}
	if !matched {
		return fmt.Errorf("%s: expected %s, got %s",
			path, strings.Join(types, " or "), valueTypeName(value))
	}

	switch typed := value.(type) {
	case map[string]any:
		return validateObject(object, typed, path)
	case []any:
		return validateArray(object, typed, path)
	case string:
		return validateString(object, typed, path)
	case json.Number:
		return validateNumber(object, typed, types, path)
	default:
		return nil
	}
}

func validateObject(schema map[string]any, value map[string]any, path string) error {
	required, err := schemaStringArray(schema, "required", path)
	if err != nil {
		return err
	}
	for _, name := range required {
		if _, ok := value[name]; !ok {
			return fmt.Errorf("%s.%s: required property is missing", path, name)
		}
	}

	properties, _ := schema["properties"].(map[string]any)
	for _, name := range sortedKeys(properties) {
		item, ok := value[name]
		if !ok {
			continue
		}
		if err := validateValue(properties[name], item, path+"."+name); err != nil {
			return err
		}
	}

	if minimum, ok, err := schemaIntKeyword(schema, "minProperties", path); err != nil {
		return err
	} else if ok && int64(len(value)) < minimum {
		return fmt.Errorf("%s: has %d properties, want at least %d", path, len(value), minimum)
	}
	if maximum, ok, err := schemaIntKeyword(schema, "maxProperties", path); err != nil {
		return err
	} else if ok && int64(len(value)) > maximum {
		return fmt.Errorf("%s: has %d properties, want at most %d", path, len(value), maximum)
	}

	for _, name := range sortedKeys(value) {
		if _, ok := properties[name]; !ok {
			return fmt.Errorf("%s.%s: unknown property", path, name)
		}
	}
	return nil
}

func validateArray(schema map[string]any, value []any, path string) error {
	if minimum, ok, err := schemaIntKeyword(schema, "minItems", path); err != nil {
		return err
	} else if ok && int64(len(value)) < minimum {
		return fmt.Errorf("%s: has %d items, want at least %d", path, len(value), minimum)
	}
	if maximum, ok, err := schemaIntKeyword(schema, "maxItems", path); err != nil {
		return err
	} else if ok && int64(len(value)) > maximum {
		return fmt.Errorf("%s: has %d items, want at most %d", path, len(value), maximum)
	}

	if items, ok := schema["items"]; ok {
		for i, item := range value {
			if err := validateValue(items, item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	if unique, _ := schema["uniqueItems"].(bool); unique {
		for i := 0; i < len(value); i++ {
			for j := i + 1; j < len(value); j++ {
				if jsonEqual(value[i], value[j]) {
					return fmt.Errorf("%s[%d]: duplicate item", path, j)
				}
			}
		}
	}
	return nil
}

func validateString(schema map[string]any, value, path string) error {
	length := int64(utf8.RuneCountInString(value))
	if minimum, ok, err := schemaIntKeyword(schema, "minLength", path); err != nil {
		return err
	} else if ok && length < minimum {
		return fmt.Errorf("%s: length %d is less than %d", path, length, minimum)
	}
	if maximum, ok, err := schemaIntKeyword(schema, "maxLength", path); err != nil {
		return err
	} else if ok && length > maximum {
		return fmt.Errorf("%s: length %d is greater than %d", path, length, maximum)
	}
	if raw, ok := schema["pattern"]; ok {
		pattern, _ := raw.(string)
		matched, err := regexp.MatchString(pattern, value)
		if err != nil {
			return fmt.Errorf("%s: invalid pattern", path)
		}
		if !matched {
			return fmt.Errorf("%s: value does not match the required pattern", path)
		}
	}
	return nil
}

func validateNumber(schema map[string]any, value json.Number, types []string, path string) error {
	if containsString(types, "integer") && !containsString(types, "number") && !numberIsIntegral(value) {
		return fmt.Errorf("%s: expected integer, got %s", path, value.String())
	}
	number, err := value.Float64()
	if err != nil {
		return fmt.Errorf("%s: invalid number", path)
	}
	if raw, ok := schema["minimum"]; ok {
		minimum, _ := raw.(json.Number)
		limit, err := minimum.Float64()
		if err != nil {
			return fmt.Errorf("%s: invalid minimum", path)
		}
		if number < limit {
			return fmt.Errorf("%s: value %s is less than the minimum %s", path, value.String(), minimum.String())
		}
	}
	if raw, ok := schema["maximum"]; ok {
		maximum, _ := raw.(json.Number)
		limit, err := maximum.Float64()
		if err != nil {
			return fmt.Errorf("%s: invalid maximum", path)
		}
		if number > limit {
			return fmt.Errorf("%s: value %s is greater than the maximum %s", path, value.String(), maximum.String())
		}
	}
	return nil
}

func valueHasType(value any, name string) bool {
	switch name {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	case "number":
		_, ok := value.(json.Number)
		return ok
	case "integer":
		number, ok := value.(json.Number)
		return ok && numberIsIntegral(number)
	default:
		return false
	}
}

func numberIsIntegral(value json.Number) bool {
	text := value.String()
	if !strings.ContainsAny(text, ".eE") {
		// A plain integer literal is integral regardless of magnitude; it is
		// parsed only when a schema constraint needs its value.
		return true
	}
	parsed, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(parsed, 0) || math.IsNaN(parsed) {
		return false
	}
	return math.Trunc(parsed) == parsed
}

func valueTypeName(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "unknown"
	}
}

func jsonEqual(left, right any) bool {
	switch value := left.(type) {
	case nil:
		return right == nil
	case bool:
		other, ok := right.(bool)
		return ok && value == other
	case string:
		other, ok := right.(string)
		return ok && value == other
	case json.Number:
		other, ok := right.(json.Number)
		if !ok {
			return false
		}
		if value.String() == other.String() {
			return true
		}
		left, leftErr := strconv.ParseFloat(value.String(), 64)
		rightNumber, rightErr := strconv.ParseFloat(other.String(), 64)
		if leftErr != nil || rightErr != nil {
			return false
		}
		return left == rightNumber
	case []any:
		other, ok := right.([]any)
		if !ok || len(value) != len(other) {
			return false
		}
		for i := range value {
			if !jsonEqual(value[i], other[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		other, ok := right.(map[string]any)
		if !ok || len(value) != len(other) {
			return false
		}
		for key, item := range value {
			otherItem, ok := other[key]
			if !ok || !jsonEqual(item, otherItem) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func hasAnyKey(schema map[string]any, keys ...string) bool {
	for _, key := range keys {
		if _, ok := schema[key]; ok {
			return true
		}
	}
	return false
}

func sortedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
