package acp

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/testutil"
)

// seedLoadable registers a deterministic acp_<hex> identity and marks its
// derived acp:local:<hex> key as already persisted on the fake runtime.
func seedLoadable(t *testing.T, fake *fakeAPI) (sessionID, sessionKey string) {
	t.Helper()
	sessionID, sessionKey, err := newSessionIdentity()
	if err != nil {
		t.Fatalf("new session identity: %v", err)
	}
	fake.mu.Lock()
	fake.statuses[sessionKey] = "sess-restored"
	fake.mu.Unlock()
	return sessionID, sessionKey
}

func nonCommandUpdates(t *testing.T, frames []wireFrame) []wireFrame {
	t.Helper()
	out := make([]wireFrame, 0, len(frames))
	for _, frame := range frames {
		if frame.Method != "session/update" {
			out = append(out, frame)
			continue
		}
		var params struct {
			Update struct {
				SessionUpdate string `json:"sessionUpdate"`
			} `json:"update"`
		}
		if err := json.Unmarshal(frame.Params, &params); err != nil {
			t.Fatalf("decode update: %v", err)
		}
		if params.Update.SessionUpdate == updateAvailableCommands {
			continue
		}
		out = append(out, frame)
	}
	return out
}

func sendLoad(h *harness, sessionID, cwd string) int {
	return h.sendRequest("session/load", map[string]any{
		"sessionId":  sessionID,
		"cwd":        cwd,
		"mcpServers": []any{},
	})
}

func TestSessionLoadReplaysHistoryAndContinues(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	fake.features = []string{localapi.FeatureControlPlane}
	h := newHarness(t, fake)
	sessionID, key := seedLoadable(t, fake)
	fake.mu.Lock()
	fake.history[key] = []localapi.Message{
		{ID: "m1", Role: "user", Text: "hello"},
		{ID: "m2", Role: "tool", Text: "tool output is not replayed"},
		{ID: "m3", Role: "assistant", Text: "first answer"},
		{ID: "m4", Role: "assistant", Text: "   "},
		{ID: "m5", Role: "assistant", Text: "second answer"},
	}
	fake.mu.Unlock()

	id := sendLoad(h, sessionID, fake.workspace)
	frame, notifications := h.readResponse(id, testTimeout)
	if frame.Error != nil {
		t.Fatalf("session/load failed: %d %s", frame.Error.Code, frame.Error.Message)
	}
	if got := strings.TrimSpace(string(frame.Result)); got != "{}" {
		t.Fatalf("load result = %s, want {}", got)
	}
	testutil.AssertAllowedFields(t, frame.Result)
	updates := decodeUpdates(t, notifications)
	wantKinds := []string{updateUserMessageChunk, updateAgentMessageChunk, updateAgentMessageChunk}
	if len(updates) != len(wantKinds) {
		t.Fatalf("updates = %+v, want %d replayed messages", updates, len(wantKinds))
	}
	for i, update := range updates {
		if update.Kind != wantKinds[i] {
			t.Fatalf("update %d kind = %q, want %q", i, update.Kind, wantKinds[i])
		}
		if update.SessionID != sessionID {
			t.Fatalf("update %d sessionId = %q, want %q", i, update.SessionID, sessionID)
		}
	}
	if updates[0].Text != "hello" || updates[1].Text != "first answer" || updates[2].Text != "second answer" {
		t.Fatalf("replayed texts = %q, %q, %q",
			updates[0].Text, updates[1].Text, updates[2].Text)
	}

	existsAt := fake.indexOf("exists:" + key)
	statusAt := fake.indexOf("status:" + key)
	if existsAt < 0 || statusAt < 0 || existsAt > statusAt {
		t.Fatalf("existence probe must precede status: %v", fake.orderSnapshot())
	}
	history := fake.historySnapshot()
	if len(history) != 1 || history[0].Key != key ||
		history[0].Limit != loadHistoryLimit ||
		history[0].MaxTextBytes != loadHistoryTextBytes {
		t.Fatalf("history calls = %+v", history)
	}

	// The restored session is live: a prompt goes through the normal command
	// plane and streams updates.
	promptID := h.sendRequest("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "continue"}},
	})
	fake.waitForOrder(t, "subscribe:"+key, testTimeout)
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-restored", "turn-load"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelDelta, SessionID: "sess-restored", TurnID: "turn-load", Text: "more",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventTurnFinished, SessionID: "sess-restored", TurnID: "turn-load", Status: "completed",
	})
	pframe, pnotifications := h.readResponse(promptID, testTimeout)
	if got := decodeResult[promptResult](t, pframe).StopReason; got != stopReasonEndTurn {
		t.Fatalf("stopReason = %q", got)
	}
	live := decodeUpdates(t, pnotifications)
	if len(live) != 1 || live[0].Kind != updateAgentMessageChunk || live[0].Text != "more" {
		t.Fatalf("live updates = %+v", live)
	}
}

