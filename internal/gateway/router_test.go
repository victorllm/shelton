package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

type fakeSubmission struct {
	Key   string
	Text  string
	Queue bool
}

type fakeGatewayRuntime struct {
	mu sync.Mutex

	submissions    []fakeSubmission
	submitErr      error
	submitSession  string
	status         SessionStatus
	statusErr      error
	interrupts     int
	interrupt      bool
	newSessions    int
	newSessionID   string
	newSessionErr  error
	subscribeCount int
	streams        map[string]*fakeEventStream
	byKey          map[string]Messages
	bySession      map[string]Messages
	skills         map[string]string
	resolveFn      func(id, decision string) (ApprovalResult, error)
	resolveCalls   []string
}

func newFakeGatewayRuntime() *fakeGatewayRuntime {
	return &fakeGatewayRuntime{
		submitSession: "sess-1",
		newSessionID:  "sess-new",
		streams:       make(map[string]*fakeEventStream),
		byKey:         make(map[string]Messages),
		bySession:     make(map[string]Messages),
		skills:        make(map[string]string),
	}
}

func (f *fakeGatewayRuntime) Submit(ctx context.Context, key, text string, queue bool) (Submitted, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submitErr != nil {
		return Submitted{}, f.submitErr
	}
	f.submissions = append(f.submissions, fakeSubmission{Key: key, Text: text, Queue: queue})
	return Submitted{SessionID: f.submitSession, Queued: queue}, nil
}

func (f *fakeGatewayRuntime) Subscribe(ctx context.Context, key string) (EventStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subscribeCount++
	if stream := f.streams[key]; stream != nil {
		return stream, nil
	}
	stream := &fakeEventStream{ch: make(chan model.Event, 32)}
	f.streams[key] = stream
	return stream, nil
}

func (f *fakeGatewayRuntime) Interrupt(ctx context.Context, key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupts++
	return f.interrupt, nil
}

func (f *fakeGatewayRuntime) NewSession(ctx context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.newSessions++
	if f.newSessionErr != nil {
		return "", f.newSessionErr
	}
	return f.newSessionID, nil
}

func (f *fakeGatewayRuntime) SessionStatus(ctx context.Context, key string) (SessionStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, f.statusErr
}

func (f *fakeGatewayRuntime) ResolveApproval(ctx context.Context, id, decision string) (ApprovalResult, error) {
	f.mu.Lock()
	f.resolveCalls = append(f.resolveCalls, id+":"+decision)
	resolve := f.resolveFn
	f.mu.Unlock()
	if resolve != nil {
		return resolve(id, decision)
	}
	return ApprovalResult{ApprovalID: id, Decision: decision}, nil
}

func (f *fakeGatewayRuntime) Messages(ctx context.Context, key string, limit int) (Messages, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if page, ok := f.byKey[key]; ok {
		return page, nil
	}
	return Messages{SessionID: f.submitSession}, nil
}

func (f *fakeGatewayRuntime) MessagesForSession(ctx context.Context, sessionID string, limit int) (Messages, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if page, ok := f.bySession[sessionID]; ok {
		return page, nil
	}
	return Messages{SessionID: sessionID}, nil
}

func (f *fakeGatewayRuntime) SkillCommand(ctx context.Context, name, args string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	expanded, ok := f.skills[name]
	return expanded, ok, nil
}

func (f *fakeGatewayRuntime) submitted() []fakeSubmission {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeSubmission(nil), f.submissions...)
}

func (f *fakeGatewayRuntime) emit(t *testing.T, key string, event model.Event) {
	t.Helper()
	f.mu.Lock()
	stream := f.streams[key]
	f.mu.Unlock()
	if stream == nil {
		t.Fatalf("no event stream for %q", key)
	}
	select {
	case stream.ch <- event:
	case <-time.After(time.Second):
		t.Fatalf("event stream for %q is full", key)
	}
}

type fakeEventStream struct {
	ch chan model.Event
}

func (s *fakeEventStream) Events() <-chan model.Event { return s.ch }
func (s *fakeEventStream) Close()                     {}

type fakeGatewayAdapter struct {
	mu sync.Mutex

	sent       []OutboundMessage
	fetchData  []byte
	fetchErr   error
	fetchLimit int64
	fetchCalls int
}

func (f *fakeGatewayAdapter) Name() string { return "telegram" }

func (f *fakeGatewayAdapter) Start(ctx context.Context, sink InboundSink) error { return nil }

func (f *fakeGatewayAdapter) Stop(ctx context.Context) error { return nil }

