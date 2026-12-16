package process

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shelton/internal/approval"
	"shelton/internal/env"
)

type fakeHandle struct {
	pid        int
	done       chan struct{}
	finishOnce sync.Once
	exitCode   atomic.Int32
	killCount  atomic.Int32
	output     env.ProcessOutput
}

func newFakeHandle(pid int) *fakeHandle {
	handle := &fakeHandle{pid: pid, done: make(chan struct{})}
	handle.exitCode.Store(-1)
	return handle
}

func (h *fakeHandle) PID() int              { return h.pid }
func (h *fakeHandle) Done() <-chan struct{} { return h.done }
func (h *fakeHandle) ExitCode() int         { return int(h.exitCode.Load()) }
func (h *fakeHandle) Output() env.ProcessOutput {
	return h.output
}

func (h *fakeHandle) Kill() error {
	h.killCount.Add(1)
	h.finish(-1)
	return nil
}

func (h *fakeHandle) finish(code int) {
	h.finishOnce.Do(func() {
		h.exitCode.Store(int32(code))
		close(h.done)
	})
}

type unsupportedFiles struct{}

func (unsupportedFiles) ReadFile(context.Context, string, int64, int64) ([]byte, error) {
	return nil, errors.New("file operations are not implemented")
}

func (unsupportedFiles) WriteFile(context.Context, string, []byte, fs.FileMode) error {
	return errors.New("file operations are not implemented")
}

func (unsupportedFiles) Stat(context.Context, string) (env.FileInfo, error) {
	return env.FileInfo{}, errors.New("file operations are not implemented")
}

func (unsupportedFiles) Glob(context.Context, string) ([]string, error) {
	return nil, errors.New("file operations are not implemented")
}

func (unsupportedFiles) Grep(context.Context, string, string, env.GrepOptions) ([]env.Match, error) {
	return nil, errors.New("file operations are not implemented")
}

type fakeEnvironment struct {
	unsupportedFiles
	mu       sync.Mutex
	pending  []*fakeHandle
	handles  []*fakeHandle
	specs    []env.ExecSpec
	startErr error
}

func (f *fakeEnvironment) Exec(context.Context, env.ExecSpec) (env.ExecResult, error) {
	return env.ExecResult{}, errors.New("fake environment does not execute foreground commands")
}

func (f *fakeEnvironment) Start(ctx context.Context, spec env.ExecSpec) (env.ProcessHandle, error) {
	if ctx == nil {
		return nil, errors.New("nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return nil, f.startErr
	}
	var handle *fakeHandle
	if len(f.pending) > 0 {
		handle = f.pending[0]
		f.pending = f.pending[1:]
	} else {
		handle = newFakeHandle(1000 + len(f.handles))
	}
	f.handles = append(f.handles, handle)
	f.specs = append(f.specs, spec)
	return handle, nil
}

func (f *fakeEnvironment) Close() error { return nil }

func (f *fakeEnvironment) handleAt(index int) *fakeHandle {
	f.mu.Lock()
	defer f.mu.Unlock()
	if index < 0 || index >= len(f.handles) {
		return nil
	}
	return f.handles[index]
}

func (f *fakeEnvironment) specAt(index int) env.ExecSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	if index < 0 || index >= len(f.specs) {
		return env.ExecSpec{}
	}
	return f.specs[index]
}

func (f *fakeEnvironment) startCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.handles)
}

