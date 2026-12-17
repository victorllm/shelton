// Package policytest provides explicit test-only policy authorizers. It must
// not be imported by production code.
package policytest

import (
	"context"

	"shelton/internal/policy"
)

type allowAll struct{}

func (allowAll) Authorize(_ context.Context, request policy.PolicyRequest) (policy.Decision, error) {
	return policy.Decision{
		Kind: policy.DecisionAllow, Risk: policy.RiskSafe, RuleID: "test.allow_all",
		Reason: "explicit test policy", RequestHash: request.RequestHash,
	}, nil
}

// AllowAll returns an explicit allow-all authorizer for unit tests. Production
// registries must inject a real PolicyEngine.
func AllowAll() policy.PolicyAuthorizer { return allowAll{} }
