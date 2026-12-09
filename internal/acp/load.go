package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"shelton/internal/localapi"
)

// loadSession implements ACP v1 session/load. It restores an ACP session after
// the bridge process restarted by mapping the deterministic acp_<hex> id back
// to acp:local:<hex>, verifying that the runtime already has that binding, and
// replaying a bounded transcript with session/update notifications. It never
// creates a session: unknown ids are rejected instead of materializing an
// empty conversation.
func (s *server) loadSession(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return nil, newRPCError(codeInvalidParams, "session/load requires params", "")
	}
	var request loadSessionParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, newRPCError(codeInvalidParams, "invalid session/load params", "")
	}
	sessionID := strings.TrimSpace(request.SessionID)
	sessionKey, ok := sessionKeyFromACPID(sessionID)
	if !ok {
		return nil, newRPCError(codeInvalidParams,
			"sessionId must match acp_<32 lowercase hex>", "")
	}

	resolvedCwd, health, rpcErr := s.validateEditorRequest(ctx, sessionKey,
		request.Cwd, request.MCPServers)
	if rpcErr != nil {
		return nil, rpcErr
	}

	// Probe existence with the read-only endpoint: the status and message
	// surfaces create an empty session for an unknown key.
	existsCtx, cancelExists := context.WithTimeout(ctx, apiCallTimeout)
	exists, err := s.client.SessionExists(existsCtx, sessionKey)
	cancelExists()
	if err != nil {
		if isStatus(err, 404) {
			// The connected serve predates session/load support.
			return nil, newRPCError(codeUnsupported,
				"the local runtime does not support session/load", sessionKey)
		}
		return nil, mapLocalError(err, sessionKey)
	}
	if !exists {
		return nil, newRPCError(codeInvalidParams, "unknown sessionId", "")
	}

	// A client reconnect may load the same id again; replay only once per
	// bridge process.
	if s.lookupSession(sessionID) != nil {
		return struct{}{}, nil
	}

	statusCtx, cancelStatus := context.WithTimeout(ctx, apiCallTimeout)
	status, err := s.client.SessionStatus(statusCtx, sessionKey)
	cancelStatus()
	if err != nil {
		return nil, mapLocalError(err, sessionKey)
	}
	if strings.TrimSpace(status.SessionID) == "" {
		return nil, newRPCError(codeInternal, "the runtime returned no session id", sessionKey)
	}

	// The session reopens in the workspace it was saved with. The editor must
	// present that same cwd; silently running an existing conversation in a
	// different directory would mix file history across projects. A runtime
	// that predates workspace persistence reports no workspace, and its only
	// workspace is the health one.
	sessionWorkspace := strings.TrimSpace(status.Workspace)
	if sessionWorkspace == "" {
		sessionWorkspace = strings.TrimSpace(health.Workspace)
	}
	resolvedSessionWorkspace, err := resolveExistingPath(sessionWorkspace)
	if err != nil {
		return nil, newRPCError(codeUnsupported,
			"the session workspace cannot be resolved", sessionKey)
	}
	if !samePath(resolvedCwd, resolvedSessionWorkspace) {
		return nil, newRPCError(codeInvalidParams,
			"cwd does not match the workspace this session was saved with", sessionKey)
	}
	sessionWorkspace = resolvedSessionWorkspace

	if rpcErr := s.replayHistory(ctx, sessionID, sessionKey); rpcErr != nil {
		return nil, rpcErr
	}

	session := newACPSession(sessionID, sessionKey, sessionWorkspace,
		health.HasFeature(localapi.FeatureControlPlane))
	session.addKnown(status.SessionID)
	s.mu.Lock()
	added := false
	if s.sessions[sessionID] == nil {
		s.sessions[sessionID] = session
		added = true
	}
	s.mu.Unlock()
	if added {
		if err := s.sendAvailableCommands(sessionID); err != nil {
			return nil, newRPCError(codeServerUnavailable,
				"the editor connection closed", sessionKey)
		}
	}
	return struct{}{}, nil
}

// replayHistory emits the bounded display history of the active session
// segment. user_message_chunk and agent_message_chunk are the ACP v1 updates
// clients accumulate into replayed user/assistant messages.
func (s *server) replayHistory(ctx context.Context, sessionID, sessionKey string) *rpcError {
	historyCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	page, err := s.client.MessagesBounded(historyCtx, sessionKey,
		loadHistoryLimit, loadHistoryTextBytes)
	cancel()
	if err != nil {
		return mapLocalError(err, sessionKey)
	}
	toolActivityOmitted := false
	for _, message := range page.Messages {
		if message.HasToolCalls {
			toolActivityOmitted = true
			continue
		}
		text := message.Text
		if strings.TrimSpace(text) == "" {
			continue
		}
		var kind string
		switch message.Role {
		case "user":
			kind = updateUserMessageChunk
		case "assistant":
			kind = updateAgentMessageChunk
		default:
			continue
		}
		// Keep the frame bounded even when an older runtime ignores the
		// max_text_bytes query parameter.
		if len(text) > loadHistoryTextBytes {
			text = truncateUTF8(text, loadHistoryTextBytes) + "..."
		}
		if err := s.sendChunk(sessionID, kind, text); err != nil {
			return newRPCError(codeServerUnavailable,
				"the editor connection closed", sessionKey)
		}
	}
	if toolActivityOmitted {
		if err := s.sendChunk(sessionID, updateAgentMessageChunk,
			"[tool activity omitted from replayed history]"); err != nil {
			return newRPCError(codeServerUnavailable, "the editor connection closed", sessionKey)
		}
	}
	if len(page.Messages) >= loadHistoryLimit {
		if err := s.sendChunk(sessionID, updateAgentMessageChunk,
			"[history replay is bounded to the most recent 100 messages]"); err != nil {
			return newRPCError(codeServerUnavailable, "the editor connection closed", sessionKey)
		}
	}
	return nil
}

// sessionKeyFromACPID maps acp_<32 lowercase hex> to acp:local:<32 hex>.
// Rejecting every other shape keeps session/load inside the ACP key namespace.
func sessionKeyFromACPID(sessionID string) (string, bool) {
	if !strings.HasPrefix(sessionID, acpSessionIDPrefix) ||
		len(sessionID) != len(acpSessionIDPrefix)+32 {
		return "", false
	}
	suffix := sessionID[len(acpSessionIDPrefix):]
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return acpSessionKeyPrefix + suffix, true
}

func isStatus(err error, status int) bool {
	var apiErr *localapi.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}