func (f *fakeGatewayAdapter) Send(ctx context.Context, message OutboundMessage) (Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, message)
	return Receipt{MessageIDs: []string{"sent-1"}}, nil
}

func (f *fakeGatewayAdapter) Capabilities() Capabilities {
	return Capabilities{MaxTextLength: 1000, Markdown: true, Media: true, Threads: true}
}

func (f *fakeGatewayAdapter) FetchAttachment(ctx context.Context, attachment Attachment, w io.Writer, limit int64) (int64, error) {
	f.mu.Lock()
	f.fetchCalls++
	f.fetchLimit = limit
	data, err := f.fetchData, f.fetchErr
	f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	written, writeErr := w.Write(data)
	return int64(written), writeErr
}

func (f *fakeGatewayAdapter) sentMessages() []OutboundMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]OutboundMessage(nil), f.sent...)
}

func (f *fakeGatewayAdapter) sentTexts() []string {
	messages := f.sentMessages()
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		if message.Text != "" {
			texts = append(texts, message.Text)
		}
	}
	return texts
}

func newRouterTest(t *testing.T, options AuthOptions, runtime *fakeGatewayRuntime) (*Router, *fakeGatewayAdapter) {
	t.Helper()
	adapter := &fakeGatewayAdapter{}
	router, err := NewRouter(RouterOptions{
		Adapter:    adapter,
		Runtime:    runtime,
		Authorizer: NewAuthorizer(options, nil),
		Logger:     slog.New(slog.NewTextHandler(discardWriter{}, nil)),
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	t.Cleanup(router.Close)
	return router, adapter
}

func allowedAuth() AuthOptions {
	return AuthOptions{AllowedUsers: []string{"42"}}
}

func telegramEvent(id, text string) MessageEvent {
	return MessageEvent{
		Platform:  PlatformTelegram,
		ChatType:  ChatPrivate,
		ChatID:    "100",
		UserID:    "42",
		UserName:  "alice",
		MessageID: id,
		Text:      text,
	}
}

func eventually(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition was not met before the timeout")
}

func TestRouterDeniesUnknownPrivateUser(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, adapter := newRouterTest(t, AuthOptions{}, runtime)
	router.Handle(context.Background(), telegramEvent("1", "hello"))

	texts := adapter.sentTexts()
	if len(texts) != 1 || !strings.Contains(texts[0], "not authorized") {
		t.Fatalf("replies = %q, want one authorization denial", texts)
	}
	if len(runtime.submitted()) != 0 {
		t.Fatal("unauthorized message reached the runtime")
	}
}

func TestRouterDeniesUnknownGroupSilently(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, adapter := newRouterTest(t, AuthOptions{}, runtime)
	event := telegramEvent("1", "hello")
	event.ChatType = ChatGroup
	event.ChatID = "-100"
	router.Handle(context.Background(), event)

	if len(adapter.sentMessages()) != 0 {
		t.Fatalf("group denial sent replies: %+v", adapter.sentMessages())
	}
	if len(runtime.submitted()) != 0 {
		t.Fatal("unauthorized group message reached the runtime")
	}
}

func TestRouterPairingReply(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	adapter := &fakeGatewayAdapter{}
	pairing := &fakePairingStore{}
	router, err := NewRouter(RouterOptions{
		Adapter:    adapter,
		Runtime:    runtime,
		Authorizer: NewAuthorizer(AuthOptions{PairingEnabled: true}, pairing),
		Logger:     slog.New(slog.NewTextHandler(discardWriter{}, nil)),
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	t.Cleanup(router.Close)

	router.Handle(context.Background(), telegramEvent("1", "hi"))
	texts := adapter.sentTexts()
	if len(texts) != 1 || !strings.Contains(texts[0], "ABCDEFGH") {
		t.Fatalf("replies = %q, want a pairing code", texts)
	}
	if len(runtime.submitted()) != 0 {
		t.Fatal("unpaired user reached the runtime")
	}
}

func TestRouterAllowlistedSubmissionUsesSessionKey(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, _ := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "hello"))

	submissions := runtime.submitted()
	if len(submissions) != 1 {
		t.Fatalf("submissions = %+v", submissions)
	}
	if submissions[0].Key != "gw:telegram:private:100" {
		t.Errorf("key = %q", submissions[0].Key)
	}
	if submissions[0].Text != "hello" || submissions[0].Queue {
		t.Errorf("submission = %+v", submissions[0])
	}
}

func TestRouterThreadSessionKey(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, _ := newRouterTest(t, allowedAuth(), runtime)
	event := telegramEvent("1", "hello")
	event.ThreadID = "77"
	router.Handle(context.Background(), event)

	submissions := runtime.submitted()
	if len(submissions) != 1 {
		t.Fatalf("submissions = %+v", submissions)
	}
	if submissions[0].Key != "gw:telegram:private:100:77" {
		t.Errorf("key = %q, want the thread-scoped key", submissions[0].Key)
	}
}

func TestRouterDedupe(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, _ := newRouterTest(t, allowedAuth(), runtime)
	event := telegramEvent("1", "hello")
	router.Handle(context.Background(), event)
	router.Handle(context.Background(), event)
	if len(runtime.submitted()) != 1 {
		t.Fatalf("duplicate delivery reached the runtime: %+v", runtime.submitted())
	}
}

func TestRouterStopAndStatus(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	runtime.interrupt = true
	runtime.status = SessionStatus{
		SessionID: "sess-1", State: "running", Model: "fake/model", Messages: 3,
	}
	router, adapter := newRouterTest(t, allowedAuth(), runtime)

	router.Handle(context.Background(), telegramEvent("1", "/stop"))
	if runtime.interrupts != 1 {
		t.Errorf("interrupts = %d, want 1", runtime.interrupts)
	}
	router.Handle(context.Background(), telegramEvent("2", "/status"))
	texts := strings.Join(adapter.sentTexts(), "\n")
	for _, want := range []string{"sess-1", "running", "fake/model", "messages: 3"} {
		if !strings.Contains(texts, want) {
			t.Errorf("status reply missing %q:\n%s", want, texts)
		}
	}
	if len(runtime.submitted()) != 0 {
		t.Error("/stop or /status was submitted as a message")
	}
}

func TestRouterQueueMode(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, _ := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "/queue"))
	router.Handle(context.Background(), telegramEvent("2", "hello"))
	router.Handle(context.Background(), telegramEvent("3", "/queue"))
	router.Handle(context.Background(), telegramEvent("4", "later"))

	submissions := runtime.submitted()
	if len(submissions) != 2 {
		t.Fatalf("submissions = %+v", submissions)
	}
	if !submissions[0].Queue || submissions[0].Text != "hello" {
		t.Errorf("queued submission = %+v", submissions[0])
	}
	if submissions[1].Queue || submissions[1].Text != "later" {
		t.Errorf("interrupt submission = %+v", submissions[1])
	}
}

