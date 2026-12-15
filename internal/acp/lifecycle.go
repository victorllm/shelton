package acp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"

	"shelton/internal/localapi"
	"shelton/internal/session"
)

const (
	sessionKeyIDPrefix = "sl_"
	sessionSIDPrefix   = "sid_"
)

type sessionRef struct {
	// identifier is accepted by the Local API (session id or session key).
	identifier string
	key        string
}

func parseSessionRef(id string) (string, string, bool) {
	id = strings.TrimSpace(id)
	if strings.HasPrefix(id, acpSessionIDPrefix) {
		key, ok := sessionKeyFromACPID(id)
		return key, key, ok
	}
	if strings.HasPrefix(id, sessionKeyIDPrefix) {
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(id, sessionKeyIDPrefix))
		if err != nil {
			return "", "", false
		}
		key := string(raw)
		if session.ValidateKey(key) != nil {
			return "", "", false
		}
		return key, key, true
	}
	if strings.HasPrefix(id, sessionSIDPrefix) {
		sid := strings.TrimSpace(strings.TrimPrefix(id, sessionSIDPrefix))
		if sid == "" || strings.ContainsAny(sid, " \t\r\n/\\") {
			return "", "", false
		}
		return sid, "", true
	}
	return "", "", false
}

func sessionIDForKey(key string) string {
	key = strings.TrimSpace(key)
	if strings.HasPrefix(key, acpSessionKeyPrefix) {
		if _, ok := sessionKeyFromACPID(acpSessionIDPrefix + strings.TrimPrefix(key, acpSessionKeyPrefix)); ok {
			return acpSessionIDPrefix + strings.TrimPrefix(key, acpSessionKeyPrefix)
		}
	}
	return sessionKeyIDPrefix + base64.RawURLEncoding.EncodeToString([]byte(key))
}

// resolveSessionRef maps an ACP id to a Local API identifier and, when the id
// refers to a session id, resolves its key read-only.
func (s *server) resolveSessionRef(ctx context.Context, id string) (sessionRef, *rpcError) {
	identifier, key, ok := parseSessionRef(id)
	if !ok {
		return sessionRef{}, newRPCError(codeInvalidParams,
			"sessionId must match acp_<32hex>, sl_<base64url>, or sid_<id>", "")
	}
	if key != "" {
		return sessionRef{identifier: identifier, key: key}, nil
	}
	resolveCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	resolved, err := s.client.ResolveSession(resolveCtx, identifier)
	cancel()
	if err != nil {
		if isStatus(err, 404) || isStatus(err, 409) {
			return sessionRef{}, newRPCError(codeInvalidParams, "unknown sessionId", "")
		}
		return sessionRef{}, mapLocalError(err, identifier)
	}
	if strings.TrimSpace(resolved.SessionKey) == "" {
		return sessionRef{}, newRPCError(codeInvalidParams, "unknown sessionId", "")
	}
	return sessionRef{identifier: identifier, key: resolved.SessionKey}, nil
}

type acpResumeParams struct {
	SessionID  string            `json:"sessionId"`
	SessionKey string            `json:"sessionKey"`
	Cwd        string            `json:"cwd"`
	Switch     bool              `json:"switch"`
	MCPServers []json.RawMessage `json:"mcpServers"`
}

type acpResumeResult struct {
	SessionID           string `json:"sessionId"`
	SessionKey          string `json:"sessionKey"`
	Workspace           string `json:"workspace"`
	FollowedCompression bool   `json:"followedCompression"`
}

