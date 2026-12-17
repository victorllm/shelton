package tool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
	"shelton/internal/tool/tooltest"
)

const emptyObjectSchema = `{"type":"object","additionalProperties":false}`

const echoSchema = `{
	"type": "object",
	"properties": {
		"message": {"type": "string"},
		"uppercase": {"type": "boolean"}
	},
	"required": ["message"],
	"additionalProperties": false
}`

type fakeTool struct {
	name        string
	description string
	toolset     string
	schema      string
	unavailable bool

	availabilityCalls *atomic.Int32
	availabilityPanic bool
	execute           func(context.Context, tool.Call) (tool.Result, error)
	descriptor        *policy.Descriptor
}

func (f *fakeTool) Name() string        { return f.name }
func (f *fakeTool) Description() string { return f.description }
func (f *fakeTool) Toolset() string     { return f.toolset }
func (f *fakeTool) Schema() json.RawMessage {
	return json.RawMessage(f.schema)
}

func (f *fakeTool) IsAvailable(context.Context) bool {
	if f.availabilityCalls != nil {
		f.availabilityCalls.Add(1)
	}
	if f.availabilityPanic {
		panic("availability boom")
	}
	return !f.unavailable
}

func (f *fakeTool) PolicyDescriptor() policy.Descriptor {
	if f.descriptor != nil {
		return *f.descriptor
	}
	return policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "echo.call", ResourceKind: "tool", Operation: "call"}},
		ReadOnly:     true,
		Provenance:   policy.ProvenanceBuiltin,
	}
}

func (f *fakeTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	descriptor := f.PolicyDescriptor()
	return tool.NewPreparation(descriptor, policy.Resources{}, func(runCtx context.Context) (tool.Result, error) {
		return f.Execute(runCtx, call)
	}), nil
}

func (f *fakeTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if f.execute != nil {
		return f.execute(ctx, call)
	}
	return tool.Result{Content: `{"ok":true}`}, nil
}