func TestRouterNewSession(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, adapter := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "hello"))
	router.Handle(context.Background(), telegramEvent("2", "/new"))

	if runtime.newSessions != 1 {
		t.Errorf("NewSession calls = %d, want 1", runtime.newSessions)
	}
	if runtime.subscribeCount != 2 {
		t.Errorf("Subscribe calls = %d, want 2 (initial + new session)", runtime.subscribeCount)
	}
	texts := strings.Join(adapter.sentTexts(), "\n")
	if !strings.Contains(texts, "sess-new") {
		t.Errorf("new session reply = %q", texts)
	}
}

func TestRouterApprovalCommands(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	runtime.status.PendingApprovals = []PendingApproval{
		{ID: "ap1", ToolName: "terminal", Command: "rm -rf build"},
	}
	router, adapter := newRouterTest(t, allowedAuth(), runtime)

	router.Handle(context.Background(), telegramEvent("1", "/approve"))
	if len(runtime.resolveCalls) != 1 || runtime.resolveCalls[0] != "ap1:once" {
		t.Fatalf("resolve calls = %v, want [ap1:once]", runtime.resolveCalls)
	}
	if len(adapter.sentTexts()) == 0 {
		t.Error("approval command sent no reply")
	}

	runtime.mu.Lock()
	runtime.status.PendingApprovals = append(runtime.status.PendingApprovals,
		PendingApproval{ID: "ap2", ToolName: "terminal"})
	runtime.mu.Unlock()
	router.Handle(context.Background(), telegramEvent("2", "/approve"))
	texts := strings.Join(adapter.sentTexts(), "\n")
	if !strings.Contains(texts, "More than one approval") {
		t.Errorf("ambiguous approval reply = %q", texts)
	}

	router.Handle(context.Background(), telegramEvent("3", "/deny ap2"))
	runtime.mu.Lock()
	resolveCalls := append([]string(nil), runtime.resolveCalls...)
	runtime.mu.Unlock()
	if len(resolveCalls) != 2 || resolveCalls[1] != "ap2:deny" {
		t.Errorf("resolve calls = %v, want second ap2:deny", resolveCalls)
	}
}

