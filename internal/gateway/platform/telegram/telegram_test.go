package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shelton/internal/gateway"
)

const (
	testToken = "123456:TEST-token_abc"
	testBot   = "shelton_test_bot"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newTestAdapter(t *testing.T, handler http.Handler) (*Adapter, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	adapter, err := New(Options{
		Token:       testToken,
		BaseURL:     server.URL,
		HTTPClient:  server.Client(),
		PollTimeout: time.Second,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return adapter, server
}

func writeOK(w http.ResponseWriter, result string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true,"result":`+result+`}`)
}

func writeAPIError(w http.ResponseWriter, status, code int, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	payload, _ := json.Marshal(map[string]any{
		"ok": false, "error_code": code, "description": description,
	})
	_, _ = w.Write(payload)
}

func TestNormalizePrivate(t *testing.T) {
	raw := update{
		UpdateID: 7,
		Message: &message{
			MessageID: 11,
			Date:      1_800_000_000,
			Chat:      chat{ID: 100, Type: "private"},
			From:      &user{ID: 42, FirstName: "Alice", LastName: "Smith", Username: "alice"},
			Text:      "  hello  ",
		},
	}
	event, ok := normalize(raw, testBot, true, time.Unix(0, 0))
	if !ok {
		t.Fatal("private message was dropped")
	}
	if event.Platform != gateway.PlatformTelegram || event.ChatType != gateway.ChatPrivate {
		t.Errorf("platform/chat = %q/%q", event.Platform, event.ChatType)
	}
	if event.ChatID != "100" || event.UserID != "42" || event.MessageID != "11" {
		t.Errorf("ids = %q/%q/%q", event.ChatID, event.UserID, event.MessageID)
	}
	if event.UserName != "alice" {
		t.Errorf("user name = %q", event.UserName)
	}
	if event.Text != "hello" {
		t.Errorf("text = %q", event.Text)
	}
	if event.ThreadID != "" || event.ReplyTo != "" {
		t.Errorf("thread/reply = %q/%q", event.ThreadID, event.ReplyTo)
	}
	if want := time.Unix(1_800_000_000, 0).UTC(); !event.ReceivedAt.Equal(want) {
		t.Errorf("received at = %v, want %v", event.ReceivedAt, want)
	}
}

func TestNormalizeDisplayNameFallsBack(t *testing.T) {
	raw := update{Message: &message{
		MessageID: 1,
		Chat:      chat{ID: 1, Type: "private"},
		From:      &user{ID: 42, FirstName: "Bob", LastName: "Jones"},
		Text:      "hi",
	}}
	event, ok := normalize(raw, testBot, true, time.Now())
	if !ok || event.UserName != "Bob Jones" {
		t.Fatalf("event = %+v, ok = %v", event, ok)
	}

	raw.Message.From = &user{ID: 42}
	event, ok = normalize(raw, testBot, true, time.Now())
	if !ok || event.UserName != "42" {
		t.Fatalf("event = %+v, ok = %v", event, ok)
	}
}

func TestNormalizeGroupMentions(t *testing.T) {
	group := func(text string) update {
		return update{Message: &message{
			MessageID: 1,
			Chat:      chat{ID: -100, Type: "supergroup"},
			From:      &user{ID: 42, Username: "alice"},
			Text:      text,
		}}
	}

	event, ok := normalize(group("hello @Shelton_Test_Bot"), testBot, true, time.Now())
	if !ok || event.ChatType != gateway.ChatGroup || event.Text != "hello" {
		t.Fatalf("mentioned group message = %+v, ok = %v", event, ok)
	}

	if _, ok := normalize(group("hello without mention"), testBot, true, time.Now()); ok {
		t.Fatal("unmentioned group message was accepted while mention is required")
	}

	event, ok = normalize(group("hello without mention"), testBot, false, time.Now())
	if !ok || event.Text != "hello without mention" {
		t.Fatalf("unmentioned group message with mention disabled = %+v, ok = %v", event, ok)
	}

	event, ok = normalize(group("/status"), testBot, true, time.Now())
	if !ok || event.Text != "/status" {
		t.Fatalf("group command = %+v, ok = %v", event, ok)
	}

	event, ok = normalize(group("/status@"+strings.ToUpper(testBot)), testBot, true, time.Now())
	if !ok || event.Text != "/status" {
		t.Fatalf("suffixed group command = %+v, ok = %v", event, ok)
	}

	if _, ok := normalize(group("/status@other_bot"), testBot, true, time.Now()); ok {
		t.Fatal("command addressed to another bot was accepted")
	}

	if _, ok := normalize(group("@"+testBot), testBot, true, time.Now()); ok {
		t.Fatal("mention-only message was accepted")
	}

	event, ok = normalize(group("mail me at alice@"+testBot+".example"), testBot, false, time.Now())
	if !ok || !strings.Contains(event.Text, "@"+testBot+".example") {
		t.Fatalf("email-like text was mangled: %+v, ok = %v", event, ok)
	}
}

func TestNormalizePrivateDoesNotStripMention(t *testing.T) {
	raw := update{Message: &message{
		MessageID: 1,
		Chat:      chat{ID: 1, Type: "private"},
		From:      &user{ID: 42, Username: "alice"},
		Text:      "hello @" + testBot,
	}}
	event, ok := normalize(raw, testBot, true, time.Now())
	if !ok || event.Text != "hello @"+testBot {
		t.Fatalf("event = %+v, ok = %v", event, ok)
	}
}

func TestNormalizeTopicAndReply(t *testing.T) {
	raw := update{Message: &message{
		MessageID:       9,
		Chat:            chat{ID: -100, Type: "supergroup", IsForum: true},
		From:            &user{ID: 42, Username: "alice"},
		Text:            "@" + testBot + " hi",
		MessageThreadID: 77,
		ReplyToMessage:  &message{MessageID: 5},
	}}
	event, ok := normalize(raw, testBot, true, time.Now())
	if !ok {
		t.Fatal("topic message was dropped")
	}
	if event.ThreadID != "77" || event.ReplyTo != "5" || event.Text != "hi" {
		t.Fatalf("event = %+v", event)
	}
}

func TestNormalizeCaptionAndAttachments(t *testing.T) {
	raw := update{Message: &message{
		MessageID: 3,
		Chat:      chat{ID: 1, Type: "private"},
		From:      &user{ID: 42, Username: "alice"},
		Caption:   "  look  ",
		Photo: []photo{
			{FileID: "small", FileSize: 10},
			{FileID: "large", FileSize: 20},
		},
		Document: &document{FileID: "doc", FileName: "report.pdf", MIMEType: "application/pdf", FileSize: 30},
		Audio:    &audio{FileID: "audio", MIMEType: "audio/ogg", FileSize: 40},
		Video:    &video{FileID: "video", MIMEType: "video/mp4", FileSize: 50},
	}}
	event, ok := normalize(raw, testBot, true, time.Now())
	if !ok || event.Text != "look" {
		t.Fatalf("event = %+v, ok = %v", event, ok)
	}
	if len(event.Attachments) != 4 {
		t.Fatalf("attachments = %+v", event.Attachments)
	}
	if event.Attachments[0].FileID != "large" || event.Attachments[0].Kind != gateway.AttachmentImage ||
		event.Attachments[0].FileName != "photo-3.jpg" {
		t.Errorf("photo = %+v", event.Attachments[0])
	}
	if event.Attachments[1].FileName != "report.pdf" || event.Attachments[1].Kind != gateway.AttachmentDocument {
		t.Errorf("document = %+v", event.Attachments[1])
	}
	if event.Attachments[2].FileName != "audio-3" || event.Attachments[3].FileName != "video-3" {
		t.Errorf("generated names = %q/%q", event.Attachments[2].FileName, event.Attachments[3].FileName)
	}
}

func TestNormalizeDropsUnsupportedMessages(t *testing.T) {
	tests := []struct {
		name string
		raw  update
	}{
		{name: "nil message", raw: update{}},
		{name: "nil sender", raw: update{Message: &message{
			Chat: chat{ID: 1, Type: "private"}, Text: "hi",
		}}},
		{name: "bot sender", raw: update{Message: &message{
			Chat: chat{ID: 1, Type: "private"}, From: &user{ID: 2, IsBot: true}, Text: "hi",
		}}},
		{name: "unknown chat", raw: update{Message: &message{
			Chat: chat{ID: 1, Type: "secret"}, From: &user{ID: 2}, Text: "hi",
		}}},
		{name: "empty", raw: update{Message: &message{
			Chat: chat{ID: 1, Type: "private"}, From: &user{ID: 2},
		}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if event, ok := normalize(test.raw, testBot, false, time.Now()); ok {
				t.Fatalf("message was accepted: %+v", event)
			}
		})
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("empty token was accepted")
	}
	if _, err := New(Options{Token: "bad/token"}); err == nil {
		t.Fatal("token with a slash was accepted")
	}
	for _, baseURL := range []string{"ftp://example.com", "http://example.com?x=1", "http://example.com#f", "://bad"} {
		if _, err := New(Options{Token: testToken, BaseURL: baseURL}); err == nil {
			t.Errorf("base URL %q was accepted", baseURL)
		}
	}
	adapter, err := New(Options{Token: testToken, PollTimeout: time.Hour})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if adapter.pollTimeout != maxPoll {
		t.Errorf("poll timeout = %v, want clamped %v", adapter.pollTimeout, maxPoll)
	}
	if adapter.baseURL != DefaultBaseURL {
		t.Errorf("base URL = %q, want %q", adapter.baseURL, DefaultBaseURL)
	}
}

func TestValidToken(t *testing.T) {
	for _, token := range []string{"1:a", "123456:ABC-def_ghi"} {
		if !validToken(token) {
			t.Errorf("validToken(%q) = false", token)
		}
	}
	for _, token := range []string{"", "a b", "a/b", "a?b", "a.b"} {
		if validToken(token) {
			t.Errorf("validToken(%q) = true", token)
		}
	}
}

func TestAdapterStartPollsAndStops(t *testing.T) {
	var (
		mu       sync.Mutex
		payloads []getUpdatesPayload
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			writeOK(w, `{"id":1,"is_bot":true,"username":"`+testBot+`"}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			var payload getUpdatesPayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			payloads = append(payloads, payload)
			count := len(payloads)
			mu.Unlock()
			if count == 1 {
				writeOK(w, `[{"update_id":5,"message":{"message_id":1,"date":1800000000,`+
					`"chat":{"id":100,"type":"private"},"from":{"id":42,"username":"alice"},"text":"hello"}}]`)
				return
			}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	})
	adapter, _ := newTestAdapter(t, handler)

	events := make(chan gateway.MessageEvent, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, gateway.InboundSinkFunc(func(_ context.Context, event gateway.MessageEvent) {
		events <- event
	})); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := adapter.Start(ctx, gateway.InboundSinkFunc(func(context.Context, gateway.MessageEvent) {})); err == nil {
		t.Fatal("second Start was accepted")
	}

	select {
	case event := <-events:
		if event.ChatID != "100" || event.UserID != "42" || event.Text != "hello" {
			t.Errorf("event = %+v", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no inbound event was delivered")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		count := len(payloads)
		first, second := getUpdatesPayload{}, getUpdatesPayload{}
		if count > 0 {
			first = payloads[0]
		}
		if count > 1 {
			second = payloads[1]
		}
		mu.Unlock()
		if first.Timeout != 1 || len(first.AllowedUpdates) != 1 || first.AllowedUpdates[0] != "message" {
			t.Fatalf("first poll payload = %+v", first)
		}
		if count > 1 {
			if second.Offset != 6 {
				t.Errorf("second poll offset = %d, want 6", second.Offset)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second getUpdates call did not happen")
		}
		time.Sleep(10 * time.Millisecond)
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer stopCancel()
	if err := adapter.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := adapter.Stop(stopCtx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestAdapterStartErrors(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeAPIError(w, http.StatusUnauthorized, http.StatusUnauthorized,
			"unauthorized token "+testToken)
	})
	adapter, _ := newTestAdapter(t, handler)

	if err := adapter.Start(nil, gateway.InboundSinkFunc(func(context.Context, gateway.MessageEvent) {})); err == nil {
		t.Fatal("nil context was accepted")
	}
	if err := adapter.Start(context.Background(), nil); err == nil {
		t.Fatal("nil sink was accepted")
	}
	err := adapter.Start(context.Background(), gateway.InboundSinkFunc(func(context.Context, gateway.MessageEvent) {}))
	if err == nil {
		t.Fatal("Start succeeded with a rejected token")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("error leaked the bot token: %v", err)
	}
	if !strings.Contains(err.Error(), tokenPlaceholder) {
		t.Errorf("error was not redacted: %v", err)
	}

	// A failed start must leave the adapter stoppable and restartable.
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("Stop after failed start: %v", err)
	}
}

func TestAdapterPollErrorsDoNotLogToken(t *testing.T) {
	var getUpdatesCalls atomic.Int32
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			writeOK(w, `{"id":1,"is_bot":true,"username":"`+testBot+`"}`)
			return
		}
		getUpdatesCalls.Add(1)
		writeAPIError(w, http.StatusInternalServerError, http.StatusInternalServerError,
			"failed for token "+testToken)
	}))
	t.Cleanup(server.Close)
	adapter, err := New(Options{
		Token:       testToken,
		BaseURL:     server.URL,
		HTTPClient:  server.Client(),
		PollTimeout: time.Second,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, gateway.InboundSinkFunc(func(context.Context, gateway.MessageEvent) {})); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for getUpdatesCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	_ = adapter.Stop(context.Background())
	deadline = time.Now().Add(time.Second)
	for !strings.Contains(logs.String(), "long poll failed") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if strings.Contains(logs.String(), testToken) {
		t.Fatalf("log leaked the bot token:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), tokenPlaceholder) {
		t.Errorf("log did not show a redacted failure:\n%s", logs.String())
	}
}

func TestAdapterSendText(t *testing.T) {
	var payload sendMessagePayload
	var path string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		writeOK(w, `{"message_id":55}`)
	})
	adapter, _ := newTestAdapter(t, handler)

	receipt, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID:   "100",
		ThreadID: "77",
		ReplyTo:  "42",
		Text:     "*hello*",
		Markdown: true,
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if path != "/bot"+testToken+"/sendMessage" {
		t.Errorf("path = %q", path)
	}
	if payload.ChatID != "100" || payload.Text != "*hello*" || payload.ParseMode != "Markdown" {
		t.Errorf("payload = %+v", payload)
	}
	if payload.MessageThreadID == nil || *payload.MessageThreadID != 77 {
		t.Errorf("thread = %v", payload.MessageThreadID)
	}
	if payload.ReplyParameters == nil || payload.ReplyParameters.MessageID != 42 ||
		!payload.ReplyParameters.AllowSendingWithoutReply {
		t.Errorf("reply = %+v", payload.ReplyParameters)
	}
	if len(receipt.MessageIDs) != 1 || receipt.MessageIDs[0] != "55" {
		t.Errorf("receipt = %+v", receipt)
	}

	if _, err := adapter.Send(context.Background(), gateway.OutboundMessage{ChatID: "100"}); err == nil {
		t.Error("empty text was accepted")
	}
	if _, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID: "100", Text: "hi", ThreadID: "not-a-number",
	}); err == nil {
		t.Error("invalid thread id was accepted")
	}
}