func TestSessionLoadNeverCreatesUnknownSessions(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	h := newHarness(t, fake)
	sessionID, _, err := newSessionIdentity()
	if err != nil {
		t.Fatalf("new session identity: %v", err)
	}

	id := sendLoad(h, sessionID, fake.workspace)
	requireError(t, mustResponse(t, h, id), codeInvalidParams)

	if fake.indexOf("status:") >= 0 {
		t.Fatalf("unknown session/load must not call the creating status endpoint: %v",
			fake.orderSnapshot())
	}
	if len(fake.historySnapshot()) != 0 {
		t.Fatalf("unknown session/load read history: %+v", fake.historySnapshot())
	}
}

func TestSessionLoadRejectsMalformedIDs(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	h := newHarness(t, fake)
	valid, _, err := newSessionIdentity()
	if err != nil {
		t.Fatalf("new session identity: %v", err)
	}

	cases := []struct {
		name   string
		params any
	}{
		{name: "missing params", params: nil},
		{name: "empty params", params: map[string]any{}},
		{name: "uppercase hex", params: map[string]any{
			"sessionId": "acp_" + strings.Repeat("A", 32), "cwd": fake.workspace,
		}},
		{name: "session key form", params: map[string]any{
			"sessionId": "acp:local:" + strings.Repeat("a", 32), "cwd": fake.workspace,
		}},
		{name: "wrong prefix", params: map[string]any{
			"sessionId": "acb_" + strings.Repeat("a", 32), "cwd": fake.workspace,
		}},
		{name: "short id", params: map[string]any{
			"sessionId": "acp_" + strings.Repeat("a", 31), "cwd": fake.workspace,
		}},
		{name: "non-hex suffix", params: map[string]any{
			"sessionId": "acp_" + strings.Repeat("g", 32), "cwd": fake.workspace,
		}},
		{name: "raw string params", params: "not-an-object"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			id := h.sendRequest("session/load", testCase.params)
			requireError(t, mustResponse(t, h, id), codeInvalidParams)
		})
	}

	// The valid shape still reaches the runtime; it is simply unknown.
	id := sendLoad(h, valid, fake.workspace)
	requireError(t, mustResponse(t, h, id), codeInvalidParams)
}

func TestSessionLoadValidatesWorkspace(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	h := newHarness(t, fake)
	sessionID, _ := seedLoadable(t, fake)

	cases := []struct {
		name   string
		params map[string]any
	}{
		{name: "other workspace", params: map[string]any{
			"sessionId": sessionID, "cwd": t.TempDir(),
		}},
		{name: "relative cwd", params: map[string]any{
			"sessionId": sessionID, "cwd": "relative",
		}},
		{name: "missing cwd", params: map[string]any{"sessionId": sessionID}},
		{name: "mcp servers", params: map[string]any{
			"sessionId": sessionID, "cwd": fake.workspace,
			"mcpServers": []map[string]any{{"name": "server"}},
		}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			id := h.sendRequest("session/load", testCase.params)
			requireError(t, mustResponse(t, h, id), codeInvalidParams)
		})
	}
	if len(fake.historySnapshot()) != 0 {
		t.Fatalf("rejected load replayed history: %+v", fake.historySnapshot())
	}

	remote := newFakeAPI(t)
	remote.workspace = ""
	remoteHarness := newHarness(t, remote)
	remoteID, _ := seedLoadable(t, remote)
	id := sendLoad(remoteHarness, remoteID, t.TempDir())
	requireError(t, mustResponse(t, remoteHarness, id), codeUnsupported)
}

