package subagent

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"shelton/internal/model"
)

// BatchNotice is one completed batch's summary on its way to the parent
// session. Text is ordered by task_index and contains only per-task summaries.
type BatchNotice struct {
	BatchID         string
	ParentSessionID string
	CompletedAt     time.Time
	Text            string
}

// NoticeStore is the persistence subset needed to append a completion notice
// directly to a parent session.
type NoticeStore interface {
	DeliverSubagentBatch(ctx context.Context, batchID, sessionID string,
		messages []model.Message, deliveredAt time.Time) (bool, error)
}

// NoticeDeliverer hands a batch notice to the parent session. The default
// implementation writes SQLite directly; the gateway control plane wraps it so
// the notice is first admitted through the durable inbox. Implementations must
// be idempotent per batch.
type NoticeDeliverer interface {
	DeliverNotice(ctx context.Context, notice BatchNotice) (bool, error)
}

// StoreNoticeDeliverer appends the notice directly to the parent session. It
// is the legacy path (control plane disabled) and the fallback for sessions
// with no gateway binding, such as standalone chat.
type StoreNoticeDeliverer struct {
	Store NoticeStore
	Now   func() time.Time
}

// DeliverNotice implements NoticeDeliverer. DeliverSubagentBatch atomically
// appends the messages and stamps the batch's delivered marker, so a retry
// after a crash cannot write the notice twice.
func (d StoreNoticeDeliverer) DeliverNotice(ctx context.Context, notice BatchNotice) (bool, error) {
	if ctx == nil {
		return false, model.NewError(model.CodeInvalidInput, "subagent.notice", "context is nil")
	}
	if d.Store == nil {
		return false, model.NewError(model.CodeInvalidInput, "subagent.notice", "notice store is nil")
	}
	batchID := strings.TrimSpace(notice.BatchID)
	if batchID == "" {
		return false, model.NewError(model.CodeInvalidInput, "subagent.notice", "batch id is empty")
	}
	sessionID := strings.TrimSpace(notice.ParentSessionID)
	if sessionID == "" {
		return false, model.NewError(model.CodeInvalidInput, "subagent.notice", "parent session id is empty")
	}
	messages, err := NoticeMessages(batchID, notice.Text)
	if err != nil {
		return false, err
	}
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	return d.Store.DeliverSubagentBatch(ctx, batchID, sessionID, messages, now().UTC())
}

// NoticeMessages builds the exact user/assistant pair written into the parent
// session. The synthetic assistant confirmation keeps strict role alternation
// valid, and the batch id lets prompt construction recognize the notice.
func NoticeMessages(batchID, text string) ([]model.Message, error) {
	batchID = strings.TrimSpace(batchID)
	if batchID == "" {
		return nil, model.NewError(model.CodeInvalidInput, "subagent.notice", "batch id is empty")
	}
	userMessage := model.UserMessage(text)
	extras, err := json.Marshal(struct {
		BatchID string `json:"batch_id"`
	}{BatchID: batchID})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "subagent.notice", err)
	}
	userMessage.Extras = map[string]json.RawMessage{"subagent_batch": extras}
	return []model.Message{
		userMessage,
		model.AssistantMessage("Subagent results received."),
	}, nil
}
