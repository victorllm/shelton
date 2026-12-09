package acp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"shelton/internal/localapi"
	"shelton/internal/model"
)

func setupPromptSession(t *testing.T, controlPlane bool) (*fakeAPI, *harness, newSessionResult) {
	t.Helper()
	fake := newFakeAPI(t)
	fake.workspace = t.TempDir()
	if controlPlane {
		fake.features = []string{localapi.FeatureControlPlane}
	}
	h := newHarness(t, fake)
	session := newSession(t, h, fake.workspace)
	return fake, h, session
}

func promptRequest(text string) map[string]any {
	return map[string]any{
		"prompt": []map[string]any{{"type": "text", "text": text}},
	}
}

func withSession(session newSessionResult, params map[string]any) map[string]any {
	params["sessionId"] = session.SessionID
	return params
}

func sendPrompt(t *testing.T, h *harness, session newSessionResult, text string) int {
	t.Helper()
	return h.sendRequest("session/prompt", withSession(session, promptRequest(text)))
}

func turnEvent(kind model.EventType, sessionID, turnID string) model.Event {
	return model.Event{Type: kind, SessionID: sessionID, TurnID: turnID, At: time.Now().UTC()}
}

type decodedUpdate struct {
	SessionID  string
	Kind       string
	Text       string
	ToolCallID string
	Title      string
	Status     string
}

func decodeUpdates(t *testing.T, frames []wireFrame) []decodedUpdate {
	t.Helper()
	var updates []decodedUpdate
	for _, frame := range frames {
		if frame.Method != "session/update" {
			continue
		}
		var params struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				SessionUpdate string          `json:"sessionUpdate"`
				Content       json.RawMessage `json:"content"`
				ToolCallID    string          `json:"toolCallId"`
				Title         string          `json:"title"`
				Status        string          `json:"status"`
			} `json:"update"`
		}
		if err := json.Unmarshal(frame.Params, &params); err != nil {
			t.Fatalf("decode session/update: %v (%s)", err, frame.Params)
		}
		if params.Update.SessionUpdate == updateAvailableCommands {
			continue
		}
		decoded := decodedUpdate{
			SessionID:  params.SessionID,
			Kind:       params.Update.SessionUpdate,
			ToolCallID: params.Update.ToolCallID,
			Title:      params.Update.Title,
			Status:     params.Update.Status,
		}
		content := strings.TrimSpace(string(params.Update.Content))
		switch {
		case strings.HasPrefix(content, "{"):
			var block struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			_ = json.Unmarshal(params.Update.Content, &block)
			decoded.Text = block.Text
		case strings.HasPrefix(content, "["):
			var blocks []struct {
				Type    string `json:"type"`
				Content struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			_ = json.Unmarshal(params.Update.Content, &blocks)
			if len(blocks) > 0 {
				decoded.Text = blocks[0].Content.Text
			}
		}
		updates = append(updates, decoded)
	}
	return updates
}

