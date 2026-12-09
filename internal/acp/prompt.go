package acp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// permissionTimeout is a safety net behind the approval broker's own
	// fail-closed timeout. The broker's approval.resolved event normally
	// releases the wait much sooner; this timer only covers a lost event.
	permissionTimeout = 5*time.Minute + 30*time.Second
	// interruptTimeout bounds one best-effort /stop call during cancellation.
	interruptTimeout = 5 * time.Second
)

// acpSession is one editor-visible session. Its id is the ACP sessionId; the
// key is the canonical Shelton session key in the resident runtime.
type acpSession struct {
	id           string
	key          string
	workspace    string
	controlPlane bool

	mu     sync.Mutex
	known  map[string]struct{}
	active *promptRun
}

func newACPSession(id, key, workspace string, controlPlane bool) *acpSession {
	return &acpSession{
		id:           id,
		key:          key,
		workspace:    workspace,
		controlPlane: controlPlane,
		known:        make(map[string]struct{}),
	}
}

// addKnown records a runtime session id (the active segment) that this ACP
// session may receive events from. Compaction creates a new segment id.
func (s *acpSession) addKnown(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	s.known[sessionID] = struct{}{}
	s.mu.Unlock()
}

func (s *acpSession) knows(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.known[sessionID]
	return ok
}

// beginPrompt claims the single in-flight prompt slot.
func (s *acpSession) beginPrompt() (*promptRun, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		return nil, false
	}
	run := &promptRun{
		session:     s,
		results:     make(chan permissionReply, 16),
		cancelCh:    make(chan struct{}),
		done:        make(chan struct{}),
		permissions: make(map[string]int64),
	}
	s.active = run
	return run, true
}

func (s *acpSession) endPrompt(run *promptRun) {
	s.mu.Lock()
	if s.active == run {
		s.active = nil
	}
	s.mu.Unlock()
}

// cancelPrompt asks the active prompt to cancel. It is a no-op when the
// session is idle.
func (s *acpSession) cancelPrompt() {
	s.mu.Lock()
	run := s.active
	s.mu.Unlock()
	if run != nil {
		run.requestCancel()
	}
}

// promptRun tracks the per-prompt permission bridge and cancellation.
type promptRun struct {
	session  *acpSession
	results  chan permissionReply
	cancelCh chan struct{}
	done     chan struct{}

	cancelOnce sync.Once
	doneOnce   sync.Once

	// permissions maps approval id to the outgoing JSON-RPC request id. Only
	// the prompt goroutine reads and writes it.
	permissions map[string]int64
}

func (r *promptRun) requestCancel() {
	r.cancelOnce.Do(func() { close(r.cancelCh) })
}

func (r *promptRun) finish() {
	r.doneOnce.Do(func() { close(r.done) })
}

func (r *promptRun) permissionID(approvalID string) (int64, bool) {
	id, ok := r.permissions[approvalID]
	return id, ok
}

// permissionReply is one answer to an outgoing session/request_permission,
// including the local safety-net timeout.
type permissionReply struct {
	id      int64
	result  permissionResult
	rpcErr  *rpcError
	timeout bool
}

