package ctxmgr

import (
	"strings"
	"testing"

	"shelton/internal/model"
)

func conversation(roles ...model.Role) []model.Message {
	messages := make([]model.Message, len(roles))
	for i, role := range roles {
		switch role {
		case model.RoleUser:
			messages[i] = model.UserMessage("user message")
		case model.RoleAssistant:
			messages[i] = model.AssistantMessage("assistant reply")
		default:
			panic("unsupported test role")
		}
	}
	return messages
}

func TestShouldCompact(t *testing.T) {
	tests := []struct {
		name      string
		estimated int
		window    int
		maxOutput int
		preflight float64
		want      bool
	}{
		{name: "below thresholds", estimated: 100, window: 1000, maxOutput: 100, preflight: 0.5, want: false},
		{name: "preflight threshold", estimated: 501, window: 1000, maxOutput: 100, preflight: 0.5, want: true},
		{name: "next request threshold", estimated: 700, window: 1000, maxOutput: 101, preflight: 0.9, want: true},
		{name: "default preflight", estimated: 501, window: 1000, maxOutput: 1, preflight: 0, want: true},
		{name: "zero window", estimated: 1, window: 0, maxOutput: 1, preflight: 0.5, want: false},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := ShouldCompact(test.estimated, test.window, test.maxOutput, test.preflight); got != test.want {
				t.Fatalf("ShouldCompact() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestPlanCompactionProtectsTail(t *testing.T) {
	messages := conversation(
		model.RoleUser, model.RoleAssistant,
		model.RoleUser, model.RoleAssistant,
		model.RoleUser, model.RoleAssistant,
	)
	plan, err := PlanCompaction(messages, 2)
	if err != nil {
		t.Fatalf("PlanCompaction() error = %v", err)
	}
	if len(plan.Middle) != 4 || len(plan.Tail) != 2 {
		t.Fatalf("plan sizes = middle %d tail %d, want 4/2", len(plan.Middle), len(plan.Tail))
	}
	if plan.Tail[0].Role != model.RoleUser {
		t.Fatalf("tail starts with %q", plan.Tail[0].Role)
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestPlanCompactionDoesNotSplitToolGroup(t *testing.T) {
	call, err := model.NewToolCall("call-1", "read_file", map[string]string{"path": "a.txt"})
	if err != nil {
		t.Fatalf("NewToolCall: %v", err)
	}
	messages := []model.Message{
		model.UserMessage("first"),
		model.AssistantMessage("first reply"),
		model.UserMessage("second"),
		{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{call}},
		model.ToolResult{CallID: "call-1", Name: "read_file", Content: "file"}.Message(),
		model.AssistantMessage("second reply"),
		model.UserMessage("third"),
		model.AssistantMessage("third reply"),
	}
	// The requested boundary lands on the tool result; it must move back to
	// the preceding user turn instead of splitting the pair.
	plan, err := PlanCompaction(messages, 3)
	if err != nil {
		t.Fatalf("PlanCompaction() error = %v", err)
	}
	if len(plan.Middle) != 2 || len(plan.Tail) != 6 {
		t.Fatalf("plan sizes = middle %d tail %d, want 2/6", len(plan.Middle), len(plan.Tail))
	}
	if plan.Tail[0].Role != model.RoleUser || plan.Tail[0].Text() != "second" {
		t.Fatalf("tail starts with %+v", plan.Tail[0])
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestPlanCompactionNoBoundary(t *testing.T) {
	call, err := model.NewToolCall("call-1", "read_file", map[string]string{"path": "a.txt"})
	if err != nil {
		t.Fatalf("NewToolCall: %v", err)
	}
	messages := []model.Message{
		model.UserMessage("one long turn"),
		{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{call}},
		model.ToolResult{CallID: "call-1", Name: "read_file", Content: "file"}.Message(),
		model.AssistantMessage("reply"),
		model.UserMessage("follow-up"),
		model.AssistantMessage("follow-up reply"),
	}
	plan, err := PlanCompaction(messages, 5)
	if err != nil {
		t.Fatalf("PlanCompaction() error = %v", err)
	}
	if !plan.Empty() {
		t.Fatalf("plan = %+v, want empty", plan)
	}
}

func TestPlanCompactionValidation(t *testing.T) {
	if _, err := PlanCompaction([]model.Message{model.UserMessage("x")}, 0); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("zero protect = %v, want invalid input", err)
	}
	if _, err := PlanCompaction([]model.Message{model.UserMessage("x")}, 5); err != nil {
		t.Fatalf("short history error = %v", err)
	}
	// A malformed history is rejected before any segment is created.
	bad := []model.Message{model.UserMessage("first"), model.UserMessage("second")}
	if _, err := PlanCompaction(bad, 1); !model.IsCode(err, model.CodeInvalidSequence) {
		t.Fatalf("bad history = %v, want invalid sequence", err)
	}
}

func TestEstimateIncludesToolCalls(t *testing.T) {
	call, err := model.NewToolCall("call-1", "terminal", map[string]string{"command": strings.Repeat("x", 400)})
	if err != nil {
		t.Fatalf("NewToolCall: %v", err)
	}
	message := model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{call}}
	if got := EstimateMessage(message); got < 100 {
		t.Fatalf("EstimateMessage() = %d, want tool arguments counted", got)
	}
	total := EstimateMessages([]model.Message{model.UserMessage("hello"), message})
	if total <= EstimateMessage(message) {
		t.Fatalf("EstimateMessages() = %d, want both messages", total)
	}
}
