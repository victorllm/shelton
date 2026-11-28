//go:build unix

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// TestChatStopCancelsChildAndKillsItsProcess proves the acceptance criterion
// that stopping the parent turn cancels the child agent and leaves no orphaned
// child process behind.
func TestChatStopCancelsChildAndKillsItsProcess(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	pidFile := filepath.Join(workspace, "child.pid")
	// WAL readers can observe job state while Chat still owns the writer.
	readStore := openChatStore(t, home)
	batchSeen := make(chan string, 1)

	var mu sync.Mutex
	childRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		var request capturedWireRequest
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		var all strings.Builder
		for _, message := range request.Messages {
			all.WriteString(message.Content)
			all.WriteByte('\n')
		}
		lastTool := len(request.Messages) > 0 && request.Messages[len(request.Messages)-1].Role == "tool"
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(all.String(), "You are a subagent executing one delegated task") {
			mu.Lock()
			childRequests++
			index := childRequests
			mu.Unlock()
			if lastTool || index > 1 {
				// The child's second model call must never finish: /stop should
				// cancel the request and kill the sleep below.
				<-r.Context().Done()
				return
			}
			command := fmt.Sprintf("echo $$ > %q; sleep 300", pidFile)
			_, _ = io.WriteString(w, m1ToolCallJSON(t, "call-sleep", "terminal",
				map[string]any{"command": command}))
			return
		}
		if lastTool {
			// Parent is waiting after delegate_task returned; hold the turn open
			// until the test sends /stop.
			if batchID := batchIDFromToolMessages(request.Messages); batchID != "" {
				select {
				case batchSeen <- batchID:
				default:
				}
			}
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, m1ToolCallJSON(t, "call-delegate", "delegate_task",
			map[string]any{"goal": "run the long check"}))
	}))
	t.Cleanup(server.Close)
	writeM1Config(t, home, server.URL, workspace, "")

	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	var out, errOut syncBuffer
	done := startAsyncChat(t, home, input, &out, &errOut)

	if _, err := io.WriteString(writer, "delegate a long check\n"); err != nil {
		t.Fatalf("write input: %v", err)
	}
	pid := waitForPIDFile(t, pidFile, 10*time.Second)
	var batchID string
	select {
	case batchID = <-batchSeen:
	case <-time.After(10 * time.Second):
		t.Fatal("parent never received the delegation batch id")
	}
	if _, err := io.WriteString(writer, "/stop\n"); err != nil {
		t.Fatalf("write stop: %v", err)
	}
	waitForOutput(t, &errOut, "turn canceled", 10*time.Second)
	// The job must be cancelled by /stop itself, before /exit closes the
	// manager (closing the manager would cancel it too).
	waitForCancelledSubagentJob(t, readStore, batchID, 5*time.Second)
	if _, err := io.WriteString(writer, "/exit\n"); err != nil {
		t.Fatalf("write exit: %v", err)
	}
	got := waitChat(t, done)
	if got.err != nil {
		t.Fatalf("Chat() error = %v", got.err)
	}
	if got.result.Turns != 0 {
		t.Errorf("turns = %d, want 0", got.result.Turns)
	}
	waitForProcessExit(t, pid, 5*time.Second)

	store := openChatStore(t, home)
	parentMessages, err := store.Messages(context.Background(), got.result.SessionID)
	if err != nil {
		t.Fatalf("parent messages: %v", err)
	}
	for _, message := range parentMessages {
		if strings.Contains(message.Text(), "[subagent completion]") {
			t.Fatalf("cancelled batch was delivered to the parent: %+v", message)
		}
	}
	jobs, err := store.SubagentBatchJobs(context.Background(), batchID)
	if err != nil {
		t.Fatalf("SubagentBatchJobs() error = %v", err)
	}
	if len(jobs) != 1 || jobs[0].Status != model.SubagentCancelled {
		t.Fatalf("jobs = %+v, want one cancelled job", jobs)
	}
	if jobs[0].DeliveredAt != nil {
		t.Errorf("cancelled job was delivered: %+v", jobs[0])
	}

	mu.Lock()
	requests := childRequests
	mu.Unlock()
	if requests == 0 {
		t.Fatal("child agent never called the provider")
	}
}

func waitForCancelledSubagentJob(t *testing.T, store *sqlite.Store, batchID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		jobs, err := store.SubagentBatchJobs(context.Background(), batchID)
		if err == nil && len(jobs) == 1 && jobs[0].Status.Terminal() {
			if jobs[0].Status != model.SubagentCancelled {
				t.Fatalf("job status = %q, want cancelled", jobs[0].Status)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("subagent job %s was not cancelled by /stop", batchID)
}

func waitForPIDFile(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if convErr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("child process never wrote %s", path)
	return 0
}

func waitForProcessExit(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("child process %d is still alive after cancellation", pid)
}
