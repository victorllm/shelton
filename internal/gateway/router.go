package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"shelton/internal/command"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/security"
	"shelton/internal/session"
)

const (
	defaultMaxInboundRunes = 8192
	defaultMaxAttachments  = 4
	defaultImageLimit      = 20 << 20
	defaultDocumentLimit   = 50 << 20
	defaultDownloadTimeout = 30 * time.Second
	defaultMessagePage     = 50
)

// Submitted is the runtime's acknowledgement of an accepted message.
type Submitted struct {
	SessionID string
	Queued    bool
}

// ApprovalResult is the runtime's approval resolution result.
type ApprovalResult struct {
	ApprovalID           string
	Decision             string
	ConfirmationRequired bool
}

// PendingApproval is one approval waiting for a decision.
type PendingApproval struct {
	ID       string
	ToolName string
	Command  string
}

// SessionStatus is the gateway's view of a session.
type SessionStatus struct {
	SessionID        string
	ConversationID   string
	State            string
	Status           string
	Model            string
	QueueMode        bool
	Queued           int
	Messages         int
	PendingApprovals []PendingApproval
}

// Message is one displayable conversation message.
type Message struct {
	ID           string
	Role         string
	Text         string
	HasToolCalls bool
}

// Messages is one page of conversation history, oldest first.
type Messages struct {
	SessionID string
	Messages  []Message
}

// EventStream is one live session event subscription.
type EventStream interface {
	Events() <-chan model.Event
	Close()
}

// Runtime is the gateway's view of the agent runtime. It mirrors the local
// API surface so adapters and routing never open the database directly.
type Runtime interface {
	Submit(ctx context.Context, key, text string, queue bool) (Submitted, error)
	Subscribe(ctx context.Context, key string) (EventStream, error)
	Interrupt(ctx context.Context, key string) (bool, error)
	NewSession(ctx context.Context, key string) (string, error)
	SessionStatus(ctx context.Context, key string) (SessionStatus, error)
	ResolveApproval(ctx context.Context, id, decision string) (ApprovalResult, error)
	Messages(ctx context.Context, key string, limit int) (Messages, error)
	// MessagesForSession reads one explicit session segment. Delivery uses it
	// because a completed turn may have compressed into a new segment before
	// the key's active session id is refreshed.
	MessagesForSession(ctx context.Context, sessionID string, limit int) (Messages, error)
	// SkillCommand expands an installed /<skill> invocation. found is false
	// when no skill has that name.
	SkillCommand(ctx context.Context, name, args string) (expanded string, found bool, err error)
}

// RouterOptions configures the platform-neutral router.
// ContentRuntime is the optional attachment-aware runtime surface.
type ContentRuntime interface {
	SubmitContent(ctx context.Context, key, text string, attachments []model.ContentPart, queue bool) (Submitted, error)
}

type RouterOptions struct {
	Platform   Platform
	Adapter    PlatformAdapter
	Runtime    Runtime
	Authorizer *Authorizer
	Delivery   *Delivery
	Logger     *slog.Logger
	// InboxDir receives downloaded inbound attachments. Empty disables
	// downloads; annotations still describe the attachment.
	InboxDir string
	// Importer copies downloaded attachments into the profile attachment store.
	// Nil keeps the legacy text-annotation path.
	Importer AttachmentImporter
	// MediaRoots bounds which local files may be sent as outbound media.
	MediaRoots []*security.PathGuard
	// MaxInboundRunes, MaxAttachments and the byte limits default to the
	// documented gateway bounds.
	MaxInboundRunes int
	MaxAttachments  int
	ImageBytes      int64
	DocumentBytes   int64
	DownloadTimeout time.Duration
	Dedupe          *Dedupe
	// Audit receives authorization denials. Nil disables audit forwarding.
	Audit AuditSink
}

// AuditSink records gateway authorization denials for the audit trail. The
// event text is intentionally not part of the interface: denial audit records
// routing metadata only.
type AuditSink interface {
	GatewayDenied(ctx context.Context, event MessageEvent, reason string)
}

