package process

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/tool"
)

const schema = `{
	"type": "object",
	"properties": {
		"action": {"type": "string", "enum": ["list", "poll", "wait", "log", "kill"], "description": "Operation to perform on background processes."},
		"process_id": {"type": "string", "minLength": 1, "description": "Process id returned by terminal(background=true)."},
		"timeout": {"type": "number", "minimum": 0.001, "maximum": 300, "description": "Wait timeout in seconds. Defaults to 30, maximum 300."}
	},
	"required": ["action"],
	"additionalProperties": false
}`

const (
	defaultWaitTimeout = 30 * time.Second
	maxWaitTimeout     = 300 * time.Second
)

// Options configures the process tool.
type Options struct {
	Processes   *Manager
	DefaultWait time.Duration
	MaxWait     time.Duration
}

// Tool implements tool.Tool for background process management.
type Tool struct {
	processes   *Manager
	defaultWait time.Duration
	maxWait     time.Duration
}

// New creates a process tool.
func New(options Options) (*Tool, error) {
	if options.Processes == nil {
		return nil, errors.New("process: manager is nil")
	}
	maxWait := options.MaxWait
	if maxWait <= 0 {
		maxWait = maxWaitTimeout
	}
	if maxWait > maxWaitTimeout {
		maxWait = maxWaitTimeout
	}
	defaultWait := options.DefaultWait
	if defaultWait <= 0 {
		defaultWait = defaultWaitTimeout
	}
	if defaultWait > maxWait {
		defaultWait = maxWait
	}
	return &Tool{processes: options.Processes, defaultWait: defaultWait, maxWait: maxWait}, nil
}

// Register adds the process tool to a registry.
func Register(registry *tool.Registry, options Options) error {
	instance, err := New(options)
	if err != nil {
		return err
	}
	return registry.Register(instance)
}

// Name implements tool.Tool.
func (*Tool) Name() string { return "process" }

// Description implements tool.Tool.
func (*Tool) Description() string {
	return "Inspect, wait for, read output from, or kill background processes started by terminal(background=true)."
}

// Schema implements tool.Tool.
func (*Tool) Schema() json.RawMessage { return json.RawMessage(schema) }

// Toolset implements tool.Tool.
func (*Tool) Toolset() string { return "core" }

// IsAvailable implements tool.Tool.
func (t *Tool) IsAvailable(context.Context) bool { return t.processes != nil }

type arguments struct {
	Action    string   `json:"action"`
	ProcessID string   `json:"process_id"`
	Timeout   *float64 `json:"timeout"`
}

type statusPayload struct {
	ProcessID  string `json:"process_id"`
	Command    string `json:"command"`
	PID        int    `json:"pid,omitempty"`
	Running    bool   `json:"running"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	StartedAt  int64  `json:"started_at"`
	DurationMS int64  `json:"duration_ms"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

type listPayload struct {
	Processes []statusPayload `json:"processes"`
}

type singlePayload struct {
	Process statusPayload `json:"process"`
}

type waitPayload struct {
	Process      statusPayload `json:"process"`
	WaitTimedOut bool          `json:"wait_timed_out,omitempty"`
}

// Execute implements tool.Tool for direct callers.
func (t *Tool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if ctx == nil {
		return tool.Result{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeInvalidArguments, "invalid process arguments")
	}
	return t.executeArguments(ctx, args)
}

func (t *Tool) executeArguments(ctx context.Context, args arguments) (tool.Result, error) {
	switch args.Action {
	case "list":
		statuses, err := t.processes.List(ctx)
		if err != nil {
			return tool.Result{}, mapManagerError(err)
		}
		payload := listPayload{Processes: make([]statusPayload, 0, len(statuses))}
		for _, status := range statuses {
			payload.Processes = append(payload.Processes, toPayload(status, false))
		}
		return marshalResult(payload)
	case "poll", "log", "wait", "kill":
		id := strings.TrimSpace(args.ProcessID)
		if id == "" {
			return tool.Result{}, tool.NewError(tool.CodeInvalidArguments, "process_id is required for "+args.Action)
		}
		switch args.Action {
		case "poll":
			status, err := t.processes.Poll(ctx, id)
			if err != nil {
				return tool.Result{}, mapManagerError(err)
			}
			return marshalResult(singlePayload{Process: toPayload(status, false)})
		case "log":
			status, err := t.processes.Log(ctx, id)
			if err != nil {
				return tool.Result{}, mapManagerError(err)
			}
			return marshalResult(singlePayload{Process: toPayload(status, true)})
		case "wait":
			return t.wait(ctx, id, args.Timeout)
		case "kill":
			status, err := t.processes.Kill(ctx, id)
			if err != nil {
				return tool.Result{}, mapManagerError(err)
			}
			return marshalResult(singlePayload{Process: toPayload(status, true)})
		}
	}
	return tool.Result{}, tool.Errorf(tool.CodeInvalidArguments, "unknown action %q", args.Action)
}

// PolicyDescriptor declares background-process management capability.
func (*Tool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "process.manage", ResourceKind: "process", Operation: "execute",
		}},
		SideEffect: true, Destructive: true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

