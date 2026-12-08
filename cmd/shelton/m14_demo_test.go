package main

// M14 gate demo: a real serve process runs one scripted turn and exposes the
// new duration histograms without leaking prompt or session text.

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"shelton/internal/localapi"
)

func TestM14GateDemo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("M14 gate demo uses loopback TCP and Unix process assumptions")
	}
	if testing.Short() {
		t.Skip("M14 gate demo builds and runs the real binary")
	}
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newM7Provider(t)
	m7WriteConfig(t, home, workspace, provider.URL)
	binary := buildE2EBinary(t)
	_, baseURL, token := startM7Serve(t, binary, home)
	client, err := localapi.NewTCPClient(baseURL, token)
	if err != nil {
		t.Fatalf("new TCP client: %v", err)
	}
	streamCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	stream, err := client.Subscribe(streamCtx, m7Key)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer stream.Close()
	turn := m7Submit(t, context.Background(), client, stream, "m14 histogram smoke")
	if !strings.Contains(turn.text, "ack-") {
		t.Fatalf("turn text = %q", turn.text)
	}
	m7WaitFor(t, 10*time.Second, "turn histogram", func() bool {
		status, _, body := m7MetricsRequest(t, baseURL, token)
		return status == 200 &&
			strings.Contains(body, "# TYPE shelton_turn_duration_seconds histogram") &&
			strings.Contains(body, `shelton_turn_duration_seconds_count{source="runtime",status="completed"} 1`) &&
			strings.Contains(body, `shelton_provider_request_duration_seconds_count{provider="local",status="ok"} 1`)
	})
	_, _, body := m7MetricsRequest(t, baseURL, token)
	if strings.Contains(body, m7Key) || strings.Contains(body, "m14 histogram smoke") {
		t.Fatalf("metrics leaked session or prompt text:\n%s", body)
	}
}
