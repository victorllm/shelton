package approval

import (
	"context"
	"errors"
	"testing"
	"time"
)

func testPolicyBroker(t *testing.T, mode Mode, rules []PolicyRule) *Broker {
	t.Helper()
	broker, err := New(Options{Mode: mode, Timeout: 20 * time.Millisecond, Policy: rules})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return broker
}

func TestPolicyHardBlacklistWins(t *testing.T) {
	broker := testPolicyBroker(t, ModeManual, []PolicyRule{{
		Name: "allow-all", Tool: "terminal", Action: PolicyAllow,
	}})
	_, err := broker.Request(context.Background(), Request{
		SessionID: "sess", ToolName: "terminal", Command: "rm -rf /",
	})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("Request error = %v, want ErrBlocked", err)
	}
}

func TestPolicyDenyAndAllow(t *testing.T) {
	broker := testPolicyBroker(t, ModeManual, []PolicyRule{
		{Name: "deny-echo", Tool: "terminal", CommandPrefix: "echo", Action: PolicyDeny},
		{Name: "allow-build", Tool: "terminal", CommandPrefix: "rm -rf build", Action: PolicyAllow},
	})
	denied, err := broker.Request(context.Background(), Request{
		SessionID: "sess", ToolName: "terminal", Command: "echo hello",
	})
	if err != nil || denied.Allowed {
		t.Fatalf("denied = %+v err=%v", denied, err)
	}
	allowed, err := broker.Request(context.Background(), Request{
		SessionID: "sess", ToolName: "terminal", Command: "rm -rf build",
	})
	if err != nil || !allowed.Allowed {
		t.Fatalf("allowed = %+v err=%v", allowed, err)
	}
}

func TestPolicyRequireFailsClosedWithoutInteractiveFrontend(t *testing.T) {
	broker := testPolicyBroker(t, ModeOff, []PolicyRule{{
		Name: "require-deploy", Tool: "terminal", CommandPrefix: "deploy", Action: PolicyRequire,
	}})
	outcome, err := broker.Request(context.Background(), Request{
		SessionID: "sess", ToolName: "terminal", Command: "deploy now",
	})
	if err != nil || outcome.Allowed {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
}

func TestPolicyToolAndCwd(t *testing.T) {
	broker := testPolicyBroker(t, ModeManual, []PolicyRule{
		{Name: "allow-tool", Tool: "mcp__read__*", Action: PolicyAllow},
		{Name: "deny-ssh-cwd", Tool: "terminal", CwdPrefix: "/home/me/.ssh", Action: PolicyDeny},
	})
	allowed, err := broker.RequestTool(context.Background(), ToolRequest{
		SessionID: "sess", ToolName: "mcp__read__file",
	})
	if err != nil || !allowed.Allowed {
		t.Fatalf("tool outcome = %+v err=%v", allowed, err)
	}
	denied, err := broker.Request(context.Background(), Request{
		SessionID: "sess", ToolName: "terminal", Command: "echo hi", Cwd: "/home/me/.ssh/keys",
	})
	if err != nil || denied.Allowed {
		t.Fatalf("cwd outcome = %+v err=%v", denied, err)
	}
}
