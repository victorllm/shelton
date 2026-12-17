package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/policy"
)

var (
	toolNamePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	toolsetPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*(?::[a-z0-9][a-z0-9_-]*)?$`)
	componentName    = "tool.registry"
	operationExecute = "tool.execute"
)

// Options configures a Registry. Zero values select the package defaults.
type Options struct {
	// MaxArgumentBytes bounds one call's encoded JSON arguments.
	MaxArgumentBytes int
	// MaxResultRunes bounds tool output returned to the model inline. Larger
	// output is written to ArtifactsDir when configured.
	MaxResultRunes int
	// ArtifactsDir is the root for oversized tool output. Empty disables
	// artifact spilling and falls back to head/tail truncation.
	ArtifactsDir string
	Logger       *slog.Logger
	// Policy is the single authorization gate evaluated before each tool call.
	// Nil selects the default gate with no approval frontend (fail closed for
	// operations that require approval).
	Policy policy.Authorizer
	// Backend describes the execution isolation for policy evaluation.
	Backend policy.BackendCapabilities
	// Workspace is the trusted execution workspace attached to policy scopes.
	Workspace string
	// Headless marks stacks that have no interactive approval frontend.
	Headless bool
	// ConfigRevision is the immutable configuration snapshot revision.
	ConfigRevision uint64
}

func (o Options) withDefaults() Options {
	if o.MaxArgumentBytes <= 0 {
		o.MaxArgumentBytes = DefaultMaxArgumentBytes
	}
	if o.MaxResultRunes <= 0 {
		o.MaxResultRunes = DefaultMaxResultRunes
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Backend.Kind == "" {
		o.Backend = policy.HostBackend()
	}
	return o
}

// ToolDefinition is the provider-facing description of one frozen tool.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type registeredTool struct {
	tool        Tool
	name        string
	description string
	toolset     string
	schema      any
	schemaJSON  json.RawMessage
	descriptor  policy.Descriptor
}

type frozenTool struct {
	tool       Tool
	definition ToolDefinition
	toolset    string
	schema     any
	descriptor policy.Descriptor
}

// Registry owns explicitly registered tools. Schemas and descriptions are
// captured at registration so later mutation of a Tool cannot change a frozen
// snapshot.
type Registry struct {
	mu      sync.RWMutex
	tools   map[string]*registeredTool
	options Options
}

// NewRegistry creates an empty registry.
func NewRegistry(options Options) *Registry {
	return &Registry{
		tools:   make(map[string]*registeredTool),
		options: options.withDefaults(),
	}
}

// Register validates and adds a tool. Registration order never affects the
// definitions returned by a frozen Set.
func (r *Registry) Register(t Tool) (err error) {
	defer func() {
		if value := recover(); value != nil {
			_ = observability.Recover(value, r.options.Logger, componentName)
			err = fmt.Errorf("tool registration panicked")
		}
	}()

	if t == nil {
		return fmt.Errorf("tool is nil")
	}
	name := strings.TrimSpace(t.Name())
	if !toolNamePattern.MatchString(name) {
		return fmt.Errorf("tool name %q is invalid", name)
	}
	description := strings.TrimSpace(t.Description())
	if description == "" {
		return fmt.Errorf("tool %q has an empty description", name)
	}
	if utf8.RuneCountInString(description) > maxDescriptionRunes {
		return fmt.Errorf("tool %q description exceeds %d runes", name, maxDescriptionRunes)
	}
	toolset := strings.TrimSpace(t.Toolset())
	if !toolsetPattern.MatchString(toolset) {
		return fmt.Errorf("tool %q has invalid toolset %q", name, toolset)
	}
	schema, canonical, err := compileSchema(t.Schema())
	if err != nil {
		return fmt.Errorf("tool %q schema is invalid: %w", name, err)
	}
	descriptor, err := captureDescriptor(t)
	if err != nil {
		return fmt.Errorf("tool %q policy descriptor is invalid: %w", name, err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("tool %q is already registered", name)
	}
	r.tools[name] = &registeredTool{
		tool:        t,
		name:        name,
		description: description,
		toolset:     toolset,
		schema:      schema,
		schemaJSON:  canonical,
		descriptor:  descriptor,
	}
	return nil
}

func captureDescriptor(t Tool) (policy.Descriptor, error) {
	provider, ok := t.(PolicyDescriptorProvider)
	if !ok {
		return policy.Descriptor{}, fmt.Errorf("PolicyDescriptor() is not implemented")
	}
	descriptor := provider.PolicyDescriptor()
	if len(descriptor.Capabilities) == 0 {
		return policy.Descriptor{}, fmt.Errorf("no capabilities declared")
	}
	if descriptor.Provenance == "" {
		descriptor.Provenance = policy.ProvenanceBuiltin
	}
	seen := make(map[policy.Capability]bool, len(descriptor.Capabilities))
	capabilities := make([]policy.Capability, 0, len(descriptor.Capabilities))
	for _, capability := range descriptor.Capabilities {
		capability.Name = strings.TrimSpace(capability.Name)
		capability.ResourceKind = strings.TrimSpace(capability.ResourceKind)
		capability.Operation = strings.TrimSpace(capability.Operation)
		if capability.Name == "" || capability.ResourceKind == "" || capability.Operation == "" {
			return policy.Descriptor{}, fmt.Errorf("capability is incomplete")
		}
		if seen[capability] {
			continue
		}
		seen[capability] = true
		capabilities = append(capabilities, capability)
	}
	descriptor.Capabilities = capabilities
	return descriptor, nil
}

// SetPolicy replaces the authorization gate for embedded/test registries.
func (r *Registry) SetPolicy(authorizer policy.Authorizer) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.options.Policy = authorizer
	r.mu.Unlock()
}

// Len reports the number of registered tools.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.tools)
}

// subagentExcludedTools is the canonical set removed from a child agent's
// inherited tools. The "subagent" preset and app's child executor both use it,
// so the two cannot drift.
var subagentExcludedTools = []string{
	"clarify",
	"code_execution",
	"cronjob",
	"delegate_task",
	// Subagents must not write shared memory or create global skills
	// (design.md §10.3, §15.3).
	"memory",
	"send_message",
	"skill_manage",
}

// SubagentExcludedTools returns a copy of the tools child sessions must not
// inherit. Callers building a child snapshot filter their parent's tool names
// through this list; the "subagent" preset already applies it.
func SubagentExcludedTools() []string {
	return append([]string(nil), subagentExcludedTools...)
}

func exclusionSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// Preset names select broad tool collections. A preset name takes precedence
// over a toolset of the same name.
var presets = map[string]map[string]bool{
	"cli":      {},
	"telegram": {},
	"cron": {
		"cronjob": true,
		// Cron jobs must not write shared memory (design.md §10.3).
		"memory":        true,
		"delegate_task": true,
	},
	"subagent": exclusionSet(subagentExcludedTools...),
	"readonly": {
		"terminal":     true,
		"process":      true,
		"write_file":   true,
		"patch":        true,
		"skill_manage": true,
		"memory":       true,
	},
}

// Freeze resolves toolset names and presets into an immutable snapshot. Tool
// availability is checked once per tool per snapshot; unavailable or panicking
// tools are excluded. Names and definitions are sorted so registration order
// cannot change provider-visible schemas.
func (r *Registry) Freeze(ctx context.Context, specs ...string) (*Set, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "tool.freeze", "context is nil")
	}
	if len(specs) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "tool.freeze", "at least one toolset or preset is required")
	}

	snapshot := r.snapshot()
	byName := make(map[string]*registeredTool, len(snapshot))
	for _, item := range snapshot {
		byName[item.name] = item
	}

	selected := make(map[string]bool, len(snapshot))
	for _, raw := range specs {
		spec := strings.TrimSpace(raw)
		if spec == "" {
			return nil, model.NewError(model.CodeInvalidInput, "tool.freeze", "empty toolset specification")
		}
		if excluded, ok := presets[spec]; ok {
			for _, item := range snapshot {
				if !excluded[item.name] {
					selected[item.name] = true
				}
			}
			continue
		}
		matched := false
		for _, item := range snapshot {
			if item.toolset == spec {
				selected[item.name] = true
				matched = true
			}
		}
		if !matched {
			return nil, model.NewError(model.CodeInvalidInput, "tool.freeze", fmt.Sprintf("unknown toolset or preset %q", spec))
		}
	}

	names := sortedKeys(selected)
	frozen := make([]*frozenTool, 0, len(names))
	definitions := make([]ToolDefinition, 0, len(names))
	for _, name := range names {
		item := byName[name]
		if !r.isAvailable(ctx, item) {
			r.options.Logger.Debug("tool is unavailable", observability.Component(componentName), observability.ToolName(name))
			continue
		}
		definition := ToolDefinition{
			Name:        item.name,
			Description: item.description,
			Parameters:  bytes.Clone(item.schemaJSON),
		}
		frozen = append(frozen, &frozenTool{tool: item.tool, definition: definition, toolset: item.toolset, schema: item.schema, descriptor: item.descriptor})
		definitions = append(definitions, definition)
	}
	if len(frozen) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "tool.freeze", "no available tools match the requested toolsets")
	}
	return &Set{registry: r, tools: frozen, definitions: definitions}, nil
}

// FreezeNames resolves an explicit list of tool names into an immutable
// snapshot. Unknown names and unavailable tools are skipped, so a child can
// inherit a parent's names even when its per-session registry only implements
// a subset. The returned Set may be empty.
func (r *Registry) FreezeNames(ctx context.Context, names []string) (*Set, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "tool.freeze_names", "context is nil")
	}
	if len(names) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "tool.freeze_names", "tool names are empty")
	}
	snapshot := r.snapshot()
	byName := make(map[string]*registeredTool, len(snapshot))
	for _, item := range snapshot {
		byName[item.name] = item
	}
	selected := make(map[string]bool, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, model.NewError(model.CodeInvalidInput, "tool.freeze_names", "tool name is empty")
		}
		selected[name] = true
	}
	frozen := make([]*frozenTool, 0, len(selected))
	definitions := make([]ToolDefinition, 0, len(selected))
	for _, name := range sortedKeys(selected) {
		item, ok := byName[name]
		if !ok {
			r.options.Logger.Debug("inherited tool is not registered",
				observability.Component(componentName), slog.String("tool", name))
			continue
		}
		if !r.isAvailable(ctx, item) {
			r.options.Logger.Debug("inherited tool is unavailable",
				observability.Component(componentName), observability.ToolName(name))
			continue
		}
		frozen = append(frozen, &frozenTool{
			tool:       item.tool,
			definition: ToolDefinition{Name: item.name, Description: item.description, Parameters: bytes.Clone(item.schemaJSON)},
			toolset:    item.toolset,
			schema:     item.schema,
			descriptor: item.descriptor,
		})
		definitions = append(definitions, ToolDefinition{
			Name:        item.name,
			Description: item.description,
			Parameters:  bytes.Clone(item.schemaJSON),
		})
	}
	return &Set{registry: r, tools: frozen, definitions: definitions}, nil
}

// Set is an immutable snapshot of resolved, available tools.
type Set struct {
	registry    *Registry
	tools       []*frozenTool
	definitions []ToolDefinition
}

// Names returns the frozen tool names in sorted order.
func (s *Set) Names() []string {
	names := make([]string, len(s.tools))
	for i, item := range s.tools {
		names[i] = item.definition.Name
	}
	return names
}

// Definitions returns a deep copy of the provider-facing definitions.
func (s *Set) Definitions() []ToolDefinition {
	definitions := make([]ToolDefinition, len(s.definitions))
	copy(definitions, s.definitions)
	for i := range definitions {
		definitions[i].Parameters = bytes.Clone(s.definitions[i].Parameters)
	}
	return definitions
}

// Toolsets returns the sorted toolsets represented in the snapshot.
func (s *Set) Toolsets() []string {
	seen := make(map[string]bool, len(s.tools))
	for _, item := range s.tools {
		seen[item.toolset] = true
	}
	return sortedKeys(seen)
}

// Interactive reports whether a call must run serially. Unknown tools are
// treated as interactive; they fail anyway, and serializing them is safe.
func (s *Set) Interactive(name string) bool {
	item := s.find(name)
	if item == nil {
		return true
	}
	return IsInteractive(item.tool)
}

// Execute runs a call against this frozen snapshot. Calls naming tools outside
// the snapshot are rejected with a structured UNKNOWN_TOOL result.
func (s *Set) Execute(ctx context.Context, call Call) (Result, error) {
	if err := validateCallIdentity(ctx, call); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, toolContextError(operationExecute, err)
	}
	item := s.find(call.Name)
	if item == nil {
		return newErrorResult(call, CodeUnknownTool,
			fmt.Sprintf("tool %q is not available in this toolset", call.Name), false), nil
	}
	return s.registry.invokeFrozen(ctx, item, call, s.registry.scopeFromContext(ctx, "tool.call"))
}

func (s *Set) find(name string) *frozenTool {
	for _, item := range s.tools {
		if item.definition.Name == name {
			return item
		}
	}
	return nil
}

// AuditArguments returns a tool-specific safe argument preview, or an empty
// string when the tool has no sanitizer. Callers should fall back to the
// generic redacted preview in that case.
func (s *Set) AuditArguments(name string, raw json.RawMessage) string {
	if s == nil {
		return ""
	}
	item := s.find(name)
	if item == nil {
		return ""
	}
	sanitizer, ok := item.tool.(AuditSanitizer)
	if !ok {
		return ""
	}
	return sanitizer.AuditArguments(raw)
}

// AuditResultSummary returns a tool-specific safe result summary, or an empty
// string when the tool has no sanitizer.
func (s *Set) AuditResultSummary(name string, result Result) string {
	if s == nil {
		return ""
	}
	item := s.find(name)
	if item == nil {
		return ""
	}
	sanitizer, ok := item.tool.(AuditResultSummarizer)
	if !ok {
		return ""
	}
	return sanitizer.AuditResultSummary(result)
}

// Execute runs a call against any registered tool. Agent code should normally
// use a frozen Set instead.
func (r *Registry) Execute(ctx context.Context, call Call) (Result, error) {
	if err := validateCallIdentity(ctx, call); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, toolContextError(operationExecute, err)
	}

	r.mu.RLock()
	item, ok := r.tools[call.Name]
	r.mu.RUnlock()
	if !ok {
		return newErrorResult(call, CodeUnknownTool,
			fmt.Sprintf("tool %q is not registered", call.Name), false), nil
	}
	if !r.isAvailable(ctx, item) {
		return newErrorResult(call, CodeUnknownTool,
			fmt.Sprintf("tool %q is not available", call.Name), false), nil
	}
	frozen := &frozenTool{tool: item.tool, schema: item.schema, descriptor: item.descriptor}
	return r.invokeFrozen(ctx, frozen, call, r.scopeFromContext(ctx, "tool.execute"))
}

// executeLegacy is retained for tools that have not yet moved to the prepared
// path. v1.37-10 removes it once every registered tool implements Preparer.
func (r *Registry) executeLegacy(ctx context.Context, item *frozenTool, call Call) (result Result, err error) {
	defer func() {
		if value := recover(); value != nil {
			_ = observability.Recover(value, r.options.Logger, componentName)
			result = newErrorResult(call, CodeToolPanic, "tool panicked", false)
			err = nil
		}
	}()

	if len(call.Arguments) > r.options.MaxArgumentBytes {
		return newErrorResult(call, CodeArgumentsTooLarge,
			fmt.Sprintf("arguments exceed %d bytes", r.options.MaxArgumentBytes), false), nil
	}
	if validationErr := validateArguments(item.schema, call.Arguments); validationErr != nil {
		return newErrorResult(call, CodeInvalidArguments, validationErr.Error(), false), nil
	}
	policyAuthorizer := r.options.Policy
	if policyAuthorizer == nil {
		if _, needsPolicy := item.tool.(PolicyRequestProvider); needsPolicy {
			policyAuthorizer = policy.NewAuthorizer(nil)
		}
	}
	if policyAuthorizer != nil {
		decision, err := r.authorizeWith(policyAuthorizer, ctx, item, call)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return Result{}, toolContextError(operationExecute, ctxErr)
			}
			return newErrorResult(call, CodeToolError, "policy evaluation failed", false), nil
		}
		switch decision.Kind {
		case policy.DecisionAllow:
			ctx = policy.WithEvaluated(ctx)
		case policy.DecisionBlocked:
			code := CodeCommandBlocked
			if decision.Code != "" {
				code = ErrorCode(decision.Code)
			}
			return newErrorResult(call, code, decision.Reason, false), nil
		case policy.DecisionDeny, policy.DecisionRequireApproval:
			code := CodeApprovalDenied
			switch decision.Code {
			case "APPROVAL_TIMEOUT":
				code = CodeApprovalTimeout
			case "APPROVAL_REQUIRED":
				code = CodeApprovalRequired
			case "APPROVAL_DENIED":
				code = CodeApprovalDenied
			}
			message := strings.TrimSpace(decision.Reason)
			if message == "" {
				message = "operation was not approved"
			}
			return newErrorResult(call, code, message, false), nil
		default:
			return newErrorResult(call, CodeToolError, "policy returned an unknown decision", false), nil
		}
	}

	result, err = item.tool.Execute(ctx, call)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Result{}, toolContextError(operationExecute, ctxErr)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Result{}, toolContextError(operationExecute, err)
		}
		code, message, retryable := toolErrorDetails(err)
		r.options.Logger.Warn("tool call failed",
			observability.Component(componentName),
			observability.ToolName(call.Name),
			observability.ToolCallID(call.ID),
			slog.String("code", string(code)),
		)
		return newErrorResult(call, code, message, retryable), nil
	}
	return finalizeResult(ctx, r.options, call, result), nil
}

func (r *Registry) authorizeWith(authorizer policy.Authorizer, ctx context.Context, item *frozenTool, call Call) (policy.Decision, error) {
	request := policy.Request{
		SessionID:      SessionFromContext(ctx),
		ToolCallID:     call.ID,
		ToolName:       call.Name,
		Toolset:        item.toolset,
		AssessmentRisk: policy.RiskSafe,
		Backend:        r.options.Backend,
	}
	if provider, ok := item.tool.(PolicyRequestProvider); ok {
		provided, err := provider.PolicyRequest(ctx, call)
		if err != nil {
			return policy.Decision{}, err
		}
		if provided.SessionID != "" {
			request.SessionID = provided.SessionID
		}
		if provided.TurnID != "" {
			request.TurnID = provided.TurnID
		}
		request.IsShell = provided.IsShell
		if provided.Command != "" {
			request.Command = provided.Command
		}
		if provided.Cwd != "" {
			request.Cwd = provided.Cwd
		}
		request.ReadOnly = provided.ReadOnly
		request.RequiresApproval = provided.RequiresApproval
		if provided.AssessmentRisk != "" {
			request.AssessmentRisk = provided.AssessmentRisk
		}
		if provided.AssessmentSummary != "" {
			request.AssessmentSummary = provided.AssessmentSummary
		}
		if provided.Backend.Kind != "" {
			request.Backend = provided.Backend
		}
	}
	return authorizer.Authorize(ctx, request)
}

func (r *Registry) scopeFromContext(ctx context.Context, _ string) policy.ExecutionScope {
	scope := policy.ExecutionScope{
		SessionID:      SessionFromContext(ctx),
		TurnID:         TurnFromContext(ctx),
		Workspace:      r.options.Workspace,
		ConfigRevision: r.options.ConfigRevision,
		Backend:        r.options.Backend,
		Headless:       r.options.Headless,
	}
	return scope
}

func (r *Registry) snapshot() []*registeredTool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	items := make([]*registeredTool, 0, len(r.tools))
	for _, item := range r.tools {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].name < items[j].name })
	return items
}

func (r *Registry) isAvailable(ctx context.Context, item *registeredTool) (available bool) {
	defer func() {
		if value := recover(); value != nil {
			_ = observability.Recover(value, r.options.Logger, componentName)
			available = false
		}
	}()
	return item.tool.IsAvailable(ctx)
}

func validateCallIdentity(ctx context.Context, call Call) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, operationExecute, "context is nil")
	}
	if strings.TrimSpace(call.ID) == "" {
		return model.NewError(model.CodeInvalidInput, operationExecute, "tool call id is empty")
	}
	if strings.TrimSpace(call.Name) == "" {
		return model.NewError(model.CodeInvalidInput, operationExecute, "tool call name is empty")
	}
	return nil
}

func toolContextError(operation string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return model.WrapErrorf(model.CodeTimeout, operation, err, "tool call timed out")
	}
	return model.WrapErrorf(model.CodeCanceled, operation, err, "tool call was canceled")
}

// UnregisterToolsetPrefix removes registered tools whose toolset starts with
// prefix. It is used before re-registering a reloaded external toolset.
func (r *Registry) UnregisterToolsetPrefix(prefix string) int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := 0
	for name, item := range r.tools {
		if strings.HasPrefix(item.toolset, prefix) {
			delete(r.tools, name)
			removed++
		}
	}
	return removed
}