func TestAdapterSendPhotoAndDocument(t *testing.T) {
	var (
		mu       sync.Mutex
		methods  []string
		fileName string
		fields   map[string]string
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := filepath.Base(r.URL.Path)
		mu.Lock()
		methods = append(methods, method)
		mu.Unlock()
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
		}
		fields = map[string]string{}
		for _, key := range []string{"chat_id", "message_thread_id", "reply_parameters"} {
			fields[key] = r.FormValue(key)
		}
		file, header, err := r.FormFile("photo")
		if err == nil {
			fileName = header.Filename
			_, _ = io.Copy(io.Discard, file)
			_ = file.Close()
		}
		writeOK(w, `{"message_id":66}`)
	})
	adapter, _ := newTestAdapter(t, handler)
	dir := t.TempDir()
	imagePath := filepath.Join(dir, "chart.png")
	if err := os.WriteFile(imagePath, []byte("not-really-a-png"), 0o600); err != nil {
		t.Fatalf("write image: %v", err)
	}

	receipt, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID:      "100",
		ThreadID:    "77",
		ReplyTo:     "42",
		Attachments: []gateway.OutboundAttachment{{Path: imagePath}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	mu.Lock()
	gotMethod := methods[len(methods)-1]
	mu.Unlock()
	if gotMethod != "sendPhoto" {
		t.Errorf("method = %q, want sendPhoto", gotMethod)
	}
	if fileName != "chart.png" {
		t.Errorf("file name = %q", fileName)
	}
	if fields["chat_id"] != "100" || fields["message_thread_id"] != "77" {
		t.Errorf("fields = %+v", fields)
	}
	var reply replyParameters
	if err := json.Unmarshal([]byte(fields["reply_parameters"]), &reply); err != nil ||
		reply.MessageID != 42 || !reply.AllowSendingWithoutReply {
		t.Errorf("reply_parameters = %q, %v", fields["reply_parameters"], err)
	}
	if len(receipt.MessageIDs) != 1 || receipt.MessageIDs[0] != "66" {
		t.Errorf("receipt = %+v", receipt)
	}

	// An image forced as a document uses sendDocument.
	methods = nil
	if _, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID: "100", Attachments: []gateway.OutboundAttachment{{Path: imagePath, Document: true}},
	}); err != nil {
		t.Fatalf("Send document: %v", err)
	}
	mu.Lock()
	gotMethod = methods[len(methods)-1]
	mu.Unlock()
	if gotMethod != "sendDocument" {
		t.Errorf("forced method = %q, want sendDocument", gotMethod)
	}

	if _, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID: "100",
		Attachments: []gateway.OutboundAttachment{
			{Path: imagePath}, {Path: imagePath},
		},
	}); err == nil {
		t.Error("multiple attachments were accepted in one call")
	}
	if _, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID: "100", Attachments: []gateway.OutboundAttachment{{Path: filepath.Join(dir, "missing.png")}},
	}); err == nil {
		t.Error("missing attachment was accepted")
	}
}

