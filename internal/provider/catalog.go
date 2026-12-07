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
// budgeting, capability checks and cost estimation. Pricing is optional; a
// model without a price table reports zero cost.
type ModelInfo struct {
	ID                string   `json:"id"`
	Provider          string   `json:"provider,omitempty"`
	ContextWindow     int      `json:"context_window"`
	MaxOutputTokens   int      `json:"max_output_tokens"`
	SupportsTools     bool     `json:"supports_tools"`
	SupportsVision    bool     `json:"supports_vision"`
	SupportsReasoning bool     `json:"supports_reasoning"`
	SupportsStreaming bool     `json:"supports_streaming"`
	Pricing           *Pricing `json:"pricing,omitempty"`
	// Source identifies where the metadata came from: "builtin", "config" or
	// "conservative". Known is false only for conservative metadata.
	Source string `json:"source,omitempty"`
	// Known is false when the values came from ConservativeModelInfo rather
	// than an explicit catalog entry.
	Known bool `json:"known"`
}

// EstimateCost returns the estimated USD cost for usage under this model's
// price table. It returns zero when no pricing is configured.
func (m ModelInfo) EstimateCost(usage model.Usage) float64 {
	if m.Pricing == nil {
		return 0
	}
	return m.Pricing.Estimate(usage)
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
	if m.Pricing != nil {
		if err := m.Pricing.Validate(); err != nil {
			return model.WrapErrorf(model.CodeInvalidInput, "model_info.validate", err,
				"model %q pricing", m.ID)
		}
	}
	return nil
}

// ModelOverride is a partial metadata override for one resolved model. Zero
// numeric fields and nil capability pointers inherit the base metadata.
type ModelOverride struct {
	ContextWindow     int
	MaxOutputTokens   int
	SupportsTools     *bool
	SupportsVision    *bool
	SupportsReasoning *bool
	SupportsStreaming *bool
}

// Empty reports whether the override changes nothing.
func (o ModelOverride) Empty() bool {
	return o.ContextWindow == 0 && o.MaxOutputTokens == 0 &&
		o.SupportsTools == nil && o.SupportsVision == nil &&
		o.SupportsReasoning == nil && o.SupportsStreaming == nil
}

// Apply returns info with the override and config provenance applied.
func (o ModelOverride) Apply(info ModelInfo) ModelInfo {
	if o.ContextWindow > 0 {
		info.ContextWindow = o.ContextWindow
	}
	if o.MaxOutputTokens > 0 {
		info.MaxOutputTokens = o.MaxOutputTokens
	}
	if o.SupportsTools != nil {
		info.SupportsTools = *o.SupportsTools
	}
	if o.SupportsVision != nil {
		info.SupportsVision = *o.SupportsVision
	}
	if o.SupportsReasoning != nil {
		info.SupportsReasoning = *o.SupportsReasoning
	}
	if o.SupportsStreaming != nil {
		info.SupportsStreaming = *o.SupportsStreaming
	}
	info.Source = "config"
	info.Known = true
	return info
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
		Source:            "conservative",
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
	// Claude 5 family. Context and output limits follow the current Anthropic
	// model catalog; users can override them through model.metadata when a
	// provider or proxy exposes different limits.
	"claude-fable-5-2": {
		ID:                "claude-fable-5-2",
		ContextWindow:     1000000,
		MaxOutputTokens:   128000,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
	"claude-fable-5-1": {
		ID:                "claude-fable-5-1",
		ContextWindow:     1000000,
		MaxOutputTokens:   128000,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
	"claude-fable-5": {
		ID:                "claude-fable-5",
		ContextWindow:     1000000,
		MaxOutputTokens:   128000,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
	"claude-opus-5-5": {
		ID:                "claude-opus-5-5",
		ContextWindow:     1000000,
		MaxOutputTokens:   128000,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
	"claude-opus-5": {
		ID:                "claude-opus-5",
		ContextWindow:     1000000,
		MaxOutputTokens:   128000,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
	"claude-sonnet-5-5": {
		ID:                "claude-sonnet-5-5",
		ContextWindow:     1000000,
		MaxOutputTokens:   128000,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
	"claude-sonnet-5": {
		ID:                "claude-sonnet-5",
		ContextWindow:     1000000,
		MaxOutputTokens:   128000,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
	"claude-haiku-5-5": {
		ID:                "claude-haiku-5-5",
		ContextWindow:     1000000,
		MaxOutputTokens:   128000,
		SupportsTools:     true,
		SupportsVision:    true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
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
	// DeepSeek V4 models: 1M context and up to 384K output. Thinking-mode
	// reasoning is billed against the output budget, so a small
	// model.max_output_tokens truncates large tool calls.
	"deepseek-flash": {
		ID:                "deepseek-flash",
		ContextWindow:     1000000,
		MaxOutputTokens:   393216,
		SupportsTools:     true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
	"deepseek-v4-pro": {
		ID:                "deepseek-v4-pro",
		ContextWindow:     1000000,
		MaxOutputTokens:   393216,
		SupportsTools:     true,
		SupportsReasoning: true,
		SupportsStreaming: true,
		Known:             true,
	},
}