// TestSessionLoadRestoresPersistedWorkspace proves that a session reopens in
// the directory it was saved with, independent of the runtime default, and
// that an editor presenting a different cwd is rejected instead of silently
// switching projects.
func TestSessionLoadRestoresPersistedWorkspace(t *testing.T) {
	fake := newFakeAPI(t)
	defaultWorkspace := t.TempDir()
	project := t.TempDir()
	resolvedProject, err := resolveExistingPath(project)
	if err != nil {
		t.Fatalf("resolve project: %v", err)
	}
	fake.workspace = defaultWorkspace
	h := newHarness(t, fake)
	sessionID, key := seedLoadable(t, fake)
	fake.mu.Lock()
	fake.workspaces[key] = resolvedProject
	fake.mu.Unlock()

	id := sendLoad(h, sessionID, project)
	frame, notifications := h.readResponse(id, testTimeout)
	if frame.Error != nil {
		t.Fatalf("load with the saved workspace failed: %d %s", frame.Error.Code, frame.Error.Message)
	}
	if filtered := nonCommandUpdates(t, notifications); len(filtered) != 0 {
		t.Fatalf("empty history produced updates: %+v", filtered)
	}

	// A fresh bridge with the same persisted session must reject the default
	// cwd: the session belongs to the project directory.
	otherBridge := newHarness(t, fake)
	id = sendLoad(otherBridge, sessionID, defaultWorkspace)
	frame = mustResponse(t, otherBridge, id)
	requireError(t, frame, codeInvalidParams)
	if !strings.Contains(frame.Error.Message, "saved with") {
		t.Fatalf("mismatch message = %q", frame.Error.Message)
	}
}

func TestSessionLoadOldRuntimeIsUnsupported(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	fake.existsDisabled = true
	h := newHarness(t, fake)
	sessionID, key := seedLoadable(t, fake)

	id := sendLoad(h, sessionID, fake.workspace)
	frame := mustResponse(t, h, id)
	requireError(t, frame, codeUnsupported)
	if !strings.Contains(frame.Error.Message, "session/load") {
		t.Fatalf("error message = %q", frame.Error.Message)
	}
	if fake.indexOf("status:"+key) >= 0 {
		t.Fatalf("unsupported runtime was asked for status: %v", fake.orderSnapshot())
	}
}

func TestSessionLoadRuntimeUnreachable(t *testing.T) {
	client, err := localapi.NewUnixClient(filepath.Join(t.TempDir(), "absent.sock"))
	if err != nil {
		t.Fatalf("new unix client: %v", err)
	}
	h := newHarnessWithClient(t, nil, client)

	id := h.sendRequest("initialize", map[string]any{"protocolVersion": 1})
	mustResponse(t, h, id)

	sessionID, _, err := newSessionIdentity()
	if err != nil {
		t.Fatalf("new session identity: %v", err)
	}
	id = sendLoad(h, sessionID, t.TempDir())
	requireError(t, mustResponse(t, h, id), codeServerUnavailable)
}

