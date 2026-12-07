package app

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
)

func writeAppAttachmentConfig(t *testing.T, home, baseURL string) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
  max_output_tokens: 500
  metadata:
    local/test-model:
      context_window: 100000
      max_output_tokens: 500
      supports_vision: true
attachments:
  enabled: true
providers:
  local:
    type: openai_chat
    base_url: %q
`, baseURL)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func appPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{B: 255, A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buffer.Bytes()
}

func TestRuntimeLocalAPIAttachmentUploadAndSubmit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"image accepted"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	home := t.TempDir()
	writeAppAttachmentConfig(t, home, server.URL)
	runtime := openTestRuntime(t, home)
	_, client := startTestAPI(t, runtime)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const key = "web:local:attachments"
	part, err := client.UploadAttachment(ctx, key, "shot.png", "image/png", appPNG(t))
	if err != nil {
		t.Fatalf("UploadAttachment: %v", err)
	}
	if part.Ref == "" || part.Type != model.ContentImage {
		t.Fatalf("uploaded part = %+v", part)
	}
	if _, err := client.SubmitContent(ctx, key, "look", []model.ContentPart{part}, false); err != nil {
		t.Fatalf("SubmitContent: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status, err := client.SessionStatus(ctx, key)
		if err == nil && status.State == "idle" && status.Messages >= 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("turn did not finish after attachment submission")
}
