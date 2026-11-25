package model

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

func messageIDs(messages []Message) []string {
	ids := make([]string, len(messages))
	for i, message := range messages {
		ids[i] = message.ToolCallID
	}
	return ids
}

func TestRepairKeepsValidSequence(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", nil)
	input := []Message{
		SystemMessage("rules"),
		UserMessage("run"),
		{ID: "assistant", Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		toolResultMessage("call-1", "terminal", "ok"),
		AssistantMessage("done"),
	}

	repaired, issues := Repair(input)
	if len(issues) != 0 {
		t.Fatalf("issues = %#v, want none", issues)
	}
	if !reflect.DeepEqual(repaired, input) {
		t.Fatalf("repaired sequence changed:\n got: %#v\nwant: %#v", repaired, input)
	}
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v", err)
	}
}

func TestRepairMissingToolResultAndUserAfterBlock(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", nil)
	input := []Message{
		UserMessage("run"),
		{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		UserMessage("next"),
	}

	repaired, issues := Repair(input)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v\n%#v", err, repaired)
	}
	if len(repaired) != 5 {
		t.Fatalf("len(repaired) = %d, want 5: %#v", len(repaired), repaired)
	}
	if repaired[2].Role != RoleTool || repaired[2].ToolCallID != "call-1" || repaired[2].Text() != "tool result missing" {
		t.Fatalf("synthetic tool result = %#v", repaired[2])
	}
	if repaired[3].Role != RoleAssistant || repaired[3].Text() != "Tool execution completed." {
		t.Fatalf("synthetic assistant = %#v", repaired[3])
	}
	if repaired[4].Role != RoleUser || repaired[4].Text() != "next" {
		t.Fatalf("user message lost = %#v", repaired[4])
	}
	joined := issuesText(issues)
	if !strings.Contains(joined, "inserted missing tool result") || !strings.Contains(joined, "inserted assistant message") {
		t.Fatalf("issues = %s", joined)
	}
}

func TestRepairOrphanToolDropped(t *testing.T) {
	input := []Message{
		UserMessage("hi"),
		toolResultMessage("call-1", "terminal", "ok"),
		AssistantMessage("done"),
	}
	repaired, issues := Repair(input)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v", err)
	}
	if len(repaired) != 2 || repaired[0].Role != RoleUser || repaired[1].Role != RoleAssistant {
		t.Fatalf("repaired = %#v", repaired)
	}
	if !strings.Contains(issuesText(issues), "orphan tool result") {
		t.Fatalf("issues = %#v", issues)
	}
}

func TestRepairReordersToolResults(t *testing.T) {
	call1 := mustCall(t, "call-1", "terminal", nil)
	call2 := mustCall(t, "call-2", "read_file", nil)
	input := []Message{
		UserMessage("run"),
		{Role: RoleAssistant, ToolCalls: []ToolCall{call1, call2}},
		toolResultMessage("call-2", "read_file", "second"),
		toolResultMessage("call-1", "terminal", "first"),
		AssistantMessage("done"),
	}

	repaired, _ := Repair(input)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v", err)
	}
	ids := messageIDs(repaired)
	if len(ids) != 5 || ids[2] != "call-1" || ids[3] != "call-2" {
		t.Fatalf("tool result order = %#v", ids)
	}
}

func TestRepairDropsExtraAndDuplicateToolResults(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", nil)
	input := []Message{
		UserMessage("run"),
		{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		toolResultMessage("call-1", "terminal", "first"),
		toolResultMessage("call-1", "terminal", "duplicate"),
		toolResultMessage("call-9", "other", "unknown"),
		AssistantMessage("done"),
	}

	repaired, issues := Repair(input)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v", err)
	}
	if len(repaired) != 4 {
		t.Fatalf("len(repaired) = %d, want 4: %#v", len(repaired), repaired)
	}
	joined := issuesText(issues)
	if !strings.Contains(joined, "duplicate tool result") || !strings.Contains(joined, "unknown call") {
		t.Fatalf("issues = %s", joined)
	}
}