func TestSessionLoadTwiceReplaysOnce(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	h := newHarness(t, fake)
	sessionID, key := seedLoadable(t, fake)
	fake.mu.Lock()
	fake.history[key] = []localapi.Message{{ID: "m1", Role: "user", Text: "hello"}}
	fake.mu.Unlock()

	id := sendLoad(h, sessionID, fake.workspace)
	_, notifications := h.readResponse(id, testTimeout)
	if updates := decodeUpdates(t, notifications); len(updates) != 1 {
		t.Fatalf("first load updates = %+v", updates)
	}

	id = sendLoad(h, sessionID, fake.workspace)
	frame, notifications := h.readResponse(id, testTimeout)
	if frame.Error != nil {
		t.Fatalf("second load failed: %+v", frame.Error)
	}
	if filtered := nonCommandUpdates(t, notifications); len(filtered) != 0 {
		t.Fatalf("second load replayed history: %+v", filtered)
	}
	if history := fake.historySnapshot(); len(history) != 1 {
		t.Fatalf("history calls = %+v, want 1", history)
	}
}

func TestSessionLoadOnLiveSessionSkipsReplay(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)

	id := sendLoad(h, session.SessionID, fake.workspace)
	frame := mustResponse(t, h, id)
	if frame.Error != nil {
		t.Fatalf("load of a live session failed: %+v", frame.Error)
	}
	if history := fake.historySnapshot(); len(history) != 0 {
		t.Fatalf("live session was replayed: %+v", history)
	}
}

func TestSessionLoadHistoryFailureLeavesSessionUnregistered(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	fake.historyStatus = 500
	h := newHarness(t, fake)
	sessionID, _ := seedLoadable(t, fake)

	id := sendLoad(h, sessionID, fake.workspace)
	requireError(t, mustResponse(t, h, id), codeInternal)

	id = h.sendRequest("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "hello"}},
	})
	requireError(t, mustResponse(t, h, id), codeInvalidParams)
}

func TestSessionLoadBoundsReplayedText(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	fake.ignoreTextCap = true
	h := newHarness(t, fake)
	sessionID, key := seedLoadable(t, fake)
	fake.mu.Lock()
	fake.history[key] = []localapi.Message{
		{ID: "m1", Role: "user", Text: strings.Repeat("x", loadHistoryTextBytes*2)},
		{ID: "m2", Role: "assistant", Text: "short"},
	}
	fake.mu.Unlock()

	id := sendLoad(h, sessionID, fake.workspace)
	_, notifications := h.readResponse(id, testTimeout)
	updates := decodeUpdates(t, notifications)
	if len(updates) != 2 {
		t.Fatalf("updates = %+v", updates)
	}
	want := strings.Repeat("x", loadHistoryTextBytes) + "..."
	if updates[0].Text != want {
		t.Fatalf("oversized text length = %d, want %d", len(updates[0].Text), len(want))
	}
	if updates[1].Text != "short" {
		t.Fatalf("short text = %q", updates[1].Text)
	}
}

func TestSessionLoadWithoutHistory(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	h := newHarness(t, fake)
	sessionID, _ := seedLoadable(t, fake)

	id := sendLoad(h, sessionID, fake.workspace)
	frame, notifications := h.readResponse(id, testTimeout)
	if frame.Error != nil {
		t.Fatalf("load failed: %+v", frame.Error)
	}
	if filtered := nonCommandUpdates(t, notifications); len(filtered) != 0 {
		t.Fatalf("empty history produced updates: %+v", filtered)
	}
}

func TestSessionKeyFromACPID(t *testing.T) {
	hexID := strings.Repeat("0a", 16)
	key, ok := sessionKeyFromACPID("acp_" + hexID)
	if !ok || key != "acp:local:"+hexID {
		t.Fatalf("mapping = %q, %v", key, ok)
	}
	for _, invalid := range []string{
		"", "acp_", "acp_short", "acp_" + strings.Repeat("A", 32),
		"acp:local:" + hexID, "acp_" + hexID + "0", "acp_" + strings.Repeat("z", 32),
	} {
		if key, ok := sessionKeyFromACPID(invalid); ok {
			t.Fatalf("%q mapped to %q", invalid, key)
		}
	}
}

