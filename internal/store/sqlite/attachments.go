package sqlite

import (
	"context"
	"regexp"

	"shelton/internal/model"
)

var attachmentRefPattern = regexp.MustCompile(`att_[a-f0-9]{64}`)

// AttachmentRefs scans persisted message content JSON for attachment
// references. It is read-only and intentionally conservative: a malformed
// message simply contributes no refs.
func (s *Store) AttachmentRefs(ctx context.Context) (map[string]struct{}, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "store.attachment_refs", "context is nil")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT content FROM messages`)
	if err != nil {
		return nil, classifyError("store.attachment_refs", err)
	}
	defer rows.Close()
	refs := make(map[string]struct{})
	for rows.Next() {
		var content string
		if err := rows.Scan(&content); err != nil {
			return nil, classifyError("store.attachment_refs", err)
		}
		for _, ref := range attachmentRefPattern.FindAllString(content, -1) {
			refs[ref] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.attachment_refs", err)
	}
	queueRows, err := s.db.QueryContext(ctx, `
		SELECT attachments FROM session_queue WHERE state IN (?, ?)`,
		model.SessionQueueQueued, model.SessionQueueDispatched)
	if err != nil {
		return nil, classifyError("store.attachment_refs", err)
	}
	defer func() { _ = queueRows.Close() }()
	for queueRows.Next() {
		var attachments string
		if err := queueRows.Scan(&attachments); err != nil {
			return nil, classifyError("store.attachment_refs", err)
		}
		for _, ref := range attachmentRefPattern.FindAllString(attachments, -1) {
			refs[ref] = struct{}{}
		}
	}
	if err := queueRows.Err(); err != nil {
		return nil, classifyError("store.attachment_refs", err)
	}
	return refs, nil
}