func TestManagerStartPollLogWait(t *testing.T) {
	environment := &fakeEnvironment{}
	handle := newFakeHandle(4242)
	handle.output = env.ProcessOutput{Stdout: "out", Stderr: "err", Truncated: true}
	environment.pending = []*fakeHandle{handle}
	manager := NewManager(ManagerOptions{})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })

	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "sleep 1", Cwd: "/tmp"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if status.ID != "proc-1" {
		t.Fatalf("id = %q, want proc-1", status.ID)
	}
	if status.PID != 4242 {
		t.Fatalf("pid = %d, want 4242", status.PID)
	}
	if !status.Running {
		t.Fatal("status should be running")
	}
	if status.Command != "sleep 1" {
		t.Fatalf("command = %q", status.Command)
	}
	if spec := environment.specAt(0); spec.Command != "sleep 1" || spec.Cwd != "/tmp" {
		t.Fatalf("environment spec = %+v", spec)
	}

	poll, err := manager.Poll(context.Background(), status.ID)
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if !poll.Running || poll.Stdout != "" || poll.Stderr != "" {
		t.Fatalf("poll status = %+v", poll)
	}

	log, err := manager.Log(context.Background(), status.ID)
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if log.Stdout != "out" || log.Stderr != "err" || !log.Truncated {
		t.Fatalf("log status = %+v", log)
	}

	shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	status, err = manager.Wait(shortCtx, status.ID)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait error = %v, want deadline exceeded", err)
	}
	if !status.Running {
		t.Fatal("wait timeout status should be running")
	}

	handle.finish(7)
	status, err = manager.Wait(context.Background(), status.ID)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if status.Running {
		t.Fatal("status should be finished")
	}
	if status.ExitCode != 7 {
		t.Fatalf("exit code = %d, want 7", status.ExitCode)
	}
	if status.Stdout != "out" || status.Stderr != "err" {
		t.Fatalf("wait status output = %+v", status)
	}
}

func TestManagerListSorted(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	first, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "first"})
	if err != nil {
		t.Fatalf("Start first: %v", err)
	}
	second, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "second"})
	if err != nil {
		t.Fatalf("Start second: %v", err)
	}
	statuses, err := manager.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(statuses) != 2 {
		t.Fatalf("len = %d, want 2", len(statuses))
	}
	if statuses[0].ID != first.ID || statuses[1].ID != second.ID {
		t.Fatalf("order = %q, %q", statuses[0].ID, statuses[1].ID)
	}
	for _, status := range statuses {
		if status.Stdout != "" || status.Stderr != "" {
			t.Fatalf("List should not include output: %+v", status)
		}
	}
}

func TestManagerKill(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{})
	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "sleep 10"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	killed, err := manager.Kill(context.Background(), status.ID)
	if err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if killed.Running {
		t.Fatal("killed status should not be running")
	}
	if killed.ExitCode != -1 {
		t.Fatalf("exit code = %d, want -1", killed.ExitCode)
	}
	handle := environment.handleAt(0)
	if handle.killCount.Load() != 1 {
		t.Fatalf("kill count = %d, want 1", handle.killCount.Load())
	}
	if _, err := manager.Kill(context.Background(), status.ID); err != nil {
		t.Fatalf("second Kill: %v", err)
	}
	if handle.killCount.Load() != 1 {
		t.Fatalf("kill count after second call = %d, want 1", handle.killCount.Load())
	}
}

func TestManagerNotFound(t *testing.T) {
	manager := NewManager(ManagerOptions{})
	ctx := context.Background()
	if _, err := manager.Poll(ctx, "proc-404"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Poll error = %v", err)
	}
	if _, err := manager.Log(ctx, "proc-404"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Log error = %v", err)
	}
	if _, err := manager.Wait(ctx, "proc-404"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Wait error = %v", err)
	}
	if _, err := manager.Kill(ctx, "proc-404"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Kill error = %v", err)
	}
}