func TestSessionLoadArbitraryKey(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	fake.features = []string{localapi.FeatureControlPlane}
	key := "web:local:cross-entry"
	fake.statuses[key] = "sess-cross"
	h := newHarness(t, fake)
	id := sessionIDForKey(key)
	if !strings.HasPrefix(id, "sl_") {
		t.Fatalf("session id = %q", id)
	}
	requestID := sendLoad(h, id, fake.workspace)
	frame, _ := h.readResponse(requestID, testTimeout)
	if frame.Error != nil {
		t.Fatalf("load failed: %d %s", frame.Error.Code, frame.Error.Message)
	}
	if _, _, ok := parseSessionRef(id); !ok {
		t.Fatal("sl_ id did not parse")
	}
}

func TestSessionLifecycleExtensions(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	fake.features = []string{localapi.FeatureControlPlane}
	sourceKey := "web:local:source"
	fake.statuses[sourceKey] = "sess-source"
	h := newHarness(t, fake)
	sourceID := sessionIDForKey(sourceKey)

	forkKey := "acp:local:forktarget"
	forkID := h.sendRequest("shelton/session/fork", map[string]any{
		"sourceSessionId": sourceID, "sessionKey": forkKey, "cwd": fake.workspace,
	})
	forkFrame, _ := h.readResponse(forkID, testTimeout)
	if forkFrame.Error != nil {
		t.Fatalf("fork failed: %d %s", forkFrame.Error.Code, forkFrame.Error.Message)
	}
	forkBody := testutil.AssertAllowedFields(t, forkFrame.Result,
		"sessionId", "sessionKey", "workspace", "messages")
	testutil.AssertObjectNoFields(t, forkBody, "conversationId", "conversation_id",
		"active_session_id", "parent_session_id", "session_key", "segments", "bindings")
	if forkBody["sessionId"] == "" || forkBody["sessionKey"] != forkKey {
		t.Fatalf("fork result = %s", forkFrame.Result)
	}

	archiveID := h.sendRequest("shelton/session/archive", map[string]any{
		"sessionId": sourceID, "confirm": true, "reason": "done",
	})
	archiveFrame, _ := h.readResponse(archiveID, testTimeout)
	if archiveFrame.Error != nil {
		t.Fatalf("archive failed: %d %s", archiveFrame.Error.Code, archiveFrame.Error.Message)
	}
	archiveBody := testutil.AssertAllowedFields(t, archiveFrame.Result, "sessionId", "archived")
	testutil.AssertObjectNoFields(t, archiveBody, "conversationId", "conversation_id",
		"active_session_id", "parent_session_id", "segments", "bindings")

	unarchiveID := h.sendRequest("shelton/session/unarchive", map[string]any{"sessionId": sourceID})
	unarchiveFrame, _ := h.readResponse(unarchiveID, testTimeout)
	if unarchiveFrame.Error != nil {
		t.Fatalf("unarchive failed: %d %s", unarchiveFrame.Error.Code, unarchiveFrame.Error.Message)
	}
	unarchiveBody := testutil.AssertAllowedFields(t, unarchiveFrame.Result, "sessionId", "archived")
	testutil.AssertObjectNoFields(t, unarchiveBody, "conversationId", "conversation_id",
		"active_session_id", "parent_session_id", "segments", "bindings")
}