// Router applies authorization, session keys, commands, running guards and
// event-driven delivery for one platform adapter.
type Router struct {
	platform   Platform
	adapter    PlatformAdapter
	runtime    Runtime
	authorizer *Authorizer
	delivery   *Delivery
	logger     *slog.Logger
	dedupe     *Dedupe
	audit      AuditSink

	inboxDir        string
	importer        AttachmentImporter
	fetcher         AttachmentFetcher
	mediaRoots      []*security.PathGuard
	maxInboundRunes int
	maxAttachments  int
	imageBytes      int64
	documentBytes   int64
	downloadTimeout time.Duration
	now             func() time.Time

	baseCtx context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	bridges map[string]*bridge
	closed  bool
}

// NewRouter validates options and creates a router. Call Start to begin
// receiving events from the adapter.
func NewRouter(options RouterOptions) (*Router, error) {
	if options.Adapter == nil {
		return nil, model.NewError(model.CodeInvalidInput, "gateway.router", "adapter is nil")
	}
	if options.Runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "gateway.router", "runtime is nil")
	}
	if options.Authorizer == nil {
		return nil, model.NewError(model.CodeInvalidInput, "gateway.router", "authorizer is nil")
	}
	platform := options.Platform
	if platform == "" {
		platform = Platform(options.Adapter.Name())
	}
	if platform == "" {
		return nil, model.NewError(model.CodeInvalidInput, "gateway.router", "platform is empty")
	}
	delivery := options.Delivery
	if delivery == nil {
		delivery = NewDelivery(options.Adapter, options.Logger)
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	router := &Router{
		platform:        platform,
		adapter:         options.Adapter,
		runtime:         options.Runtime,
		authorizer:      options.Authorizer,
		delivery:        delivery,
		logger:          logger,
		dedupe:          options.Dedupe,
		audit:           options.Audit,
		inboxDir:        strings.TrimSpace(options.InboxDir),
		importer:        options.Importer,
		mediaRoots:      append([]*security.PathGuard(nil), options.MediaRoots...),
		maxInboundRunes: options.MaxInboundRunes,
		maxAttachments:  options.MaxAttachments,
		imageBytes:      options.ImageBytes,
		documentBytes:   options.DocumentBytes,
		downloadTimeout: options.DownloadTimeout,
		now:             time.Now,
		bridges:         make(map[string]*bridge),
	}
	if router.dedupe == nil {
		router.dedupe = NewDedupe(0, 0)
	}
	if router.maxInboundRunes <= 0 {
		router.maxInboundRunes = defaultMaxInboundRunes
	}
	if router.maxAttachments <= 0 {
		router.maxAttachments = defaultMaxAttachments
	}
	if router.imageBytes <= 0 {
		router.imageBytes = defaultImageLimit
	}
	if router.documentBytes <= 0 {
		router.documentBytes = defaultDocumentLimit
	}
	if router.downloadTimeout <= 0 {
		router.downloadTimeout = defaultDownloadTimeout
	}
	if fetcher, ok := options.Adapter.(AttachmentFetcher); ok {
		router.fetcher = fetcher
	}
	router.baseCtx, router.cancel = context.WithCancel(context.Background())
	return router, nil
}

// Start starts the adapter's receive loop. It returns once the adapter is
// ready, or with an error when credentials or configuration are invalid.
func (r *Router) Start(ctx context.Context) error {
	return r.adapter.Start(ctx, r)
}

// Stop stops the adapter, then closes every session subscription. It is
// idempotent.
func (r *Router) Stop(ctx context.Context) error {
	stopErr := r.adapter.Stop(ctx)
	r.Close()
	return stopErr
}

// Close closes subscriptions without touching the adapter. It is safe to call
// more than once.
func (r *Router) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	bridges := make([]*bridge, 0, len(r.bridges))
	for _, item := range r.bridges {
		bridges = append(bridges, item)
	}
	r.bridges = make(map[string]*bridge)
	r.mu.Unlock()

	if r.cancel != nil {
		r.cancel()
	}
	for _, item := range bridges {
		item.close()
	}
}

// Deliver implements InboundSink.
func (r *Router) Deliver(ctx context.Context, event MessageEvent) { r.Handle(ctx, event) }