func (s *server) resumeSession(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return nil, newRPCError(codeInvalidParams, "shelton/session/resume requires params", "")
	}
	var request acpResumeParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, newRPCError(codeInvalidParams, "invalid resume params", "")
	}
	ref, rpcErr := s.resolveSessionRef(ctx, request.SessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if strings.TrimSpace(request.SessionKey) == "" {
		request.SessionKey = ref.key
	}
	if session.ValidateKey(request.SessionKey) != nil {
		return nil, newRPCError(codeInvalidParams, "invalid sessionKey", ref.key)
	}
	resolvedCwd, health, rpcErr := s.validateEditorRequest(ctx, ref.key, request.Cwd, request.MCPServers)
	if rpcErr != nil {
		return nil, rpcErr
	}
	resumeCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	result, err := s.client.ResumeSession(resumeCtx, ref.identifier, localapi.SessionResumeRequest{
		Key: request.SessionKey, Switch: request.Switch,
	})
	cancel()
	if err != nil {
		return nil, mapLocalError(err, request.SessionKey)
	}
	workspace := resolvedCwd
	statusCtx, cancelStatus := context.WithTimeout(ctx, apiCallTimeout)
	status, err := s.client.SessionStatus(statusCtx, request.SessionKey)
	cancelStatus()
	if err != nil {
		return nil, mapLocalError(err, request.SessionKey)
	}
	if strings.TrimSpace(status.Workspace) != "" {
		workspace, err = resolveExistingPath(status.Workspace)
		if err != nil {
			return nil, newRPCError(codeInvalidParams, "session workspace cannot be resolved", request.SessionKey)
		}
		if !samePath(resolvedCwd, workspace) {
			return nil, newRPCError(codeInvalidParams, "cwd does not match the workspace this session was saved with", request.SessionKey)
		}
	}
	acpID := sessionIDForKey(request.SessionKey)
	if strings.HasPrefix(strings.TrimSpace(request.SessionID), acpSessionIDPrefix) {
		acpID = request.SessionID
	}
	if rpcErr := s.replayHistory(ctx, acpID, request.SessionKey); rpcErr != nil {
		return nil, rpcErr
	}
	sessionRecord := newACPSession(acpID, request.SessionKey, workspace, health.HasFeature(localapi.FeatureControlPlane))
	sessionRecord.addKnown(result.SessionID)
	s.mu.Lock()
	s.sessions[acpID] = sessionRecord
	s.mu.Unlock()
	if err := s.sendAvailableCommands(acpID); err != nil {
		return nil, newRPCError(codeServerUnavailable, "the editor connection closed", request.SessionKey)
	}
	return acpResumeResult{SessionID: acpID, SessionKey: request.SessionKey,
		Workspace: workspace, FollowedCompression: result.FollowedCompression}, nil
}

type acpForkParams struct {
	SourceSessionID string `json:"sourceSessionId"`
	SessionKey      string `json:"sessionKey"`
	Title           string `json:"title"`
	BeforeMessageID string `json:"beforeMessageId"`
	Cwd             string `json:"cwd"`
}

type acpForkResult struct {
	SessionID  string `json:"sessionId"`
	SessionKey string `json:"sessionKey"`
	// ConversationID is internal and must not be exposed to editors.
	ConversationID string `json:"-"`
	Workspace      string `json:"workspace"`
	Messages       int    `json:"messages"`
}

func (s *server) forkSession(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return nil, newRPCError(codeInvalidParams, "shelton/session/fork requires params", "")
	}
	var request acpForkParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, newRPCError(codeInvalidParams, "invalid fork params", "")
	}
	ref, rpcErr := s.resolveSessionRef(ctx, request.SourceSessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if session.ValidateKey(request.SessionKey) != nil {
		return nil, newRPCError(codeInvalidParams, "invalid sessionKey", ref.key)
	}
	resolvedCwd, health, rpcErr := s.validateEditorRequest(ctx, ref.key, request.Cwd, nil)
	if rpcErr != nil {
		return nil, rpcErr
	}
	statusCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	status, err := s.client.SessionStatus(statusCtx, ref.key)
	cancel()
	if err != nil {
		return nil, mapLocalError(err, ref.key)
	}
	workspace := resolvedCwd
	if strings.TrimSpace(status.Workspace) != "" {
		workspace, err = resolveExistingPath(status.Workspace)
		if err != nil {
			return nil, newRPCError(codeInvalidParams, "session workspace cannot be resolved", ref.key)
		}
		if !samePath(resolvedCwd, workspace) {
			return nil, newRPCError(codeInvalidParams, "cwd does not match the workspace this session was saved with", ref.key)
		}
	}
	forkCtx, cancelFork := context.WithTimeout(ctx, apiCallTimeout)
	result, err := s.client.ForkSession(forkCtx, ref.identifier, localapi.SessionForkRequest{
		Key: request.SessionKey, Title: request.Title, BeforeMessageID: request.BeforeMessageID,
	})
	cancelFork()
	if err != nil {
		return nil, mapLocalError(err, request.SessionKey)
	}
	acpID := sessionIDForKey(request.SessionKey)
	if rpcErr := s.replayHistory(ctx, acpID, request.SessionKey); rpcErr != nil {
		return nil, rpcErr
	}
	sessionRecord := newACPSession(acpID, request.SessionKey, workspace, health.HasFeature(localapi.FeatureControlPlane))
	sessionRecord.addKnown(result.SessionID)
	s.mu.Lock()
	s.sessions[acpID] = sessionRecord
	s.mu.Unlock()
	if err := s.sendAvailableCommands(acpID); err != nil {
		return nil, newRPCError(codeServerUnavailable, "the editor connection closed", request.SessionKey)
	}
	return acpForkResult{SessionID: acpID, SessionKey: request.SessionKey,
		Workspace: workspace, Messages: result.MessageCount}, nil
}

type acpArchiveParams struct {
	SessionID string `json:"sessionId"`
	Confirm   bool   `json:"confirm"`
	Reason    string `json:"reason"`
}

