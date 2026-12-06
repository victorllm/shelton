package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/model"
)

type serveProcess struct {
	cancel   context.CancelFunc
	exited   chan struct{}
	stopOnce sync.Once
	err      error
}

func startServeProcess(t *testing.T, home, socket string, errOut *syncBuffer) *serveProcess {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	process := &serveProcess{cancel: cancel, exited: make(chan struct{})}
	go func() {
		process.err = Serve(ctx, ServeOptions{
			Home:    home,
			Version: "test",
			Socket:  socket,
			Err:     errOut,
		})
		close(process.exited)
	}()
	t.Cleanup(func() { process.stop(t) })

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socket); err == nil {
			return process
		}
		select {
		case <-process.exited:
			t.Fatalf("shelton serve exited before creating the socket: %v\nstderr: %s",
				process.err, errOut.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatalf("unix socket %s did not appear; stderr: %s", socket, errOut.String())
	return nil
}

func (p *serveProcess) stop(t *testing.T) error {
	t.Helper()
	p.stopOnce.Do(func() {
		p.cancel()
		select {
		case <-p.exited:
		case <-time.After(15 * time.Second):
			t.Error("shelton serve did not stop")
		}
	})
	return p.err
}

// shortSocketPath keeps the Unix socket under the sun_path limit (100 bytes
// on Linux); t.TempDir may live under a long scratch directory.
func shortSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "shelton-m2-")
	if err != nil {
		t.Fatalf("create short socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "api.sock")
}

type attachOutcome struct {
	result AttachResult
	err    error
}

func startAttach(t *testing.T, home, socket string, input *io.PipeReader, out, errOut *syncBuffer) <-chan attachOutcome {
	t.Helper()
	return startAttachWithOptions(t, AttachOptions{
		Home:    home,
		Version: "test",
		Socket:  socket,
		In:      input,
		Out:     out,
		Err:     errOut,
	})
}

func startAttachWithOptions(t *testing.T, options AttachOptions) <-chan attachOutcome {
	t.Helper()
	if options.Version == "" {
		options.Version = "test"
	}
	done := make(chan attachOutcome, 1)
	go func() {
		result, err := Attach(context.Background(), options)
		done <- attachOutcome{result: result, err: err}
	}()
	return done
}

func waitForSessionIdle(t *testing.T, client *localapi.Client, key string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, err := client.SessionStatus(context.Background(), key)
		if err == nil && status.State == "idle" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %q did not become idle", key)
}

func waitAttach(t *testing.T, done <-chan attachOutcome) attachOutcome {
	t.Helper()
	select {
	case outcome := <-done:
		return outcome
	case <-time.After(20 * time.Second):
		t.Fatal("shelton attach did not return")
		return attachOutcome{}
	}
}

func TestServeAttachConversationOverUnixSocket(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	socket := shortSocketPath(t)

	serveOut := &syncBuffer{}
	startServeProcess(t, home, socket, serveOut)
	info, err := os.Stat(socket)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %o, want 600", info.Mode().Perm())
	}

	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	var out, errOut syncBuffer
	done := startAttach(t, home, socket, input, &out, &errOut)
	select {
	case outcome := <-done:
		t.Fatalf("Attach returned early: err=%v out=%q errOut=%q",
			outcome.err, out.String(), errOut.String())
	case <-time.After(500 * time.Millisecond):
	}

	if _, err := io.WriteString(writer, "hello over attach\n"); err != nil {
		t.Fatalf("write input: %v", err)
	}
	waitForOutput(t, &out, "reply-1", 15*time.Second)
	// The streamed reply can arrive before the actor finishes the turn, so a
	// /status sent immediately after it may still report "running". Wait for
	// the persisted turn to finish before asserting on command output.
	admin, err := localapi.NewUnixClient(socket)
	if err != nil {
		t.Fatalf("NewUnixClient() error = %v", err)
	}
	defer admin.CloseIdleConnections()
	waitForSessionIdle(t, admin, "cli:local:default", 10*time.Second)
	if _, err := io.WriteString(writer, "/status\n"); err != nil {
		t.Fatalf("write status: %v", err)
	}
	waitForOutput(t, &out, "state: idle", 10*time.Second)

	if _, err := io.WriteString(writer, "/new\n"); err != nil {
		t.Fatalf("write new: %v", err)
	}
	waitForOutput(t, &out, "new session:", 10*time.Second)
	if _, err := io.WriteString(writer, "/status\n"); err != nil {
		t.Fatalf("write second status: %v", err)
	}
	waitForOutput(t, &out, "messages: 0", 10*time.Second)

	if _, err := io.WriteString(writer, "second conversation\n"); err != nil {
		t.Fatalf("write second turn: %v", err)
	}
	waitForOutput(t, &out, "reply-2", 15*time.Second)
	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	outcome := waitAttach(t, done)
	if outcome.err != nil {
		t.Fatalf("Attach() error = %v", outcome.err)
	}
	if outcome.result.SessionKey != "cli:local:default" {
		t.Errorf("session key = %q", outcome.result.SessionKey)
	}
	if outcome.result.Turns != 2 {
		t.Errorf("turns = %d, want 2", outcome.result.Turns)
	}
}