func TestManagerLimitAndPrune(t *testing.T) {
	environment := &fakeEnvironment{}
	first := newFakeHandle(1)
	second := newFakeHandle(2)
	third := newFakeHandle(3)
	environment.pending = []*fakeHandle{first, second, third}
	manager := NewManager(ManagerOptions{MaxProcesses: 2})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })

	if _, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "one"}); err != nil {
		t.Fatalf("Start one: %v", err)
	}
	if _, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "two"}); err != nil {
		t.Fatalf("Start two: %v", err)
	}
	if _, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "three"}); !errors.Is(err, ErrLimit) {
		t.Fatalf("Start over limit error = %v", err)
	}
	if environment.startCount() != 2 {
		t.Fatalf("environment starts = %d, want 2", environment.startCount())
	}

	first.finish(0)
	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "three"})
	if err != nil {
		t.Fatalf("Start after prune: %v", err)
	}
	if status.ID != "proc-3" {
		t.Fatalf("id = %q, want proc-3", status.ID)
	}
	if manager.Len() != 2 {
		t.Fatalf("Len = %d, want 2", manager.Len())
	}
	if _, err := manager.Poll(context.Background(), "proc-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pruned process error = %v", err)
	}
	for _, id := range []string{"proc-2", "proc-3"} {
		if _, err := manager.Poll(context.Background(), id); err != nil {
			t.Fatalf("Poll %s: %v", id, err)
		}
	}
}

func TestManagerCloseKillsRunningProcesses(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{})
	for i := 0; i < 2; i++ {
		if _, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: fmt.Sprintf("job %d", i)}); err != nil {
			t.Fatalf("Start: %v", err)
		}
	}
	if err := manager.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for i := 0; i < 2; i++ {
		handle := environment.handleAt(i)
		select {
		case <-handle.done:
		default:
			t.Fatalf("handle %d is still running", i)
		}
	}
	if manager.Len() != 2 {
		t.Fatalf("Len = %d, want retained records", manager.Len())
	}
}

func TestManagerStartContextCanceled(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.Start(ctx, environment, env.ExecSpec{Command: "true"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start error = %v, want canceled", err)
	}
	if environment.startCount() != 0 {
		t.Fatal("environment should not have been started")
	}
	if manager.Len() != 0 {
		t.Fatalf("Len = %d, want 0", manager.Len())
	}
}

func TestManagerStartEnvironmentError(t *testing.T) {
	environment := &fakeEnvironment{startErr: errors.New("boom")}
	manager := NewManager(ManagerOptions{})
	if _, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "true"}); err == nil {
		t.Fatal("expected an error")
	}
	if manager.Len() != 0 {
		t.Fatalf("Len = %d, want 0", manager.Len())
	}
	environment.mu.Lock()
	environment.startErr = nil
	environment.mu.Unlock()
	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "true"})
	if err != nil {
		t.Fatalf("Start after failure: %v", err)
	}
	if status.ID != "proc-2" {
		t.Fatalf("id = %q, want proc-2", status.ID)
	}
}

func TestManagerRejectsNilInputs(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{})
	if _, err := manager.Start(nil, environment, env.ExecSpec{Command: "true"}); err == nil {
		t.Fatal("Start with nil context should fail")
	}
	if _, err := manager.Start(context.Background(), nil, env.ExecSpec{Command: "true"}); err == nil {
		t.Fatal("Start with nil environment should fail")
	}
	if _, err := manager.List(nil); err == nil {
		t.Fatal("List with nil context should fail")
	}
	if _, err := manager.Poll(nil, "proc-1"); err == nil {
		t.Fatal("Poll with nil context should fail")
	}
	if err := manager.Close(nil); err == nil {
		t.Fatal("Close with nil context should fail")
	}
}

func TestManagerConcurrentStarts(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{MaxProcesses: 64})
	var group sync.WaitGroup
	ids := make(chan string, 32)
	for i := 0; i < 32; i++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: fmt.Sprintf("job %d", index)})
			if err != nil {
				t.Errorf("Start: %v", err)
				return
			}
			ids <- status.ID
		}(i)
	}
	group.Wait()
	close(ids)
	seen := make(map[string]bool)
	for id := range ids {
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
	if len(seen) != 32 {
		t.Fatalf("started %d processes, want 32", len(seen))
	}
	if manager.Len() != 32 {
		t.Fatalf("Len = %d, want 32", manager.Len())
	}
	if err := manager.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestManagerRejectsStartAfterClose(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{})
	if err := manager.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := manager.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "true"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Start error = %v, want ErrClosed", err)
	}
	if environment.startCount() != 0 {
		t.Fatal("environment should not have been started")
	}
}

