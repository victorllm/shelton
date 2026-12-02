// Package telegram implements the Telegram Bot API adapter for Shelton's
// gateway (design.md §13.7). It uses long polling and normalizes private,
// group and forum-topic messages before handing them to the gateway router.
package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// PlatformName is the adapter name used in session keys.
	PlatformName = "telegram"
	// DefaultBaseURL is the public Bot API endpoint.
	DefaultBaseURL = "https://api.telegram.org"
	defaultPoll    = 25 * time.Second
	maxPoll        = 50 * time.Second
	maxBackoff     = 30 * time.Second
)

// Options configures the adapter. Token should come from the profile .env and
// must never be logged.
type Options struct {
	Token               string
	BaseURL             string
	HTTPClient          *http.Client
	PollTimeout         time.Duration
	GroupRequireMention bool
	Logger              *slog.Logger
}

// Adapter is one Telegram bot connection.
type Adapter struct {
	token               string
	baseURL             string
	httpClient          *http.Client
	pollTimeout         time.Duration
	groupRequireMention bool
	logger              *slog.Logger
	now                 func() time.Time

	mu          sync.Mutex
	state       adapterState
	cancel      context.CancelFunc
	done        chan struct{}
	started     chan struct{}
	botUsername string
}

type adapterState int

const (
	stateStopped adapterState = iota
	stateStarting
	stateRunning
)

// New validates options and builds an adapter. It performs no network I/O.
func New(options Options) (*Adapter, error) {
	token := strings.TrimSpace(options.Token)
	if token == "" {
		return nil, model.NewError(model.CodeInvalidInput, "telegram.new", "bot token is empty")
	}
	if !validToken(token) {
		return nil, model.NewError(model.CodeInvalidInput, "telegram.new",
			"bot token contains unsupported characters")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(options.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, model.NewError(model.CodeInvalidInput, "telegram.new",
			fmt.Sprintf("invalid Telegram API base URL %q", baseURL))
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, model.NewError(model.CodeInvalidInput, "telegram.new",
			"Telegram API base URL must not contain a query or fragment")
	}
	pollTimeout := options.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = defaultPoll
	}
	if pollTimeout > maxPoll {
		pollTimeout = maxPoll
	}
	httpClient := options.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: pollTimeout + 20*time.Second}
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Adapter{
		token:               token,
		baseURL:             baseURL,
		httpClient:          httpClient,
		pollTimeout:         pollTimeout,
		groupRequireMention: options.GroupRequireMention,
		logger:              logger,
		now:                 time.Now,
		state:               stateStopped,
	}, nil
}

// Name implements gateway.PlatformAdapter.
func (a *Adapter) Name() string { return PlatformName }

// Capabilities implements gateway.PlatformAdapter. Telegram text messages are
// limited to 4096 UTF-16 code units, while the gateway splits by rune. A
// 2000-rune cap guarantees the encoded text stays under the limit even when
// every rune is outside the BMP (two UTF-16 code units).
func (a *Adapter) Capabilities() gateway.Capabilities {
	return gateway.Capabilities{
		MaxTextLength: 2000,
		Markdown:      true,
		Media:         true,
		Threads:       true,
		Edit:          false,
		Typing:        true,
		// Approvals and commands are carried as text and parsed by the gateway.
		Approval: true,
		Commands: true,
	}
}

// Start validates the token with getMe and starts long polling. It returns
// once the polling goroutine is running; Stop cancels it.
func (a *Adapter) Start(ctx context.Context, sink gateway.InboundSink) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "telegram.start", "context is nil")
	}
	if sink == nil {
		return model.NewError(model.CodeInvalidInput, "telegram.start", "inbound sink is nil")
	}

	a.mu.Lock()
	if a.state != stateStopped {
		a.mu.Unlock()
		return model.NewError(model.CodeConflict, "telegram.start", "Telegram adapter is already running")
	}
	a.state = stateStarting
	a.started = make(chan struct{})
	loopCtx, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	a.mu.Unlock()

	me, err := a.getMe(loopCtx)
	if err != nil {
		a.resetStart(err)
		return err
	}
	if strings.TrimSpace(me.Username) == "" {
		a.resetStart(nil)
		return model.NewError(model.CodeUnavailable, "telegram.start",
			"Telegram getMe returned no bot username; cannot apply group mention rules")
	}

	done := make(chan struct{})
	a.mu.Lock()
	a.state = stateRunning
	a.botUsername = me.Username
	a.done = done
	a.mu.Unlock()
	go a.pollLoop(loopCtx, sink, done)
	a.finishStart()
	a.logger.Info("telegram adapter started",
		observability.Component("gateway.telegram"),
		slog.String("bot", "@"+me.Username))
	return nil
}