type acpArchiveResult struct {
	SessionID string `json:"sessionId"`
	Archived  bool   `json:"archived"`
}

func (s *server) archiveSession(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return nil, newRPCError(codeInvalidParams, "shelton/session/archive requires params", "")
	}
	var request acpArchiveParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, newRPCError(codeInvalidParams, "invalid archive params", "")
	}
	if !request.Confirm {
		return nil, newRPCError(codeInvalidParams, "archive requires confirm=true", "")
	}
	ref, rpcErr := s.resolveSessionRef(ctx, request.SessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	archiveCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	result, err := s.client.ArchiveSession(archiveCtx, ref.key, localapi.SessionArchiveRequest{Reason: request.Reason})
	cancel()
	if err != nil {
		return nil, mapLocalError(err, ref.key)
	}
	s.dropSessionsByKey(ref.key)
	return acpArchiveResult{SessionID: request.SessionID, Archived: result.Archived}, nil
}

func (s *server) unarchiveSession(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return nil, newRPCError(codeInvalidParams, "shelton/session/unarchive requires params", "")
	}
	var request acpArchiveParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, newRPCError(codeInvalidParams, "invalid unarchive params", "")
	}
	ref, rpcErr := s.resolveSessionRef(ctx, request.SessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	unarchiveCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	_, err := s.client.UnarchiveSession(unarchiveCtx, ref.key)
	cancel()
	if err != nil {
		return nil, mapLocalError(err, ref.key)
	}
	return acpArchiveResult{SessionID: request.SessionID, Archived: false}, nil
}

func (s *server) dropSessionsByKey(key string) {
	s.mu.Lock()
	for id, session := range s.sessions {
		if session != nil && session.key == key {
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()
}

type acpModelParams struct {
	Action    string `json:"action"`
	SessionID string `json:"sessionId"`
	Model     string `json:"model"`
}

type acpModelResult struct {
	SessionID string                         `json:"sessionId"`
	Model     string                         `json:"model"`
	Provider  string                         `json:"provider,omitempty"`
	Source    string                         `json:"source,omitempty"`
	Busy      bool                           `json:"busy,omitempty"`
	Archived  bool                           `json:"archived,omitempty"`
	ModelInfo *localapi.ModelInfo            `json:"modelInfo,omitempty"`
	LastTurn  *localapi.SessionModelLastTurn `json:"lastTurn,omitempty"`
	Changed   bool                           `json:"changed,omitempty"`
}

func (s *server) sessionModel(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
		return nil, newRPCError(codeInvalidParams, "shelton/session/model requires params", "")
	}
	var request acpModelParams
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, newRPCError(codeInvalidParams, "invalid model params", "")
	}
	ref, rpcErr := s.resolveSessionRef(ctx, request.SessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	action := strings.TrimSpace(request.Action)
	if action == "" {
		action = "get"
	}
	switch action {
	case "get":
		modelCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
		response, err := s.client.SessionModel(modelCtx, ref.key)
		cancel()
		if err != nil {
			return nil, mapLocalError(err, ref.key)
		}
		return acpModelResult{SessionID: request.SessionID, Model: response.Model,
			Provider: response.Provider, Source: response.Source, Busy: response.Busy,
			Archived: response.Archived, ModelInfo: response.ModelInfo,
			LastTurn: response.LastTurn}, nil
	case "set":
		if strings.TrimSpace(request.Model) == "" {
			return nil, newRPCError(codeInvalidParams, "model is required", ref.key)
		}
		modelCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
		response, err := s.client.SwitchModel(modelCtx, ref.key, request.Model)
		cancel()
		if err != nil {
			return nil, mapLocalError(err, ref.key)
		}
		return acpModelResult{SessionID: request.SessionID, Model: response.Model, Changed: true}, nil
	default:
		return nil, newRPCError(codeInvalidParams, "action must be get or set", ref.key)
	}
}

type acpMCPReloadResult struct {
	Version  uint64                    `json:"version,omitempty"`
	Tools    []string                  `json:"tools"`
	Servers  []localapi.MCPServerState `json:"servers,omitempty"`
	Warnings []string                  `json:"warnings,omitempty"`
}

func (s *server) reloadMCP(ctx context.Context) (any, *rpcError) {
	reloadCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	response, err := s.client.ReloadMCP(reloadCtx)
	cancel()
	if err != nil {
		return nil, mapLocalError(err, "")
	}
	return acpMCPReloadResult{Version: response.Version, Tools: response.Tools,
		Servers: response.Servers, Warnings: response.Warnings}, nil
}

func (s *server) listModels(ctx context.Context) (any, *rpcError) {
	catalogCtx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	catalog, err := s.client.ModelCatalog(catalogCtx)
	cancel()
	if err != nil {
		return nil, mapLocalError(err, "")
	}
	return catalog, nil
}