func TestRepairMergesConsecutiveMessages(t *testing.T) {
	users := []Message{UserMessage("one"), UserMessage("two")}
	repaired, issues := Repair(users)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("user repair invalid: %v", err)
	}
	if len(repaired) != 1 || repaired[0].Text() != "one\ntwo" {
		t.Fatalf("user repair = %#v", repaired)
	}
	if !strings.Contains(issuesText(issues), "merged consecutive user") {
		t.Fatalf("user issues = %#v", issues)
	}

	assistants := []Message{AssistantMessage("one"), AssistantMessage("two")}
	repaired, issues = Repair(assistants)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("assistant repair invalid: %v", err)
	}
	if len(repaired) != 1 || repaired[0].Text() != "one\ntwo" {
		t.Fatalf("assistant repair = %#v", repaired)
	}
	if !strings.Contains(issuesText(issues), "merged consecutive assistant") {
		t.Fatalf("assistant issues = %#v", issues)
	}
}

func TestRepairDropsLateSystemAndInvalidMessages(t *testing.T) {
	input := []Message{
		UserMessage("hi"),
		SystemMessage("late"),
		{Role: "developer", Content: []ContentPart{TextPart("bad")}},
		{Role: RoleUser},
		{Role: RoleAssistant},
		AssistantMessage("done"),
	}
	repaired, issues := Repair(input)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v", err)
	}
	if len(repaired) != 2 || repaired[0].Role != RoleUser || repaired[1].Role != RoleAssistant {
		t.Fatalf("repaired = %#v", repaired)
	}
	joined := issuesText(issues)
	for _, want := range []string{"system message after conversation start", "invalid role", "no content", "empty assistant"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("issues missing %q:\n%s", want, joined)
		}
	}
}

func TestRepairCorrectsToolName(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", nil)
	input := []Message{
		UserMessage("run"),
		{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		toolResultMessage("call-1", "other", "ok"),
		AssistantMessage("done"),
	}
	repaired, issues := Repair(input)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v", err)
	}
	if repaired[2].ToolName != "terminal" {
		t.Fatalf("tool name = %q, want terminal", repaired[2].ToolName)
	}
	if !strings.Contains(issuesText(issues), "corrected tool result name") {
		t.Fatalf("issues = %#v", issues)
	}
}

func TestRepairAssistantCallsAtEnd(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", nil)
	input := []Message{
		UserMessage("run"),
		{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
	}
	repaired, issues := Repair(input)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v", err)
	}
	if len(repaired) != 3 || repaired[2].Role != RoleTool || repaired[2].ToolCallID != "call-1" {
		t.Fatalf("repaired = %#v", repaired)
	}
	if !strings.Contains(issuesText(issues), "inserted missing tool result") {
		t.Fatalf("issues = %#v", issues)
	}
}

func TestRepairDuplicateCallIDs(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", nil)
	input := []Message{
		UserMessage("run"),
		{Role: RoleAssistant, ToolCalls: []ToolCall{call, call}},
	}
	repaired, issues := Repair(input)
	if err := ValidateSequence(repaired); err != nil {
		t.Fatalf("repaired sequence invalid: %v", err)
	}
	if len(repaired) != 3 || len(repaired[1].ToolCalls) != 1 {
		t.Fatalf("repaired = %#v", repaired)
	}
	if !strings.Contains(issuesText(issues), "duplicate tool call id") {
		t.Fatalf("issues = %#v", issues)
	}
}

