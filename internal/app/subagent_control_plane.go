package app

import (
	"log/slog"

	"shelton/internal/app/agentops"
	"shelton/internal/store/sqlite"
)

const (
	subagentInternalChannel    = "subagent"
	subagentInternalExternalID = "subagent"
)

type subagentNoticeDeliverer = agentops.NoticeDeliverer

func newSubagentNoticeDeliverer(store *sqlite.Store, logger *slog.Logger) (*subagentNoticeDeliverer, error) {
	return agentops.NewNoticeDeliverer(store, logger)
}
