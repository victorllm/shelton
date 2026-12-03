package app

import (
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
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// newGatewayEventsAPI builds a Local API server backed by a real store and the
// production cursor adapter. The runtime is only a placeholder: the cursor
// endpoint must never touch it.
func newGatewayEventsAPI(t *testing.T, store *sqlite.Store, enabled bool) *httptest.Server {
	t.Helper()
	options := localapi.Options{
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
	server, err := localapi.NewServer(options)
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
