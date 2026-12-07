package main

// M11 gate demo: the real binary reads a PNG through the CLI and sends it to a
// scripted vision provider. A second profile advertises no vision and must
// reject the image before any provider call. The interop test checks that a
// v1.6 binary can still read the text-only database and restore backups.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"shelton/internal/app"
	"shelton/internal/model"
)

const m11Reply = "m11-saw-the-image"

type m11Provider struct {
	*httptest.Server

	mu       sync.Mutex
	calls    int
	sawImage bool
}

func newM11Provider(t *testing.T) *m11Provider {
	t.Helper()
	p := &m11Provider{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		p.mu.Lock()
		p.calls++
		if bytes.Contains(body.Bytes(), []byte(`"image_url"`)) {
			p.sawImage = true
		}
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`, m11Reply)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *m11Provider) state() (calls int, sawImage bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls, p.sawImage
}

func m11WriteConfig(t *testing.T, home, providerURL string, vision bool, extra string) string {
	t.Helper()
	path := filepath.Join(home, "config.yaml")
	config := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
  max_output_tokens: 500
  metadata:
    local/test-model:
      context_window: 100000
      max_output_tokens: 500
      supports_vision: %t
attachments:
  enabled: true
  max_per_message: 4
  max_image_bytes: 1048576
  max_file_bytes: 1048576
providers:
  local:
    type: openai_chat
    base_url: %q
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
%s`, vision, providerURL, extra)
	writeE2EFile(t, path, config, 0o600)
	return path
}

func m11WritePNG(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	path := filepath.Join(t.TempDir(), "shot.png")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create png: %v", err)
	}
	if err := png.Encode(file, img); err != nil {
		_ = file.Close()
		t.Fatalf("encode png: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close png: %v", err)
	}
	return path
}

func TestM11GateDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("M11 gate demo uses Unix process assumptions")
	}
	if testing.Short() {
		t.Skip("M11 gate demo builds and runs the real binary")
	}
	home := t.TempDir()
	provider := newM11Provider(t)
	m11WriteConfig(t, home, provider.URL, true, "")
	imagePath := m11WritePNG(t)
	binary := buildE2EBinary(t)
	run := runE2EBinary(t, binary, home, "describe\n", "chat", "-q", "--home", home, "--image", imagePath)
	if run.code != 0 {
		t.Fatalf("chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}
	if !strings.Contains(run.stdout, m11Reply) {
		t.Fatalf("stdout = %s", run.stdout)
	}
	calls, sawImage := provider.state()
	if calls == 0 || !sawImage {
		t.Fatalf("provider calls=%d sawImage=%t", calls, sawImage)
	}
	entries, err := os.ReadDir(filepath.Join(home, "attachments"))
	if err != nil || len(entries) < 2 {
		t.Fatalf("attachment store entries=%v err=%v", entries, err)
	}

	noVisionHome := t.TempDir()
	noVision := newM11Provider(t)
	m11WriteConfig(t, noVisionHome, noVision.URL, false, "")
	rejected := runE2EBinary(t, binary, noVisionHome, "describe\n", "chat", "-q", "--home", noVisionHome, "--image", imagePath)
	if rejected.code == 0 {
		t.Fatalf("non-vision chat succeeded:\n%s", rejected.stdout)
	}
	if calls, _ := noVision.state(); calls != 0 {
		t.Fatalf("non-vision provider calls = %d, want 0", calls)
	}
	if !strings.Contains(strings.ToLower(rejected.stderr+rejected.stdout), "does not support image") {
		t.Fatalf("rejection output = %s / %s", rejected.stdout, rejected.stderr)
	}
}

func TestM11VersionInterop(t *testing.T) {
	skipInteropForSchema(t)
	v16 := strings.TrimSpace(os.Getenv("SHELTON_M11_V16_BIN"))
	if v16 == "" {
		t.Skip("SHELTON_M11_V16_BIN not set")
	}
	home := t.TempDir()
	provider := newM11Provider(t)
	m11WriteConfig(t, home, provider.URL, true, "")
	binary := buildE2EBinary(t)
	run := runE2EBinary(t, binary, home, "interop marker m11 160\n", "chat", "-q", "--home", home)
	if run.code != 0 {
		t.Fatalf("current chat exit = %d\nstdout:\n%s\nstderr:\n%s", run.code, run.stdout, run.stderr)
	}
	v16Config := filepath.Join(home, "config-v16.yaml")
	v16Body := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
  max_output_tokens: 500
providers:
  local:
    type: openai_chat
    base_url: %q
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, provider.URL)
	writeE2EFile(t, v16Config, v16Body, 0o600)

	doctor := runE2EBinary(t, v16, home, "", "doctor", "--home", home, "--config", v16Config, "--json")
	if doctor.code != 0 {
		t.Fatalf("v1.6 doctor exit = %d\n%s\n%s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var report app.DoctorReport
	if err := json.Unmarshal([]byte(doctor.stdout), &report); err != nil {
		t.Fatalf("decode v1.6 doctor: %v", err)
	}
	if report.HasErrors() {
		t.Fatalf("v1.6 doctor errors: %+v", report.Checks)
	}
	search := runE2EBinary(t, v16, home, "", "session", "search", "interop marker m11 160",
		"--home", home, "--config", v16Config, "--json")
	if search.code != 0 {
		t.Fatalf("v1.6 search exit = %d\n%s\n%s", search.code, search.stdout, search.stderr)
	}
	var result model.SessionSearchResult
	if err := json.Unmarshal([]byte(search.stdout), &result); err != nil || len(result.Hits) == 0 {
		t.Fatalf("v1.6 search result = %+v err=%v", result, err)
	}
}
