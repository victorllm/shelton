package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/app/sessionregistry"
	"shelton/internal/approval"
	"shelton/internal/policy"
	"shelton/internal/session"
	"shelton/internal/subagent"
)

func writeSessionCacheConfig(t *testing.T, home, baseURL string, size, idleSeconds int) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
server:
  session_cache_size: %d
  session_idle_timeout_seconds: %d
`, baseURL, size, idleSeconds)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func waitCacheCondition(t *testing.T, description string, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

// sessionSubscriberCount reads the bus count without refreshing lastUsed so a
// wait loop does not perturb the LRU order under test.
func newSessionCacheForTest(limit int, idle time.Duration, entries ...*runtimeSession) *sessionregistry.Cache[*runtimeSession] {
	cache := sessionregistry.New[*runtimeSession](limit, idle)
	for _, managed := range entries {
		at := managed.LastUsed()
		cache.Put(managed.key, managed)
		if !at.IsZero() {
			cache.SetLastUsed(managed.key, at)
		}
	}
	return cache
}

func sessionSubscriberCount(runtime *Runtime, key string) int {
	managed, _ := runtime.sessions.Get(key)
	if managed == nil || managed.events == nil {
		return 0
	}
	return managed.events.SubscriberCount()
}

func setSessionLastUsed(t *testing.T, runtime *Runtime, key string, at time.Time) {
	t.Helper()
	if !runtime.sessions.SetLastUsed(key, at) {
		t.Fatalf("session %q is not resident", key)
	}
}

func TestRuntimeSessionCacheCapacityAndReopenHistory(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeSessionCacheConfig(t, home, fake.URL, 2, 2700)
	runtime := openTestRuntime(t, home)
	_, client := startTestAPI(t, runtime)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const keyA, keyB, keyC = "lru:local:a", "lru:local:b", "lru:local:c"
	stream, err := client.Subscribe(ctx, keyA)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	submitted, err := client.Submit(ctx, keyA, "hello", false)
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	waitTurnFinished(t, stream, 15*time.Second)
	waitSessionIdle(t, client, keyA)
	stream.Close()
	waitCacheCondition(t, "the event subscriber to detach", 5*time.Second, func() bool {
		return sessionSubscriberCount(runtime, keyA) == 0
	})
	// Make the LRU order deterministic: A is the oldest session when B and C
	// arrive.
	setSessionLastUsed(t, runtime, keyA, time.Now().Add(-time.Hour))

	if _, err := client.SessionStatus(ctx, keyB); err != nil {
		t.Fatalf("SessionStatus(%s) error = %v", keyB, err)
	}
	if _, err := client.SessionStatus(ctx, keyC); err != nil {
		t.Fatalf("SessionStatus(%s) error = %v", keyC, err)
	}
	stats := runtime.sessionStats()
	if stats.Active != 2 || stats.Limit != 2 || stats.Evictions != 1 {
		t.Fatalf("cache stats after capacity eviction = %+v, want active 2/limit 2/evictions 1", stats)
	}
	if managed := runtime.lookupSession(keyA); managed != nil {
		t.Fatalf("least recently used session %q is still resident", keyA)
	}

	status, err := client.SessionStatus(ctx, keyA)
	if err != nil {
		t.Fatalf("reopened SessionStatus() error = %v", err)
	}
	if status.SessionID != submitted.SessionID {
		t.Errorf("reopened session = %q, want %q", status.SessionID, submitted.SessionID)
	}
	page, err := client.Messages(ctx, keyA, 20)
	if err != nil {
		t.Fatalf("reopened Messages() error = %v", err)
	}
	if got := lastAssistantText(t, page); got != "reply-1" {
		t.Errorf("reopened assistant text = %q, want reply-1", got)
	}
	stats = runtime.sessionStats()
	if stats.Active != 2 || stats.Evictions != 2 {
		t.Fatalf("cache stats after reopen = %+v, want active 2/evictions 2", stats)
	}
}

func TestRuntimeSessionCacheIdleEvictionProtectsSubscribers(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeSessionCacheConfig(t, home, fake.URL, 10, 60)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()

	const keyA, keyB = "lru:local:idle-a", "lru:local:idle-b"
	if _, err := runtime.SessionStatus(ctx, keyA); err != nil {
		t.Fatalf("SessionStatus(%s) error = %v", keyA, err)
	}
	if _, err := runtime.SessionStatus(ctx, keyB); err != nil {
		t.Fatalf("SessionStatus(%s) error = %v", keyB, err)
	}
	stream, err := runtime.Subscribe(ctx, keyA)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}

	old := time.Now().Add(-2 * time.Minute)
	setSessionLastUsed(t, runtime, keyA, old.Add(-time.Second))
	setSessionLastUsed(t, runtime, keyB, old)

	if evicted := runtime.evictIdleSessions(time.Now()); evicted != 1 {
		t.Fatalf("evictIdleSessions() = %d, want 1", evicted)
	}
	if runtime.lookupSession(keyA) == nil {
		t.Fatal("subscribed session was evicted")
	}
	if runtime.lookupSession(keyB) != nil {
		t.Fatal("idle unsubscribed session was not evicted")
	}
	stream.Close()
	waitCacheCondition(t, "the idle subscriber to detach", 5*time.Second, func() bool {
		return sessionSubscriberCount(runtime, keyA) == 0
	})

	setSessionLastUsed(t, runtime, keyA, old)
	if evicted := runtime.evictIdleSessions(time.Now()); evicted != 1 {
		t.Fatalf("evictIdleSessions() after unsubscribe = %d, want 1", evicted)
	}
	if runtime.lookupSession(keyA) != nil {
		t.Fatal("session with no subscriber was not evicted after idle timeout")
	}
	stats := runtime.sessionStats()
	if stats.Active != 0 || stats.Evictions != 2 {
		t.Fatalf("cache stats = %+v, want active 0/evictions 2", stats)
	}
}

func TestRuntimeSessionCacheSoftCapProtectsSubscribedSession(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeSessionCacheConfig(t, home, fake.URL, 1, 60)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()

	const keyA, keyB = "lru:local:soft-a", "lru:local:soft-b"
	if _, err := runtime.SessionStatus(ctx, keyA); err != nil {
		t.Fatalf("SessionStatus(%s) error = %v", keyA, err)
	}
	stream, err := runtime.Subscribe(ctx, keyA)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	if _, err := runtime.SessionStatus(ctx, keyB); err != nil {
		t.Fatalf("SessionStatus(%s) error = %v", keyB, err)
	}
	stats := runtime.sessionStats()
	if stats.Active != 2 || stats.Evictions != 0 || !stats.OverCap {
		t.Fatalf("soft-cap stats = %+v, want active 2/evictions 0/over cap", stats)
	}
	if runtime.lookupSession(keyA) == nil || runtime.lookupSession(keyB) == nil {
		t.Fatal("a protected session was evicted under the soft cap")
	}

	stream.Close()
	waitCacheCondition(t, "the subscriber to detach", 5*time.Second, func() bool {
		return sessionSubscriberCount(runtime, keyA) == 0
	})
	runtime.enforceSessionCap()
	stats = runtime.sessionStats()
	if stats.Active != 1 || stats.Evictions != 1 || stats.OverCap {
		t.Fatalf("stats after protection lifted = %+v, want active 1/evictions 1", stats)
	}
	if runtime.lookupSession(keyA) != nil {
		t.Fatal("oldest session was not evicted after its subscriber left")
	}
}

func TestRuntimeSessionCacheProtectsRunningAndQueuedSession(t *testing.T) {
	home := t.TempDir()
	fake := newBlockingChatServer(t)
	writeSessionCacheConfig(t, home, fake.URL, 1, 60)
	runtime := openTestRuntime(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const keyA, keyB = "lru:local:busy-a", "lru:local:busy-b"
	if _, err := runtime.Submit(ctx, keyA, "first", false); err != nil {
		t.Fatalf("Submit(first) error = %v", err)
	}
	waitCacheCondition(t, "the first provider request", 5*time.Second, func() bool {
		return len(fake.started) > 0
	})
	<-fake.started
	if _, err := runtime.SessionStatus(ctx, keyB); err != nil {
		t.Fatalf("SessionStatus(%s) error = %v", keyB, err)
	}
	// Keep B resident too, so the only thing standing between A and eviction is
	// its running turn and queued message.
	stream, err := runtime.Subscribe(ctx, keyB)
	if err != nil {
		t.Fatalf("Subscribe(%s) error = %v", keyB, err)
	}
	defer stream.Close()
	if _, err := runtime.Submit(ctx, keyA, "second", true); err != nil {
		t.Fatalf("Submit(queued) error = %v", err)
	}

	runtime.enforceSessionCap()
	stats := runtime.sessionStats()
	if stats.Active != 2 || stats.Evictions != 0 {
		t.Fatalf("running/queued protection stats = %+v, want active 2/evictions 0", stats)
	}
	managed := runtime.lookupSession(keyA)
	if managed == nil || managed.actor.State() != session.StateRunning || managed.actor.Pending() != 1 {
		t.Fatalf("actor state = %+v, want running with one queued message", managed)
	}

	fake.release <- struct{}{}
	waitCacheCondition(t, "the queued provider request", 5*time.Second, func() bool {
		return len(fake.started) > 0
	})
	<-fake.started
	fake.release <- struct{}{}
	waitCacheCondition(t, "the session to become idle", 10*time.Second, func() bool {
		managed := runtime.lookupSession(keyA)
		return managed != nil && managed.actor.State() == session.StateIdle && managed.actor.Pending() == 0
	})
	stream.Close()
	waitCacheCondition(t, "the subscriber to detach", 5*time.Second, func() bool {
		return sessionSubscriberCount(runtime, keyB) == 0
	})

	// Once both protections are gone, the LRU session is evicted.
	setSessionLastUsed(t, runtime, keyA, time.Now().Add(-time.Hour))
	runtime.enforceSessionCap()
	stats = runtime.sessionStats()
	if stats.Active != 1 || stats.Evictions != 1 || stats.OverCap {
		t.Fatalf("stats after turns finished = %+v, want active 1/evictions 1", stats)
	}
	if runtime.lookupSession(keyA) != nil {
		t.Fatal("idle session was not evicted after its turn finished")
	}
	if runtime.lookupSession(keyB) == nil {
		t.Fatal("recently used session was evicted")
	}
}

func TestRuntimeSessionCacheProtectsPendingApproval(t *testing.T) {
	broker, err := approval.New(approval.Options{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("approval.New() error = %v", err)
	}
	const sessionID = "sess-approval"
	actor, err := session.New(session.Options{
		SessionID: sessionID,
		Key:       "lru:local:approval",
		Runner:    idleRunner{},
	})
	if err != nil {
		t.Fatalf("session.New() error = %v", err)
	}
	events := agentevent.NewBus(agentevent.Options{Buffer: 1})
	managed := &runtimeSession{
		key:            "lru:local:approval",
		conversationID: "conv-approval",
		actor:          actor,
		events:         events,
		sessionIDs:     map[string]struct{}{sessionID: {}},
		current:        sessionID,
		lastUsed:       time.Now().Add(-time.Minute),
	}
	runtime := &Runtime{
		approvals: broker,
		sessions:  newSessionCacheForTest(1, time.Minute, managed),
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		_ = actor.Close(closeCtx)
		events.Close()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = broker.Decide(ctx, policy.ApprovalTicket{
			Scope:    policy.ExecutionScope{SessionID: sessionID},
			ToolName: "terminal", ToolCallID: "call-1",
			Command: "chmod 600 notes.txt", Risk: policy.RiskDangerous,
			IsShell: true, RequestHash: "test",
		})
	}()
	waitCacheCondition(t, "the approval to become pending", 5*time.Second, func() bool {
		return len(broker.Pending()) == 1
	})
	pending := broker.Pending()
	approvalID := pending[0].ID
	if ids := runtime.pendingApprovalSessionIDsLocked(); len(ids) != 1 {
		t.Fatalf("pending approval sessions = %+v, want one", ids)
	}
	if runtime.evictableLocked(managed, runtime.pendingApprovalSessionIDsLocked()) {
		t.Fatal("session with a pending approval is evictable")
	}

	before := managed.LastUsed()
	runtime.touchApprovalSession(approvalID)
	if !managed.LastUsed().After(before) {
		t.Fatal("approval access did not refresh lastUsed")
	}

	cancel()
	<-done
	waitCacheCondition(t, "the approval to clear", 5*time.Second, func() bool {
		return len(broker.Pending()) == 0
	})
	if !runtime.evictableLocked(managed, nil) {
		t.Fatal("idle session without approvals should be evictable")
	}
}

func TestRuntimeSessionCacheProtectsUnfinishedSubagentBatch(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeSessionCacheConfig(t, home, fake.URL, 8, 60)
	host := openTestRuntime(t, home)
	ctx := context.Background()

	status, err := host.SessionStatus(ctx, "lru:local:parent")
	if err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	binding, err := host.store.Binding(ctx, status.Key)
	if err != nil {
		t.Fatalf("Binding() error = %v", err)
	}
	conversationID := binding.ConversationID
	activeSegmentID := binding.ActiveSessionID
	executor := &blockingSubagentExecutor{started: make(chan struct{}, 1)}
	manager, err := subagent.NewManager(subagent.Options{
		Store:         host.store,
		Executor:      executor,
		MaxConcurrent: 1,
	})
	if err != nil {
		t.Fatalf("subagent.NewManager() error = %v", err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Close(closeCtx)
	})

	submission, err := manager.Delegate(ctx, subagent.Request{
		ParentConversationID: conversationID,
		ParentSessionID:      activeSegmentID,
		Tasks:                []subagent.Task{{Goal: "wait for cancellation"}},
	})
	if err != nil {
		t.Fatalf("Delegate() error = %v", err)
	}
	if submission.BatchID == "" {
		t.Fatal("Delegate() returned an empty batch id")
	}
	waitCacheCondition(t, "the subagent executor to start", 5*time.Second, func() bool {
		return len(executor.started) > 0
	})
	<-executor.started

	actor, err := session.New(session.Options{
		SessionID: activeSegmentID,
		Key:       status.Key,
		Runner:    idleRunner{},
	})
	if err != nil {
		t.Fatalf("session.New() error = %v", err)
	}
	events := agentevent.NewBus(agentevent.Options{Buffer: 1})
	managed := &runtimeSession{
		key:            status.Key,
		conversationID: conversationID,
		actor:          actor,
		events:         events,
		sessionIDs:     map[string]struct{}{activeSegmentID: {}},
		current:        activeSegmentID,
		lastUsed:       time.Now(),
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = actor.Close(closeCtx)
		events.Close()
	}()

	probe := &Runtime{subagents: manager}
	if probe.evictableLocked(managed, nil) {
		t.Fatal("session with an unfinished subagent batch is evictable")
	}
	manager.CancelParent(conversationID)
	waitCacheCondition(t, "the subagent batch to finish", 5*time.Second, func() bool {
		return !manager.HasUnfinishedForParent(conversationID)
	})
	if !probe.evictableLocked(managed, nil) {
		t.Fatal("idle session without child batches should be evictable")
	}
}

type blockingSubagentExecutor struct {
	started chan struct{}
}

func (e *blockingSubagentExecutor) Execute(ctx context.Context, _ subagent.ExecutorRequest) (subagent.Execution, error) {
	select {
	case e.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return subagent.Execution{}, ctx.Err()
}

func TestRuntimeSessionCacheConcurrentAccessAndEviction(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeSessionCacheConfig(t, home, fake.URL, 4, 60)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()

	const workers = 16
	errs := make(chan error, workers)
	var wait sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wait.Add(1)
		go func(worker int) {
			defer wait.Done()
			for iteration := 0; iteration < 20; iteration++ {
				key := fmt.Sprintf("lru:local:concurrent-%d", (worker+iteration)%8)
				if _, err := runtime.SessionStatus(ctx, key); err != nil {
					errs <- fmt.Errorf("SessionStatus(%s): %w", key, err)
					return
				}
				if iteration%5 == 0 {
					// Pretend the idle timeout has elapsed so the reaper path
					// races the acquire path.
					runtime.evictIdleSessions(time.Now().Add(2 * time.Minute))
				}
			}
		}(worker)
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent session access error = %v", err)
	}

	runtime.enforceSessionCap()
	stats := runtime.sessionStats()
	if stats.Active > stats.Limit {
		t.Fatalf("cache stats after quiescing = %+v, want active <= limit", stats)
	}
	if stats.Evictions == 0 {
		t.Fatal("aggressive idle reaping produced no evictions")
	}
}

type idleRunner struct{}

func (idleRunner) RunTurn(context.Context, agent.TurnInput) (agent.TurnResult, error) {
	return agent.TurnResult{Status: agent.TurnStatusCompleted}, nil
}

type blockingChatServer struct {
	*httptest.Server
	started chan struct{}
	release chan struct{}
	done    chan struct{}
}

func newBlockingChatServer(t *testing.T) *blockingChatServer {
	t.Helper()
	server := &blockingChatServer{
		started: make(chan struct{}, 8),
		release: make(chan struct{}, 8),
		done:    make(chan struct{}),
	}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case server.started <- struct{}{}:
		default:
		}
		select {
		case <-server.release:
		case <-server.done:
			return
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id": "chatcmpl-blocking",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "done"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7}
		}`)
	}))
	t.Cleanup(server.Server.Close)
	// Close releases any handler still parked on release; it must be registered
	// after Server.Close so LIFO cleanup unblocks handlers before Close waits.
	t.Cleanup(func() { close(server.done) })
	return server
}