func TestPromptStreamsUpdatesAndDoesNotDoubleSubmit(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "hello")
	fake.waitForOrder(t, "subscribe:"+key, testTimeout)
	fake.waitForOrder(t, "command:"+key, testTimeout)

	subscribeAt := fake.indexOf("subscribe:" + key)
	commandAt := fake.indexOf("command:" + key)
	if subscribeAt < 0 || commandAt < 0 || subscribeAt > commandAt {
		t.Fatalf("SSE must be subscribed before the command: %v", fake.orderSnapshot())
	}

	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelReasoning, SessionID: "sess-run-1", TurnID: "turn-1", Text: "thinking",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelDelta, SessionID: "sess-run-1", TurnID: "turn-1", Text: "hel",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelDelta, SessionID: "sess-run-1", TurnID: "turn-1", Text: "lo",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventToolStarted, SessionID: "sess-run-1", TurnID: "turn-1",
		ToolCallID: "call-1", ToolName: "terminal",
		Data: json.RawMessage(`{"args_preview":"SECRET-ARGS-SHOULD-NOT-LEAK"}`),
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventToolProgress, SessionID: "sess-run-1", TurnID: "turn-1",
		ToolCallID: "call-1", ToolName: "terminal", Text: "running",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventToolFinished, SessionID: "sess-run-1", TurnID: "turn-1",
		ToolCallID: "call-1", ToolName: "terminal", Status: "ok", Text: "done",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventTurnFinished, SessionID: "sess-run-1", TurnID: "turn-1", Status: "completed",
	})

	frame, notifications := h.readResponse(id, testTimeout)
	result := decodeResult[promptResult](t, frame)
	if result.StopReason != stopReasonEndTurn {
		t.Fatalf("stopReason = %q", result.StopReason)
	}
	updates := decodeUpdates(t, notifications)
	var kinds []string
	var texts []string
	for _, update := range updates {
		kinds = append(kinds, update.Kind)
		texts = append(texts, update.Text)
		if update.SessionID != session.SessionID {
			t.Fatalf("update sessionId = %q, want %q", update.SessionID, session.SessionID)
		}
	}
	wantKinds := []string{
		updateAgentThoughtChunk, updateAgentMessageChunk, updateAgentMessageChunk,
		updateToolCall, updateToolCallUpdate, updateToolCallUpdate,
	}
	if strings.Join(kinds, ",") != strings.Join(wantKinds, ",") {
		t.Fatalf("update kinds = %v, want %v", kinds, wantKinds)
	}
	if texts[0] != "thinking" || texts[1] != "hel" || texts[2] != "lo" {
		t.Fatalf("text updates = %v", texts)
	}
	if updates[3].Title != "terminal" || updates[3].Status != "in_progress" || updates[3].ToolCallID != "call-1" {
		t.Fatalf("tool_call update = %+v", updates[3])
	}
	if updates[4].Status != "in_progress" || updates[4].Text != "running" {
		t.Fatalf("tool progress update = %+v", updates[4])
	}
	if updates[5].Status != "completed" || updates[5].Text != "done" {
		t.Fatalf("tool finished update = %+v", updates[5])
	}

	for _, frame := range notifications {
		if strings.Contains(string(frame.Params), "SECRET-ARGS") {
			t.Fatalf("tool arguments leaked to the editor: %s", frame.Params)
		}
	}

	commands := fake.commandSnapshot()
	if len(commands) != 1 || commands[0].Text != "hello" || commands[0].Key != key {
		t.Fatalf("commands = %+v", commands)
	}
	if messages := fake.messageSnapshot(); len(messages) != 0 {
		t.Fatalf("message outcome was submitted twice via /messages: %+v", messages)
	}
}

func TestPromptHandledAndRejectedOutcomes(t *testing.T) {
	for _, outcome := range []string{localapi.CommandOutcomeHandled, localapi.CommandOutcomeRejected} {
		t.Run(outcome, func(t *testing.T) {
			fake, h, session := setupPromptSession(t, true)
			fake.commandOutcome = outcome
			fake.commandText = "server-side reply"

			id := sendPrompt(t, h, session, "/status")
			frame, notifications := h.readResponse(id, testTimeout)
			result := decodeResult[promptResult](t, frame)
			if result.StopReason != stopReasonEndTurn {
				t.Fatalf("stopReason = %q", result.StopReason)
			}
			updates := decodeUpdates(t, notifications)
			if len(updates) != 1 || updates[0].Kind != updateAgentMessageChunk || updates[0].Text != "server-side reply" {
				t.Fatalf("updates = %+v", updates)
			}
			if len(fake.messageSnapshot()) != 0 {
				t.Fatalf("handled command must not submit a message")
			}
		})
	}
}