// Handle processes one normalized inbound event. It is synchronous so a chat's
// commands observe the same order the platform delivered.
func (r *Router) Handle(ctx context.Context, event MessageEvent) {
	if ctx == nil {
		ctx = r.baseCtx
	}
	if err := event.Validate(); err != nil {
		r.logger.Warn("discarding invalid gateway event",
			observability.Component("gateway.router"),
			slog.String("platform", string(event.Platform)),
			observability.Err(err))
		return
	}
	if event.Platform != r.platform {
		r.logger.Warn("discarding event for another platform",
			observability.Component("gateway.router"),
			slog.String("platform", string(event.Platform)),
			slog.String("router_platform", string(r.platform)))
		return
	}
	if r.isClosed() {
		return
	}
	if r.dedupe.Seen(dedupeKey(event), r.now()) {
		return
	}
	if utf8.RuneCountInString(event.Text) > r.maxInboundRunes {
		r.reply(ctx, event, fmt.Sprintf("Message is too long (limit %d characters).", r.maxInboundRunes), false)
		return
	}
	if len(event.Attachments) > r.maxAttachments {
		r.reply(ctx, event, fmt.Sprintf("Too many attachments (limit %d).", r.maxAttachments), false)
		return
	}
	for _, attachment := range event.Attachments {
		limit := r.documentBytes
		if attachment.Kind == AttachmentImage {
			limit = r.imageBytes
		}
		if attachment.Size > limit {
			r.reply(ctx, event, fmt.Sprintf("Attachment %q exceeds the %d MB limit.",
				attachment.FileName, limit>>20), false)
			return
		}
	}

	decision := r.authorizer.Authorize(ctx, event)
	if decision.Cause != nil {
		r.logger.Warn("gateway authorization degraded",
			observability.Component("gateway.router"),
			slog.String("platform", string(event.Platform)),
			slog.String("reason", decision.Reason),
			observability.Err(decision.Cause))
	}
	if !decision.Allowed {
		r.recordDenial(ctx, event, decision.Reason)
		if decision.Reply != "" {
			r.reply(ctx, event, decision.Reply, false)
		}
		return
	}

	key, err := sessionKey(event)
	if err != nil {
		r.logger.Warn("could not build gateway session key",
			observability.Component("gateway.router"),
			slog.String("chat_type", string(event.ChatType)),
			slog.String("chat_id", event.ChatID),
			observability.Err(err))
		return
	}
	item, err := r.ensureBridge(ctx, key, event.ChatID, event.ThreadID)
	if err != nil {
		r.logger.Warn("could not open gateway session",
			observability.Component("gateway.router"),
			slog.String("session_key", key),
			observability.Err(err))
		r.reply(ctx, event, "The agent session is unavailable. Try again in a moment.", false)
		return
	}
	item.updateRoute(event.ChatID, event.ThreadID)
	r.sendTyping(ctx, item)

	if err := r.route(ctx, event, item); err != nil && ctx.Err() == nil {
		r.logger.Warn("gateway message handling failed",
			observability.Component("gateway.router"),
			slog.String("session_key", key),
			observability.Err(err))
		r.reply(ctx, event, "The agent could not process that message. Try again.", false)
	}
}

func (r *Router) route(ctx context.Context, event MessageEvent, item *bridge) error {
	text := strings.TrimSpace(event.Text)
	registry := command.Default()
	invocation, err := registry.Parse(text)
	if err != nil {
		var unknown *command.UnknownCommandError
		var ambiguous *command.AmbiguousCommandError
		switch {
		case errors.Is(err, command.ErrNotCommand):
			return r.submitMessage(ctx, event, item, text, item.queue(), true)
		case errors.As(err, &unknown):
			return r.skillOrUnknown(ctx, event, item, text)
		case errors.As(err, &ambiguous):
			r.reply(ctx, event, fmt.Sprintf("Command /%s is ambiguous.", ambiguous.Prefix), false)
			return nil
		default:
			return err
		}
	}

	switch invocation.Name {
	case command.NameNew:
		return r.newSession(ctx, event, item)
	case command.NameStop:
		return r.stop(ctx, event, item)
	case command.NameStatus:
		return r.status(ctx, event, item)
	case command.NameQueue:
		return r.queue(ctx, event, item, invocation.RawArgs)
	case command.NameApprove:
		return r.approvalCommand(ctx, event, item, invocation.RawArgs, false)
	case command.NameDeny:
		return r.approvalCommand(ctx, event, item, invocation.RawArgs, true)
	case command.NameHelp:
		r.reply(ctx, event, gatewayHelp(), false)
		return nil
	case command.NameModel:
		return r.modelCommand(ctx, event, item, invocation.RawArgs)
	case command.NameSkills, command.NameMemory, command.NameCompact,
		command.NameResume, command.NameExit:
		return r.unavailableCommand(ctx, event, item, invocation)
	default:
		r.reply(ctx, event, fmt.Sprintf("/%s is not available in the gateway.", invocation.Name), false)
		return nil
	}
}