func (s *server) prompt(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	request, text, rpcErr := parsePromptParams(params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	session := s.lookupSession(request.SessionID)
	if session == nil {
		return nil, newRPCError(codeInvalidParams, "unknown sessionId", "")
	}

	run, ok := session.beginPrompt()
	if !ok {
		return nil, newRPCError(codeBusy,
			"the session already has an active prompt", session.key)
	}
	defer func() {
		s.denyPendingPermissions(run)
		session.endPrompt(run)
		run.finish()
	}()

	statusCtx, cancelStatus := context.WithTimeout(ctx, apiCallTimeout)
	status, err := s.client.SessionStatus(statusCtx, session.key)
	cancelStatus()
	if err != nil {
		return nil, mapLocalError(err, session.key)
	}
	session.addKnown(status.SessionID)
	if status.State != "idle" || status.Queued > 0 {
		return nil, newRPCError(codeBusy,
			"the session is running; cancel or wait before prompting", session.key)
	}
	if session.controlPlane && strings.HasPrefix(strings.TrimSpace(text), "/") && hasImageBlocks(request.Prompt) {
		return nil, newRPCError(codeUnsupported,
			"slash commands do not accept attachments", session.key)
	}
	attachments, rpcErr := s.uploadACPImages(ctx, session.key, request.Prompt)
	if rpcErr != nil {
		return nil, rpcErr
	}

	// Subscribe before submitting so turn.started cannot be missed. The
	// subscription belongs to the handler context; stdin EOF or a termination
	// signal closes it.
	stream, err := s.client.Subscribe(ctx, session.key)
	if err != nil {
		return nil, mapLocalError(err, session.key)
	}
	defer stream.Close()

	if session.controlPlane && len(attachments) == 0 {
		commandCtx, cancelCommand := context.WithTimeout(ctx, apiCallTimeout)
		response, err := s.client.Command(commandCtx, session.key, text, false)
		cancelCommand()
		if err != nil {
			return nil, mapLocalError(err, session.key)
		}
		session.addKnown(response.SessionID)
		switch response.Outcome {
		case localapi.CommandOutcomeHandled, localapi.CommandOutcomeRejected:
			// Rejections are ordinary replies, not JSON-RPC errors.
			if err := s.sendChunk(session.id, updateAgentMessageChunk, response.Text); err != nil {
				return nil, newRPCError(codeServerUnavailable,
					"the editor connection closed", session.key)
			}
			return promptResult{StopReason: stopReasonEndTurn}, nil
		case localapi.CommandOutcomeMessage, localapi.CommandOutcomeSkill:
			// The command endpoint has already submitted the message. Calling
			// /messages here would start the same turn twice.
		default:
			return nil, newRPCError(codeInternal,
				"the runtime returned an unknown command outcome", session.key)
		}
	} else {
		if strings.HasPrefix(strings.TrimSpace(text), "/") {
			return nil, newRPCError(codeUnsupported,
				"slash commands require the unified command control plane", session.key)
		}
		submitCtx, cancelSubmit := context.WithTimeout(ctx, apiCallTimeout)
		var submitted localapi.Submitted
		if len(attachments) > 0 {
			submitted, err = s.client.SubmitContent(submitCtx, session.key, text, attachments, false)
		} else {
			submitted, err = s.client.Submit(submitCtx, session.key, text, false)
		}
		cancelSubmit()
		if err != nil {
			return nil, mapLocalError(err, session.key)
		}
		session.addKnown(submitted.SessionID)
	}

	return s.streamTurn(ctx, session, run, stream)
}

func hasImageBlocks(blocks []contentBlock) bool {
	for _, block := range blocks {
		if block.Type == "image" {
			return true
		}
	}
	return false
}

func (s *server) uploadACPImages(ctx context.Context, key string, blocks []contentBlock) ([]model.ContentPart, *rpcError) {
	parts := make([]model.ContentPart, 0, len(blocks))
	for _, block := range blocks {
		if block.Type != "image" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(block.Data)
		if err != nil {
			return nil, newRPCError(codeInvalidParams, "image prompt block is not valid base64", key)
		}
		uploadCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
		part, uploadErr := s.client.UploadAttachment(uploadCtx, key, "acp-image", block.MIMEType, data)
		cancel()
		if uploadErr != nil {
			return nil, mapLocalError(uploadErr, key)
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func parsePromptParams(params json.RawMessage) (promptParams, string, *rpcError) {
	var request promptParams
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return request, "", newRPCError(codeInvalidParams, "session/prompt requires params", "")
	}
	if err := json.Unmarshal(params, &request); err != nil {
		return request, "", newRPCError(codeInvalidParams, "invalid session/prompt params", "")
	}
	if strings.TrimSpace(request.SessionID) == "" {
		return request, "", newRPCError(codeInvalidParams, "sessionId is required", "")
	}
	if len(request.Prompt) == 0 {
		return request, "", newRPCError(codeInvalidParams,
			"prompt must contain at least one content block", "")
	}
	hasImage := false
	parts := make([]string, 0, len(request.Prompt))
	for _, block := range request.Prompt {
		switch block.Type {
		case "text":
			if block.Text == "" {
				return request, "", newRPCError(codeInvalidParams,
					"text prompt blocks must not be empty", "")
			}
			parts = append(parts, block.Text)
		case "image":
			if strings.TrimSpace(block.Data) == "" {
				return request, "", newRPCError(codeInvalidParams,
					"image prompt blocks require base64 data", "")
			}
			hasImage = true
		default:
			return request, "", newRPCError(codeInvalidParams,
				"only text and image prompt blocks are supported", "")
		}
	}
	text := strings.Join(parts, "\n")
	if strings.TrimSpace(text) == "" && !hasImage {
		return request, "", newRPCError(codeInvalidParams, "prompt text is empty", "")
	}
	if len(text) > maxPromptBytes {
		return request, "", newRPCError(codeInvalidParams, "prompt exceeds 64 KiB", "")
	}
	return request, text, nil
}

func (s *server) streamTurn(
	ctx context.Context,
	session *acpSession,
	run *promptRun,
	stream *localapi.Subscription,
) (any, *rpcError) {
	events := stream.Events()
	var turnID string
	for {
		select {
		case <-ctx.Done():
			s.interruptTurn(session.key)
			return promptResult{StopReason: stopReasonCancelled}, nil
		case <-run.cancelCh:
			s.interruptTurn(session.key)
			return promptResult{StopReason: stopReasonCancelled}, nil
		case reply := <-run.results:
			s.applyPermissionReply(run, reply)
		case event, ok := <-events:
			if !ok {
				if ctx.Err() != nil {
					s.interruptTurn(session.key)
					return promptResult{StopReason: stopReasonCancelled}, nil
				}
				return nil, newRPCError(codeServerUnavailable,
					"the local runtime event stream closed", session.key)
			}
			done, result, rpcErr := s.handleEvent(session, run, event, &turnID)
			if done {
				return result, rpcErr
			}
		}
	}
}

func (s *server) handleEvent(
	session *acpSession,
	run *promptRun,
	event model.Event,
	turnID *string,
) (bool, any, *rpcError) {
	// approval.resolved often carries no session id. Match it by approval id
	// so a broker-side timeout releases a waiting prompt.
	if event.Type == model.EventApprovalResolved {
		s.handleApprovalResolved(run, event)
		return false, nil, nil
	}

	if event.Type == model.EventTurnStarted {
		if !session.knows(event.SessionID) {
			return false, nil, nil
		}
		if *turnID == "" {
			*turnID = event.TurnID
		}
		return false, nil, nil
	}

	if event.Type == model.EventContextCompressed {
		if !turnMatches(*turnID, event.TurnID) {
			return false, nil, nil
		}
		session.addKnown(event.SessionID)
		if err := s.sendChunk(session.id, updateAgentThoughtChunk,
			"Context was compacted to stay within the model window."); err != nil {
			return true, nil, newRPCError(codeServerUnavailable,
				"the editor connection closed", session.key)
		}
		return false, nil, nil
	}

	// A terminal event ends the prompt even if turn.started was lost. Adopt
	// the terminal turn only when no turn has been observed yet.
	if event.Type == model.EventTurnFinished {
		if *turnID == "" {
			if !session.knows(event.SessionID) {
				return false, nil, nil
			}
			*turnID = event.TurnID
		}
		if event.TurnID != *turnID {
			return false, nil, nil
		}
		switch event.Status {
		case "completed":
			return true, promptResult{StopReason: stopReasonEndTurn}, nil
		case "canceled":
			return true, promptResult{StopReason: stopReasonCancelled}, nil
		case "budget_exceeded":
			return true, promptResult{StopReason: stopReasonMaxTurnRequests}, nil
		case "failed":
			return true, nil, newRPCError(codeInternal,
				turnErrorMessage(event), session.key)
		default:
			return true, nil, newRPCError(codeInternal,
				"the agent turn ended in an unknown state", session.key)
		}
	}

	if event.Type == model.EventSessionError {
		if !session.knows(event.SessionID) {
			return false, nil, nil
		}
		if *turnID != "" && event.TurnID != "" && event.TurnID != *turnID {
			return false, nil, nil
		}
		return true, nil, newRPCError(codeInternal,
			turnErrorMessage(event), session.key)
	}

	if !turnMatches(*turnID, event.TurnID) || !session.knows(event.SessionID) {
		return false, nil, nil
	}

	switch event.Type {
	case model.EventModelDelta:
		if err := s.sendChunk(session.id, updateAgentMessageChunk, event.Text); err != nil {
			return true, nil, newRPCError(codeServerUnavailable,
				"the editor connection closed", session.key)
		}
	case model.EventModelReasoning:
		if err := s.sendChunk(session.id, updateAgentThoughtChunk, event.Text); err != nil {
			return true, nil, newRPCError(codeServerUnavailable,
				"the editor connection closed", session.key)
		}
	case model.EventToolStarted:
		if err := s.sendToolCall(session.id, event); err != nil {
			return true, nil, newRPCError(codeServerUnavailable,
				"the editor connection closed", session.key)
		}
	case model.EventToolProgress:
		if err := s.sendToolUpdate(session.id, event, "in_progress"); err != nil {
			return true, nil, newRPCError(codeServerUnavailable,
				"the editor connection closed", session.key)
		}
	case model.EventToolFinished:
		if err := s.sendToolUpdate(session.id, event, mapToolStatus(event.Status)); err != nil {
			return true, nil, newRPCError(codeServerUnavailable,
				"the editor connection closed", session.key)
		}
	case model.EventApprovalRequested:
		if err := s.handleApprovalRequested(session, run, event); err != nil {
			return true, nil, newRPCError(codeServerUnavailable,
				"the editor connection closed", session.key)
		}
	}
	return false, nil, nil
}

func turnMatches(turnID, eventTurnID string) bool {
	if turnID == "" {
		return false
	}
	return eventTurnID == "" || eventTurnID == turnID
}

func turnErrorMessage(event model.Event) string {
	if event.Error != nil && strings.TrimSpace(event.Error.Message) != "" {
		return sanitizeSummary(event.Error.Message)
	}
	return "the agent turn failed"
}

func mapToolStatus(status string) string {
	switch status {
	case "ok", "completed":
		return "completed"
	case "error", "failed", "canceled", "cancelled":
		return "failed"
	default:
		return "in_progress"
	}
}

func (s *server) sendChunk(sessionID, kind, text string) error {
	if text == "" {
		return nil
	}
	return s.sendUpdate(sessionID, textChunkUpdate{
		SessionUpdate: kind,
		Content:       textContent{Type: "text", Text: text},
	})
}

func (s *server) sendToolCall(sessionID string, event model.Event) error {
	return s.sendUpdate(sessionID, toolCallUpdate{
		SessionUpdate: updateToolCall,
		ToolCallID:    event.ToolCallID,
		Title:         toolTitle(event.ToolName),
		Status:        "in_progress",
	})
}

func (s *server) sendToolUpdate(sessionID string, event model.Event, status string) error {
	update := toolCallUpdate{
		SessionUpdate: updateToolCallUpdate,
		ToolCallID:    event.ToolCallID,
		Status:        status,
	}
	if text := sanitizeToolText(event.Text); text != "" {
		update.Content = []toolCallContent{{
			Type:    "content",
			Content: textContent{Type: "text", Text: text},
		}}
	}
	return s.sendUpdate(sessionID, update)
}

func (s *server) sendUpdate(sessionID string, update any) error {
	err := s.sendNotification("session/update", sessionUpdateParams{
		SessionID: sessionID,
		Update:    update,
	})
	if err != nil {
		s.diag("write session/update failed: %v", err)
		s.cancel()
	}
	return err
}

func toolTitle(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return defaultPromptToolTitle
	}
	if len(name) > 200 {
		name = truncateUTF8(name, 200)
	}
	return name
}

func sanitizeToolText(text string) string {
	text = strings.TrimSpace(observability.RedactString(text))
	if text == "" {
		return ""
	}
	if len(text) > maxToolUpdateTextBytes {
		text = truncateUTF8(text, maxToolUpdateTextBytes) + "..."
	}
	return text
}

func (s *server) handleApprovalRequested(session *acpSession, run *promptRun, event model.Event) error {
	var payload struct {
		ApprovalID string `json:"approval_id"`
	}
	if len(event.Data) > 0 {
		_ = json.Unmarshal(event.Data, &payload)
	}
	approvalID := strings.TrimSpace(payload.ApprovalID)
	if approvalID == "" {
		s.diag("approval event carries no approval id")
		return nil
	}
	if _, exists := run.permissions[approvalID]; exists {
		return nil
	}
	id := s.registerPermission(run, approvalID)
	run.permissions[approvalID] = id

	request := permissionRequest{
		SessionID: session.id,
		ToolCall: permissionToolCall{
			ToolCallID: event.ToolCallID,
			Title:      toolTitle(event.ToolName),
		},
		Options: []permissionOption{
			{OptionID: optionAllowOnce, Name: "Allow once", Kind: optionAllowOnce},
			{OptionID: optionAllowAlways, Name: "Allow for this session", Kind: optionAllowAlways},
			{OptionID: optionRejectOnce, Name: "Reject", Kind: optionRejectOnce},
		},
	}
	err := s.writer.write(rpcOutgoing{
		JSONRPC: jsonrpcVersion,
		ID:      json.RawMessage(strconv.FormatInt(id, 10)),
		Method:  "session/request_permission",
		Params:  request,
	})
	if err != nil {
		s.unregisterPermission(id)
		delete(run.permissions, approvalID)
		s.diag("write permission request failed: %v", err)
		return err
	}
	go s.watchPermissionTimeout(run, id)
	return nil
}

func (s *server) watchPermissionTimeout(run *promptRun, id int64) {
	timer := time.NewTimer(permissionTimeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		select {
		case run.results <- permissionReply{id: id, timeout: true}:
		default:
		}
	case <-run.done:
	}
}

func (s *server) applyPermissionReply(run *promptRun, reply permissionReply) {
	approvalID := ""
	for candidate, id := range run.permissions {
		if id == reply.id {
			approvalID = candidate
			break
		}
	}
	if approvalID == "" {
		return
	}
	s.unregisterPermission(reply.id)
	delete(run.permissions, approvalID)

	if reply.timeout {
		s.resolveApproval(approvalID, "deny")
		return
	}
	decision := "deny"
	if reply.rpcErr == nil && reply.result.Outcome.Outcome == permissionSelected {
		switch reply.result.Outcome.OptionID {
		case optionAllowOnce:
			decision = "once"
		case optionAllowAlways:
			decision = "session"
		case optionRejectOnce:
			decision = "deny"
		}
	}
	s.resolveApproval(approvalID, decision)
}

// handleApprovalResolved drops a pending permission request when the broker
// resolved the approval first (timeout, another frontend, or cancellation).
func (s *server) handleApprovalResolved(run *promptRun, event model.Event) {
	var payload struct {
		ApprovalID string `json:"approval_id"`
	}
	if len(event.Data) > 0 {
		_ = json.Unmarshal(event.Data, &payload)
	}
	approvalID := strings.TrimSpace(payload.ApprovalID)
	if approvalID == "" {
		return
	}
	id, ok := run.permissions[approvalID]
	if !ok {
		return
	}
	s.unregisterPermission(id)
	delete(run.permissions, approvalID)
}

func (s *server) denyPendingPermissions(run *promptRun) {
	if len(run.permissions) == 0 {
		return
	}
	for approvalID, id := range run.permissions {
		s.unregisterPermission(id)
		s.resolveApproval(approvalID, "deny")
		delete(run.permissions, approvalID)
	}
}

func (s *server) resolveApproval(approvalID, decision string) {
	ctx, cancel := context.WithTimeout(context.Background(), approvalResolveTimeout)
	defer cancel()
	if _, err := s.client.ResolveApproval(ctx, approvalID, decision); err != nil {
		var apiErr *localapi.APIError
		if errors.As(err, &apiErr) &&
			(apiErr.StatusCode == 404 || apiErr.StatusCode == 409) {
			// The broker already resolved it (usually its own timeout).
			return
		}
		s.diag("approval decision %q failed", decision)
	}
}

func (s *server) interruptTurn(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), interruptTimeout)
	defer cancel()
	_, _ = s.client.Interrupt(ctx, key)
}