func (a *Adapter) resetStart(cause error) {
	if cause != nil && !errors.Is(cause, context.Canceled) {
		a.logger.Warn("telegram adapter start failed",
			observability.Component("gateway.telegram"),
			observability.Err(cause))
	}
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.state = stateStopped
	a.mu.Unlock()
	a.finishStart()
}

func (a *Adapter) finishStart() {
	a.mu.Lock()
	started := a.started
	a.started = nil
	a.mu.Unlock()
	if started != nil {
		close(started)
	}
}

// Stop cancels polling and waits for the loop to exit. It is safe to call
// when the adapter never started.
func (a *Adapter) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.Lock()
	if a.state == stateStopped {
		a.mu.Unlock()
		return nil
	}
	cancel := a.cancel
	started := a.started
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if started != nil {
		select {
		case <-started:
		case <-ctx.Done():
			return model.WrapError(model.CodeCanceled, "telegram.stop", ctx.Err())
		}
	}

	a.mu.Lock()
	done := a.done
	a.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return model.WrapError(model.CodeCanceled, "telegram.stop", ctx.Err())
		}
	}

	a.mu.Lock()
	a.state = stateStopped
	a.cancel = nil
	a.done = nil
	a.mu.Unlock()
	return nil
}

func (a *Adapter) pollLoop(ctx context.Context, sink gateway.InboundSink, done chan struct{}) {
	defer close(done)
	defer func() {
		if value := recover(); value != nil {
			_ = observability.Recover(value, a.logger, "gateway.telegram")
		}
	}()

	offset := int64(0)
	backoff := time.Second
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		updates, err := a.getUpdates(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			delay := backoff
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.RetryAfter() > delay {
				delay = apiErr.RetryAfter()
			}
			a.logger.Warn("telegram long poll failed",
				observability.Component("gateway.telegram"),
				slog.Duration("retry_in", delay),
				observability.Err(err))
			if !sleepContext(ctx, delay) {
				return
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}
		backoff = time.Second
		for _, raw := range updates {
			if raw.UpdateID >= offset {
				offset = raw.UpdateID + 1
			}
			event, ok := normalize(raw, a.botUsername, a.groupRequireMention, a.now())
			if !ok {
				continue
			}
			// Long polling has no per-update acknowledgement: the offset is the
			// acknowledgement. A result-aware sink therefore only observes the
			// failure (and health); redelivery cannot be requested from Telegram.
			if err := observability.Protect(a.logger, "gateway.telegram", func() error {
				if resultSink, ok := sink.(gateway.InboundResultSink); ok {
					return resultSink.DeliverResult(ctx, event)
				}
				sink.Deliver(ctx, event)
				return nil
			}); err != nil {
				a.logger.Warn("telegram inbound event was not accepted",
					observability.Component("gateway.telegram"),
					slog.String("platform_message_id", event.MessageID),
					observability.Err(err))
			}
		}
	}
}

// Send implements gateway.PlatformAdapter. At most one attachment is sent per
// call; Delivery splits batches into individual sends.
func (a *Adapter) Send(ctx context.Context, message gateway.OutboundMessage) (gateway.Receipt, error) {
	if ctx == nil {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "telegram.send", "context is nil")
	}
	if len(message.Attachments) > 1 {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "telegram.send",
			"Telegram sends support at most one attachment per call")
	}
	if len(message.Attachments) == 0 {
		return a.sendText(ctx, message)
	}
	receipt, err := a.sendAttachment(ctx, message, message.Attachments[0])
	if err != nil {
		return gateway.Receipt{}, err
	}
	if strings.TrimSpace(message.Text) != "" {
		textReceipt, textErr := a.sendText(ctx, message)
		if textErr != nil {
			return receipt, textErr
		}
		receipt.MessageIDs = append(receipt.MessageIDs, textReceipt.MessageIDs...)
	}
	return receipt, nil
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func validToken(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r == ':', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}
