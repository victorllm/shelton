package anthropic

import (
	"os"
	"path/filepath"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

const testAPIKey = "sk-ant-test-SECRET-1234567890"

func minimalRequest() provider.Request {
	return provider.Request{
		Model:    "claude-sonnet-5-5",
		Messages: []model.Message{model.UserMessage("hello")},
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

func float64Ptr(value float64) *float64 { return &value }
