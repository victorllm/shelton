package policy_test

import (
	"testing"

	"shelton/internal/policy"
)

func TestBackendCapabilitiesRejectUnsafeSuppression(t *testing.T) {
	if err := (policy.BackendCapabilities{
		Kind: policy.BackendContainer, Isolated: false, SuppressesHostApproval: true,
	}).Validate(); err == nil {
		t.Fatal("Validate accepted approval suppression without isolation")
	}
}