func TestAdapterPhotoFallsBackToDocument(t *testing.T) {
	var (
		mu      sync.Mutex
		methods []string
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := filepath.Base(r.URL.Path)
		mu.Lock()
		methods = append(methods, method)
		mu.Unlock()
		if method == "sendPhoto" {
			writeAPIError(w, http.StatusBadRequest, http.StatusBadRequest, "wrong file type")
			return
		}
		writeOK(w, `{"message_id":77}`)
	})
	adapter, _ := newTestAdapter(t, handler)
	imagePath := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(imagePath, []byte("x"), 0o600); err != nil {
		t.Fatalf("write image: %v", err)
	}
	if _, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID: "100", Attachments: []gateway.OutboundAttachment{{Path: imagePath}},
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(methods) != 2 || methods[0] != "sendPhoto" || methods[1] != "sendDocument" {
		t.Fatalf("methods = %v, want sendPhoto then sendDocument", methods)
	}
}

func TestAdapterFetchAttachment(t *testing.T) {
	var downloadCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			var payload struct {
				FileID string `json:"file_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload.FileID != "f1" {
				t.Errorf("file id = %q", payload.FileID)
			}
			writeOK(w, `{"file_id":"f1","file_size":5,"file_path":"documents/a.txt"}`)
		case strings.HasPrefix(r.URL.Path, "/file/bot"+testToken+"/"):
			downloadCalls.Add(1)
			_, _ = io.WriteString(w, "hello")
		default:
			http.NotFound(w, r)
		}
	})
	adapter, _ := newTestAdapter(t, handler)

	var out bytes.Buffer
	written, err := adapter.FetchAttachment(context.Background(), gateway.Attachment{
		Kind: gateway.AttachmentDocument, FileID: "f1",
	}, &out, 10)
	if err != nil {
		t.Fatalf("FetchAttachment: %v", err)
	}
	if written != 5 || out.String() != "hello" || downloadCalls.Load() != 1 {
		t.Errorf("written = %d, body = %q, calls = %d", written, out.String(), downloadCalls.Load())
	}

	downloadCalls.Store(0)
	if _, err := adapter.FetchAttachment(context.Background(), gateway.Attachment{FileID: "f1"},
		io.Discard, 3); err == nil {
		t.Error("file larger than the declared limit was accepted")
	}
	if downloadCalls.Load() != 0 {
		t.Error("oversized file was downloaded before the size check")
	}
}

func TestAdapterFetchAttachmentEnforcesStreamLimit(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			writeOK(w, `{"file_id":"f1","file_path":"documents/big.bin"}`)
		case strings.HasPrefix(r.URL.Path, "/file/bot"):
			_, _ = io.WriteString(w, strings.Repeat("x", 64))
		default:
			http.NotFound(w, r)
		}
	})
	adapter, _ := newTestAdapter(t, handler)

	var out bytes.Buffer
	_, err := adapter.FetchAttachment(context.Background(), gateway.Attachment{FileID: "f1"}, &out, 10)
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("FetchAttachment = %v, want an exceeded-limit error", err)
	}
}

func TestAdapterFetchAttachmentRedactsToken(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeAPIError(w, http.StatusUnauthorized, http.StatusUnauthorized,
			"bad token "+testToken)
	})
	adapter, _ := newTestAdapter(t, handler)
	_, err := adapter.FetchAttachment(context.Background(), gateway.Attachment{FileID: "f1"},
		io.Discard, 10)
	if err == nil {
		t.Fatal("FetchAttachment succeeded")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("error leaked the bot token: %v", err)
	}
}

func TestAdapterTyping(t *testing.T) {
	var payload chatActionPayload
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendChatAction") {
			t.Errorf("path = %q", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode: %v", err)
		}
		writeOK(w, "true")
	})
	adapter, _ := newTestAdapter(t, handler)
	if err := adapter.Typing(context.Background(), "100", "77"); err != nil {
		t.Fatalf("Typing: %v", err)
	}
	if payload.ChatID != "100" || payload.Action != "typing" ||
		payload.MessageThreadID == nil || *payload.MessageThreadID != 77 {
		t.Errorf("payload = %+v", payload)
	}
	if err := adapter.Typing(context.Background(), "100", "bad"); err == nil {
		t.Error("invalid thread id was accepted")
	}
}

func TestAdapterSendRejectsInvalidMultipart(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("server should not be reached")
	})
	adapter, _ := newTestAdapter(t, handler)
	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	// The reply id is parsed before any HTTP work; a malformed one fails fast.
	_, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID: "100", ReplyTo: "-1", Attachments: []gateway.OutboundAttachment{{Path: path}},
	})
	if err == nil {
		t.Fatal("negative reply id was accepted")
	}
}

func TestMultipartAttachmentID(t *testing.T) {
	// Guard the helper used for both text and multipart sends.
	if id, err := parseTelegramID(" 42 "); err != nil || id == nil || *id != 42 {
		t.Fatalf("parseTelegramID = %v, %v", id, err)
	}
	if id, err := parseTelegramID(""); err != nil || id != nil {
		t.Fatalf("empty parseTelegramID = %v, %v", id, err)
	}
	for _, raw := range []string{"0", "-1", "abc"} {
		if _, err := parseTelegramID(raw); err == nil {
			t.Errorf("parseTelegramID(%q) succeeded", raw)
		}
	}
}