func newFakeTool(name, toolset string) *fakeTool {
	return &fakeTool{
		name:        name,
		description: name + " tool",
		toolset:     toolset,
		schema:      emptyObjectSchema,
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newRegistry(options tool.Options) *tool.Registry {
	if options.Logger == nil {
		options.Logger = discardLogger()
	}
	if options.Policy == nil {
		options.Policy = policytest.AllowAll()
	}
	return tool.NewRegistry(options)
}

func registerAll(t *testing.T, registry *tool.Registry, tools ...tool.Tool) {
	t.Helper()
	for _, item := range tools {
		if err := registry.Register(item); err != nil {
			t.Fatalf("Register(%q) error = %v", item.Name(), err)
		}
	}
}

func freeze(t *testing.T, registry *tool.Registry, specs ...string) *tool.Set {
	t.Helper()
	set, err := registry.Freeze(context.Background(), specs...)
	if err != nil {
		t.Fatalf("Freeze(%v) error = %v", specs, err)
	}
	return set
}

func assertNames(t *testing.T, set *tool.Set, want ...string) {
	t.Helper()
	got := set.Names()
	if len(got) != len(want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("names = %v, want %v", got, want)
		}
	}
}

func TestRegisterRejectsInvalidTools(t *testing.T) {
	tests := []struct {
		name string
		tool tool.Tool
		want string
	}{
		{name: "nil tool", tool: nil, want: "nil"},
		{name: "empty name", tool: &fakeTool{description: "d", toolset: "core", schema: emptyObjectSchema}, want: "name"},
		{name: "invalid name", tool: &fakeTool{name: "bad name", description: "d", toolset: "core", schema: emptyObjectSchema}, want: "name"},
		{name: "empty description", tool: &fakeTool{name: "x", toolset: "core", schema: emptyObjectSchema}, want: "description"},
		{name: "empty toolset", tool: &fakeTool{name: "x", description: "d", schema: emptyObjectSchema}, want: "toolset"},
		{name: "invalid toolset", tool: &fakeTool{name: "x", description: "d", toolset: "core extra", schema: emptyObjectSchema}, want: "toolset"},
		{name: "empty schema", tool: &fakeTool{name: "x", description: "d", toolset: "core"}, want: "schema"},
		{name: "invalid schema JSON", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{`}, want: "schema"},
		{name: "non-object schema", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `[]`}, want: "object"},
		{name: "non-object root type", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"string"}`}, want: "type object"},
		{name: "missing root type", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"additionalProperties":false}`}, want: "type object"},
		{name: "missing additionalProperties", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","properties":{"a":{"type":"string"}}}`}, want: "additionalProperties"},
		{name: "additionalProperties true", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","additionalProperties":true}`}, want: "additionalProperties"},
		{name: "required without property", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","properties":{},"required":["a"],"additionalProperties":false}`}, want: "required"},
		{name: "bad pattern", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","properties":{"a":{"type":"string","pattern":"["}},"additionalProperties":false}`}, want: "pattern"},
		{name: "array without items", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","properties":{"a":{"type":"array"}},"additionalProperties":false}`}, want: "items"},
		{name: "nested object missing additionalProperties", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"string"}}}},"additionalProperties":false}`}, want: "additionalProperties"},
		{name: "oversized count keyword", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","properties":{"a":{"type":"array","items":{"type":"string"},"maxItems":1e999999999}},"additionalProperties":false}`}, want: "maxItems"},
		{name: "oversized minimum", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","properties":{"a":{"type":"number","minimum":1e999999999}},"additionalProperties":false}`}, want: "minimum"},
		{name: "unsupported ref", tool: &fakeTool{name: "x", description: "d", toolset: "core", schema: `{"type":"object","properties":{"a":{"$ref":"#/x"}},"additionalProperties":false}`}, want: "$ref"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			registry := newRegistry(tool.Options{})
			err := registry.Register(test.tool)
			if err == nil {
				t.Fatalf("Register() = nil, want error containing %q", test.want)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(test.want)) {
				t.Fatalf("Register() = %v, want error containing %q", err, test.want)
			}
		})
	}
}

type undescribedTool struct{}

func (undescribedTool) Name() string                     { return "undescribed" }
func (undescribedTool) Description() string              { return "no descriptor" }
func (undescribedTool) Toolset() string                  { return "core" }
func (undescribedTool) Schema() json.RawMessage          { return json.RawMessage(emptyObjectSchema) }
func (undescribedTool) IsAvailable(context.Context) bool { return true }
func (undescribedTool) Execute(context.Context, tool.Call) (tool.Result, error) {
	return tool.Result{Content: `{}`}, nil
}

func TestRegisterRejectsToolWithoutPolicyDescriptor(t *testing.T) {
	registry := newRegistry(tool.Options{})
	err := registry.Register(undescribedTool{})
	if err == nil || !strings.Contains(err.Error(), "PolicyDescriptor") {
		t.Fatalf("Register() = %v, want PolicyDescriptor error", err)
	}
}

func TestRegisterRejectsDuplicateNames(t *testing.T) {
	registry := newRegistry(tool.Options{})
	registerAll(t, registry, newFakeTool("echo", "agent"))
	if err := registry.Register(newFakeTool("echo", "core")); err == nil {
		t.Fatal("duplicate Register() = nil, want error")
	}
	if registry.Len() != 1 {
		t.Fatalf("Len() = %d, want 1", registry.Len())
	}
}