func (r *Router) submitMessage(ctx context.Context, event MessageEvent, item *bridge, text string, queue bool, includeAttachments bool) error {
	var parts []model.ContentPart
	if includeAttachments {
		var err error
		text, parts, err = r.prepareInboundContent(ctx, event, text)
		if err != nil {
			return err
		}
	}
	if strings.TrimSpace(text) == "" && len(parts) == 0 {
		r.reply(ctx, event, "Send a message or attach a file.", false)
		return nil
	}
	var submitted Submitted
	var err error
	if len(parts) > 0 {
		contentRuntime, ok := r.runtime.(ContentRuntime)
		if !ok {
			r.reply(ctx, event, "This runtime does not support attachments; update `shelton serve`.", false)
			return nil
		}
		submitted, err = contentRuntime.SubmitContent(ctx, item.key, text, parts, queue)
	} else {
		submitted, err = r.runtime.Submit(ctx, item.key, text, queue)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		r.reply(ctx, event, "The agent could not accept this message: "+shortError(err), false)
		return nil
	}
	item.setSessionID(submitted.SessionID)
	return nil
}

func (r *Router) skillOrUnknown(ctx context.Context, event MessageEvent, item *bridge, text string) error {
	name, args, ok := splitSkill(text)
	if ok {
		expanded, found, err := r.runtime.SkillCommand(ctx, name, args)
		if err != nil {
			return err
		}
		if found {
			return r.submitMessage(ctx, event, item, expanded, item.queue(), true)
		}
	}
	r.reply(ctx, event, fmt.Sprintf("Unknown command /%s. Send /help for available commands.", name), false)
	return nil
}

func splitSkill(text string) (name, args string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		return "", "", false
	}
	rest := strings.TrimPrefix(trimmed, "/")
	if index := strings.IndexAny(rest, " \t\r\n"); index >= 0 {
		return rest[:index], strings.TrimSpace(rest[index:]), true
	}
	return rest, "", true
}

func (r *Router) newSession(ctx context.Context, event MessageEvent, item *bridge) error {
	sessionID, err := r.runtime.NewSession(ctx, item.key)
	if err != nil {
		return err
	}
	r.dropBridge(item.key)
	item.setQueue(false)
	if _, err := r.ensureBridge(ctx, item.key, event.ChatID, event.ThreadID); err != nil {
		r.logger.Warn("could not subscribe to the new gateway session",
			observability.Component("gateway.router"),
			slog.String("session_key", item.key),
			observability.Err(err))
	}
	r.reply(ctx, event, "Started a new session: "+sessionID, false)
	return nil
}

func (r *Router) stop(ctx context.Context, event MessageEvent, item *bridge) error {
	stopped, err := r.runtime.Interrupt(ctx, item.key)
	if err != nil {
		return err
	}
	if stopped {
		r.reply(ctx, event, "Stopping the current turn.", false)
	} else {
		r.reply(ctx, event, "Nothing is running.", false)
	}
	return nil
}