// TestAttachResumeBySessionID creates a session on another key, then resumes
// it through --resume. The client must attach to the resolved key without
// creating a session for the id it was given.
func TestAttachResumeBySessionID(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	socket := shortSocketPath(t)
	startServeProcess(t, home, socket, &syncBuffer{})

	admin, err := localapi.NewUnixClient(socket)
	if err != nil {
		t.Fatalf("NewUnixClient() error = %v", err)
	}
	defer admin.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sessionID, err := admin.NewSession(ctx, "cli:local:resume-source")
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}

	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	var out, errOut syncBuffer
	done := startAttachWithOptions(t, AttachOptions{
		Home:            home,
		Version:         "test",
		Socket:          socket,
		ResumeSessionID: sessionID,
		In:              input,
		Out:             &out,
		Err:             &errOut,
	})
	waitForOutput(t, &out, "session: cli:local:resume-source", 10*time.Second)
	waitForOutput(t, &out, "session id: "+sessionID, 10*time.Second)
	if err := writer.Close(); err != nil {
		t.Fatalf("close input: %v", err)
	}
	outcome := waitAttach(t, done)
	if outcome.err != nil {
		t.Fatalf("Attach(--resume) error = %v", outcome.err)
	}
	if outcome.result.SessionKey != "cli:local:resume-source" ||
		outcome.result.SessionID != sessionID {
		t.Errorf("resume result = %+v, want the resolved key and session", outcome.result)
	}
}

func TestAttachResumeUnknownSessionFails(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	socket := shortSocketPath(t)
	startServeProcess(t, home, socket, &syncBuffer{})

	var out, errOut syncBuffer
	done := startAttachWithOptions(t, AttachOptions{
		Home:            home,
		Version:         "test",
		Socket:          socket,
		ResumeSessionID: "sess-does-not-exist",
		In:              strings.NewReader(""),
		Out:             &out,
		Err:             &errOut,
	})
	outcome := waitAttach(t, done)
	if outcome.err == nil {
		t.Fatalf("Attach(--resume unknown) succeeded: %+v", outcome.result)
	}
	if !model.IsCode(outcome.err, model.CodeNotFound) {
		t.Fatalf("Attach(--resume unknown) error = %v, want not found", outcome.err)
	}
	if outcome.result.SessionKey != "" {
		t.Errorf("unknown resume created a session key %q", outcome.result.SessionKey)
	}
	if captured := fake.captured(); len(captured) != 0 {
		t.Errorf("unknown resume reached the provider %d time(s)", len(captured))
	}
}

// TestAttachReconnectsAfterRuntimeRestart covers the M2 acceptance criterion
// that disconnecting and reconnecting keeps the same session.
func TestAttachReconnectsAfterRuntimeRestart(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	socket := shortSocketPath(t)

	first := startServeProcess(t, home, socket, &syncBuffer{})
	admin, err := localapi.NewUnixClient(socket)
	if err != nil {
		t.Fatalf("NewUnixClient() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	statusBefore, err := admin.SessionStatus(ctx, "cli:local:default")
	if err != nil {
		t.Fatalf("initial SessionStatus() error = %v", err)
	}

	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	var out, errOut syncBuffer
	done := startAttach(t, home, socket, input, &out, &errOut)

	if _, err := io.WriteString(writer, "hello before restart\n"); err != nil {
		t.Fatalf("write first turn: %v", err)
	}
	waitForOutput(t, &out, "reply-1", 15*time.Second)
	if err := first.stop(t); err != nil {
		t.Fatalf("first Serve() error = %v", err)
	}
	admin.CloseIdleConnections()
	waitForOutput(t, &errOut, "reconnecting", 10*time.Second)

	second := startServeProcess(t, home, socket, &syncBuffer{})
	waitForOutput(t, &errOut, "reconnected", 20*time.Second)
	statusAfter, err := admin.SessionStatus(ctx, "cli:local:default")
	if err != nil {
		t.Fatalf("restarted SessionStatus() error = %v", err)
	}
	if statusAfter.SessionID != statusBefore.SessionID {
		t.Errorf("session after reconnect = %q, want %q", statusAfter.SessionID, statusBefore.SessionID)
	}
	page, err := admin.Messages(ctx, "cli:local:default", 20)
	if err != nil {
		t.Fatalf("restarted Messages() error = %v", err)
	}
	if len(page.Messages) < 2 {
		t.Errorf("history after reconnect has %d messages, want the earlier turn", len(page.Messages))
	}

	if _, err := io.WriteString(writer, "hello after restart\n"); err != nil {
		t.Fatalf("write second turn: %v", err)
	}
	waitForOutput(t, &out, "reply-2", 15*time.Second)
	// Close stdin instead of /exit: the client must drain the finished turn,
	// report its turn count, and exit once the input is done.
	if err := writer.Close(); err != nil {
		t.Fatalf("close input: %v", err)
	}
	outcome := waitAttach(t, done)
	if outcome.err != nil {
		t.Fatalf("Attach() error = %v", outcome.err)
	}
	if outcome.result.Turns != 2 {
		t.Errorf("turns after reconnect = %d, want 2", outcome.result.Turns)
	}
	if err := second.stop(t); err != nil {
		t.Fatalf("second Serve() error = %v", err)
	}
}

func TestSocketPathPrecedence(t *testing.T) {
	home := t.TempDir()
	res, err := config.LoadAndValidate(config.Options{Home: home})
	if err != nil {
		t.Fatalf("LoadAndValidate() error = %v", err)
	}
	override := filepath.Join(t.TempDir(), "override.sock")
	got, err := socketPathFor(res.Paths, res.Config, override)
	if err != nil {
		t.Fatalf("socketPathFor(override) error = %v", err)
	}
	absoluteOverride, err := filepath.Abs(override)
	if err != nil {
		t.Fatalf("abs override: %v", err)
	}
	if got != absoluteOverride {
		t.Errorf("override socket = %q, want %q", got, absoluteOverride)
	}
	got, err = socketPathFor(res.Paths, res.Config, "")
	if err != nil {
		t.Fatalf("socketPathFor(default) error = %v", err)
	}
	if got != res.Paths.SocketFile() {
		t.Errorf("default socket = %q, want %q", got, res.Paths.SocketFile())
	}
}
