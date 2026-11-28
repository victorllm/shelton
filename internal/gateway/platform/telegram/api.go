package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
)

const (
	maxAPIResponseBytes = 8 << 20
	// Telegram Bot API limits: photos are 10 MB, bot downloads are 20 MB and
	// documents sent by bots are 50 MB.
	maxPhotoBytes    = 10 << 20
	maxDocumentBytes = 50 << 20
	tokenPlaceholder = "<redacted>"
)

// APIError is a sanitized Telegram API or transport failure. Its Error text
// never contains the bot token.
type APIError struct {
	Method      string
	Code        int
	Description string
	retryable   bool
	retryAfter  time.Duration
}

// Error implements error.
func (e *APIError) Error() string {
	if e == nil {
		return "telegram: <nil>"
	}
	method := e.Method
	if method == "" {
		method = "request"
	}
	if e.Code > 0 {
		return fmt.Sprintf("telegram %s: %s (code %d)", method, e.Description, e.Code)
	}
	return fmt.Sprintf("telegram %s: %s", method, e.Description)
}

// Retryable reports whether a retry may succeed.
func (e *APIError) Retryable() bool { return e != nil && e.retryable }

// RetryAfter reports the platform-requested delay (HTTP 429).
func (e *APIError) RetryAfter() time.Duration {
	if e == nil {
		return 0
	}
	return e.retryAfter
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	ErrorCode   int             `json:"error_code"`
	Parameters  *struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

type getMeResult struct {
	ID       int64  `json:"id"`
	IsBot    bool   `json:"is_bot"`
	Username string `json:"username"`
}

type getUpdatesPayload struct {
	Offset         int64    `json:"offset,omitempty"`
	Timeout        int      `json:"timeout,omitempty"`
	AllowedUpdates []string `json:"allowed_updates,omitempty"`
}

type sendMessagePayload struct {
	ChatID          string           `json:"chat_id"`
	Text            string           `json:"text"`
	MessageThreadID *int64           `json:"message_thread_id,omitempty"`
	ParseMode       string           `json:"parse_mode,omitempty"`
	ReplyParameters *replyParameters `json:"reply_parameters,omitempty"`
}

type replyParameters struct {
	MessageID                int64 `json:"message_id"`
	AllowSendingWithoutReply bool  `json:"allow_sending_without_reply"`
}

type sentMessage struct {
	MessageID int64 `json:"message_id"`
}

func (a *Adapter) getMe(ctx context.Context) (getMeResult, error) {
	var result getMeResult
	err := a.call(ctx, "getMe", struct{}{}, &result)
	return result, err
}

func (a *Adapter) getUpdates(ctx context.Context, offset int64) ([]update, error) {
	payload := getUpdatesPayload{
		Offset:         offset,
		Timeout:        int(a.pollTimeout / time.Second),
		AllowedUpdates: []string{"message"},
	}
	var updates []update
	err := a.call(ctx, "getUpdates", payload, &updates)
	return updates, err
}

func (a *Adapter) sendText(ctx context.Context, message gateway.OutboundMessage) (gateway.Receipt, error) {
	if strings.TrimSpace(message.Text) == "" {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "telegram.send", "message text is empty")
	}
	threadID, err := parseTelegramID(message.ThreadID)
	if err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInvalidInput, "telegram.send", err)
	}
	replyID, err := parseTelegramID(message.ReplyTo)
	if err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInvalidInput, "telegram.send", err)
	}
	payload := sendMessagePayload{
		ChatID:          message.ChatID,
		Text:            message.Text,
		MessageThreadID: threadID,
	}
	if message.Markdown {
		payload.ParseMode = "Markdown"
	}
	if replyID != nil {
		payload.ReplyParameters = &replyParameters{
			MessageID:                *replyID,
			AllowSendingWithoutReply: true,
		}
	}
	var result sentMessage
	if err := a.call(ctx, "sendMessage", payload, &result); err != nil {
		return gateway.Receipt{}, err
	}
	return gateway.Receipt{MessageIDs: []string{strconv.FormatInt(result.MessageID, 10)}}, nil
}

