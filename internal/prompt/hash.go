package prompt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"shelton/internal/model"
	"shelton/internal/provider"
)

// toolFingerprint is the stable representation hashed for a tool schema. It
// deliberately mirrors the fields sent to providers, with canonical JSON
// parameters so formatting differences do not invalidate prompt caches.
type toolFingerprint struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// fingerprintTools validates tools, canonicalizes their schemas, and returns
// the stable JSON used for both hashing and token estimation.
func fingerprintTools(tools []provider.ToolDefinition) ([]byte, string, error) {
	if len(tools) == 0 {
		return nil, "", nil
	}

	fingerprints := make([]toolFingerprint, 0, len(tools))
	seen := make(map[string]bool, len(tools))
	for i, tool := range tools {
		if err := tool.Validate(); err != nil {
			return nil, "", model.WrapErrorf(model.CodeInvalidInput, "prompt.tools", err, "tool %d", i)
		}
		if seen[tool.Name] {
			return nil, "", model.NewError(model.CodeInvalidInput, "prompt.tools",
				fmt.Sprintf("duplicate tool definition %q", tool.Name))
		}
		seen[tool.Name] = true

		parameters := tool.Parameters
		if len(parameters) > 0 {
			canonical, err := model.CanonicalJSON(parameters)
			if err != nil {
				return nil, "", model.WrapErrorf(model.CodeInvalidInput, "prompt.tools", err,
					"tool %q parameters", tool.Name)
			}
			parameters = json.RawMessage(canonical)
		}
		fingerprints = append(fingerprints, toolFingerprint{
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  parameters,
		})
	}

	encoded, err := model.MarshalStable(fingerprints)
	if err != nil {
		return nil, "", model.WrapErrorf(model.CodeInternal, "prompt.tools", err, "encode tool schemas")
	}
	sum := sha256.Sum256(encoded)
	return encoded, hex.EncodeToString(sum[:]), nil
}

// hashBlocks returns the SHA-256 of the stable JSON encoding of the block list.
// The hash covers block order, kind, text, and cacheability, but not snapshot
// metadata such as CreatedAt.
func hashBlocks(blocks []Block) (string, error) {
	encoded, err := model.MarshalStable(blocks)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInternal, "prompt.hash", err, "encode blocks")
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func validHash(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}
