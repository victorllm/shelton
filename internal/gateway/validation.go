package gateway

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
)

const (
	maxEnvelopeBytes         = 256 * 1024
	maxTextBytes             = 64 * 1024
	maxAttachments           = 16
	maxAttachmentRefBytes    = 1024
	maxMetadataBytes         = 16 * 1024
	maxMetadataDepth         = 16
	maxRawRefBytes           = 1024
	maxIdempotencyKeyBytes   = 256
	maxChannelNameBytes      = 64
	maxAccountBytes          = 256
	maxPeerBytes             = 256
	maxThreadBytes           = 256
	maxPlatformMessageBytes  = 256
	maxScopes                = 32
	maxScopeBytes            = 128
	maxSessionKeyBytes       = 256
	maxAgentProfileBytes     = 128
	maxAttachmentNameBytes   = 256
	maxMIMETypeBytes         = 128
	maxTraceFieldBytes       = 256
	maxMetadataValueNodes    = 4096
	maxWorkspaceBytes        = 1024
	maxReceiptMessageIDs     = 64
	maxReceiptMessageIDBytes = 256
)

var scopePrefixes = []string{"session:", "toolset:", "approval:", "delivery:"}

var sensitiveMetadataKeys = map[string]struct{}{
	"authorization": {},
	"bearer":        {},
	"cookie":        {},
	"credential":    {},
	"credentials":   {},
	"password":      {},
	"passwd":        {},
	"private_key":   {},
	"secret":        {},
	"secret_key":    {},
	"access_key":    {},
	"access_token":  {},
	"api_key":       {},
	"apikey":        {},
	"client_secret": {},
	"id_token":      {},
	"refresh_token": {},
	"session_token": {},
	"set_cookie":    {},
	"token":         {},
}

var sensitiveMetadataSuffixes = []string{
	"_api_key",
	"_password",
	"_private_key",
	"_secret",
	"_token",
}

func validGatewayID(id, prefix string) bool {
	if len(id) != len(prefix)+32 || !strings.HasPrefix(id, prefix) {
		return false
	}
	for _, r := range id[len(prefix):] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func validChannelName(name string) bool {
	if name == "" || len(name) > maxChannelNameBytes {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validText(value string, min, max int) bool {
	if len(value) < min || len(value) > max || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r == 0 || r == 0x7f {
			return false
		}
		if r < 0x20 && r != '\n' && r != '\t' && r != '\r' {
			return false
		}
	}
	return true
}

func validMachineText(value string, min, max int) bool {
	if len(value) < min || len(value) > max || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validScope(scope string) bool {
	if len(scope) == 0 || len(scope) > maxScopeBytes || !validMachineText(scope, 1, maxScopeBytes) {
		return false
	}
	for _, prefix := range scopePrefixes {
		if strings.HasPrefix(scope, prefix) && len(scope) > len(prefix) {
			return true
		}
	}
	return false
}

func validateUTC(field string, value time.Time) error {
	if value.IsZero() {
		return invalidEnvelope("%s is required", field)
	}
	if _, offset := value.Zone(); offset != 0 {
		return invalidEnvelope("%s must be UTC", field)
	}
	return nil
}

func validateOptionalUTC(field string, value time.Time) error {
	if value.IsZero() {
		return nil
	}
	if _, offset := value.Zone(); offset != 0 {
		return invalidEnvelope("%s must be UTC", field)
	}
	return nil
}

func validateMetadata(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	canonical, err := model.CanonicalJSON(raw)
	if err != nil {
		return invalidEnvelope("content.metadata is not valid JSON")
	}
	if len(canonical) > maxMetadataBytes {
		return invalidEnvelope("content.metadata exceeds %d bytes", maxMetadataBytes)
	}
	var value any
	if err := json.Unmarshal(canonical, &value); err != nil {
		return invalidEnvelope("content.metadata is not valid JSON")
	}
	object, ok := value.(map[string]any)
	if !ok {
		return invalidEnvelope("content.metadata must be a JSON object")
	}
	nodes := 0
	return validateMetadataValue(object, 0, &nodes)
}

func validateMetadataValue(value any, depth int, nodes *int) error {
	*nodes++
	if *nodes > maxMetadataValueNodes {
		return invalidEnvelope("content.metadata is too large")
	}
	if depth > maxMetadataDepth {
		return invalidEnvelope("content.metadata is nested too deeply")
	}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if !validMachineText(key, 1, 128) {
				return invalidEnvelope("content.metadata has an invalid key")
			}
			if sensitiveMetadataKey(key) {
				return invalidEnvelope("content.metadata contains a sensitive field")
			}
			if err := validateMetadataValue(child, depth+1, nodes); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := validateMetadataValue(child, depth+1, nodes); err != nil {
				return err
			}
		}
	}
	return nil
}

func sensitiveMetadataKey(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	normalized = strings.ReplaceAll(normalized, "-", "_")
	if _, ok := sensitiveMetadataKeys[normalized]; ok {
		return true
	}
	for _, suffix := range sensitiveMetadataSuffixes {
		if strings.HasSuffix(normalized, suffix) {
			return true
		}
	}
	return false
}
