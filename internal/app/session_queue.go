package app

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/session"
	"shelton/internal/store/sqlite"
)

// runtimeQueueStore binds one resident session's queue to the durable store.
type runtimeQueueStore struct {
	store          *sqlite.Store
	key            string
	conversationID string
	source         string
	metrics        *metricsHistograms
	mu             sync.Mutex
	enqueued       map[string]time.Time
}

func newRuntimeQueueStore(store *sqlite.Store, key, conversationID string, metrics *metricsHistograms) *runtimeQueueStore {
	return &runtimeQueueStore{
		store: store, key: key, conversationID: conversationID, source: queueSourceFor(key),
		metrics: metrics, enqueued: make(map[string]time.Time),
	}
}

func queueSourceFor(key string) string {
	switch {
	case strings.HasPrefix(key, "cli:"):
		return "cli"
	case strings.HasPrefix(key, "web:"):
		return "web"
	case strings.HasPrefix(key, "acp:"):
		return "acp"
	case strings.HasPrefix(key, "api:"):
		return "api"
	default:
		return "local"
	}
}

func (q *runtimeQueueStore) Enqueue(ctx context.Context, text string, attachments []model.ContentPart) (string, error) {
	depth, err := q.store.SessionQueueDepth(ctx, q.key)
	if err != nil {
		return "", err
	}
	if depth >= 16 {
		return "", model.NewError(model.CodeQueueFull, "app.runtime.queue", "session queue is full")
	}
	id, err := newID("q")
	if err != nil {
		return "", err
	}
	message := model.SessionQueueMessage{
		ID: id, SessionKey: q.key, ConversationID: q.conversationID,
		Text: text, Attachments: append([]model.ContentPart(nil), attachments...),
		Source: q.source, State: model.SessionQueueQueued, Priority: 50,
		CreatedAt: time.Now().UTC(),
	}
	if err := q.store.EnqueueSessionMessage(ctx, message); err != nil {
		return "", err
	}
	q.mu.Lock()
	q.enqueued[id] = message.CreatedAt
	q.mu.Unlock()
	return id, nil
}

func (q *runtimeQueueStore) Claim(ctx context.Context, id string) error {
	if err := q.store.ClaimSessionMessage(ctx, id); err != nil {
		return err
	}
	q.mu.Lock()
	createdAt, ok := q.enqueued[id]
	delete(q.enqueued, id)
	q.mu.Unlock()
	if ok && q.metrics != nil {
		wait := time.Since(createdAt)
		if wait < 0 {
			wait = 0
		}
		q.metrics.ObserveQueueWait(q.source, wait)
	}
	return nil
}

func (q *runtimeQueueStore) Finish(ctx context.Context, id string, state model.SessionQueueState,
	errorCode, errorSummary string,
) error {
	return q.store.FinishSessionMessage(ctx, id, state, errorCode, errorSummary)
}

func (r *Runtime) recoverSessionQueue(ctx context.Context) error {
	if r.store == nil {
		return nil
	}
	interrupted, err := r.store.RecoverSessionQueue(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	if interrupted > 0 {
		r.logger.Warn("marked dispatched queued messages interrupted",
			observability.Component("app.runtime"),
			slog.Int("count", interrupted))
	}
	retention := 30
	if r.config() != nil && r.config().Agent.QueueRetentionDays > 0 {
		retention = r.config().Agent.QueueRetentionDays
	}
	if _, err := r.store.PruneSessionQueue(ctx, time.Now().UTC().AddDate(0, 0, -retention)); err != nil {
		return err
	}
	return nil
}

// SessionQueue returns a non-content durable queue view for one key.
func (r *Runtime) SessionQueue(ctx context.Context, key string, limit int) (localapi.QueueStatus, error) {
	if err := session.ValidateKey(key); err != nil {
		return localapi.QueueStatus{}, err
	}
	if limit <= 0 {
		limit = 100
	}
	messages, err := r.store.ListQueuedSessionMessages(ctx, key, limit)
	if err != nil {
		return localapi.QueueStatus{}, err
	}
	depth, err := r.store.SessionQueueDepth(ctx, key)
	if err != nil {
		return localapi.QueueStatus{}, err
	}
	status := localapi.QueueStatus{Key: key, Queued: depth}
	for _, message := range messages {
		status.Items = append(status.Items, localapi.QueueItem{
			ID: message.ID, Source: message.Source, CreatedAt: message.CreatedAt,
			AttachmentCount: len(message.Attachments), TextBytes: len(message.Text),
		})
	}
	return status, nil
}
