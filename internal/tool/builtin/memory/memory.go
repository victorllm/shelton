// Package memory exposes the agent's durable memory files through the
// "memory" tool. The tool has no read operation: memory is injected into the
// system prompt, and every mutation response returns the live entries and
// usage so the model can merge or remove entries when capacity is tight.
package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/tool"
)

// Structured tool error codes. They are stable so the model can correct calls
// without parsing prose.
const (
	CodeInvalidTarget  tool.ErrorCode = "INVALID_TARGET"
	CodeInvalidContent tool.ErrorCode = "INVALID_CONTENT"
	CodeDuplicateEntry tool.ErrorCode = "DUPLICATE_ENTRY"
	CodeEntryNotFound  tool.ErrorCode = "ENTRY_NOT_FOUND"
	CodeAmbiguousMatch tool.ErrorCode = "AMBIGUOUS_MATCH"
	CodeLimitExceeded  tool.ErrorCode = "MEMORY_LIMIT_EXCEEDED"
	CodeRejected       tool.ErrorCode = "MEMORY_REJECTED"
	CodeMemoryIO       tool.ErrorCode = "MEMORY_IO_ERROR"
)

const memorySchema = `{
	"type": "object",
	"properties": {
		"target": {
			"type": "string",
			"enum": ["memory", "user"],
			"description": "memory is your own durable notes; user is the user profile."
		},
		"action": {
			"type": "string",
			"enum": ["add", "replace", "remove"],
			"description": "add appends an entry, replace rewrites one entry, remove deletes one entry."
		},
		"content": {
			"type": "string",
			"description": "New entry text for add or replace. Use replace with old_text to update in place."
		},
		"old_text": {
			"type": "string",
			"description": "A unique substring identifying the entry for replace or remove."
		}
	},
	"required": ["target", "action"],
	"additionalProperties": false
}`

// Options configures the memory tool.
type Options struct {
	// Manager owns the profile memory files.
	Manager *memorystore.Manager
}

// Register adds the memory tool to a registry.
func Register(registry *tool.Registry, options Options) error {
	if registry == nil {
		return errors.New("memory: registry is nil")
	}
	if options.Manager == nil {
		return errors.New("memory: manager is nil")
	}
	return registry.Register(&memoryTool{manager: options.Manager})
}

type memoryTool struct {
	manager *memorystore.Manager
}

// Name implements tool.Tool.
func (*memoryTool) Name() string { return "memory" }

// Description implements tool.Tool.
func (*memoryTool) Description() string {
	return "Manage durable memory. target=memory stores your own notes; target=user stores stable user profile facts. " +
		"add appends a unique entry, replace rewrites the single entry containing old_text, and remove deletes it. " +
		"Limits are in Unicode characters. Every response includes the current entries and live usage; " +
		"when a write would exceed the limit, merge or remove entries and retry."
}

// Schema implements tool.Tool.
func (*memoryTool) Schema() json.RawMessage { return json.RawMessage(memorySchema) }

// Toolset implements tool.Tool.
func (*memoryTool) Toolset() string { return "memory" }

// IsAvailable implements tool.Tool.
func (t *memoryTool) IsAvailable(context.Context) bool {
	return t != nil && t.manager != nil
}

type arguments struct {
	Target  string `json:"target"`
	Action  string `json:"action"`
	Content string `json:"content,omitempty"`
	OldText string `json:"old_text,omitempty"`
}

type successPayload struct {
	OK      bool               `json:"ok"`
	Action  string             `json:"action"`
	Target  memorystore.Target `json:"target"`
	Usage   memorystore.Usage  `json:"usage"`
	Entries []string           `json:"entries"`
}

type failurePayload struct {
	OK      bool               `json:"ok"`
	Action  string             `json:"action,omitempty"`
	Target  memorystore.Target `json:"target,omitempty"`
	Code    tool.ErrorCode     `json:"code"`
	Error   string             `json:"error"`
	Usage   *memorystore.Usage `json:"usage,omitempty"`
	Entries *[]string          `json:"entries,omitempty"`
}

// Execute implements tool.Tool for direct callers.
func (t *memoryTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeInvalidArguments, "invalid memory arguments")
	}
	return t.executeArguments(ctx, call, args)
}