func TestRouterApprovalConfirmation(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	runtime.status.PendingApprovals = []PendingApproval{{ID: "ap1", ToolName: "terminal"}}
	runtime.resolveFn = func(id, decision string) (ApprovalResult, error) {
		if decision == "always" {
			return ApprovalResult{ApprovalID: id, Decision: decision, ConfirmationRequired: true}, nil
		}
		return ApprovalResult{ApprovalID: id, Decision: decision}, nil
	}
	router, adapter := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "/approve ap1 always"))
	texts := strings.Join(adapter.sentTexts(), "\n")
	if !strings.Contains(texts, "/approve ap1 confirm") {
		t.Errorf("confirmation reply = %q", texts)
	}
}

func TestRouterUnknownAndSkillCommands(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	runtime.skills["summarize"] = "<skill name=\"summarize\">body</skill>"
	router, adapter := newRouterTest(t, allowedAuth(), runtime)

	router.Handle(context.Background(), telegramEvent("1", "/nope"))
	texts := strings.Join(adapter.sentTexts(), "\n")
	if !strings.Contains(texts, "Unknown command /nope") {
		t.Errorf("unknown command reply = %q", texts)
	}
	if len(runtime.submitted()) != 0 {
		t.Error("unknown command reached the model")
	}

	router.Handle(context.Background(), telegramEvent("2", "/summarize all"))
	submissions := runtime.submitted()
	if len(submissions) != 1 || !strings.Contains(submissions[0].Text, "<skill name=\"summarize\">") {
		t.Fatalf("skill submission = %+v", submissions)
	}
}

func TestRouterIdleOnlyCommandsWhileRunning(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	runtime.status.State = "running"
	router, adapter := newRouterTest(t, allowedAuth(), runtime)

	router.Handle(context.Background(), telegramEvent("1", "/compact"))
	texts := strings.Join(adapter.sentTexts(), "\n")
	if !strings.Contains(texts, "session is busy") {
		t.Errorf("compact reply = %q", texts)
	}
	if len(runtime.submitted()) != 0 {
		t.Error("/compact ran while busy")
	}

	router.Handle(context.Background(), telegramEvent("2", "/model other-model"))
	texts = strings.Join(adapter.sentTexts(), "\n")
	if !strings.Contains(texts, "session is busy") {
		t.Errorf("model reply = %q", texts)
	}
}

func TestRouterModelQuery(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	runtime.status.Model = "fake/model"
	router, adapter := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "/model"))
	if texts := strings.Join(adapter.sentTexts(), "\n"); !strings.Contains(texts, "fake/model") {
		t.Errorf("model reply = %q", texts)
	}
	router.Handle(context.Background(), telegramEvent("2", "/model other"))
	if texts := strings.Join(adapter.sentTexts(), "\n"); !strings.Contains(texts, "not available yet") {
		t.Errorf("model change reply = %q", texts)
	}
}

func TestRouterDeliversFinishedTurnOnce(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, adapter := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "hello"))

	runtime.mu.Lock()
	runtime.bySession["sess-1"] = Messages{
		SessionID: "sess-1",
		Messages: []Message{
			{ID: "u1", Role: "user", Text: "hello"},
			{ID: "a1", Role: "assistant", Text: "Done"},
		},
	}
	runtime.mu.Unlock()
	event := model.Event{Type: model.EventTurnFinished, SessionID: "sess-1", Status: "completed"}
	runtime.emit(t, "gw:telegram:private:100", event)

	eventually(t, time.Second, func() bool {
		for _, message := range adapter.sentMessages() {
			if message.Text == "Done" && message.Markdown {
				return true
			}
		}
		return false
	})

	runtime.emit(t, "gw:telegram:private:100", event)
	time.Sleep(50 * time.Millisecond)
	count := 0
	for _, message := range adapter.sentMessages() {
		if message.Text == "Done" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("reply delivered %d times, want once", count)
	}
}

func TestRouterSkipsToolCallsAndCanceledTurns(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, adapter := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "hello"))

	runtime.mu.Lock()
	runtime.bySession["sess-1"] = Messages{
		SessionID: "sess-1",
		Messages: []Message{
			{ID: "a1", Role: "assistant", Text: "", HasToolCalls: true},
			{ID: "a2", Role: "assistant", Text: "Final"},
		},
	}
	runtime.mu.Unlock()
	runtime.emit(t, "gw:telegram:private:100",
		model.Event{Type: model.EventTurnFinished, SessionID: "sess-1", Status: "canceled"})
	runtime.emit(t, "gw:telegram:private:100",
		model.Event{Type: model.EventTurnFinished, SessionID: "sess-1", Status: "completed"})
	eventually(t, time.Second, func() bool {
		for _, text := range adapter.sentTexts() {
			if text == "Final" {
				return true
			}
		}
		return false
	})
	for _, text := range adapter.sentTexts() {
		if strings.Contains(text, "tool") {
			t.Errorf("tool-call message was delivered: %q", text)
		}
	}
}

