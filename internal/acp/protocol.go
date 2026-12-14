package acp

import "encoding/json"

const (
	// protocolVersion is the only ACP protocol version accepted. ACP v2 is
	// still a preview and is deliberately not implemented.
	protocolVersion = 1

	stopReasonEndTurn          = "end_turn"
	stopReasonCancelled        = "cancelled"
	stopReasonMaxTurnRequests  = "max_turn_requests"
	maxPromptBytes             = 64 << 10
	maxToolUpdateTextBytes     = 8 << 10
	defaultPromptToolTitle     = "tool"
	defaultPromptApprovalTitle = "approval"
)

type initializeParams struct {
	ProtocolVersion int             `json:"protocolVersion"`
	ClientInfo      json.RawMessage `json:"clientInfo,omitempty"`
}

type initializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentInfo         agentInfo         `json:"agentInfo"`
	AgentCapabilities agentCapabilities `json:"agentCapabilities"`
	AuthMethods       []any             `json:"authMethods"`
	Metadata          any               `json:"_meta,omitempty"`
}

type agentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type agentCapabilities struct {
	LoadSession        bool               `json:"loadSession"`
	PromptCapabilities promptCapabilities `json:"promptCapabilities"`
	MCPCapabilities    mcpCapabilities    `json:"mcpCapabilities"`
}

type promptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

type mcpCapabilities struct {
	HTTP bool `json:"http"`
	SSE  bool `json:"sse"`
}

type newSessionParams struct {
	Cwd        string            `json:"cwd"`
	MCPServers []json.RawMessage `json:"mcpServers"`
}

// loadSessionParams mirrors ACP v1 LoadSessionRequest. cwd and mcpServers are
// validated exactly like session/new: full workspace equality and no ACP MCP
// servers.
type loadSessionParams struct {
	SessionID  string            `json:"sessionId"`
	Cwd        string            `json:"cwd"`
	MCPServers []json.RawMessage `json:"mcpServers"`
}

type newSessionResult struct {
	SessionID string `json:"sessionId"`
	// AvailableCommands is additive metadata. Clients that do not understand
	// it ignore the field; /help remains the compatibility fallback.
	AvailableCommands []CommandInfo `json:"availableCommands,omitempty"`
	// The wire shape uses dotted keys inside _meta. A dedicated struct keeps
	// those keys explicit instead of relying on free-form maps.
	Metadata sessionMetadata `json:"_meta"`
}

type sessionMetadata struct {
	SessionKey string `json:"shelton.sessionKey"`
	Workspace  string `json:"shelton.workspace"`
}

type promptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []contentBlock `json:"prompt"`
}

type contentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
}

type promptResult struct {
	StopReason string `json:"stopReason"`
}

type cancelParams struct {
	SessionID string `json:"sessionId"`
}

type sessionUpdateParams struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type textChunkUpdate struct {
	SessionUpdate string      `json:"sessionUpdate"`
	Content       textContent `json:"content"`
}

type toolCallUpdate struct {
	SessionUpdate string            `json:"sessionUpdate"`
	ToolCallID    string            `json:"toolCallId"`
	Title         string            `json:"title,omitempty"`
	Status        string            `json:"status,omitempty"`
	Content       []toolCallContent `json:"content,omitempty"`
}

type toolCallContent struct {
	Type    string      `json:"type"`
	Content textContent `json:"content"`
}

type availableCommandInput struct {
	Hint string `json:"hint,omitempty"`
}

type availableCommand struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Input       *availableCommandInput `json:"input,omitempty"`
}

type availableCommandsUpdate struct {
	SessionUpdate     string             `json:"sessionUpdate"`
	AvailableCommands []availableCommand `json:"availableCommands"`
}

type permissionRequest struct {
	SessionID string                 `json:"sessionId"`
	ToolCall  permissionToolCall     `json:"toolCall"`
	Options   []permissionOption     `json:"options"`
	Meta      map[string]interface{} `json:"_meta,omitempty"`
}

type permissionToolCall struct {
	ToolCallID string `json:"toolCallId"`
	Title      string `json:"title"`
}

type permissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

const (
	optionAllowOnce   = "allow_once"
	optionAllowAlways = "allow_always"
	optionRejectOnce  = "reject_once"

	permissionSelected  = "selected"
	permissionCancelled = "cancelled"
)

type permissionResult struct {
	Outcome permissionOutcome `json:"outcome"`
}

type permissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// sessionUpdateNames are the ACP v1 update discriminators used by the bridge.
const (
	updateUserMessageChunk  = "user_message_chunk"
	updateAgentMessageChunk = "agent_message_chunk"
	updateAgentThoughtChunk = "agent_thought_chunk"
	updateToolCall          = "tool_call"
	updateToolCallUpdate    = "tool_call_update"
	updateAvailableCommands = "available_commands_update"
)