func (a *Adapter) sendAttachment(ctx context.Context, message gateway.OutboundMessage, attachment gateway.OutboundAttachment) (gateway.Receipt, error) {
	path := strings.TrimSpace(attachment.Path)
	if path == "" {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "telegram.send", "attachment path is empty")
	}
	info, err := os.Stat(path)
	if err != nil {
		return gateway.Receipt{}, model.WrapErrorf(model.CodeInvalidInput, "telegram.send", err,
			"stat attachment %q", filepath.Base(path))
	}
	if !info.Mode().IsRegular() {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "telegram.send",
			fmt.Sprintf("attachment %q is not a regular file", filepath.Base(path)))
	}
	if info.Size() > maxDocumentBytes {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "telegram.send",
			fmt.Sprintf("attachment %q exceeds the %d MB limit", filepath.Base(path), maxDocumentBytes>>20))
	}
	fileName := strings.TrimSpace(attachment.FileName)
	if fileName == "" {
		fileName = filepath.Base(path)
	}
	asDocument := attachment.Document || !isPhoto(path, attachment.MIMEType) || info.Size() > maxPhotoBytes

	method := "sendDocument"
	field := "document"
	if !asDocument {
		method = "sendPhoto"
		field = "photo"
	}
	receipt, err := a.sendMultipart(ctx, method, field, path, fileName, message)
	if err == nil {
		return receipt, nil
	}
	if method == "sendPhoto" && isBadRequest(err) {
		// Telegram rejects some images that are otherwise valid documents.
		return a.sendMultipart(ctx, "sendDocument", "document", path, fileName, message)
	}
	return gateway.Receipt{}, err
}

func (a *Adapter) sendMultipart(ctx context.Context, method, field, path, fileName string, message gateway.OutboundMessage) (gateway.Receipt, error) {
	threadID, err := parseTelegramID(message.ThreadID)
	if err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInvalidInput, "telegram.send", err)
	}
	replyID, err := parseTelegramID(message.ReplyTo)
	if err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInvalidInput, "telegram.send", err)
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("chat_id", message.ChatID); err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInternal, "telegram.send", err)
	}
	if threadID != nil {
		if err := writer.WriteField("message_thread_id", strconv.FormatInt(*threadID, 10)); err != nil {
			return gateway.Receipt{}, model.WrapError(model.CodeInternal, "telegram.send", err)
		}
	}
	if replyID != nil {
		encoded, err := json.Marshal(replyParameters{
			MessageID:                *replyID,
			AllowSendingWithoutReply: true,
		})
		if err != nil {
			return gateway.Receipt{}, model.WrapError(model.CodeInternal, "telegram.send", err)
		}
		if err := writer.WriteField("reply_parameters", string(encoded)); err != nil {
			return gateway.Receipt{}, model.WrapError(model.CodeInternal, "telegram.send", err)
		}
	}
	part, err := writer.CreateFormFile(field, fileName)
	if err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInternal, "telegram.send", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return gateway.Receipt{}, model.WrapErrorf(model.CodeInvalidInput, "telegram.send", err,
			"open attachment %q", filepath.Base(path))
	}
	if _, err := io.Copy(part, io.LimitReader(file, maxDocumentBytes+1)); err != nil {
		_ = file.Close()
		return gateway.Receipt{}, model.WrapErrorf(model.CodeInternal, "telegram.send", err,
			"read attachment %q", filepath.Base(path))
	}
	if err := file.Close(); err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInternal, "telegram.send", err)
	}
	if err := writer.Close(); err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInternal, "telegram.send", err)
	}

	var result sentMessage
	if err := a.do(ctx, method, writer.FormDataContentType(), body.Bytes(), &result); err != nil {
		return gateway.Receipt{}, err
	}
	return gateway.Receipt{MessageIDs: []string{strconv.FormatInt(result.MessageID, 10)}}, nil
}