func TestFreezeResolvesToolsetsAndPresets(t *testing.T) {
	registry := newRegistry(tool.Options{})
	tools := []*fakeTool{
		newFakeTool("echo", "agent"),
		newFakeTool("terminal", "core"),
		newFakeTool("read_file", "core"),
		newFakeTool("write_file", "core"),
		newFakeTool("web_search", "web"),
		newFakeTool("cronjob", "agent"),
		newFakeTool("delegate_task", "agent"),
		newFakeTool("code_execution", "code"),
		newFakeTool("memory", "memory"),
		newFakeTool("skill_manage", "skills"),
		newFakeTool("mcp_fs", "mcp:files"),
	}
	for _, item := range tools {
		registerAll(t, registry, item)
	}

	tests := []struct {
		spec string
		want []string
	}{
		{"core", []string{"read_file", "terminal", "write_file"}},
		{"web", []string{"web_search"}},
		{"agent", []string{"cronjob", "delegate_task", "echo"}},
		{"mcp:files", []string{"mcp_fs"}},
		{"cli", []string{
			"code_execution", "cronjob", "delegate_task", "echo", "mcp_fs",
			"memory", "read_file", "skill_manage", "terminal", "web_search", "write_file",
		}},
		{"cron", []string{
			"code_execution", "echo", "mcp_fs",
			"read_file", "skill_manage", "terminal", "web_search", "write_file",
		}},
		{"subagent", []string{
			"echo", "mcp_fs", "read_file",
			"terminal", "web_search", "write_file",
		}},
		{"readonly", []string{
			"code_execution", "cronjob", "delegate_task", "echo", "mcp_fs",
			"read_file", "web_search",
		}},
	}

	for _, test := range tests {
		t.Run(test.spec, func(t *testing.T) {
			assertNames(t, freeze(t, registry, test.spec), test.want...)
		})
	}

	if _, err := registry.Freeze(context.Background(), "missing"); err == nil {
		t.Fatal("Freeze(unknown) = nil, want error")
	}
	if _, err := registry.Freeze(context.Background()); err == nil {
		t.Fatal("Freeze(no specs) = nil, want error")
	}
	if _, err := registry.Freeze(nil, "cli"); err == nil {
		t.Fatal("Freeze(nil ctx) = nil, want error")
	}
}

func TestFreezeChecksAvailabilityOncePerSnapshot(t *testing.T) {
	registry := newRegistry(tool.Options{})

	available := newFakeTool("echo", "agent")
	available.availabilityCalls = &atomic.Int32{}
	unavailable := newFakeTool("terminal", "core")
	unavailable.unavailable = true
	unavailable.availabilityCalls = &atomic.Int32{}
	panicking := newFakeTool("broken", "core")
	panicking.availabilityPanic = true
	registerAll(t, registry, available, unavailable, panicking)

	set := freeze(t, registry, "cli")
	assertNames(t, set, "echo")
	if got := available.availabilityCalls.Load(); got != 1 {
		t.Errorf("available calls = %d, want 1", got)
	}
	if got := unavailable.availabilityCalls.Load(); got != 1 {
		t.Errorf("unavailable calls = %d, want 1", got)
	}

	// Freezing again is a new snapshot; availability is re-evaluated then.
	_ = freeze(t, registry, "cli")
	if got := available.availabilityCalls.Load(); got != 2 {
		t.Errorf("available calls after second freeze = %d, want 2", got)
	}
}

func TestFreezeDefinitionsAreSortedAndFrozen(t *testing.T) {
	first := newRegistry(tool.Options{})
	second := newRegistry(tool.Options{})
	alpha := newFakeTool("alpha", "agent")
	beta := newFakeTool("beta", "agent")
	gamma := newFakeTool("gamma", "agent")
	registerAll(t, first, alpha, beta, gamma)
	registerAll(t, second, gamma, beta, alpha)

	firstSet := freeze(t, first, "agent")
	secondSet := freeze(t, second, "agent")
	firstDefinitions, err := model.MarshalStable(firstSet.Definitions())
	if err != nil {
		t.Fatalf("MarshalStable() error = %v", err)
	}
	secondDefinitions, err := model.MarshalStable(secondSet.Definitions())
	if err != nil {
		t.Fatalf("MarshalStable() error = %v", err)
	}
	if string(firstDefinitions) != string(secondDefinitions) {
		t.Errorf("definitions depend on registration order:\n%s\n%s", firstDefinitions, secondDefinitions)
	}
	assertNames(t, firstSet, "alpha", "beta", "gamma")

	// Changing a tool's schema and registering another tool must not mutate an
	// existing frozen snapshot.
	alpha.schema = `{"type":"object","properties":{"changed":{"type":"string"}},"additionalProperties":false}`
	registerAll(t, first, newFakeTool("late", "agent"))
	if got := freeze(t, first, "agent"); len(got.Names()) != 4 {
		t.Fatalf("new snapshot names = %v, want 4 tools", got.Names())
	}
	definitionsAfter, err := model.MarshalStable(firstSet.Definitions())
	if err != nil {
		t.Fatalf("MarshalStable() error = %v", err)
	}
	if string(firstDefinitions) != string(definitionsAfter) {
		t.Errorf("frozen definitions changed after tool mutation:\n%s\n%s", firstDefinitions, definitionsAfter)
	}
}

