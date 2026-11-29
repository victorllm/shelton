// Package mcptest provides a minimal stdio MCP server for tests. It is not a
// production server: it implements initialize, tools/list and tools/call with
// deterministic JSON output and deliberately no authentication.
package mcptest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// Tool is one tools/list entry.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema any            `json:"inputSchema,omitempty"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// Content is one tools/call content block.
type Content struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	Data     string    `json:"data,omitempty"`
	MIMEType string    `json:"mimeType,omitempty"`
	URI      string    `json:"uri,omitempty"`
	Resource *Resource `json:"resource,omitempty"`
}

// Resource is an embedded resource content block.
type Resource struct {
	URI      string `json:"uri,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// Result is one tools/call result.
type Result struct {
	Content           []Content `json:"content,omitempty"`
	StructuredContent any       `json:"structuredContent,omitempty"`
	IsError           bool      `json:"isError,omitempty"`
}

// RPCError makes Serve return a JSON-RPC error instead of a tool result.
type RPCError struct {
	Code    int
	Message string
}

// Error implements error.
func (e *RPCError) Error() string { return e.Message }

// Server describes the behavior of one fake MCP server.
type Server struct {
	Tools        []Tool
	Call         func(name string, arguments json.RawMessage) (Result, error)
	PageSize     int
	Instructions string
}

type wireMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Serve runs the server over stdin/stdout until EOF.
func Serve(server *Server) error {
	return ServeWith(server, os.Stdin, os.Stdout)
}

// ServeWith runs the server over the supplied streams.
func ServeWith(server *Server, in io.Reader, out io.Writer) error {
	if server == nil {
		return fmt.Errorf("mcptest: server is nil")
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 8<<20)
	encoder := json.NewEncoder(out)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var message wireMessage
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			return fmt.Errorf("mcptest: decode request: %w", err)
		}
		response, send := server.handle(message)
		if !send {
			continue
		}
		if err := encoder.Encode(response); err != nil {
			return fmt.Errorf("mcptest: encode response: %w", err)
		}
	}
	return scanner.Err()
}

func (s *Server) handle(message wireMessage) (map[string]any, bool) {
	if message.Method == "" {
		return nil, false
	}
	id := message.ID
	if len(id) == 0 || string(id) == "null" {
		// Notification: initialized and other client notifications need no
		// response.
		return nil, false
	}
	switch message.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(message.Params, &params)
		version := params.ProtocolVersion
		if version == "" {
			version = "2024-11-05"
		}
		result := map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "mcptest", "version": "1.0"},
		}
		if s.Instructions != "" {
			result["instructions"] = s.Instructions
		}
		return success(id, result), true
	case "tools/list":
		return s.listTools(id, message.Params), true
	case "tools/call":
		return s.callTool(id, message.Params), true
	default:
		return failure(id, -32601, "method not found"), true
	}
}

func (s *Server) listTools(id json.RawMessage, raw json.RawMessage) map[string]any {
	var params struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(raw, &params)
	offset := 0
	if params.Cursor != "" {
		parsed, err := strconv.Atoi(params.Cursor)
		if err != nil || parsed < 0 || parsed > len(s.Tools) {
			return failure(id, -32602, "invalid cursor")
		}
		offset = parsed
	}
	end := len(s.Tools)
	next := ""
	if s.PageSize > 0 && offset+s.PageSize < len(s.Tools) {
		end = offset + s.PageSize
		next = strconv.Itoa(end)
	}
	page := s.Tools[offset:end]
	result := map[string]any{"tools": page}
	if next != "" {
		result["nextCursor"] = next
	}
	return success(id, result)
}

func (s *Server) callTool(id json.RawMessage, raw json.RawMessage) map[string]any {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return failure(id, -32602, "invalid tools/call params")
	}
	if !s.hasTool(params.Name) {
		return failure(id, -32602, "unknown tool")
	}
	if s.Call == nil {
		return success(id, Result{Content: []Content{{Type: "text", Text: params.Name}}})
	}
	result, err := s.Call(params.Name, params.Arguments)
	if err != nil {
		var rpcErr *RPCError
		if ok := asRPCError(err, &rpcErr); ok {
			return failure(id, rpcErr.Code, rpcErr.Message)
		}
		return failure(id, -32603, err.Error())
	}
	return success(id, result)
}

func asRPCError(err error, target **RPCError) bool {
	if rpcErr, ok := err.(*RPCError); ok {
		*target = rpcErr
		return true
	}
	return false
}

func (s *Server) hasTool(name string) bool {
	for _, item := range s.Tools {
		if item.Name == name {
			return true
		}
	}
	return false
}

func success(id json.RawMessage, result any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}

func failure(id json.RawMessage, code int, message string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": message},
	}
}