// Prepare parses the action once and returns the process fact for policy
// evaluation plus an execution closure bound to the parsed arguments.
func (t *Tool) Prepare(ctx context.Context, call tool.Call, scope policy.ExecutionScope) (tool.Preparation, error) {
	if ctx == nil {
		return tool.Preparation{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Preparation{}, tool.Errorf(tool.CodeInvalidArguments, "invalid process arguments")
	}
	resources := policy.Resources{Process: &policy.ProcessRef{
		ProcessID: strings.TrimSpace(args.ProcessID), Action: strings.TrimSpace(args.Action),
		SessionID: strings.TrimSpace(scope.SessionID),
	}}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executeArguments(runCtx, args)
	}), nil
}

func (t *Tool) wait(ctx context.Context, id string, rawTimeout *float64) (tool.Result, error) {
	timeout, err := t.waitTimeout(rawTimeout)
	if err != nil {
		return tool.Result{}, err
	}
	waitContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	status, waitErr := t.processes.Wait(waitContext, id)
	if waitErr != nil {
		if ctx.Err() != nil {
			return tool.Result{}, ctx.Err()
		}
		if errors.Is(waitErr, context.DeadlineExceeded) {
			status, pollErr := t.processes.Poll(ctx, id)
			if pollErr != nil {
				return tool.Result{}, mapManagerError(pollErr)
			}
			return marshalResult(waitPayload{
				Process:      toPayload(status, false),
				WaitTimedOut: true,
			})
		}
		return tool.Result{}, mapManagerError(waitErr)
	}
	return marshalResult(waitPayload{Process: toPayload(status, true)})
}

func (t *Tool) waitTimeout(raw *float64) (time.Duration, error) {
	if raw == nil {
		return t.defaultWait, nil
	}
	seconds := *raw
	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, tool.NewError(tool.CodeInvalidArguments, "timeout must be a positive number of seconds")
	}
	if seconds > t.maxWait.Seconds() {
		return 0, tool.Errorf(tool.CodeInvalidArguments, "timeout exceeds the maximum of %.0f seconds", t.maxWait.Seconds())
	}
	timeout := time.Duration(seconds * float64(time.Second))
	if timeout <= 0 {
		return 0, tool.NewError(tool.CodeInvalidArguments, "timeout is too small")
	}
	return timeout, nil
}

func toPayload(status Status, includeOutput bool) statusPayload {
	payload := statusPayload{
		ProcessID:  status.ID,
		Command:    status.Command,
		PID:        status.PID,
		Running:    status.Running,
		StartedAt:  status.StartedAt.Unix(),
		DurationMS: status.Duration.Milliseconds(),
	}
	if !status.Running {
		exitCode := status.ExitCode
		payload.ExitCode = &exitCode
	}
	if includeOutput {
		payload.Stdout = status.Stdout
		payload.Stderr = status.Stderr
		payload.Truncated = status.Truncated
	}
	return payload
}

func marshalResult(value any) (tool.Result, error) {
	payload, err := model.MarshalStable(value)
	if err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeToolError, "encode process result")
	}
	return tool.Result{Content: string(payload)}, nil
}

func mapManagerError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, ErrNotFound):
		return tool.NewError("PROCESS_NOT_FOUND", "no process with that id")
	case errors.Is(err, ErrLimit):
		return tool.NewError("PROCESS_LIMIT", "too many background processes")
	default:
		return tool.Errorf(tool.CodeToolError, "process: %v", err)
	}
}