func (t *memoryTool) executeArguments(ctx context.Context, call tool.Call, args arguments) (tool.Result, error) {
	target := memorystore.Target(args.Target)
	action := strings.TrimSpace(args.Action)
	if !target.Valid() {
		return t.failure(call, action, target, nil, CodeInvalidTarget,
			fmt.Sprintf("target must be %q or %q", memorystore.TargetMemory, memorystore.TargetUser))
	}

	switch action {
	case "add":
		if strings.TrimSpace(args.Content) == "" {
			return t.invalidArguments(call, action, target, "add requires non-empty content")
		}
		if strings.TrimSpace(args.OldText) != "" {
			return t.invalidArguments(call, action, target, "add does not accept old_text")
		}
	case "replace":
		if strings.TrimSpace(args.OldText) == "" {
			return t.invalidArguments(call, action, target, "replace requires old_text")
		}
		if strings.TrimSpace(args.Content) == "" {
			return t.invalidArguments(call, action, target, "replace requires non-empty content")
		}
	case "remove":
		if strings.TrimSpace(args.OldText) == "" {
			return t.invalidArguments(call, action, target, "remove requires old_text")
		}
		if strings.TrimSpace(args.Content) != "" {
			return t.invalidArguments(call, action, target, "remove does not accept content")
		}
	default:
		return t.invalidArguments(call, action, target, "action must be add, replace or remove")
	}

	var (
		state memorystore.State
		err   error
	)
	switch action {
	case "add":
		state, err = t.manager.Add(target, args.Content)
	case "replace":
		state, err = t.manager.Replace(target, args.OldText, args.Content)
	case "remove":
		state, err = t.manager.Remove(target, args.OldText)
	}
	if err != nil {
		var statePtr *memorystore.State
		if current, ok := memorystore.StateOf(err); ok {
			statePtr = &current
		}
		return t.failure(call, action, target, statePtr,
			mapErrorCode(memorystore.CodeOf(err)), errorMessage(err))
	}
	return t.success(call, action, target, state)
}

func (t *memoryTool) invalidArguments(call tool.Call, action string, target memorystore.Target, message string) (tool.Result, error) {
	return t.failure(call, action, target, t.currentState(target), tool.CodeInvalidArguments, message)
}

func (t *memoryTool) currentState(target memorystore.Target) *memorystore.State {
	if !target.Valid() {
		return nil
	}
	state, err := t.manager.State(target)
	if err != nil {
		return nil
	}
	return &state
}

func (t *memoryTool) success(call tool.Call, action string, target memorystore.Target, state memorystore.State) (tool.Result, error) {
	entries := state.Entries
	if entries == nil {
		entries = []string{}
	}
	payload := successPayload{
		OK:      true,
		Action:  action,
		Target:  target,
		Usage:   state.Usage,
		Entries: entries,
	}
	return encodeResult(call, payload, false)
}

func (t *memoryTool) failure(call tool.Call, action string, target memorystore.Target, state *memorystore.State,
	code tool.ErrorCode, message string) (tool.Result, error) {
	payload := failurePayload{
		OK:     false,
		Action: action,
		Target: target,
		Code:   code,
		Error:  message,
	}
	if state != nil {
		usage := state.Usage
		entries := state.Entries
		if entries == nil {
			entries = []string{}
		}
		payload.Usage = &usage
		payload.Entries = &entries
	}
	return encodeResult(call, payload, true)
}

func encodeResult(call tool.Call, payload any, isError bool) (tool.Result, error) {
	encoded, err := model.MarshalStable(payload)
	if err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeToolError, "encode memory result")
	}
	return tool.Result{
		CallID:  call.ID,
		Name:    call.Name,
		Content: string(encoded),
		IsError: isError,
	}, nil
}

func mapErrorCode(code memorystore.ErrorCode) tool.ErrorCode {
	switch code {
	case memorystore.CodeInvalidTarget:
		return CodeInvalidTarget
	case memorystore.CodeInvalidContent:
		return CodeInvalidContent
	case memorystore.CodeDuplicateEntry:
		return CodeDuplicateEntry
	case memorystore.CodeEntryNotFound:
		return CodeEntryNotFound
	case memorystore.CodeAmbiguousMatch:
		return CodeAmbiguousMatch
	case memorystore.CodeLimitExceeded:
		return CodeLimitExceeded
	case memorystore.CodeRejected:
		return CodeRejected
	default:
		return CodeMemoryIO
	}
}

func errorMessage(err error) string {
	var memoryErr *memorystore.Error
	if errors.As(err, &memoryErr) {
		if memoryErr.Message != "" {
			return memoryErr.Message
		}
		return string(memoryErr.Code)
	}
	return "memory operation failed"
}
