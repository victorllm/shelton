package app

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/localapi"
	"shelton/internal/localapi/localapitest"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// newGatewayEventsAPI builds a Local API server backed by a real store and the
// production cursor adapter. The runtime is only a placeholder: the cursor
// endpoint must never touch it.
func newGatewayEventsAPI(t *testing.T, store *sqlite.Store, enabled bool) *httptest.Server {
	t.Helper()
	options := localapitest.Options{
		Runtime: &Runtime{store: store},
		Token:   "secret-token",
	}
	if enabled {
		cursor, err := gateway.NewEventCursor(store)
		if err != nil {
			t.Fatalf("NewEventCursor() error = %v", err)
		}
		options.GatewayEvents = localGatewayEventReader{cursor: cursor}
	}
	server, err := localapitest.NewLegacyServer(options)
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer
}

func getGatewayEvents(t *testing.T, baseURL, query string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, baseURL+"/local/gateway/events?"+query, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer secret-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET gateway events: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, body
}

func decodeGatewayEventPage(t *testing.T, body []byte) localapi.GatewayEventPage {
	t.Helper()
	var page localapi.GatewayEventPage
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode page: %v (body=%s)", err, body)
	}
	return page
}

func TestLocalGatewayEventsCursorEndpoint(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	seed := []model.GatewayEvent{
		{Type: "gateway.inbound", Channel: "telegram", PrincipalID: "prn_secret",
			SessionKey: "gw:telegram:private:1", InboxID: "gwi_secret",
			Summary: "inbound message", CreatedAt: now.Add(-time.Hour)},
		{Type: "gateway.delivery.sent", Channel: "telegram", PrincipalID: "prn_secret",
			SessionKey: "gw:telegram:private:1", OutboxID: "gwo_secret",
			Summary: "delivered", CreatedAt: now},
		{Type: "gateway.inbound", Channel: "webhook", PrincipalID: "prn_other",
			SessionKey: "gw:webhook:private:2", Summary: "other session", CreatedAt: now},
	}
	for _, event := range seed {
		if err := store.RecordGatewayEvent(ctx, event); err != nil {
			t.Fatalf("record event: %v", err)
		}
	}

	server := newGatewayEventsAPI(t, store, true)
	const session = "gw:telegram:private:1"

	// Filtering: only the requested session is returned; bounds are global.
	status, body := getGatewayEvents(t, server.URL, "session="+session+"&limit=10")
	if status != http.StatusOK {
		t.Fatalf("filter status = %d body=%s", status, body)
	}
	page := decodeGatewayEventPage(t, body)
	if len(page.Events) != 2 || page.Events[0].Seq != 1 || page.Events[1].Seq != 2 {
		t.Fatalf("filtered events = %+v", page.Events)
	}
	if page.Events[0].Channel != "telegram" || page.Events[1].Channel != "telegram" {
		t.Fatalf("session filter leaked channels: %+v", page.Events)
	}
	if page.Cursor != "evt_2" || page.HasMore || page.Reset ||
		page.OldestSeq != 1 || page.LatestSeq != 3 {
		t.Fatalf("filter metadata = %+v", page)
	}

	// Projection: the HTTP body must not carry principal, queue ids or payload.
	for _, forbidden := range []string{
		"principal_id", "inbox_id", "outbox_id", "payload", "envelope",
		"prn_secret", "gwi_secret", "gwo_secret",
	} {
		if strings.Contains(string(body), forbidden) {
			t.Fatalf("projection leaks %q: %s", forbidden, body)
		}
	}

	// Pagination: limit+1 probes for more rows and the cursor advances.
	status, body = getGatewayEvents(t, server.URL, "session="+session+"&limit=1")
	if status != http.StatusOK {
		t.Fatalf("page 1 status = %d body=%s", status, body)
	}
	page = decodeGatewayEventPage(t, body)
	if len(page.Events) != 1 || page.Events[0].Seq != 1 || !page.HasMore || page.Cursor != "evt_1" {
		t.Fatalf("page 1 = %+v", page)
	}
	status, body = getGatewayEvents(t, server.URL, "session="+session+"&cursor=evt_1&limit=1")
	if status != http.StatusOK {
		t.Fatalf("page 2 status = %d body=%s", status, body)
	}
	page = decodeGatewayEventPage(t, body)
	if len(page.Events) != 1 || page.Events[0].Seq != 2 || page.HasMore || page.Cursor != "evt_2" {
		t.Fatalf("page 2 = %+v", page)
	}

	// A cursor past the latest sequence is a reset, not a silent skip.
	status, body = getGatewayEvents(t, server.URL, "session="+session+"&cursor=evt_999")
	if status != http.StatusOK {
		t.Fatalf("ahead status = %d body=%s", status, body)
	}
	page = decodeGatewayEventPage(t, body)
	if !page.Reset || page.Cursor != "evt_3" || len(page.Events) != 0 {
		t.Fatalf("ahead page = %+v", page)
	}

	// Retention: pruning the oldest event makes an older cursor reset to the
	// oldest retained position, and the response stays session-filtered.
	if _, err := store.PruneGatewayEvents(ctx, now.Add(-30*time.Minute), 0); err != nil {
		t.Fatalf("prune events: %v", err)
	}
	status, body = getGatewayEvents(t, server.URL, "session="+session+"&cursor=evt_0")
	if status != http.StatusOK {
		t.Fatalf("pruned status = %d body=%s", status, body)
	}
	page = decodeGatewayEventPage(t, body)
	if !page.Reset || page.OldestSeq != 2 || page.LatestSeq != 3 {
		t.Fatalf("pruned page = %+v", page)
	}
	if len(page.Events) != 1 || page.Events[0].Seq != 2 || page.Cursor != "evt_2" {
		t.Fatalf("pruned events = %+v cursor=%s", page.Events, page.Cursor)
	}

	// A malformed cursor is a client error, never a silent fresh read.
	status, body = getGatewayEvents(t, server.URL, "session="+session+"&cursor=evt_abc")
	if status != http.StatusBadRequest {
		t.Fatalf("invalid cursor status = %d body=%s, want 400", status, body)
	}
	var problem struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if problem.Error.Code != string(model.CodeInvalidInput) {
		t.Fatalf("invalid cursor code = %q", problem.Error.Code)
	}
}