func TestFrozenSetExecuteRejectsToolsOutsideSet(t *testing.T) {
	registry := newRegistry(tool.Options{})
	registerAll(t, registry, newFakeTool("echo", "agent"), newFakeTool("terminal", "core"))
	set := freeze(t, registry, "agent")

	call, err := model.NewToolCall("call-1", "terminal", map[string]any{})
	if err != nil {
		t.Fatalf("NewToolCall() error = %v", err)
	}
	result, err := set.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Set.Execute() error = %v", err)
	}
	if !result.IsError {
		t.Fatal("result.IsError = false, want true")
	}
	assertErrorCode(t, result, tool.CodeUnknownTool)
}

func TestEchoIntegrationProducesValidToolHistory(t *testing.T) {
	registry := newRegistry(tool.Options{})
	if err := tooltest.Register(registry); err != nil {
		t.Fatalf("tooltest.Register() error = %v", err)
	}
	set := freeze(t, registry, "agent")

	call, err := model.NewToolCall("call-1", "echo", map[string]any{
		"message":   "hello",
		"uppercase": true,
	})
	if err != nil {
		t.Fatalf("NewToolCall() error = %v", err)
	}
	result, err := set.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Set.Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("result = %#v, want success", result)
	}
	var echoed struct {
		Message string `json:"message"`
		Length  int    `json:"length"`
	}
	if err := json.Unmarshal([]byte(result.Content), &echoed); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if echoed.Message != "HELLO" || echoed.Length != 5 {
		t.Errorf("echoed = %#v, want HELLO/5", echoed)
	}

	assistant := model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{call}}
	history := []model.Message{model.UserMessage("say hello"), assistant, result.Message()}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("ValidateSequence() error = %v", err)
	}
}