// FetchAttachment resolves a Telegram file id and streams the file into w,
// enforcing limit bytes. The bot token is part of the download URL and is
// redacted from every error.
func (a *Adapter) FetchAttachment(ctx context.Context, attachment gateway.Attachment, w io.Writer, limit int64) (int64, error) {
	if w == nil {
		return 0, model.NewError(model.CodeInvalidInput, "telegram.fetch", "writer is nil")
	}
	if limit <= 0 {
		return 0, model.NewError(model.CodeInvalidInput, "telegram.fetch", "size limit must be positive")
	}
	var file getFileResult
	if err := a.call(ctx, "getFile", struct {
		FileID string `json:"file_id"`
	}{FileID: attachment.FileID}, &file); err != nil {
		return 0, err
	}
	if file.FilePath == "" {
		return 0, &APIError{Method: "getFile", Description: "response did not include a file path"}
	}
	if file.FileSize > limit {
		return 0, model.NewError(model.CodeInvalidInput, "telegram.fetch",
			fmt.Sprintf("file is %d bytes, limit is %d", file.FileSize, limit))
	}
	url := a.fileURL(file.FilePath)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, model.NewError(model.CodeInternal, "telegram.fetch", a.sanitize(err.Error()))
	}
	response, err := a.httpClient.Do(request)
	if err != nil {
		return 0, a.transportError("download", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return 0, &APIError{
			Method:      "download",
			Code:        response.StatusCode,
			Description: "file download failed",
			retryable:   response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500,
		}
	}
	written, err := io.Copy(w, io.LimitReader(response.Body, limit+1))
	if err != nil {
		return written, model.NewError(model.CodeInternal, "telegram.fetch", a.sanitize(err.Error()))
	}
	if written > limit {
		return written, model.NewError(model.CodeInvalidInput, "telegram.fetch",
			fmt.Sprintf("download exceeded the %d byte limit", limit))
	}
	return written, nil
}

// Typing sends a best-effort typing indicator.
func (a *Adapter) Typing(ctx context.Context, chatID, threadID string) error {
	thread, err := parseTelegramID(threadID)
	if err != nil {
		return model.WrapError(model.CodeInvalidInput, "telegram.typing", err)
	}
	payload := chatActionPayload{ChatID: chatID, MessageThreadID: thread, Action: "typing"}
	return a.call(ctx, "sendChatAction", payload, nil)
}

func (a *Adapter) call(ctx context.Context, method string, payload any, result any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return model.WrapError(model.CodeInternal, "telegram.api", err)
	}
	return a.do(ctx, method, "application/json", body, result)
}

func (a *Adapter) do(ctx context.Context, method, contentType string, body []byte, result any) error {
	url := a.apiURL(method)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return model.NewError(model.CodeInternal, "telegram.api", a.sanitize(err.Error()))
	}
	request.Header.Set("Content-Type", contentType)
	response, err := a.httpClient.Do(request)
	if err != nil {
		return a.transportError(method, err)
	}
	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxAPIResponseBytes+1))
	if err != nil {
		return model.NewError(model.CodeInternal, "telegram.api", a.sanitize(err.Error()))
	}
	if len(raw) > maxAPIResponseBytes {
		return &APIError{Method: method, Code: response.StatusCode, Description: "response is too large"}
	}
	var envelope apiResponse
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return &APIError{
				Method:      method,
				Code:        response.StatusCode,
				Description: "response is not valid JSON",
				retryable:   response.StatusCode >= 500,
			}
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 || !envelope.OK {
		code := envelope.ErrorCode
		if code == 0 {
			code = response.StatusCode
		}
		description := strings.TrimSpace(envelope.Description)
		if description == "" {
			description = http.StatusText(response.StatusCode)
		}
		apiErr := &APIError{
			Method:      method,
			Code:        code,
			Description: a.sanitize(description),
			retryable:   code == http.StatusTooManyRequests || code >= 500,
		}
		if envelope.Parameters != nil && envelope.Parameters.RetryAfter > 0 {
			apiErr.retryAfter = time.Duration(envelope.Parameters.RetryAfter) * time.Second
		}
		return apiErr
	}
	if result != nil && len(envelope.Result) > 0 {
		if err := json.Unmarshal(envelope.Result, result); err != nil {
			return &APIError{Method: method, Description: "result has an unexpected shape"}
		}
	}
	return nil
}

func (a *Adapter) transportError(method string, err error) error {
	return &APIError{
		Method:      method,
		Description: "request failed: " + a.sanitize(err.Error()),
		retryable:   true,
	}
}

func (a *Adapter) apiURL(method string) string {
	return a.baseURL + "/bot" + a.token + "/" + method
}

func (a *Adapter) fileURL(filePath string) string {
	return a.baseURL + "/file/bot" + a.token + "/" + strings.TrimLeft(filePath, "/")
}

func (a *Adapter) sanitize(value string) string {
	if a.token == "" {
		return value
	}
	return strings.ReplaceAll(value, a.token, tokenPlaceholder)
}

func parseTelegramID(raw string) (*int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return nil, fmt.Errorf("invalid Telegram id %q", raw)
	}
	return &value, nil
}

func isPhoto(path, mimeType string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType)), "image/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
		return true
	default:
		return false
	}
}

func isBadRequest(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == http.StatusBadRequest
}
