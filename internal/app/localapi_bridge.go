package app

import (
	"shelton/internal/contract"
	"shelton/internal/localapi"
)

func pendingContractFromLocal(items []localapi.PendingApproval) []contract.PendingApproval {
	out := make([]contract.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, contract.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

func pendingLocalFromContract(items []contract.PendingApproval) []localapi.PendingApproval {
	out := make([]localapi.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, localapi.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}
