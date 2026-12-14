package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"shelton/internal/localapi"
	"shelton/internal/model"
)

// fakeAPI is a scripted Local API server. It records the order of calls so
// tests can prove SSE subscription happens before a prompt is submitted.
type fakeAPI struct {
	server *httptest.Server

	mu                 sync.Mutex
	workspace          string
	workspaces         map[string]string
	features           []string
	state              string
	queued             int
	statuses           map[string]string
	nextSession        int
	order              []string
	openCalls          []fakeOpenCall
	commandCalls       []fakeCommandCall
	messageCalls       []fakeMessageCall
	stopCalls          int
	approvalDecisions  []string
	approvalStatus     int
	commandOutcome     string
	commandText        string
	runSessionID       string
	eventSubs          map[string]map[uint64]chan model.Event
	nextSubID          uint64
	eventsClosed       map[string]bool
	healthStatus       int
	healthErrorMessage string

	// session/load fixtures.
	existsDisabled bool
	history        map[string][]localapi.Message
	historyCalls   []fakeHistoryCall
	historyStatus  int
	ignoreTextCap  bool

	// session/new workspace fixtures. openDisabled simulates a serve binary
	// from before the per-session workspace endpoint; openStatus simulates a
	// runtime rejection such as a workspace outside the allowlist.
	openDisabled bool
	openStatus   int
	openMessage  string
}

type fakeOpenCall struct {
	Key       string
	Workspace string
}

type fakeHistoryCall struct {
	Key          string
	Limit        int
	MaxTextBytes int
}

type fakeCommandCall struct {
	Key   string
	Text  string
	Queue bool
}

type fakeMessageCall struct {
	Key   string
	Text  string
	Queue bool
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	fake := &fakeAPI{
		statuses:       make(map[string]string),
		workspaces:     make(map[string]string),
		runSessionID:   "sess-run-1",
		eventSubs:      make(map[string]map[uint64]chan model.Event),
		eventsClosed:   make(map[string]bool),
		commandOutcome: "",
		history:        make(map[string][]localapi.Message),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /local/health", fake.handleHealth)
	mux.HandleFunc("GET /local/sessions/{key}/exists", fake.handleExists)
	mux.HandleFunc("POST /local/sessions/{key}/open", fake.handleOpen)
	mux.HandleFunc("GET /local/sessions/{key}/messages", fake.handleHistory)
	mux.HandleFunc("GET /local/sessions/{key}", fake.handleStatus)
	mux.HandleFunc("POST /local/sessions/{key}/commands", fake.handleCommand)
	mux.HandleFunc("POST /local/sessions/{key}/messages", fake.handleSubmit)
	mux.HandleFunc("POST /local/sessions/{key}/stop", fake.handleStop)
	mux.HandleFunc("POST /local/sessions/{key}/resume", fake.handleLifecycle("resume"))
	mux.HandleFunc("POST /local/sessions/{key}/fork", fake.handleLifecycle("fork"))
	mux.HandleFunc("POST /local/sessions/{key}/archive", fake.handleLifecycle("archive"))
	mux.HandleFunc("POST /local/sessions/{key}/unarchive", fake.handleLifecycle("unarchive"))
	mux.HandleFunc("GET /local/sessions/{key}/model", fake.handleGetModel)
	mux.HandleFunc("POST /local/sessions/{key}/model", fake.handleSetModel)
	mux.HandleFunc("POST /local/mcp/reload", fake.handleMCPReload)
	mux.HandleFunc("GET /local/models", fake.handleModelCatalog)
	mux.HandleFunc("GET /local/events", fake.handleEvents)
	mux.HandleFunc("POST /local/approvals/{id}", fake.handleApproval)
	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeAPI) record(action string) {
	f.mu.Lock()
	f.order = append(f.order, action)
	f.mu.Unlock()
}

func (f *fakeAPI) orderSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.order))
	copy(out, f.order)
	return out
}

func (f *fakeAPI) indexOf(prefix string) int {
	for index, action := range f.orderSnapshot() {
		if len(action) >= len(prefix) && action[:len(prefix)] == prefix {
			return index
		}
	}
	return -1
}

func (f *fakeAPI) waitForOrder(t *testing.T, prefix string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if f.indexOf(prefix) >= 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for call %q; order=%v", prefix, f.orderSnapshot())
}

