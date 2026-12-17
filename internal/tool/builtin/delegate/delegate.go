// Package delegate exposes background child-agent delegation to the parent
// model. The tool only submits work; children run in isolated sessions and
// return a bounded summary as a completion notice on a later parent turn
// (design.md §15).
package delegate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/subagent"
	"shelton/internal/tool"
)

// Structured error codes are stable so the model can correct calls.
const (
	CodeDelegationUnavailable tool.ErrorCode = "DELEGATION_UNAVAILABLE"
	CodeDelegationInvalid     tool.ErrorCode = "DELEGATION_INVALID_REQUEST"
	CodeDelegationBusy        tool.ErrorCode = "DELEGATION_BUSY"
)

const schema = `{
	"type": "object",
	"properties": {
		"goal": {
			"type": "string",
			"description": "Single-task shorthand. The child receives only this goal, its context, the project files and its inherited tools."
		},
		"context": {
			"type": "string",
			"description": "Optional single-task context. Pass facts the child needs; it cannot see the parent conversation."
		},
		"tasks": {
			"type": "array",
			"minItems": 1,
			"maxItems": 10,
			"description": "Batch form: independent tasks run concurrently (subject to the global limit) and their summaries return in this order.",
			"items": {
				"type": "object",
				"properties": {
					"goal": {"type": "string", "description": "The child's concrete objective."},
					"context": {"type": "string", "description": "Facts the child needs; no parent history is shared."}
				},
				"required": ["goal"],
				"additionalProperties": false
			}
		}
	},
	"additionalProperties": false
}`

// Manager is the delegation surface used by the tool.
type Manager interface {
	Delegate(ctx context.Context, request subagent.Request) (subagent.Submission, error)
}

// Register adds delegate_task to a registry.
func Register(registry *tool.Registry, manager Manager) error {
	if registry == nil {
		return errors.New("delegate: registry is nil")
	}
	if manager == nil {
		return errors.New("delegate: manager is nil")
	}
	return registry.Register(&delegateTool{manager: manager})
}

type delegateTool struct {
	manager Manager
}

// Name implements tool.Tool.
func (*delegateTool) Name() string { return "delegate_task" }

// Description implements tool.Tool.
func (*delegateTool) Description() string {
	return "Delegate one or more independent tasks to isolated background child agents. " +
		"Children see only the goal, context, project files and a restricted copy of your tools; " +
		"they cannot read your conversation, delegate further, write shared memory, manage skills or cron. " +
		"Use this for parallel research or self-contained subtasks. The call returns immediately; " +
		"a bounded summary for the whole batch arrives as a completion notice on a later turn. " +
		"Pass either goal/context or a tasks array, not both."
}

// Schema implements tool.Tool.
func (*delegateTool) Schema() json.RawMessage { return json.RawMessage(schema) }

// Toolset implements tool.Tool.
func (*delegateTool) Toolset() string { return "agent" }

// IsAvailable implements tool.Tool.
func (t *delegateTool) IsAvailable(context.Context) bool {
	return t != nil && t.manager != nil
}

type taskArguments struct {
	Goal    string `json:"goal"`
	Context string `json:"context,omitempty"`
}

type arguments struct {
	Goal    string          `json:"goal,omitempty"`
	Context string          `json:"context,omitempty"`
	Tasks   []taskArguments `json:"tasks,omitempty"`
}

type response struct {
	OK      bool                    `json:"ok"`
	BatchID string                  `json:"batch_id"`
	Jobs    []subagent.SubmittedJob `json:"jobs"`
	Message string                  `json:"message"`
}

// Execute implements tool.Tool for direct callers.
func (t *delegateTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return failure(call, CodeDelegationInvalid, "invalid delegate_task arguments")
	}
	return t.executeArguments(ctx, call, args)
}

func (t *delegateTool) executeArguments(ctx context.Context, call tool.Call, args arguments) (tool.Result, error) {
	hasGoal := strings.TrimSpace(args.Goal) != ""
	if hasGoal && len(args.Tasks) > 0 {
		return failure(call, CodeDelegationInvalid, "pass either goal/context or tasks, not both")
	}
	var tasks []subagent.Task
	switch {
	case len(args.Tasks) > 0:
		tasks = make([]subagent.Task, 0, len(args.Tasks))
		for _, item := range args.Tasks {
			tasks = append(tasks, subagent.Task{Goal: item.Goal, Context: item.Context})
		}
	case hasGoal:
		tasks = []subagent.Task{{Goal: args.Goal, Context: args.Context}}
	default:
		return failure(call, CodeDelegationInvalid, "provide goal/context or a non-empty tasks array")
	}

	parentConversationID := tool.ConversationFromContext(ctx)
	parentSessionID := tool.SessionFromContext(ctx)
	inherited := tool.AvailableToolsFromContext(ctx)
	if parentConversationID == "" || parentSessionID == "" || len(inherited) == 0 {
		return failure(call, CodeDelegationUnavailable,
			"delegation requires an active parent agent turn")
	}

	submission, err := t.manager.Delegate(ctx, subagent.Request{
		ParentConversationID: parentConversationID,
		ParentSessionID:      parentSessionID,
		InheritedTools:       inherited,
		Tasks:                tasks,
		TreeBudget:           agent.BudgetTreeFromContext(ctx),
	})
	if err != nil {
		switch {
		case model.IsCode(err, model.CodeInvalidInput):
			return failure(call, CodeDelegationInvalid, message(err))
		case model.IsCode(err, model.CodeConflict):
			return failure(call, CodeDelegationBusy,
				"too many child agents are already queued; wait for a completion notice and try again")
		case model.IsCode(err, model.CodeCanceled):
			return tool.Result{}, err
		default:
			return failure(call, tool.CodeToolError, "could not delegate tasks")
		}
	}

	payload := response{
		OK:      true,
		BatchID: submission.BatchID,
		Jobs:    submission.Jobs,
		Message: "Tasks are running in isolated sessions. Do not poll; their ordered summaries " +
			"will arrive as a completion notice on a later turn.",
	}
	encoded, err := model.MarshalStable(payload)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Result{CallID: call.ID, Name: call.Name, Content: string(encoded)}, nil
}

func failure(call tool.Call, code tool.ErrorCode, message string) (tool.Result, error) {
	encoded, err := model.MarshalStable(tool.NewError(code, message))
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Result{
		CallID:  call.ID,
		Name:    call.Name,
		Content: string(encoded),
		IsError: true,
	}, nil
}

func message(err error) string {
	var modelErr *model.Error
	if errors.As(err, &modelErr) && modelErr.Message != "" {
		return modelErr.Message
	}
	return "delegation request was rejected"
}
