package policy

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

func commandRequest(command, cwd string) PolicyRequest {
	return PolicyRequest{
		Scope:      ExecutionScope{SessionID: "s1", Workspace: "/workspace"},
		ToolCallID: "call-1", ToolName: "terminal", Toolset: "core",
		Descriptor: Descriptor{Capabilities: []Capability{{Name: "shell.exec", ResourceKind: "command", Operation: "execute"}}, SideEffect: true},
		Resources:  Resources{Command: command, Cwd: cwd},
		Backend:    HostBackend(), RequestHash: "test",
	}
}

func TestShellRiskEvaluator(t *testing.T) {
	evaluator := ShellRiskEvaluator{}
	tests := []struct {
		name     string
		command  string
		kind     ConstraintKind
		ruleID   string
		waivable bool
	}{
		{name: "safe", command: "ls -la", kind: ConstraintAllow, ruleID: "shell.safe"},
		{name: "dangerous", command: "rm -rf build", kind: ConstraintRequireApproval, ruleID: "shell.risk", waivable: true},
		{name: "hard block", command: "rm -rf /", kind: ConstraintBlocked, ruleID: "shell.hard_block"},
		{name: "fork bomb", command: ":(){ :|:& };:", kind: ConstraintBlocked, ruleID: "shell.hard_block"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			constraints, err := evaluator.Evaluate(context.Background(), commandRequest(test.command, "/workspace"))
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if len(constraints) != 1 {
				t.Fatalf("constraints = %+v, want one", constraints)
			}
			got := constraints[0]
			if got.Kind != test.kind || got.RuleID != test.ruleID {
				t.Fatalf("constraint = %+v, want kind=%s rule=%s", got, test.kind, test.ruleID)
			}
			if got.WaivableByIsolation != test.waivable {
				t.Fatalf("waivable = %v, want %v", got.WaivableByIsolation, test.waivable)
			}
		})
	}
}

func pathRequest(path, operation string) PolicyRequest {
	return PolicyRequest{
		Scope:      ExecutionScope{SessionID: "s1", Workspace: "/workspace"},
		ToolCallID: "call-2", ToolName: "write_file", Toolset: "core",
		Descriptor: Descriptor{Capabilities: []Capability{{Name: "file.write", ResourceKind: "path", Operation: operation}}, SideEffect: true},
		Resources:  Resources{Paths: []PathRef{{Path: path, Operation: operation}}},
		Backend:    HostBackend(), RequestHash: "test",
	}
}

func TestPathEvaluator(t *testing.T) {
	evaluator := PathEvaluator{Workspace: "/workspace", ProtectedPaths: []string{"/workspace/secret", "/etc"}}
	tests := []struct {
		name    string
		path    string
		kind    ConstraintKind
		ruleID  string
		resolve PathResolver
	}{
		{name: "relative inside", path: "src/main.go", kind: ConstraintAllow, ruleID: "path.allowed"},
		{name: "absolute inside", path: "/workspace/src/main.go", kind: ConstraintAllow, ruleID: "path.allowed"},
		{name: "relative escape", path: "../outside.txt", kind: ConstraintBlocked, ruleID: "path.escape"},
		{name: "absolute escape", path: "/etc/passwd", kind: ConstraintBlocked, ruleID: "path.escape"},
		{name: "protected relative", path: "secret/key", kind: ConstraintBlocked, ruleID: "path.protected"},
		{name: "symlink escape", path: "link", kind: ConstraintBlocked, ruleID: "path.escape",
			resolve: func(string, string) (string, error) { return "/outside/target", nil }},
		{name: "resolver error", path: "dangling", kind: ConstraintBlocked, ruleID: "path.resolve",
			resolve: func(string, string) (string, error) { return "", errors.New("escape") }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			local := evaluator
			local.Resolver = test.resolve
			constraints, err := local.Evaluate(context.Background(), pathRequest(test.path, "write"))
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if len(constraints) != 1 || constraints[0].Kind != test.kind || constraints[0].RuleID != test.ruleID {
				t.Fatalf("constraints = %+v, want kind=%s rule=%s", constraints, test.kind, test.ruleID)
			}
		})
	}
}

func urlRequest(raw string) PolicyRequest {
	return PolicyRequest{
		Scope:      ExecutionScope{SessionID: "s1"},
		ToolCallID: "call-3", ToolName: "web_extract", Toolset: "web",
		Descriptor: Descriptor{Capabilities: []Capability{{Name: "web.fetch", ResourceKind: "url", Operation: "network"}}, SideEffect: true, ReadOnly: true},
		Resources:  Resources{URLs: []URLRef{{URL: raw}}},
		Backend:    HostBackend(), RequestHash: "test",
	}
}

func TestWebPolicyEvaluator(t *testing.T) {
	evaluator := WebPolicyEvaluator{AllowedDomains: []string{"example.com"}}
	tests := []struct {
		name   string
		url    string
		kind   ConstraintKind
		ruleID string
	}{
		{name: "allowed", url: "https://example.com/page", kind: ConstraintAllow, ruleID: "web.allowed"},
		{name: "loopback literal", url: "http://127.0.0.1/admin", kind: ConstraintBlocked, ruleID: "web.ssrf"},
		{name: "metadata literal", url: "http://169.254.169.254/latest/meta-data", kind: ConstraintBlocked, ruleID: "web.ssrf"},
		{name: "localhost name", url: "http://localhost:8080/", kind: ConstraintBlocked, ruleID: "web.ssrf"},
		{name: "domain not allowed", url: "https://other.example/", kind: ConstraintDeny, ruleID: "web.domain_not_allowed"},
		{name: "invalid scheme", url: "file:///etc/passwd", kind: ConstraintDeny, ruleID: "web.url_syntax"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			constraints, err := evaluator.Evaluate(context.Background(), urlRequest(test.url))
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if len(constraints) != 1 || constraints[0].Kind != test.kind || constraints[0].RuleID != test.ruleID {
				t.Fatalf("constraints = %+v, want kind=%s rule=%s", constraints, test.kind, test.ruleID)
			}
		})
	}
}

func TestWebPolicyEvaluatorDeniedAndPrivateResolution(t *testing.T) {
	denied := WebPolicyEvaluator{DeniedDomains: []string{"blocked.example"}}
	constraints, err := denied.Evaluate(context.Background(), urlRequest("https://blocked.example/"))
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintDeny || constraints[0].RuleID != "web.domain_denied" {
		t.Fatalf("denied constraints=%+v err=%v", constraints, err)
	}
	private := WebPolicyEvaluator{Resolve: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
	}}
	constraints, err = private.Evaluate(context.Background(), urlRequest("https://example.com/"))
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintBlocked || constraints[0].RuleID != "web.ssrf" {
		t.Fatalf("private constraints=%+v err=%v", constraints, err)
	}
}