func TestRouterDeliversApprovalPrompt(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, adapter := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "run it"))

	data, err := json.Marshal(map[string]any{
		"approval_id": "ap1",
		"command":     "rm -rf build",
		"risk":        "high",
		"reasons":     []string{"deletes files"},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	runtime.emit(t, "gw:telegram:private:100", model.Event{
		Type: model.EventApprovalRequested, SessionID: "sess-1",
		ToolName: "terminal", Data: data,
	})
	eventually(t, time.Second, func() bool {
		for _, text := range adapter.sentTexts() {
			if strings.Contains(text, "Approval required for terminal") &&
				strings.Contains(text, "/approve ap1") {
				return true
			}
		}
		return false
	})
}

func TestRouterInboundAttachmentAnnotation(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	adapter := &fakeGatewayAdapter{fetchData: []byte("file-body")}
	inbox := filepath.Join(t.TempDir(), "inbox")
	router, err := NewRouter(RouterOptions{
		Adapter:    adapter,
		Runtime:    runtime,
		Authorizer: NewAuthorizer(allowedAuth(), nil),
		Logger:     slog.New(slog.NewTextHandler(discardWriter{}, nil)),
		InboxDir:   inbox,
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	t.Cleanup(router.Close)

	event := telegramEvent("1", "read this")
	event.Attachments = []Attachment{{
		Kind: AttachmentDocument, FileID: "f1", FileName: "report.txt", Size: 9,
	}}
	router.Handle(context.Background(), event)
	submissions := runtime.submitted()
	if len(submissions) != 1 {
		t.Fatalf("submissions = %+v", submissions)
	}
	text := submissions[0].Text
	if !strings.Contains(text, "Attachments from the user") ||
		!strings.Contains(text, "saved to") ||
		!strings.Contains(text, "read this") {
		t.Fatalf("annotation = %q", text)
	}
	entries, err := os.ReadDir(inbox)
	if err != nil || len(entries) != 1 {
		t.Fatalf("inbox entries = %v, %v", entries, err)
	}
}

func TestRouterRejectsOversizedInput(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, adapter := newRouterTest(t, allowedAuth(), runtime)

	router.Handle(context.Background(), telegramEvent("1", strings.Repeat("a", defaultMaxInboundRunes+1)))
	if texts := strings.Join(adapter.sentTexts(), "\n"); !strings.Contains(texts, "too long") {
		t.Errorf("oversized text reply = %q", texts)
	}

	event := telegramEvent("2", "files")
	for i := 0; i < defaultMaxAttachments+1; i++ {
		event.Attachments = append(event.Attachments, Attachment{Kind: AttachmentDocument, FileID: "f"})
	}
	router.Handle(context.Background(), event)
	if texts := strings.Join(adapter.sentTexts(), "\n"); !strings.Contains(texts, "Too many attachments") {
		t.Errorf("attachment limit reply = %q", texts)
	}
	if len(runtime.submitted()) != 0 {
		t.Error("oversized input reached the runtime")
	}
}

func TestRouterIgnoresInvalidAndForeignEvents(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	router, adapter := newRouterTest(t, allowedAuth(), runtime)

	invalid := telegramEvent("1", "hi")
	invalid.UserID = ""
	router.Handle(context.Background(), invalid)

	foreign := telegramEvent("2", "hi")
	foreign.Platform = "webhook"
	router.Handle(context.Background(), foreign)

	if len(runtime.submitted()) != 0 || len(adapter.sentMessages()) != 0 {
		t.Fatalf("invalid events were processed: %+v / %+v", runtime.submitted(), adapter.sentMessages())
	}
}

func TestRouterSubmitErrorIsReported(t *testing.T) {
	runtime := newFakeGatewayRuntime()
	runtime.submitErr = model.NewError(model.CodeUnavailable, "test", "busy")
	router, adapter := newRouterTest(t, allowedAuth(), runtime)
	router.Handle(context.Background(), telegramEvent("1", "hello"))
	if texts := strings.Join(adapter.sentTexts(), "\n"); !strings.Contains(texts, "could not accept") {
		t.Errorf("submit error reply = %q", texts)
	}
}