func (f *fakeAPI) handleHealth(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	status := f.healthStatus
	message := f.healthErrorMessage
	health := localapi.Health{
		Status:    "ok",
		Version:   "fake",
		Features:  append([]string(nil), f.features...),
		Workspace: f.workspace,
	}
	f.mu.Unlock()
	if status != 0 {
		http.Error(w, message, status)
		return
	}
	writeFakeJSON(w, http.StatusOK, health)
}

func (f *fakeAPI) sessionIDLocked(key string) string {
	if id := f.statuses[key]; id != "" {
		return id
	}
	f.nextSession++
	id := fmt.Sprintf("sess-%d", f.nextSession)
	f.statuses[key] = id
	return id
}

func (f *fakeAPI) handleStatus(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	f.mu.Lock()
	id := f.sessionIDLocked(key)
	state := f.state
	if state == "" {
		state = "idle"
	}
	workspace := f.workspaces[key]
	if workspace == "" {
		workspace = f.workspace
	}
	status := localapi.SessionStatus{
		Key:       key,
		SessionID: id,
		State:     state,
		Queued:    f.queued,
		Workspace: workspace,
		Status:    "active",
	}
	f.order = append(f.order, "status:"+key)
	f.mu.Unlock()
	writeFakeJSON(w, http.StatusOK, status)
}