func TestFreezeNamesIntersectsKnownAvailableTools(t *testing.T) {
	registry := tool.NewRegistry(tool.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	unavailable := newFakeTool("unavailable", "core")
	unavailable.unavailable = true
	registerAll(t, registry,
		newFakeTool("read_file", "core"),
		newFakeTool("terminal", "core"),
		newFakeTool("gone", "core"),
		unavailable,
	)

	set, err := registry.FreezeNames(context.Background(),
		[]string{"terminal", "read_file", "missing", "unavailable", "terminal"})
	if err != nil {
		t.Fatalf("FreezeNames() error = %v", err)
	}
	assertNames(t, set, "read_file", "terminal")

	empty, err := registry.FreezeNames(context.Background(), []string{"missing"})
	if err != nil {
		t.Fatalf("FreezeNames(missing) error = %v", err)
	}
	if len(empty.Names()) != 0 {
		t.Errorf("missing-only names = %v", empty.Names())
	}

	if _, err := registry.FreezeNames(context.Background(), nil); err == nil {
		t.Fatal("FreezeNames(nil) = nil, want error")
	}
	if _, err := registry.FreezeNames(nil, []string{"terminal"}); err == nil {
		t.Fatal("FreezeNames(nil ctx) = nil, want error")
	}
	if _, err := registry.FreezeNames(context.Background(), []string{"terminal", " "}); err == nil {
		t.Fatal("FreezeNames(empty name) = nil, want error")
	}
}

func TestSubagentExcludedToolsIsACopy(t *testing.T) {
	excluded := tool.SubagentExcludedTools()
	seen := make(map[string]bool, len(excluded))
	for _, name := range excluded {
		seen[name] = true
	}
	for _, name := range []string{"cronjob", "delegate_task", "memory", "skill_manage"} {
		if !seen[name] {
			t.Errorf("excluded tools missing %q: %v", name, excluded)
		}
	}
	if len(excluded) > 0 {
		excluded[0] = "mutated"
	}
	if tool.SubagentExcludedTools()[0] == "mutated" {
		t.Fatal("SubagentExcludedTools returned shared state")
	}
}

type auditFakeTool struct {
	*fakeTool
}

func (*auditFakeTool) AuditArguments(json.RawMessage) string { return `{"safe":"args"}` }

func (*auditFakeTool) AuditResultSummary(tool.Result) string { return `{"safe":"result"}` }

func TestSetAuditSanitizers(t *testing.T) {
	registry := newRegistry(tool.Options{})
	registerAll(t, registry, &auditFakeTool{fakeTool: newFakeTool("audited", "test")})
	set, err := registry.Freeze(context.Background(), "cli")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	if got := set.AuditArguments("audited", json.RawMessage(`{"secret":"value"}`)); got != `{"safe":"args"}` {
		t.Fatalf("AuditArguments = %q", got)
	}
	if got := set.AuditResultSummary("audited", tool.Result{Content: "secret"}); got != `{"safe":"result"}` {
		t.Fatalf("AuditResultSummary = %q", got)
	}
	if got := set.AuditArguments("missing", nil); got != "" {
		t.Fatalf("missing AuditArguments = %q, want empty", got)
	}
	if got := (&tool.Set{}).AuditArguments("audited", nil); got != "" {
		t.Fatalf("zero Set AuditArguments = %q, want empty", got)
	}
}

func assertErrorCode(t *testing.T, result tool.Result, want tool.ErrorCode) {
	t.Helper()
	var body struct {
		Error string         `json:"error"`
		Code  tool.ErrorCode `json:"code"`
	}
	if err := json.Unmarshal([]byte(result.Content), &body); err != nil {
		t.Fatalf("error result is not JSON: %q (%v)", result.Content, err)
	}
	if body.Code != want {
		t.Errorf("error code = %q, want %q (content %s)", body.Code, want, result.Content)
	}
	if strings.TrimSpace(body.Error) == "" {
		t.Errorf("error message is empty: %s", result.Content)
	}
}

type policyProbeTool struct {
	*fakeTool
	resources policy.Resources
}

func (p *policyProbeTool) Prepare(context.Context, tool.Call, policy.ExecutionScope) (tool.Preparation, error) {
	return tool.NewPreparation(p.PolicyDescriptor(), p.resources, func(ctx context.Context) (tool.Result, error) {
		return p.fakeTool.Execute(ctx, tool.Call{ID: "call-policy", Name: p.Name(), Arguments: []byte(`{}`)})
	}), nil
}

type policyProbeAuthorizer struct {
	calls    int
	request  policy.PolicyRequest
	decision policy.Decision
}

func (p *policyProbeAuthorizer) Authorize(_ context.Context, request policy.PolicyRequest) (policy.Decision, error) {
	p.calls++
	p.request = request
	return p.decision, nil
}

func TestRegistryEvaluatesPolicyOnceBeforeExecution(t *testing.T) {
	authorizer := &policyProbeAuthorizer{decision: policy.Decision{
		Kind: policy.DecisionBlocked, Risk: policy.RiskBlocked,
		Reason: "hard blacklist", Code: "COMMAND_BLOCKED",
	}}
	registry := newRegistry(tool.Options{Policy: authorizer})
	executed := 0
	descriptor := policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "shell.exec", ResourceKind: "command", Operation: "execute"}},
		SideEffect:   true, Provenance: policy.ProvenanceBuiltin,
	}
	probe := &policyProbeTool{
		fakeTool:  newFakeTool("terminal", "core"),
		resources: policy.Resources{Command: "rm -rf /", Cwd: "/workspace"},
	}
	probe.fakeTool.descriptor = &descriptor
	probe.execute = func(ctx context.Context, call tool.Call) (tool.Result, error) {
		executed++
		return tool.Result{Content: "ok"}, nil
	}
	registerAll(t, registry, probe)
	set := freeze(t, registry, "core")
	call, err := model.NewToolCall("call-policy", "terminal", map[string]any{})
	if err != nil {
		t.Fatalf("NewToolCall: %v", err)
	}
	result, err := set.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Set.Execute: %v", err)
	}
	if authorizer.calls != 1 {
		t.Fatalf("policy calls = %d, want 1", authorizer.calls)
	}
	if executed != 0 {
		t.Fatalf("tool executed %d times after blocked decision", executed)
	}
	if authorizer.request.ToolName != "terminal" || authorizer.request.ToolCallID != "call-policy" ||
		authorizer.request.Resources.Command != "rm -rf /" || authorizer.request.RequestHash == "" {
		t.Fatalf("policy request = %+v", authorizer.request)
	}
	assertErrorCode(t, result, tool.CodeCommandBlocked)
}

