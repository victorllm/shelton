package kernel

import "shelton/internal/approval"

// PendingApprovalSessionIDs snapshots non-empty session segment ids with
// unresolved approvals.
func PendingApprovalSessionIDs(pending []approval.Request) map[string]struct{} {
	if len(pending) == 0 {
		return nil
	}
	ids := make(map[string]struct{}, len(pending))
	for _, request := range pending {
		if request.SessionID != "" {
			ids[request.SessionID] = struct{}{}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return ids
}

// SessionEvictable applies the cache eviction protection rules.
func SessionEvictable(actorIdle bool, pendingCount, subscribers int, hasPendingApproval, hasUnfinishedSubagent bool) bool {
	if !actorIdle || pendingCount != 0 {
		return false
	}
	if subscribers != 0 {
		return false
	}
	if hasPendingApproval || hasUnfinishedSubagent {
		return false
	}
	return true
}
