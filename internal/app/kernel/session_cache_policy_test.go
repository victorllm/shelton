package kernel

import (
	"testing"

	"shelton/internal/approval"
)

func TestSessionCachePolicies(t *testing.T) {
	ids := PendingApprovalSessionIDs([]approval.Request{{SessionID: "s1"}, {SessionID: ""}})
	if _, ok := ids["s1"]; !ok || len(ids) != 1 {
		t.Fatalf("ids = %+v", ids)
	}
	if !SessionEvictable(true, 0, 0, false, false) {
		t.Fatal("idle session should be evictable")
	}
	if SessionEvictable(false, 0, 0, false, false) ||
		SessionEvictable(true, 1, 0, false, false) ||
		SessionEvictable(true, 0, 1, false, false) ||
		SessionEvictable(true, 0, 0, true, false) ||
		SessionEvictable(true, 0, 0, false, true) {
		t.Fatal("protected session must not be evictable")
	}
}