func (r *Router) status(ctx context.Context, event MessageEvent, item *bridge) error {
	status, err := r.runtime.SessionStatus(ctx, item.key)
	if err != nil {
		return err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "session: %s\n", status.SessionID)
	fmt.Fprintf(&out, "state: %s\n", status.State)
	fmt.Fprintf(&out, "queue mode: %s\n", onOff(item.queue()))
	fmt.Fprintf(&out, "queued: %d\n", status.Queued)
	fmt.Fprintf(&out, "model: %s\n", status.Model)
	fmt.Fprintf(&out, "session status: %s\n", status.Status)
	fmt.Fprintf(&out, "messages: %d\n", status.Messages)
	fmt.Fprintf(&out, "pending approvals: %d\n", len(status.PendingApprovals))
	for _, pending := range status.PendingApprovals {
		fmt.Fprintf(&out, "  %s: %s: %s\n", pending.ID, pending.ToolName,
			truncateRunes(pending.Command, 200))
	}
	r.reply(ctx, event, strings.TrimRight(out.String(), "\n"), false)
	return nil
}

func (r *Router) queue(ctx context.Context, event MessageEvent, item *bridge, rawArgs string) error {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		enabled := !item.queue()
		item.setQueue(enabled)
		if enabled {
			r.reply(ctx, event, "Queue mode on: new messages wait for the current turn.", false)
		} else {
			r.reply(ctx, event, "Queue mode off: new messages interrupt the current turn.", false)
		}
		return nil
	}
	return r.submitMessage(ctx, event, item, rawArgs, true, true)
}

func (r *Router) modelCommand(ctx context.Context, event MessageEvent, item *bridge, rawArgs string) error {
	status, err := r.runtime.SessionStatus(ctx, item.key)
	if err != nil {
		return err
	}
	if strings.TrimSpace(rawArgs) == "" {
		r.reply(ctx, event, "model: "+status.Model, false)
		return nil
	}
	if busy(status) {
		r.reply(ctx, event, "The session is busy. Send /stop before changing the model.", false)
		return nil
	}
	r.reply(ctx, event,
		"Changing the model from Telegram is not available yet. Use `shelton chat` or `shelton attach`.", false)
	return nil
}

func (r *Router) unavailableCommand(ctx context.Context, event MessageEvent, item *bridge, invocation command.Invocation) error {
	switch invocation.Name {
	case command.NameCompact, command.NameResume:
		status, err := r.runtime.SessionStatus(ctx, item.key)
		if err == nil && busy(status) {
			r.reply(ctx, event, fmt.Sprintf("The session is busy. Send /stop before /%s.", invocation.Name), false)
			return nil
		}
	case command.NameExit:
		r.reply(ctx, event, "The gateway stays connected. Use /stop to cancel a running turn.", false)
		return nil
	}
	r.reply(ctx, event, fmt.Sprintf("/%s is not available on the Telegram gateway yet. Use `shelton chat`.", invocation.Name), false)
	return nil
}

func (r *Router) approvalCommand(ctx context.Context, event MessageEvent, item *bridge, rawArgs string, deny bool) error {
	status, err := r.runtime.SessionStatus(ctx, item.key)
	if err != nil {
		return err
	}
	pending := status.PendingApprovals
	if len(pending) == 0 {
		r.reply(ctx, event, "There is no pending approval for this chat.", false)
		return nil
	}

	fields := strings.Fields(rawArgs)
	decision := "deny"
	id := ""
	if deny {
		if len(fields) > 1 {
			r.reply(ctx, event, "usage: /deny [id]", false)
			return nil
		}
		if len(fields) == 1 {
			id = fields[0]
		}
	} else {
		if len(fields) > 2 {
			r.reply(ctx, event, "usage: /approve [id] [once|session|always|confirm]", false)
			return nil
		}
		decision = "once"
		switch len(fields) {
		case 1:
			if isApprovalDecision(fields[0]) {
				decision = strings.ToLower(fields[0])
			} else {
				id = fields[0]
			}
		case 2:
			id = fields[0]
			decision = strings.ToLower(fields[1])
		}
		if !isApprovalDecision(decision) {
			r.reply(ctx, event, fmt.Sprintf("Unsupported approval decision %q.", decision), false)
			return nil
		}
	}
	if id == "" {
		if len(pending) != 1 {
			r.reply(ctx, event, "More than one approval is pending; include the approval id.", false)
			return nil
		}
		id = pending[0].ID
	}
	if !containsApproval(pending, id) {
		r.reply(ctx, event, "No pending approval with that id belongs to this chat.", false)
		return nil
	}

	result, err := r.runtime.ResolveApproval(ctx, id, decision)
	if err != nil {
		return err
	}
	if result.ConfirmationRequired {
		r.reply(ctx, event, fmt.Sprintf("Reply `/approve %s confirm` to persist this command.", result.ApprovalID), true)
		return nil
	}
	r.reply(ctx, event, fmt.Sprintf("Approval %s: %s.", result.ApprovalID, result.Decision), false)
	return nil
}