func TestRepairDoesNotMutateInput(t *testing.T) {
	call := mustCall(t, "call-1", "terminal", nil)
	input := []Message{
		SystemMessage("rules"),
		UserMessage("run"),
		{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		toolResultMessage("call-1", "terminal", "ok"),
		UserMessage("next"),
	}
	before, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = Repair(input)
	after, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("Repair mutated input:\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestRepairAlwaysProducesValidSequence(t *testing.T) {
	call1 := mustCall(t, "call-1", "terminal", nil)
	call2 := mustCall(t, "call-2", "read_file", nil)
	cases := map[string][]Message{
		"empty": nil,
		"missing result": {
			UserMessage("run"),
			{Role: RoleAssistant, ToolCalls: []ToolCall{call1}},
		},
		"missing result before user": {
			UserMessage("run"),
			{Role: RoleAssistant, ToolCalls: []ToolCall{call1, call2}},
			toolResultMessage("call-1", "terminal", "ok"),
			UserMessage("next"),
		},
		"orphan tool": {
			toolResultMessage("call-1", "terminal", "ok"),
			UserMessage("hi"),
			AssistantMessage("hello"),
		},
		"late system and empty": {
			UserMessage("hi"),
			SystemMessage("late"),
			{Role: RoleUser},
			AssistantMessage("hello"),
		},
		"tool block then users": {
			UserMessage("run"),
			{Role: RoleAssistant, ToolCalls: []ToolCall{call1}},
			toolResultMessage("call-1", "terminal", "ok"),
			UserMessage("one"),
			UserMessage("two"),
		},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			repaired, issues := Repair(input)
			if err := ValidateSequence(repaired); err != nil {
				t.Fatalf("repaired sequence invalid: %v\nissues: %#v\nmessages: %#v", err, issues, repaired)
			}
		})
	}
}

func TestRepairRandomSequencesAlwaysValidate(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	for iteration := 0; iteration < 2000; iteration++ {
		input := make([]Message, rng.Intn(9))
		for i := range input {
			input[i] = randomMessage(rng, i)
		}
		repaired, issues := Repair(input)
		if err := ValidateSequence(repaired); err != nil {
			t.Fatalf("iteration %d: repaired invalid: %v\ninput: %#v\nrepaired: %#v\nissues: %#v",
				iteration, err, input, repaired, issues)
		}
		again, againIssues := Repair(repaired)
		if len(againIssues) != 0 {
			t.Fatalf("iteration %d: repair is not idempotent: %#v\ninput: %#v\nrepaired: %#v",
				iteration, againIssues, input, repaired)
		}
		if !reflect.DeepEqual(again, repaired) {
			t.Fatalf("iteration %d: second repair changed output:\nfirst:  %#v\nsecond: %#v",
				iteration, repaired, again)
		}
	}
}

func randomMessage(rng *rand.Rand, index int) Message {
	switch rng.Intn(10) {
	case 0:
		return SystemMessage(fmt.Sprintf("system-%d", index))
	case 1, 2:
		return UserMessage(fmt.Sprintf("user-%d", index))
	case 3, 4:
		return AssistantMessage(fmt.Sprintf("assistant-%d", index))
	case 5, 6:
		callID := fmt.Sprintf("call-%d", rng.Intn(3))
		name := []string{"terminal", "read_file", "todo"}[rng.Intn(3)]
		call, err := NewToolCall(callID, name, map[string]any{"i": index})
		if err != nil {
			return Message{}
		}
		return Message{Role: RoleAssistant, ToolCalls: []ToolCall{call}}
	case 7:
		return Message{}
	case 8:
		return Message{Role: RoleTool}
	default:
		callID := fmt.Sprintf("call-%d", rng.Intn(3))
		name := []string{"terminal", "read_file", "wrong"}[rng.Intn(3)]
		return ToolMessage(ToolResult{CallID: callID, Name: name, Content: fmt.Sprintf("result-%d", index)})
	}
}

func issuesText(issues []RepairIssue) string {
	var builder strings.Builder
	for _, issue := range issues {
		builder.WriteString(issue.Reason)
		builder.WriteByte('\n')
	}
	return builder.String()
}