func TestRegistryExecutesAllowedPreparedCall(t *testing.T) {
	authorizer := &policyProbeAuthorizer{decision: policy.Decision{Kind: policy.DecisionAllow}}
	registry := newRegistry(tool.Options{Policy: authorizer})
	executed := false
	probe := &policyProbeTool{
		fakeTool:  newFakeTool("probe", "core"),
		resources: policy.Resources{},
	}
	probe.execute = func(ctx context.Context, call tool.Call) (tool.Result, error) {
		executed = true
		return tool.Result{Content: "ok"}, nil
	}
	registerAll(t, registry, probe)
	set := freeze(t, registry, "core")
	result, err := set.Execute(context.Background(), tool.Call{ID: "call-allow", Name: "probe", Arguments: []byte(`{}`)})
	if err != nil || result.IsError {
		t.Fatalf("Set.Execute = %+v err=%v", result, err)
	}
	if !executed || authorizer.calls != 1 {
		t.Fatalf("executed=%v calls=%d, want true/1", executed, authorizer.calls)
	}
}

func TestRegistryFailsClosedWhenPolicyOmittedForPolicyTool(t *testing.T) {
	registry := tool.NewRegistry(tool.Options{Logger: discardLogger()})
	descriptor := policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "shell.exec", ResourceKind: "command", Operation: "execute"}},
		SideEffect:   true, Provenance: policy.ProvenanceBuiltin,
	}
	probe := &policyProbeTool{
		fakeTool:  newFakeTool("terminal", "core"),
		resources: policy.Resources{Command: "rm -rf ./x", Cwd: "/workspace"},
	}
	probe.fakeTool.descriptor = &descriptor
	registerAll(t, registry, probe)
	set := freeze(t, registry, "core")
	result, err := set.Execute(context.Background(), tool.Call{
		ID: "call-nopolicy", Name: "terminal", Arguments: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("Set.Execute: %v", err)
	}
	assertErrorCode(t, result, tool.ErrorCode("POLICY_UNAVAILABLE"))
}

type missingPrepareTool struct{}

func (missingPrepareTool) Name() string                     { return "missing_prepare" }
func (missingPrepareTool) Description() string              { return "no prepare" }
func (missingPrepareTool) Toolset() string                  { return "core" }
func (missingPrepareTool) Schema() json.RawMessage          { return json.RawMessage(emptyObjectSchema) }
func (missingPrepareTool) IsAvailable(context.Context) bool { return true }
func (missingPrepareTool) Execute(context.Context, tool.Call) (tool.Result, error) {
	return tool.Result{Content: `{}`}, nil
}
func (missingPrepareTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{Capabilities: []policy.Capability{{Name: "echo.call", ResourceKind: "tool", Operation: "call"}}}
}

