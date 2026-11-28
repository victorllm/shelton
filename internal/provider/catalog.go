package provider

import (
	"fmt"
	"strings"

	"shelton/internal/model"
)

// Conservative metadata used when a model is not in the catalog. A small
// context window keeps the agent well inside limits for unknown endpoints.
const (
	DefaultContextWindow   = 32768
	DefaultMaxOutputTokens = 8192
)

// ModelInfo is the provider-independent metadata the agent needs for prompt
// budgeting and capability checks. Pricing and tokenizer family are added in a
// later milestone when usage accounting is implemented.
type ModelInfo struct {
	ID                string `json:"id"`
	Provider          string `json:"provider,omitempty"`
	ContextWindow     int    `json:"context_window"`
	MaxOutputTokens   int    `json:"max_output_tokens"`
	SupportsTools     bool   `json:"supports_tools"`
	SupportsVision    bool   `json:"supports_vision"`
	SupportsReasoning bool   `json:"supports_reasoning"`
	SupportsStreaming bool   `json:"supports_streaming"`
	// Known is false when the values came from ConservativeModelInfo rather
	// than an explicit catalog entry.
	Known bool `json:"known"`
}

// Validate checks the metadata needed for context planning.
func (m ModelInfo) Validate() error {
	if strings.TrimSpace(m.ID) == "" {
		return model.NewError(model.CodeInvalidInput, "model_info.validate", "model id is empty")
	}
	if m.Provider != "" {
		if err := validateName("provider", m.Provider); err != nil {
			return err
		}
	}
	if m.ContextWindow <= 0 {
		return model.NewError(model.CodeInvalidInput, "model_info.validate",
			fmt.Sprintf("model %q context window must be positive", m.ID))
	}
	if m.MaxOutputTokens <= 0 {
		return model.NewError(model.CodeInvalidInput, "model_info.validate",
			fmt.Sprintf("model %q max output tokens must be positive", m.ID))
	}
	if m.MaxOutputTokens > m.ContextWindow {
		return model.NewError(model.CodeInvalidInput, "model_info.validate",
			fmt.Sprintf("model %q max output tokens exceed its context window", m.ID))
	}
	return nil
}

// ConservativeModelInfo returns safe metadata for an unknown model. The result
// is marked Known=false so callers can log or warn about the fallback.
func ConservativeModelInfo(id string) ModelInfo {
	return ModelInfo{
		ID:                id,
		ContextWindow:     DefaultContextWindow,
		MaxOutputTokens:   DefaultMaxOutputTokens,
		SupportsTools:     true,
		SupportsStreaming: true,
		Known:             false,
	}
}

// BuiltinModels returns a copy of the built-in model catalog. Keys are model
// ids; provider-specific overrides are registered on a Router.
func BuiltinModels() map[string]ModelInfo {
	models := make(map[string]ModelInfo, len(builtinModels))
	for id, info := range builtinModels {
		models[id] = info
	}
	return models
}

var builtinModels = map[string]ModelInfo{
	"gpt-4o": {
		ID:                "gpt-4o",
		ContextWindow:     128000,
		MaxOutputTokens:   16384,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsStreaming: true,
		Known:             true,
	},
	"gpt-4o-mini": {
		ID:                "gpt-4o-mini",
		ContextWindow:     128000,
		MaxOutputTokens:   16384,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsStreaming: true,
		Known:             true,
	},
	"deepseek-chat": {
		ID:                "deepseek-chat",
		ContextWindow:     65536,
		MaxOutputTokens:   8192,
		SupportsTools:     true,
		SupportsStreaming: true,
		Known:             true,
	},
	"deepseek-reasoner": {
		ID:                "deepseek-reasoner",
		ContextWindow:     65536,
		MaxOutputTokens:   8192,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
}