func isApprovalDecision(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "once", "session", "always", "confirm":
		return true
	default:
		return false
	}
}

func containsApproval(pending []PendingApproval, id string) bool {
	for _, item := range pending {
		if item.ID == id {
			return true
		}
	}
	return false
}

func busy(status SessionStatus) bool {
	return status.State != "" && status.State != "idle" || status.Queued > 0
}

// recordDenial forwards one denial to the audit sink without letting a faulty
// sink break message routing.
func (r *Router) recordDenial(ctx context.Context, event MessageEvent, reason string) {
	if r.audit == nil {
		return
	}
	defer func() {
		if value := recover(); value != nil {
			r.logger.Warn("gateway audit sink panicked",
				observability.Component("gateway.router"),
				slog.Any("panic", value))
		}
	}()
	r.audit.GatewayDenied(context.WithoutCancel(ctx), event, reason)
}

func (r *Router) reply(ctx context.Context, event MessageEvent, text string, markdown bool) {
	if strings.TrimSpace(text) == "" {
		return
	}
	err := r.delivery.Send(ctx, OutboundMessage{
		ChatID:   event.ChatID,
		ThreadID: event.ThreadID,
		ReplyTo:  event.MessageID,
		Text:     text,
		Markdown: markdown,
	})
	if err != nil && ctx.Err() == nil {
		r.logger.Warn("could not send gateway reply",
			observability.Component("gateway.router"),
			slog.String("platform", string(event.Platform)),
			slog.String("chat_id", event.ChatID),
			observability.Err(err))
	}
}

func (r *Router) sendTyping(ctx context.Context, item *bridge) {
	notifier, ok := r.adapter.(TypingNotifier)
	if !ok || !r.adapter.Capabilities().Typing {
		return
	}
	chatID, threadID := item.route()
	typingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = notifier.Typing(typingCtx, chatID, threadID)
}

func (r *Router) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

func (r *Router) prepareInboundContent(ctx context.Context, event MessageEvent, text string) (string, []model.ContentPart, error) {
	return PrepareInboundContent(ctx, event, text, InboundAttachmentOptions{
		Fetcher:         r.fetcher,
		InboxDir:        r.inboxDir,
		Importer:        r.importer,
		ImageBytes:      r.imageBytes,
		DocumentBytes:   r.documentBytes,
		DownloadTimeout: r.downloadTimeout,
		Logger:          r.logger,
	})
}

func sessionKey(event MessageEvent) (string, error) {
	parts := []string{"gw", string(event.Platform), string(event.ChatType), event.ChatID}
	if strings.TrimSpace(event.ThreadID) != "" {
		parts = append(parts, event.ThreadID)
	}
	return session.BuildKey(parts...)
}

func dedupeKey(event MessageEvent) string {
	return strings.Join([]string{
		string(event.Platform), string(event.ChatType), event.ChatID, event.ThreadID, event.MessageID,
	}, ":")
}

func gatewayHelp() string {
	return strings.TrimSpace(`Shelton gateway commands:
/new - start a new session (cancels a running turn)
/stop - cancel the current turn
/status - session, model, queue and approval status
/queue [message] - toggle queue mode, or queue a message
/approve [id] [once|session|always|confirm] - approve a pending command
/deny [id] - deny a pending command
/help - show this help
/<skill> [args] - apply an installed skill

Messages without a command interrupt a running turn unless queue mode is on.
/model, /skills, /memory, /compact and /resume are not available on Telegram yet.`)
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func truncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

func shortError(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	if len(message) > 300 {
		message = message[:300] + "..."
	}
	return message
}