// handleOpen mirrors POST /local/sessions/{key}/open: it binds the key to the
// requested cwd and remembers the resolved workspace for later status calls.
func (f *fakeAPI) handleOpen(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var request struct {
		Workspace string `json:"workspace"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeFakeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]string{"code": "invalid_input", "message": "bad workspace"},
		})
		return
	}
	f.mu.Lock()
	f.openCalls = append(f.openCalls, fakeOpenCall{Key: key, Workspace: request.Workspace})
	f.order = append(f.order, "open:"+key)
	disabled := f.openDisabled
	status := f.openStatus
	message := f.openMessage
	f.mu.Unlock()
	if disabled {
		writeFakeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]string{"code": "not_found", "message": "not supported"},
		})
		return
	}
	if status != 0 {
		if message == "" {
			message = "workspace rejected"
		}
		writeFakeJSON(w, status, map[string]any{
			"error": map[string]string{"code": "invalid_input", "message": message},
		})
		return
	}
	workspace := request.Workspace
	if resolved, err := resolveExistingPath(workspace); err == nil {
		workspace = resolved
	}
	f.mu.Lock()
	if existing := f.workspaces[key]; existing != "" && !samePath(existing, workspace) {
		f.mu.Unlock()
		writeFakeJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]string{"code": "conflict", "message": "different workspace"},
		})
		return
	}
	f.workspaces[key] = workspace
	id := f.sessionIDLocked(key)
	state := f.state
	if state == "" {
		state = "idle"
	}
	statusBody := localapi.SessionStatus{
		Key:       key,
		SessionID: id,
		State:     state,
		Workspace: workspace,
		Status:    "active",
	}
	f.mu.Unlock()
	writeFakeJSON(w, http.StatusOK, statusBody)
}

func (f *fakeAPI) openSnapshot() []fakeOpenCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeOpenCall, len(f.openCalls))
	copy(out, f.openCalls)
	return out
}

// handleExists mirrors GET /local/sessions/{key}/exists: it never allocates a
// session. existsDisabled simulates a serve binary from before session/load.
func (f *fakeAPI) handleExists(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	f.mu.Lock()
	disabled := f.existsDisabled
	exists := f.statuses[key] != ""
	f.order = append(f.order, "exists:"+key)
	f.mu.Unlock()
	if disabled {
		writeFakeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]string{"code": "not_found", "message": "not found"},
		})
		return
	}
	writeFakeJSON(w, http.StatusOK, map[string]bool{"exists": exists})
}

// handleHistory mirrors GET /local/sessions/{key}/messages. It does not
// create a session and applies the same display cap as the real server.
func (f *fakeAPI) handleHistory(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 200 {
			writeFakeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "invalid_input", "message": "bad limit"},
			})
			return
		}
		limit = value
	}
	maxTextBytes := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("max_text_bytes")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 64<<10 {
			writeFakeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "invalid_input", "message": "bad max_text_bytes"},
			})
			return
		}
		maxTextBytes = value
	}
	f.mu.Lock()
	f.historyCalls = append(f.historyCalls, fakeHistoryCall{
		Key: key, Limit: limit, MaxTextBytes: maxTextBytes,
	})
	messages := append([]localapi.Message(nil), f.history[key]...)
	sessionID := f.statuses[key]
	status := f.historyStatus
	ignoreCap := f.ignoreTextCap
	f.mu.Unlock()
	if status != 0 {
		writeFakeJSON(w, status, map[string]any{
			"error": map[string]string{"code": "internal", "message": "history failed"},
		})
		return
	}
	if len(messages) > limit {
		messages = messages[len(messages)-limit:]
	}
	if maxTextBytes > 0 && !ignoreCap {
		for i := range messages {
			messages[i].Text = fakeTruncateText(messages[i].Text, maxTextBytes)
		}
	}
	writeFakeJSON(w, http.StatusOK, localapi.Messages{
		Key: key, SessionID: sessionID, Messages: messages,
	})
}

func fakeTruncateText(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "..."
}

func (f *fakeAPI) historySnapshot() []fakeHistoryCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeHistoryCall, len(f.historyCalls))
	copy(out, f.historyCalls)
	return out
}

func (f *fakeAPI) handleCommand(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var request struct {
		Text  string `json:"text"`
		Queue bool   `json:"queue"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.commandCalls = append(f.commandCalls, fakeCommandCall{Key: key, Text: request.Text, Queue: request.Queue})
	f.order = append(f.order, "command:"+key)
	outcome := f.commandOutcome
	if outcome == "" {
		outcome = localapi.CommandOutcomeMessage
	}
	response := localapi.CommandResponse{
		Key:     key,
		Outcome: outcome,
		Name:    "command",
		Text:    f.commandText,
	}
	if outcome == localapi.CommandOutcomeMessage || outcome == localapi.CommandOutcomeSkill {
		response.SessionID = f.runSessionID
	}
	f.mu.Unlock()
	writeFakeJSON(w, http.StatusOK, response)
}

func (f *fakeAPI) handleSubmit(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var request struct {
		Text  string `json:"text"`
		Queue bool   `json:"queue"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.messageCalls = append(f.messageCalls, fakeMessageCall{Key: key, Text: request.Text, Queue: request.Queue})
	f.order = append(f.order, "message:"+key)
	sessionID := f.runSessionID
	f.mu.Unlock()
	writeFakeJSON(w, http.StatusAccepted, localapi.Submitted{
		Key: key, SessionID: sessionID,
	})
}

func (f *fakeAPI) handleStop(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	f.mu.Lock()
	f.stopCalls++
	f.order = append(f.order, "stop:"+key)
	f.mu.Unlock()
	writeFakeJSON(w, http.StatusOK, map[string]bool{"stopped": true})
}

func (f *fakeAPI) approvalSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.approvalDecisions))
	copy(out, f.approvalDecisions)
	return out
}

func (f *fakeAPI) handleApproval(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Decision string `json:"decision"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.approvalDecisions = append(f.approvalDecisions, request.Decision)
	status := f.approvalStatus
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		writeFakeJSON(w, status, map[string]any{
			"error": map[string]string{"code": "conflict", "message": "already resolved"},
		})
		return
	}
	writeFakeJSON(w, http.StatusOK, localapi.ApprovalResult{
		ApprovalID: r.PathValue("id"),
		Decision:   request.Decision,
	})
}

// subscribeEvents registers one SSE reader. Unlike a single shared channel,
// each connection gets its own buffer: a closed client whose handler has not
// noticed cancellation yet can no longer steal events from the next prompt.
func (f *fakeAPI) subscribeEvents(key string) (uint64, chan model.Event, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.eventsClosed[key] {
		return 0, nil, false
	}
	f.nextSubID++
	id := f.nextSubID
	events := make(chan model.Event, 64)
	if f.eventSubs[key] == nil {
		f.eventSubs[key] = make(map[uint64]chan model.Event)
	}
	f.eventSubs[key][id] = events
	return id, events, true
}

func (f *fakeAPI) unsubscribeEvents(key string, id uint64) {
	f.mu.Lock()
	delete(f.eventSubs[key], id)
	f.mu.Unlock()
}

func (f *fakeAPI) handleEvents(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("session")
	id, events, live := f.subscribeEvents(key)
	defer f.unsubscribeEvents(key, id)
	f.record("subscribe:" + key)

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()
	if !live {
		return
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			data, err := json.Marshal(event)
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (f *fakeAPI) sendEvent(t *testing.T, key string, event model.Event) {
	t.Helper()
	f.mu.Lock()
	subs := make([]chan model.Event, 0, len(f.eventSubs[key]))
	for _, events := range f.eventSubs[key] {
		subs = append(subs, events)
	}
	f.mu.Unlock()
	if len(subs) == 0 {
		t.Fatalf("no live SSE subscriber for %q (event %s)", key, event.Type)
	}
	deadline := time.After(3 * time.Second)
	for _, events := range subs {
		select {
		case events <- event:
		case <-deadline:
			t.Fatalf("timed out sending event %s", event.Type)
		}
	}
}

func (f *fakeAPI) closeEvents(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.eventsClosed[key] {
		return
	}
	f.eventsClosed[key] = true
	for id, events := range f.eventSubs[key] {
		close(events)
		delete(f.eventSubs[key], id)
	}
}

func (f *fakeAPI) commandSnapshot() []fakeCommandCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeCommandCall, len(f.commandCalls))
	copy(out, f.commandCalls)
	return out
}

func (f *fakeAPI) messageSnapshot() []fakeMessageCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeMessageCall, len(f.messageCalls))
	copy(out, f.messageCalls)
	return out
}