func TestSessionModelExtension(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	key := "web:local:model"
	fake.statuses[key] = "sess-model"
	h := newHarness(t, fake)
	id := sessionIDForKey(key)
	getID := h.sendRequest("shelton/session/model", map[string]any{"action": "get", "sessionId": id})
	getFrame, _ := h.readResponse(getID, testTimeout)
	if getFrame.Error != nil {
		t.Fatalf("get model: %d %s", getFrame.Error.Code, getFrame.Error.Message)
	}
	setID := h.sendRequest("shelton/session/model", map[string]any{"action": "set", "sessionId": id, "model": "local/new"})
	setFrame, _ := h.readResponse(setID, testTimeout)
	if setFrame.Error != nil {
		t.Fatalf("set model: %d %s", setFrame.Error.Code, setFrame.Error.Message)
	}
	testutil.AssertAllowedFields(t, setFrame.Result,
		"sessionId", "model", "provider", "source", "busy", "archived",
		"modelInfo", "lastTurn", "changed")
	var result acpModelResult
	if err := json.Unmarshal(setFrame.Result, &result); err != nil || result.Model != "local/new" {
		t.Fatalf("set result = %s err=%v", setFrame.Result, err)
	}
}

func TestMCPReloadExtension(t *testing.T) {
	fake := newFakeAPI(t)
	h := newHarness(t, fake)
	id := h.sendRequest("shelton/mcp/reload", map[string]any{})
	frame, _ := h.readResponse(id, testTimeout)
	if frame.Error != nil {
		t.Fatalf("mcp reload: %d %s", frame.Error.Code, frame.Error.Message)
	}
	var result acpMCPReloadResult
	if err := json.Unmarshal(frame.Result, &result); err != nil || len(result.Tools) != 1 {
		t.Fatalf("result = %s err=%v", frame.Result, err)
	}
}

func TestModelsListExtension(t *testing.T) {
	fake := newFakeAPI(t)
	h := newHarness(t, fake)
	id := h.sendRequest("shelton/models/list", map[string]any{})
	frame, _ := h.readResponse(id, testTimeout)
	if frame.Error != nil {
		t.Fatalf("models list: %d %s", frame.Error.Code, frame.Error.Message)
	}
	var catalog localapi.ModelCatalogResponse
	if err := json.Unmarshal(frame.Result, &catalog); err != nil || len(catalog.Models) != 1 || catalog.Default != "local/test" {
		t.Fatalf("catalog = %s err=%v", frame.Result, err)
	}
}

func TestSessionResumeResponseWhitelist(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	fake.features = []string{localapi.FeatureControlPlane}
	key := "web:local:resume-whitelist"
	fake.statuses[key] = "sess-resume-source"
	h := newHarness(t, fake)
	id := sessionIDForKey(key)
	requestID := h.sendRequest("shelton/session/resume", map[string]any{
		"sessionId": id, "sessionKey": key, "cwd": fake.workspace,
	})
	frame, _ := h.readResponse(requestID, testTimeout)
	if frame.Error != nil {
		t.Fatalf("resume failed: %d %s", frame.Error.Code, frame.Error.Message)
	}
	body := testutil.AssertAllowedFields(t, frame.Result,
		"sessionId", "sessionKey", "workspace", "followedCompression")
	testutil.AssertObjectNoFields(t, body, "conversationId", "conversation_id",
		"active_session_id", "parent_session_id", "session_id", "segments", "bindings")
}

func TestSessionIDCompatibilityMatrix(t *testing.T) {
	key := "web:local:compat"
	sl := sessionIDForKey(key)
	cases := []struct{ id, wantIdentifier, wantKey string }{
		{sl, key, key},
		{"acp_0123456789abcdef0123456789abcdef", "acp:local:0123456789abcdef0123456789abcdef",
			"acp:local:0123456789abcdef0123456789abcdef"},
		{"sid_sess-123", "sess-123", ""},
	}
	for _, tc := range cases {
		gotIdentifier, gotKey, ok := parseSessionRef(tc.id)
		if !ok || gotKey != tc.wantKey || gotIdentifier != tc.wantIdentifier {
			t.Fatalf("parseSessionRef(%q) = %q, %q, %v; want %q, %q",
				tc.id, gotIdentifier, gotKey, ok, tc.wantIdentifier, tc.wantKey)
		}
	}
	if _, _, ok := parseSessionRef("../../etc"); ok {
		t.Fatal("path traversal accepted as ACP id")
	}
}
