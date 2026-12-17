package policy

import (
	"context"
	"net/netip"
	"testing"

	"shelton/internal/security"
)

// Policy evaluation can allow a hostname that later resolves to a private
// address (DNS rebinding). NetGuard repeats the SSRF check with pinned DNS at
// execution time and must still block it.
func TestWebPolicyAllowDoesNotBypassNetGuardDNSBlock(t *testing.T) {
	evaluator := WebPolicyEvaluator{AllowedDomains: []string{"example.com"}}
	constraints, err := evaluator.Evaluate(context.Background(), urlRequest("https://example.com/"))
	if err != nil || AggregateConstraints(constraints).Kind != DecisionAllow {
		t.Fatalf("policy evaluation = %+v err=%v, want allow", constraints, err)
	}
	guard, err := security.NewNetGuard(security.NetGuardConfig{
		AllowedDomains: []string{"example.com"},
		LookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	if _, err := guard.Get(context.Background(), "https://example.com/"); err == nil {
		t.Fatal("NetGuard allowed a rebinding DNS answer to a private address")
	} else if code, ok := security.NetGuardErrorCodeOf(err); !ok || code != security.NetCodeBlocked {
		t.Fatalf("NetGuard error = %v, want blocked", err)
	}
}