func (f *fakeAPI) stopSnapshot() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopCalls
}

func writeFakeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
}

// wireFrame is the decoded protocol frame seen by the test client.
type wireFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *wireError      `json:"error"`
}

type wireError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

type harness struct {
	t      *testing.T
	fake   *fakeAPI
	in     *io.PipeWriter
	out    *io.PipeReader
	reader *bufio.Reader
	outIn  *io.PipeWriter
	errOut *bytes.Buffer
	cancel context.CancelFunc
	done   chan error
	nextID int

	exitOnce sync.Once
	exitErr  error
}

func newHarness(t *testing.T, fake *fakeAPI) *harness {
	t.Helper()
	client, err := localapi.NewTCPClient(fake.server.URL, "")
	if err != nil {
		t.Fatalf("new local API client: %v", err)
	}
	return newHarnessWithClient(t, fake, client)
}

func newHarnessWithClient(t *testing.T, fake *fakeAPI, client *localapi.Client) *harness {
	t.Helper()
	inReader, inWriter := io.Pipe()
	outReader, outWriter := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{
		t:      t,
		fake:   fake,
		in:     inWriter,
		out:    outReader,
		reader: bufio.NewReaderSize(outReader, 64*1024),
		outIn:  outWriter,
		errOut: &bytes.Buffer{},
		cancel: cancel,
		done:   make(chan error, 1),
	}
	go func() {
		h.done <- Run(ctx, Options{
			Client:  client,
			Version: "1.2.3-test",
			In:      inReader,
			Out:     outWriter,
			Err:     h.errOut,
		})
	}()
	t.Cleanup(h.close)
	return h
}

func (h *harness) close() {
	h.cancel()
	_ = h.in.Close()
	_ = h.outIn.Close()
	_ = h.out.Close()
	_ = h.waitExit(5 * time.Second)
}

func (h *harness) waitExit(timeout time.Duration) error {
	h.exitOnce.Do(func() {
		select {
		case h.exitErr = <-h.done:
		case <-time.After(timeout):
			h.t.Errorf("acp.Run did not stop")
		}
	})
	return h.exitErr
}

func (h *harness) sendRequest(method string, params any) int {
	h.nextID++
	id := h.nextID
	frame := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		frame["params"] = params
	}
	h.writeJSON(frame)
	return id
}

func (h *harness) sendNotification(method string, params any) {
	frame := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		frame["params"] = params
	}
	h.writeJSON(frame)
}

