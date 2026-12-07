package provider

import (
	"testing"

	"shelton/internal/model"
)

func TestModelInfoValidate(t *testing.T) {
	valid := ModelInfo{
		ID:              "model",
		ContextWindow:   1000,
		MaxOutputTokens: 100,
	}
	tests := []struct {
		name     string
		info     ModelInfo
		wantCode model.ErrorCode
	}{
		{name: "valid", info: valid},
		{
			name: "empty id",
			info: func() ModelInfo {
				m := valid
				m.ID = " "
				return m
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "zero context",
			info: func() ModelInfo {
				m := valid
				m.ContextWindow = 0
				return m
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "zero max output",
			info: func() ModelInfo {
				m := valid
				m.MaxOutputTokens = 0
				return m
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "max output exceeds context",
			info: func() ModelInfo {
				m := valid
				m.MaxOutputTokens = m.ContextWindow + 1
				return m
			}(),
			wantCode: model.CodeInvalidInput,
		},
		{
			name: "invalid provider name",
			info: func() ModelInfo {
				m := valid
				m.Provider = "bad/name"
				return m
			}(),
			wantCode: model.CodeInvalidInput,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.info.Validate()
			if test.wantCode == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if !model.IsCode(err, test.wantCode) {
				t.Fatalf("Validate() = %v, want code %s", err, test.wantCode)
			}
		})
	}
}

func TestConservativeModelInfoIsSafeAndValid(t *testing.T) {
	info := ConservativeModelInfo("unknown-model")
	if err := info.Validate(); err != nil {
		t.Fatalf("conservative info invalid: %v", err)
	}
	if info.Known {
		t.Error("conservative info must be marked unknown")
	}
	if info.ContextWindow != DefaultContextWindow || info.MaxOutputTokens != DefaultMaxOutputTokens {
		t.Errorf("context/output = %d/%d, want %d/%d",
			info.ContextWindow, info.MaxOutputTokens, DefaultContextWindow, DefaultMaxOutputTokens)
	}
	if !info.SupportsTools || !info.SupportsStreaming {
		t.Error("conservative info should allow tools and streaming")
	}
	if info.SupportsVision || info.SupportsReasoning {
		t.Error("conservative info should not claim vision or reasoning")
	}
}

func TestBuiltinModelsAreValidAndCopied(t *testing.T) {
	models := BuiltinModels()
	if len(models) == 0 {
		t.Fatal("builtin model catalog is empty")
	}
	for id, info := range models {
		if info.ID != id {
			t.Errorf("catalog key %q does not match id %q", id, info.ID)
		}
		if err := info.Validate(); err != nil {
			t.Errorf("builtin model %q invalid: %v", id, err)
		}
		if !info.Known {
			t.Errorf("builtin model %q is not marked known", id)
		}
	}

	models["gpt-4o"] = ModelInfo{}
	if again := BuiltinModels(); again["gpt-4o"].ContextWindow == 0 {
		t.Error("BuiltinModels returned the shared map")
	}
}

func TestCatalogIncludesClaude5Models(t *testing.T) {
	models := BuiltinModels()
	for _, id := range []string{
		"claude-fable-5-2", "claude-fable-5-1", "claude-fable-5",
		"claude-opus-5-5", "claude-opus-5",
		"claude-sonnet-5-5", "claude-sonnet-5", "claude-haiku-5-5",
	} {
		info, ok := models[id]
		if !ok {
			t.Fatalf("catalog is missing %q", id)
		}
		if !info.Known || !info.SupportsTools || !info.SupportsVision ||
			!info.SupportsReasoning || !info.SupportsStreaming {
			t.Errorf("%q capabilities = %#v", id, info)
		}
		if info.ContextWindow != 1000000 || info.MaxOutputTokens != 128000 {
			t.Errorf("%q window/output = %d/%d, want 1000000/128000",
				id, info.ContextWindow, info.MaxOutputTokens)
		}
	}
}

func TestCatalogIncludesCurrentDeepSeekModels(t *testing.T) {
	models := BuiltinModels()
	for _, id := range []string{"deepseek-flash", "deepseek-v4-pro"} {
		info, ok := models[id]
		if !ok {
			t.Fatalf("catalog is missing %q", id)
		}
		if !info.Known || !info.SupportsTools || !info.SupportsReasoning || !info.SupportsStreaming {
			t.Errorf("%q capabilities = %#v", id, info)
		}
		if info.MaxOutputTokens <= DefaultMaxOutputTokens {
			t.Errorf("%q max output = %d, want more than the conservative default %d",
				id, info.MaxOutputTokens, DefaultMaxOutputTokens)
		}
	}
}