func TestPromptWithoutControlPlane(t *testing.T) {
	fake, h, session := setupPromptSession(t, false)
	key := session.Metadata.SessionKey

	// Slash commands need the unified command plane; prompt text is still
	// submitted directly.
	id := sendPrompt(t, h, session, "/status")
	requireError(t, mustResponse(t, h, id), codeUnsupported)
	if len(fake.messageSnapshot()) != 0 || len(fake.commandSnapshot()) != 0 {
		t.Fatalf("unsupported slash command reached the runtime")
	}

	id = sendPrompt(t, h, session, "plain text")
	fake.waitForOrder(t, "message:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelDelta, SessionID: "sess-run-1", TurnID: "turn-1", Text: "reply",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventTurnFinished, SessionID: "sess-run-1", TurnID: "turn-1", Status: "completed",
	})
	frame, notifications := h.readResponse(id, testTimeout)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonEndTurn {
		t.Fatalf("stopReason = %q", got)
	}
	if updates := decodeUpdates(t, notifications); len(updates) != 1 || updates[0].Text != "reply" {
		t.Fatalf("updates = %+v", updates)
	}
	if len(fake.commandSnapshot()) != 0 {
		t.Fatalf("control plane was disabled but /commands was called")
	}
}

func TestPromptBusy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  string
		queued int
	}{
		{name: "running", state: "running"},
		{name: "queued", queued: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, h, session := setupPromptSession(t, true)
			fake.state = tc.state
			fake.queued = tc.queued

			id := sendPrompt(t, h, session, "hello")
			requireError(t, mustResponse(t, h, id), codeBusy)
			if fake.indexOf("subscribe:") >= 0 || fake.indexOf("command:") >= 0 {
				t.Fatalf("busy prompt reached the runtime: %v", fake.orderSnapshot())
			}
		})
	}
}

func TestPromptConcurrentRequestsRejected(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	first := sendPrompt(t, h, session, "first")
	fake.waitForOrder(t, "command:"+key, testTimeout)

	second := sendPrompt(t, h, session, "second")
	requireError(t, mustResponse(t, h, second), codeBusy)

	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventTurnFinished, SessionID: "sess-run-1", TurnID: "turn-1", Status: "completed",
	})
	frame, _ := h.readResponse(first, testTimeout)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonEndTurn {
		t.Fatalf("first prompt stopReason = %q", got)
	}
	if commands := fake.commandSnapshot(); len(commands) != 1 || commands[0].Text != "first" {
		t.Fatalf("second prompt was submitted: %+v", commands)
	}
}

func TestPromptApprovalBridge(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "run a command")
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventApprovalRequested, SessionID: "sess-run-1", TurnID: "turn-1",
		ToolCallID: "call-9", ToolName: "terminal",
		Data: json.RawMessage(`{"approval_id":"ap-1","command":"echo hi"}`),
	})

	permID, request := readPermissionRequest(t, h)
	if request.SessionID != session.SessionID {
		t.Fatalf("permission sessionId = %q, want ACP id %q", request.SessionID, session.SessionID)
	}
	if request.ToolCall.ToolCallID != "call-9" || request.ToolCall.Title != "terminal" {
		t.Fatalf("permission toolCall = %+v", request.ToolCall)
	}
	if len(request.Options) != 3 {
		t.Fatalf("permission options = %+v", request.Options)
	}
	wantOptions := []string{optionAllowOnce, optionAllowAlways, optionRejectOnce}
	for index, option := range request.Options {
		if option.OptionID != wantOptions[index] || option.Kind != wantOptions[index] {
			t.Fatalf("option %d = %+v", index, option)
		}
	}

	h.sendResponse(permID, permissionResult{Outcome: permissionOutcome{
		Outcome: permissionSelected, OptionID: optionAllowAlways,
	}})
	waitForApproval(t, fake, "session")

	fake.sendEvent(t, key, model.Event{
		Type: model.EventToolFinished, SessionID: "sess-run-1", TurnID: "turn-1",
		ToolCallID: "call-9", ToolName: "terminal", Status: "ok", Text: "ok",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventTurnFinished, SessionID: "sess-run-1", TurnID: "turn-1", Status: "completed",
	})
	frame, _ := h.readResponse(id, testTimeout)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonEndTurn {
		t.Fatalf("stopReason = %q", got)
	}
}