func TestLocalGatewayEventsEmptyAndDisabled(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Empty projection: a fresh reader gets no events and no reset.
	server := newGatewayEventsAPI(t, store, true)
	status, body := getGatewayEvents(t, server.URL, "session=gw:telegram:private:1")
	if status != http.StatusOK {
		t.Fatalf("empty status = %d body=%s", status, body)
	}
	page := decodeGatewayEventPage(t, body)
	if len(page.Events) != 0 || page.Cursor != "" || page.Reset ||
		page.OldestSeq != 0 || page.LatestSeq != 0 {
		t.Fatalf("empty page = %+v", page)
	}

	// With the control plane disabled the route answers 404 and the reader is
	// never constructed.
	disabled := newGatewayEventsAPI(t, store, false)
	status, body = getGatewayEvents(t, disabled.URL, "session=gw:telegram:private:1")
	if status != http.StatusNotFound {
		t.Fatalf("disabled status = %d body=%s, want 404", status, body)
	}
	if !strings.Contains(string(body), string(model.CodeNotFound)) {
		t.Fatalf("disabled body = %s", body)
	}
}

// appGatewaySSEFrame is one parsed SSE frame from the gateway event stream.
type appGatewaySSEFrame struct {
	id    string
	event string
	data  string
}

func openAppGatewayEventStream(t *testing.T, baseURL, query string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		baseURL+"/local/gateway/events/stream?"+query, nil)
	if err != nil {
		cancel()
		t.Fatalf("build stream request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer secret-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		cancel()
		t.Fatalf("open stream: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		cancel()
		t.Fatalf("stream status = %d body=%s", response.StatusCode, body)
	}
	timer := time.AfterFunc(10*time.Second, cancel)
	t.Cleanup(func() {
		timer.Stop()
		cancel()
		response.Body.Close()
	})
	return response
}

func readAppGatewaySSEFrame(t *testing.T, reader *bufio.Reader) appGatewaySSEFrame {
	t.Helper()
	frame := appGatewaySSEFrame{}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v (frame=%+v)", err, frame)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.id != "" || frame.event != "" || frame.data != "" {
				return frame
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "id: "):
			frame.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			frame.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			frame.data = strings.TrimPrefix(line, "data: ")
		}
	}
}