type blockingEnvironment struct {
	unsupportedFiles
	started chan struct{}
	release chan struct{}
	handle  *fakeHandle
}

func (b *blockingEnvironment) Exec(context.Context, env.ExecSpec) (env.ExecResult, error) {
	return env.ExecResult{}, errors.New("not implemented")
}

func (b *blockingEnvironment) Start(ctx context.Context, spec env.ExecSpec) (env.ProcessHandle, error) {
	close(b.started)
	<-b.release
	return b.handle, nil
}

func (b *blockingEnvironment) Close() error { return nil }

func TestManagerCloseDuringStart(t *testing.T) {
	handle := newFakeHandle(1)
	environment := &blockingEnvironment{
		started: make(chan struct{}),
		release: make(chan struct{}),
		handle:  handle,
	}
	manager := NewManager(ManagerOptions{})
	result := make(chan error, 1)
	go func() {
		_, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "sleep 10"})
		result <- err
	}()

	<-environment.started
	if err := manager.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(environment.release)
	if err := <-result; !errors.Is(err, ErrClosed) {
		t.Fatalf("Start error = %v, want ErrClosed", err)
	}
	if handle.killCount.Load() != 1 {
		t.Fatalf("kill count = %d, want 1", handle.killCount.Load())
	}
	select {
	case <-handle.done:
	default:
		t.Fatal("process started after Close should have been killed")
	}
	if manager.Len() != 0 {
		t.Fatalf("Len = %d, want 0", manager.Len())
	}
}

func TestManagerScopesProcessesBySession(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	ctxA := approval.WithSession(context.Background(), "session-a")
	ctxB := approval.WithSession(context.Background(), "session-b")
	a, err := manager.Start(ctxA, environment, env.ExecSpec{Command: "a"})
	if err != nil {
		t.Fatalf("Start A: %v", err)
	}
	b, err := manager.Start(ctxB, environment, env.ExecSpec{Command: "b"})
	if err != nil {
		t.Fatalf("Start B: %v", err)
	}
	listA, err := manager.List(ctxA)
	if err != nil || len(listA) != 1 || listA[0].ID != a.ID {
		t.Fatalf("List A = %+v err=%v", listA, err)
	}
	if _, err := manager.Poll(ctxA, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Poll B from A error = %v, want ErrNotFound", err)
	}
	if _, err := manager.Kill(ctxA, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Kill B from A error = %v, want ErrNotFound", err)
	}
	if err := manager.CloseSession(ctxA, "session-a"); err != nil {
		t.Fatalf("CloseSession A: %v", err)
	}
	if handle := environment.handleAt(0); handle.killCount.Load() != 1 {
		t.Fatalf("A process kill count = %d, want 1", handle.killCount.Load())
	}
	if handle := environment.handleAt(1); handle.killCount.Load() != 0 {
		t.Fatalf("B process kill count = %d, want 0", handle.killCount.Load())
	}
	listB, err := manager.List(ctxB)
	if err != nil || len(listB) != 1 || listB[0].ID != b.ID {
		t.Fatalf("List B after closing A = %+v err=%v", listB, err)
	}
}

func TestManagerRequireOwnerRejectsUnscopedAccess(t *testing.T) {
	manager := NewManager(ManagerOptions{RequireOwner: true})
	environment := &fakeEnvironment{}
	if _, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "x"}); !errors.Is(err, ErrOwnerRequired) {
		t.Fatalf("unscoped Start error = %v, want ErrOwnerRequired", err)
	}
	if _, err := manager.List(context.Background()); !errors.Is(err, ErrOwnerRequired) {
		t.Fatalf("unscoped List error = %v, want ErrOwnerRequired", err)
	}
}