func TestPromptApprovalDecisionMapping(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reply       any
		wantDecide  string
		useError    bool
		noReplyData bool
	}{
		{name: "allow once", reply: permissionResult{Outcome: permissionOutcome{Outcome: permissionSelected, OptionID: optionAllowOnce}}, wantDecide: "once"},
		{name: "allow session", reply: permissionResult{Outcome: permissionOutcome{Outcome: permissionSelected, OptionID: optionAllowAlways}}, wantDecide: "session"},
		{name: "reject", reply: permissionResult{Outcome: permissionOutcome{Outcome: permissionSelected, OptionID: optionRejectOnce}}, wantDecide: "deny"},
		{name: "cancelled", reply: permissionResult{Outcome: permissionOutcome{Outcome: permissionCancelled}}, wantDecide: "deny"},
		{name: "client error", useError: true, wantDecide: "deny"},
		{name: "empty result", wantDecide: "deny", noReplyData: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, h, session := setupPromptSession(t, true)
			key := session.Metadata.SessionKey

			id := sendPrompt(t, h, session, "run")
			fake.waitForOrder(t, "command:"+key, testTimeout)
			fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
			fake.sendEvent(t, key, model.Event{
				Type: model.EventApprovalRequested, SessionID: "sess-run-1", TurnID: "turn-1",
				ToolCallID: "call-1", ToolName: "terminal",
				Data: json.RawMessage(`{"approval_id":"ap-map"}`),
			})

			permID, _ := readPermissionRequest(t, h)
			switch {
			case tc.useError:
				h.sendErrorResponse(permID, codeInternal, "client failed")
			case tc.noReplyData:
				h.write([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`+"\n", permID)))
			default:
				h.sendResponse(permID, tc.reply)
			}
			waitForApproval(t, fake, tc.wantDecide)

			fake.sendEvent(t, key, model.Event{
				Type: model.EventTurnFinished, SessionID: "sess-run-1", TurnID: "turn-1", Status: "completed",
			})
			frame, _ := h.readResponse(id, testTimeout)
			if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonEndTurn {
				t.Fatalf("stopReason = %q", got)
			}
		})
	}
}

func TestPromptApprovalResolvedUnblocksWithoutDecision(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "run")
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventApprovalRequested, SessionID: "sess-run-1", TurnID: "turn-1",
		ToolCallID: "call-1", ToolName: "terminal",
		Data: json.RawMessage(`{"approval_id":"ap-timeout"}`),
	})
	permID, _ := readPermissionRequest(t, h)

	// The broker's own timeout resolves the approval first; approval.resolved
	// carries no session id and must still clear the pending request.
	fake.sendEvent(t, key, model.Event{
		Type: model.EventApprovalResolved, Data: json.RawMessage(`{"approval_id":"ap-timeout","decision":"deny"}`),
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventTurnFinished, SessionID: "sess-run-1", TurnID: "turn-1", Status: "completed",
	})

	frame, _ := h.readResponse(id, testTimeout)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonEndTurn {
		t.Fatalf("stopReason = %q", got)
	}
	if decisions := fake.approvalSnapshot(); len(decisions) != 0 {
		t.Fatalf("resolved approval was decided again: %v", decisions)
	}

	// A late editor reply for an already resolved approval is ignored.
	h.sendResponse(permID, permissionResult{Outcome: permissionOutcome{
		Outcome: permissionSelected, OptionID: optionAllowOnce,
	}})
	probe := h.sendRequest("initialize", map[string]any{"protocolVersion": 1})
	mustResponse(t, h, probe)
	if decisions := fake.approvalSnapshot(); len(decisions) != 0 {
		t.Fatalf("late reply resolved an approval: %v", decisions)
	}
}

func TestPromptIgnoresForeignSessionsAndTurns(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "hello")
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))

	// Events from another runtime session or turn must not surface.
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelDelta, SessionID: "sess-foreign", TurnID: "turn-1", Text: "foreign",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelDelta, SessionID: "sess-run-1", TurnID: "turn-other", Text: "other-turn",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventApprovalRequested, SessionID: "sess-foreign", TurnID: "turn-1",
		ToolCallID: "call-x", ToolName: "terminal",
		Data: json.RawMessage(`{"approval_id":"ap-foreign"}`),
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelDelta, SessionID: "sess-run-1", TurnID: "turn-1", Text: "accepted",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventTurnFinished, SessionID: "sess-run-1", TurnID: "turn-1", Status: "completed",
	})

	frame, notifications := h.readResponse(id, testTimeout)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonEndTurn {
		t.Fatalf("stopReason = %q", got)
	}
	updates := decodeUpdates(t, notifications)
	if len(updates) != 1 || updates[0].Text != "accepted" {
		t.Fatalf("updates = %+v", updates)
	}
	for _, notification := range notifications {
		if notification.Method == "session/request_permission" {
			t.Fatalf("foreign approval was bridged to the editor")
		}
	}
}

func TestPromptCompactionFollowsChildSession(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "hello")
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventContextCompressed, SessionID: "sess-child", TurnID: "turn-1",
		Text: "summarized with secret sk-abcdefghijklmnopqrstuvwx",
		Data: json.RawMessage(`{"summary":"SECRET-SUMMARY"}`),
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventModelDelta, SessionID: "sess-child", TurnID: "turn-1", Text: "after compaction",
	})
	fake.sendEvent(t, key, model.Event{
		Type: model.EventTurnFinished, SessionID: "sess-child", TurnID: "turn-1", Status: "completed",
	})

	frame, notifications := h.readResponse(id, testTimeout)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonEndTurn {
		t.Fatalf("stopReason = %q", got)
	}
	updates := decodeUpdates(t, notifications)
	if len(updates) != 2 {
		t.Fatalf("updates = %+v", updates)
	}
	if updates[0].Kind != updateAgentThoughtChunk || !strings.Contains(updates[0].Text, "compacted") {
		t.Fatalf("compaction thought = %+v", updates[0])
	}
	if updates[1].Kind != updateAgentMessageChunk || updates[1].Text != "after compaction" {
		t.Fatalf("post-compaction delta = %+v", updates[1])
	}
	for _, notification := range notifications {
		if strings.Contains(string(notification.Params), "SECRET-SUMMARY") ||
			strings.Contains(string(notification.Params), "sk-abcdefghijklmnopqrstuvwx") {
			t.Fatalf("compaction summary leaked: %s", notification.Params)
		}
	}
}

func TestPromptTurnFinishedMapping(t *testing.T) {
	cases := []struct {
		name       string
		status     string
		wantStop   string
		wantErr    int
		eventError *model.Error
	}{
		{name: "completed", status: "completed", wantStop: stopReasonEndTurn},
		{name: "canceled", status: "canceled", wantStop: stopReasonCancelled},
		{name: "budget", status: "budget_exceeded", wantStop: stopReasonMaxTurnRequests},
		{name: "failed", status: "failed", wantErr: codeInternal},
		{name: "unknown", status: "mystery", wantErr: codeInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, h, session := setupPromptSession(t, true)
			key := session.Metadata.SessionKey

			id := sendPrompt(t, h, session, "hello")
			fake.waitForOrder(t, "command:"+key, testTimeout)
			fake.sendEvent(t, key, model.Event{
				Type: model.EventTurnFinished, SessionID: "sess-run-1", TurnID: "turn-1",
				Status: tc.status,
				Error:  &model.Error{Code: "provider_error", Message: "failed with sk-abcdefghijklmnopqrstuvwx"},
			})

			frame := mustResponse(t, h, id)
			if tc.wantErr != 0 {
				requireError(t, frame, tc.wantErr)
				if tc.status == "failed" {
					if strings.Contains(frame.Error.Message, "sk-abcdefghijklmnopqrstuvwx") {
						t.Fatalf("error leaked the API key: %q", frame.Error.Message)
					}
					if !strings.Contains(frame.Error.Message, "[REDACTED]") {
						t.Fatalf("error was not redacted: %q", frame.Error.Message)
					}
				}
				return
			}
			result := decodeResult[promptResult](t, frame)
			if result.StopReason != tc.wantStop {
				t.Fatalf("stopReason = %q, want %q", result.StopReason, tc.wantStop)
			}
		})
	}
}

func TestPromptSessionErrorFailsTurn(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "hello")
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventSessionError, SessionID: "sess-run-1", TurnID: "turn-1",
		Error: &model.Error{Code: "internal", Message: "agent exploded"},
	})
	frame := mustResponse(t, h, id)
	requireError(t, frame, codeInternal)
	if !strings.Contains(frame.Error.Message, "agent exploded") {
		t.Fatalf("error = %q", frame.Error.Message)
	}
}

func TestPromptCancelNotification(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "hello")
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))

	h.sendNotification("session/cancel", map[string]any{"sessionId": session.SessionID})

	frame := mustResponse(t, h, id)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonCancelled {
		t.Fatalf("stopReason = %q, want %q", got, stopReasonCancelled)
	}
	if fake.stopSnapshot() == 0 {
		t.Fatalf("session/cancel did not interrupt the runtime turn")
	}
}

func TestPromptValidation(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)

	cases := []struct {
		name   string
		params any
	}{
		{name: "missing session", params: map[string]any{
			"prompt": []map[string]any{{"type": "text", "text": "hello"}},
		}},
		{name: "unknown session", params: map[string]any{
			"sessionId": "acp_missing",
			"prompt":    []map[string]any{{"type": "text", "text": "hello"}},
		}},
		{name: "empty prompt", params: map[string]any{
			"sessionId": session.SessionID,
		}},
		{name: "empty text", params: map[string]any{
			"sessionId": session.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": ""}},
		}},
		{name: "blank text", params: map[string]any{
			"sessionId": session.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": "   "}},
		}},
		{name: "image block", params: map[string]any{
			"sessionId": session.SessionID,
			"prompt":    []map[string]any{{"type": "image", "text": "x"}},
		}},
		{name: "oversize", params: map[string]any{
			"sessionId": session.SessionID,
			"prompt":    []map[string]any{{"type": "text", "text": strings.Repeat("a", maxPromptBytes+1)}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := h.sendRequest("session/prompt", tc.params)
			requireError(t, mustResponse(t, h, id), codeInvalidParams)
		})
	}

	// A prompt exactly at the limit is accepted; finish it so cleanup is clean.
	exact := strings.Repeat("a", maxPromptBytes)
	id := h.sendRequest("session/prompt", withSession(session, map[string]any{
		"prompt": []map[string]any{{"type": "text", "text": exact}},
	}))
	fake.waitForOrder(t, "command:"+session.Metadata.SessionKey, testTimeout)
	finished := turnEvent(model.EventTurnFinished, "sess-run-1", "turn-1")
	finished.Status = "completed"
	fake.sendEvent(t, session.Metadata.SessionKey, finished)
	frame := mustResponse(t, h, id)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonEndTurn {
		t.Fatalf("stopReason = %q", got)
	}
	if len(fake.commandSnapshot()) != 1 {
		t.Fatalf("invalid prompts reached the runtime")
	}
}

func TestPromptEOFDeniesPendingApproval(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "run")
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.sendEvent(t, key, model.Event{
		Type: model.EventApprovalRequested, SessionID: "sess-run-1", TurnID: "turn-1",
		ToolCallID: "call-1", ToolName: "terminal",
		Data: json.RawMessage(`{"approval_id":"ap-eof"}`),
	})
	readPermissionRequest(t, h)

	// Closing stdin represents the editor going away while an approval is
	// pending: the bridge shuts down, stops the turn and denies the approval.
	_ = h.in.Close()
	frame, _ := h.readResponse(id, testTimeout)
	if got := decodeResult[promptResult](t, frame).StopReason; got != stopReasonCancelled {
		t.Fatalf("stopReason = %q, want %q", got, stopReasonCancelled)
	}
	if err := h.waitExit(testTimeout); err != nil {
		t.Fatalf("acp.Run returned %v", err)
	}
	waitForApproval(t, fake, "deny")
}

func TestPromptEventStreamClosureFailsPrompt(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	key := session.Metadata.SessionKey

	id := sendPrompt(t, h, session, "hello")
	fake.waitForOrder(t, "command:"+key, testTimeout)
	fake.sendEvent(t, key, turnEvent(model.EventTurnStarted, "sess-run-1", "turn-1"))
	fake.closeEvents(key)

	frame := mustResponse(t, h, id)
	requireError(t, frame, codeServerUnavailable)
}

func readPermissionRequest(t *testing.T, h *harness) (int64, permissionRequest) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for {
		frame := h.nextFrame(time.Until(deadline))
		if frame.Method != "session/request_permission" {
			continue
		}
		var id int64
		if err := json.Unmarshal(frame.ID, &id); err != nil || id >= 0 {
			t.Fatalf("permission request id = %s", frame.ID)
		}
		var request permissionRequest
		if err := json.Unmarshal(frame.Params, &request); err != nil {
			t.Fatalf("decode permission request: %v", err)
		}
		return id, request
	}
}

func waitForApproval(t *testing.T, fake *fakeAPI, decision string) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		for _, got := range fake.approvalSnapshot() {
			if got == decision {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for approval decision %q; got %v", decision, fake.approvalSnapshot())
}

func TestParsePromptParamsAcceptImages(t *testing.T) {
	params := json.RawMessage(`{"sessionId":"s","prompt":[{"type":"text","text":"look"},{"type":"image","mimeType":"image/png","data":"aW1n"}]}`)
	request, text, rpcErr := parsePromptParams(params)
	if rpcErr != nil {
		t.Fatalf("parsePromptParams: %+v", rpcErr)
	}
	if text != "look" || len(request.Prompt) != 2 || request.Prompt[1].MIMEType != "image/png" {
		t.Fatalf("parsed = %+v text=%q", request, text)
	}
	onlyImage := json.RawMessage(`{"sessionId":"s","prompt":[{"type":"image","mimeType":"image/png","data":"aW1n"}]}`)
	if _, text, rpcErr := parsePromptParams(onlyImage); rpcErr != nil || text != "" {
		t.Fatalf("image-only prompt = %q err=%+v", text, rpcErr)
	}
	audio := json.RawMessage(`{"sessionId":"s","prompt":[{"type":"audio","data":"aW1n"}]}`)
	if _, _, rpcErr := parsePromptParams(audio); rpcErr == nil {
		t.Fatal("audio prompt accepted")
	}
}

func TestPromptRejectsSlashCommandWithImageBeforeUpload(t *testing.T) {
	fake, h, session := setupPromptSession(t, true)
	id := h.sendRequest("session/prompt", withSession(session, map[string]any{
		"prompt": []map[string]any{
			{"type": "text", "text": "/status"},
			{"type": "image", "mimeType": "image/png", "data": "aW1n"},
		},
	}))
	requireError(t, mustResponse(t, h, id), codeUnsupported)
	if len(fake.commandSnapshot()) != 0 || len(fake.messageSnapshot()) != 0 {
		t.Fatalf("slash command with image reached the runtime: commands=%+v messages=%+v",
			fake.commandSnapshot(), fake.messageSnapshot())
	}
}