func TestLocalGatewayEventsStreamReplayFollowAndReset(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const session = "gw:telegram:private:1"
	now := time.Now().UTC().Truncate(time.Second)
	seed := []model.GatewayEvent{
		{Type: "gateway.inbound", Channel: "telegram", PrincipalID: "prn_secret",
			SessionKey: session, InboxID: "gwi_secret",
			Summary: "first inbound", CreatedAt: now.Add(-2 * time.Minute)},
		{Type: "gateway.delivery.sent", Channel: "telegram", PrincipalID: "prn_secret",
			SessionKey: session, OutboxID: "gwo_secret",
			Summary: "delivered", CreatedAt: now.Add(-time.Minute)},
		{Type: "gateway.inbound", Channel: "webhook", PrincipalID: "prn_other",
			SessionKey: "gw:webhook:private:2", Summary: "other session", CreatedAt: now},
	}
	for _, event := range seed {
		if err := store.RecordGatewayEvent(ctx, event); err != nil {
			t.Fatalf("record event: %v", err)
		}
	}

	server := newGatewayEventsAPI(t, store, true)

	// Replay: events after the cursor for the requested session only.
	response := openAppGatewayEventStream(t, server.URL, "session="+session+"&cursor=evt_0")
	stream := bufio.NewReader(response.Body)
	first := readAppGatewaySSEFrame(t, stream)
	if first.event != "gateway.event" || first.id != "1" ||
		!strings.Contains(first.data, `"summary":"first inbound"`) {
		t.Fatalf("first replay frame = %+v", first)
	}
	second := readAppGatewaySSEFrame(t, stream)
	if second.event != "gateway.event" || second.id != "2" ||
		!strings.Contains(second.data, `"summary":"delivered"`) {
		t.Fatalf("second replay frame = %+v", second)
	}
	for _, frame := range []appGatewaySSEFrame{first, second} {
		for _, forbidden := range []string{
			"principal_id", "inbox_id", "outbox_id", "payload", "envelope",
			"prn_secret", "gwi_secret", "gwo_secret", "prn_other",
		} {
			if strings.Contains(frame.data, forbidden) {
				t.Fatalf("frame leaks %q: %s", forbidden, frame.data)
			}
		}
	}

	// Follow: a row appended after the replay is delivered without reopening
	// the stream; the webhook row stays filtered out.
	if err := store.RecordGatewayEvent(ctx, model.GatewayEvent{
		Type: "gateway.delivery.sent", Channel: "telegram",
		SessionKey: session, Summary: "live delivery", CreatedAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("record live event: %v", err)
	}
	live := readAppGatewaySSEFrame(t, stream)
	if live.event != "gateway.event" || live.id != "4" ||
		!strings.Contains(live.data, `"summary":"live delivery"`) {
		t.Fatalf("live frame = %+v", live)
	}

	// Close the following stream before pruning so its next poll cannot race
	// the reset expectations below.
	response.Body.Close()

	// Retention: pruning the oldest row turns an older cursor into a reset
	// frame followed by the oldest retained row for this session.
	if _, err := store.PruneGatewayEvents(ctx, now.Add(-90*time.Second), 0); err != nil {
		t.Fatalf("prune events: %v", err)
	}
	resetResponse := openAppGatewayEventStream(t, server.URL, "session="+session+"&cursor=evt_0")
	resetStream := bufio.NewReader(resetResponse.Body)
	reset := readAppGatewaySSEFrame(t, resetStream)
	if reset.event != "reset" {
		t.Fatalf("reset frame = %+v", reset)
	}
	var bounds struct {
		OldestSeq int64 `json:"oldest_seq"`
		LatestSeq int64 `json:"latest_seq"`
	}
	if err := json.Unmarshal([]byte(reset.data), &bounds); err != nil {
		t.Fatalf("decode reset: %v (%s)", err, reset.data)
	}
	if bounds.OldestSeq != 2 || bounds.LatestSeq != 4 {
		t.Fatalf("reset bounds = %+v", bounds)
	}
	retained := readAppGatewaySSEFrame(t, resetStream)
	if retained.event != "gateway.event" || retained.id != "2" {
		t.Fatalf("retained frame = %+v", retained)
	}
}
