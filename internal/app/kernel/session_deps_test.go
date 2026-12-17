package kernel

import (
	"testing"

	"shelton/internal/approval"
)

func TestPendingApprovalViews(t *testing.T) {
	views := PendingApprovalViews([]approval.Request{{ID: "ap-1", ToolName: "terminal", Command: "rm -rf tmp"}})
	if len(views) != 1 || views[0].ID != "ap-1" || views[0].ToolName != "terminal" {
		t.Fatalf("views = %+v", views)
	}
}