func (h *harness) sendResponse(id any, result any) {
	h.writeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (h *harness) sendErrorResponse(id any, code int, message string) {
	h.writeJSON(map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": message}})
}

func (h *harness) sendRaw(raw string) {
	h.write([]byte(raw + "\n"))
}

func (h *harness) writeJSON(value any) {
	data, err := json.Marshal(value)
	if err != nil {
		h.t.Fatalf("marshal frame: %v", err)
	}
	h.write(append(data, '\n'))
}

func (h *harness) write(data []byte) {
	done := make(chan error, 1)
	go func() {
		_, err := h.in.Write(data)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			h.t.Fatalf("write request: %v", err)
		}
	case <-time.After(5 * time.Second):
		h.t.Fatalf("timed out writing request")
	}
}

func (h *harness) nextFrame(timeout time.Duration) wireFrame {
	h.t.Helper()
	type result struct {
		frame wireFrame
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := h.reader.ReadBytes('\n')
		if err != nil {
			ch <- result{err: err}
			return
		}
		var frame wireFrame
		if err := json.Unmarshal(bytes.TrimSpace(line), &frame); err != nil {
			ch <- result{err: fmt.Errorf("decode frame: %w (line %q)", err, line)}
			return
		}
		ch <- result{frame: frame}
	}()
	select {
	case got := <-ch:
		if got.err != nil {
			h.t.Fatalf("read frame: %v", got.err)
		}
		return got.frame
	case <-time.After(timeout):
		h.t.Fatalf("timed out waiting for a frame")
		return wireFrame{}
	}
}

// readResponse collects notifications until the response with id arrives.
func (h *harness) readResponse(id int, timeout time.Duration) (wireFrame, []wireFrame) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	var notifications []wireFrame
	for {
		frame := h.nextFrame(time.Until(deadline))
		if frame.Method != "" || len(frame.ID) == 0 || string(frame.ID) == "null" {
			notifications = append(notifications, frame)
			continue
		}
		var got int
		if err := json.Unmarshal(frame.ID, &got); err == nil && got == id {
			return frame, notifications
		}
		notifications = append(notifications, frame)
	}
}

func decodeResult[T any](t *testing.T, frame wireFrame) T {
	t.Helper()
	if frame.Error != nil {
		t.Fatalf("expected result, got error %d: %s", frame.Error.Code, frame.Error.Message)
	}
	var value T
	if err := json.Unmarshal(frame.Result, &value); err != nil {
		t.Fatalf("decode result: %v\nraw: %s", err, frame.Result)
	}
	return value
}

func requireError(t *testing.T, frame wireFrame, code int) {
	t.Helper()
	if frame.Error == nil {
		t.Fatalf("expected JSON-RPC error %d, got result %s", code, frame.Result)
	}
	if frame.Error.Code != code {
		t.Fatalf("error code = %d, want %d (message %q)", frame.Error.Code, code, frame.Error.Message)
	}
	if got, _ := frame.Error.Data["code"].(float64); int(got) != code {
		t.Fatalf("error data code = %v, want %d", frame.Error.Data["code"], code)
	}
}

func (f *fakeAPI) handleLifecycle(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		var request struct {
			Key             string `json:"key"`
			Title           string `json:"title"`
			BeforeMessageID string `json:"before_message_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		f.mu.Lock()
		f.order = append(f.order, action+":"+key)
		targetKey := key
		if action == "resume" && request.Key != "" {
			targetKey = request.Key
		}
		if action == "fork" && request.Key != "" {
			targetKey = request.Key
		}
		if action == "fork" || action == "resume" {
			if f.statuses[targetKey] == "" {
				f.statuses[targetKey] = "sess-" + action
			}
		}
		f.mu.Unlock()
		result := localapi.SessionLifecycleResult{SessionKey: targetKey, SessionID: "sess-" + action,
			ConversationID: "conv-" + action, Archived: action == "archive"}
		writeFakeJSON(w, http.StatusOK, result)
	}
}

func (f *fakeAPI) handleGetModel(w http.ResponseWriter, r *http.Request) {
	writeFakeJSON(w, http.StatusOK, localapi.SessionModelResponse{Model: "local/test",
		SessionID: "sess-model", Provider: "local", Source: "session",
		ModelInfo: &localapi.ModelInfo{ID: "local/test", Provider: "local", Model: "test", Available: true}})
}

func (f *fakeAPI) handleSetModel(w http.ResponseWriter, r *http.Request) {
	var request localapi.SessionModelRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeFakeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_input", "message": "bad model"}})
		return
	}
	writeFakeJSON(w, http.StatusOK, localapi.SessionModelResponse{Model: request.Model})
}

func (f *fakeAPI) handleMCPReload(w http.ResponseWriter, r *http.Request) {
	writeFakeJSON(w, http.StatusOK, localapi.MCPReloadResponse{Tools: []string{"mcp__demo__echo"}})
}

func (f *fakeAPI) handleModelCatalog(w http.ResponseWriter, r *http.Request) {
	writeFakeJSON(w, http.StatusOK, localapi.ModelCatalogResponse{Default: "local/test",
		Models: []localapi.ModelInfo{{ID: "local/test", Provider: "local", Model: "test", Available: true}}})
}