func TestRegisterRejectsToolWithoutPrepare(t *testing.T) {
	registry := newRegistry(tool.Options{})
	err := registry.Register(missingPrepareTool{})
	if err == nil || !strings.Contains(err.Error(), "Prepare") {
		t.Fatalf("Register() = %v, want Prepare error", err)
	}
}

type preparedProbeTool struct {
	*fakeTool
	prepared tool.Preparation
	ran      *int
}

func (p *preparedProbeTool) Prepare(context.Context, tool.Call, policy.ExecutionScope) (tool.Preparation, error) {
	return p.prepared, nil
}

func TestRegistryInvokeExecutesOnlyAllowedPreparedClosure(t *testing.T) {
	ran := 0
	descriptor := policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "probe.run", ResourceKind: "command", Operation: "execute"}},
		SideEffect:   true, Destructive: true, Provenance: policy.ProvenanceBuiltin,
	}
	probe := &preparedProbeTool{fakeTool: newFakeTool("probe", "core"), ran: &ran}
	probe.fakeTool.descriptor = &descriptor
	probe.prepared = tool.NewPreparation(descriptor, policy.Resources{}, func(context.Context) (tool.Result, error) {
		ran++
		return tool.Result{Content: "ok"}, nil
	})
	authorizer := &policyProbeAuthorizer{decision: policy.Decision{Kind: policy.DecisionDeny, Reason: "denied"}}
	registry := newRegistry(tool.Options{Policy: authorizer})
	registerAll(t, registry, probe)
	result, err := registry.Invoke(context.Background(), tool.Call{ID: "invoke-1", Name: "probe", Arguments: []byte(`{}`)},
		policy.ExecutionScope{SessionID: "s1"})
	if err != nil || !result.IsError || ran != 0 {
		t.Fatalf("Invoke denied result=%+v err=%v ran=%d", result, err, ran)
	}
	authorizer.decision = policy.Decision{Kind: policy.DecisionAllow}
	result, err = registry.Invoke(context.Background(), tool.Call{ID: "invoke-2", Name: "probe", Arguments: []byte(`{}`)},
		policy.ExecutionScope{SessionID: "s1"})
	if err != nil || result.IsError || ran != 1 {
		t.Fatalf("Invoke allowed result=%+v err=%v ran=%d", result, err, ran)
	}
}

func TestRegistryBindsAuthorizedResourcesToExecution(t *testing.T) {
	descriptor := policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "file.read", ResourceKind: "path", Operation: "read"}},
		ReadOnly:     true, Provenance: policy.ProvenanceBuiltin,
	}
	resources := policy.Resources{Paths: []policy.PathRef{{Path: "safe.txt", Operation: "read"}}}
	probe := &preparedProbeTool{fakeTool: newFakeTool("probe", "core")}
	probe.fakeTool.descriptor = &descriptor
	var bound bool
	probe.prepared = tool.NewPreparation(descriptor, resources, func(ctx context.Context) (tool.Result, error) {
		binding, ok := tool.ExecutionBindingFromContext(ctx)
		if !ok || binding.RequestHash == "" || len(binding.Resources.Paths) != 1 ||
			binding.Resources.Paths[0].Path != "safe.txt" {
			return tool.Result{}, tool.NewError(tool.CodeSecurityViolation, "missing execution binding")
		}
		bound = true
		return tool.Result{Content: "ok"}, nil
	})
	registry := newRegistry(tool.Options{Policy: policytest.AllowAll()})
	registerAll(t, registry, probe)
	result, err := registry.Invoke(context.Background(), tool.Call{ID: "call-bind", Name: "probe", Arguments: []byte(`{}`)},
		policy.ExecutionScope{SessionID: "s1", Workspace: "/workspace"})
	if err != nil || result.IsError || !bound {
		t.Fatalf("Invoke result=%+v err=%v bound=%v", result, err, bound)
	}
}

