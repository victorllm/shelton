package agentops

import mcpclient "shelton/internal/mcp"

// MCPReloadResult is the structured Local API/ACP reload response.
type MCPReloadResult struct {
	Version  uint64                         `json:"version,omitempty"`
	Tools    []string                       `json:"tools"`
	Servers  []mcpclient.ServerReloadResult `json:"servers,omitempty"`
	Warnings []string                       `json:"warnings,omitempty"`
}