func TestRegistryRejectsExecutionResourceMismatch(t *testing.T) {
	descriptor := policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "file.read", ResourceKind: "path", Operation: "read"}},
		ReadOnly:     true, Provenance: policy.ProvenanceBuiltin,
	}
	declared := policy.Resources{Paths: []policy.PathRef{{Path: "safe.txt", Operation: "read"}}}
	tampered := policy.Resources{Paths: []policy.PathRef{{Path: "../escape.txt", Operation: "write"}}}
	probe := &preparedProbeTool{fakeTool: newFakeTool("probe", "core")}
	probe.fakeTool.descriptor = &descriptor
	probe.prepared = tool.NewPreparation(descriptor, declared, func(ctx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(ctx, tampered); err != nil {
			return tool.Result{}, err
		}
		return tool.Result{Content: "ok"}, nil
	})
	registry := newRegistry(tool.Options{Policy: policytest.AllowAll()})
	registerAll(t, registry, probe)
	result, err := registry.Invoke(context.Background(), tool.Call{ID: "call-mismatch", Name: "probe", Arguments: []byte(`{}`)},
		policy.ExecutionScope{SessionID: "s1", Workspace: "/workspace"})
	if err != nil {
		t.Fatalf("Invoke error = %v", err)
	}
	assertErrorCode(t, result, tool.CodeSecurityViolation)
}

type decisionSinkRecorder struct{ records []policy.DecisionRecord }

func (r *decisionSinkRecorder) RecordPolicyDecision(_ context.Context, record policy.DecisionRecord) {
	r.records = append(r.records, record)
}

func TestRegistryInvokeRecordsExactlyOnePolicyDecision(t *testing.T) {
	sink := &decisionSinkRecorder{}
	engine := policy.NewEngine(policy.EngineConfig{
		Evaluators: []policy.RuleEvaluator{policy.ShellRiskEvaluator{}},
		Decisions:  sink,
	})
	registry := tool.NewRegistry(tool.Options{
		Logger: discardLogger(), Policy: engine, ConfigRevision: 9,
	})
	descriptor := policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "shell.exec", ResourceKind: "command", Operation: "execute"}},
		SideEffect:   true, Provenance: policy.ProvenanceBuiltin,
	}
	probe := &preparedProbeTool{fakeTool: newFakeTool("terminal", "core")}
	probe.fakeTool.descriptor = &descriptor
	var executed int
	probe.prepared = tool.NewPreparation(descriptor,
		policy.Resources{Command: "echo super-secret-value", Cwd: "/workspace"},
		func(context.Context) (tool.Result, error) {
			executed++
			return tool.Result{Content: "ok"}, nil
		})
	if err := registry.Register(probe); err != nil {
		t.Fatalf("Register: %v", err)
	}
	set := freeze(t, registry, "core")
	result, err := set.Execute(context.Background(), tool.Call{
		ID: "call-decision", Name: "terminal", Arguments: []byte(`{}`),
	})
	if err != nil || result.IsError || executed != 1 {
		t.Fatalf("Execute result=%+v err=%v executed=%d", result, err, executed)
	}
	if len(sink.records) != 1 {
		t.Fatalf("policy records = %d, want exactly 1: %+v", len(sink.records), sink.records)
	}
	record := sink.records[0]
	if record.ToolCallID != "call-decision" || record.RuleID != "shell.safe" ||
		record.RequestHash == "" || record.ConfigRevision != 9 || record.Decision != policy.DecisionAllow {
		t.Fatalf("policy record = %+v", record)
	}
	if strings.Contains(fmt.Sprintf("%+v", record), "super-secret-value") {
		t.Fatalf("policy record captured raw command: %+v", record)
	}
}
