package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

type fakeData struct {
	sessions      func(context.Context, int) ([]SessionInfo, error)
	session       func(context.Context, string, int) (SessionDetail, error)
	memory        func(context.Context) ([]MemorySection, error)
	skills        func(context.Context) ([]SkillInfo, error)
	cron          func(context.Context) ([]CronJobInfo, error)
	cronRuns      func(context.Context, string, int) ([]CronRunInfo, error)
	cronAction    func(context.Context, string, string) (CronJobInfo, error)
	config        func(context.Context) (ConfigInfo, error)
	audit         func(context.Context, int) ([]observability.AuditEvent, error)
	usage         func(context.Context, UsageQuery) (model.UsageSummary, error)
	lastAction    string
	lastActionRef string
}

func (f *fakeData) DashboardSessions(ctx context.Context, limit int) ([]SessionInfo, error) {
	if f.sessions == nil {
		return nil, nil
	}
	return f.sessions(ctx, limit)
}

func (f *fakeData) DashboardSession(ctx context.Context, id string, limit int) (SessionDetail, error) {
	if f.session == nil {
		return SessionDetail{}, nil
	}
	return f.session(ctx, id, limit)
}

func (f *fakeData) DashboardMemory(ctx context.Context) ([]MemorySection, error) {
	if f.memory == nil {
		return nil, nil
	}
	return f.memory(ctx)
}

func (f *fakeData) DashboardSkills(ctx context.Context) ([]SkillInfo, error) {
	if f.skills == nil {
		return nil, nil
	}
	return f.skills(ctx)
}

func (f *fakeData) DashboardCron(ctx context.Context) ([]CronJobInfo, error) {
	if f.cron == nil {
		return nil, nil
	}
	return f.cron(ctx)
}

func (f *fakeData) DashboardCronRuns(ctx context.Context, ref string, limit int) ([]CronRunInfo, error) {
	if f.cronRuns == nil {
		return nil, nil
	}
	return f.cronRuns(ctx, ref, limit)
}

func (f *fakeData) DashboardCronAction(ctx context.Context, action, ref string) (CronJobInfo, error) {
	f.lastAction = action
	f.lastActionRef = ref
	if f.cronAction == nil {
		return CronJobInfo{}, nil
	}
	return f.cronAction(ctx, action, ref)
}

func (f *fakeData) DashboardConfig(ctx context.Context) (ConfigInfo, error) {
	if f.config == nil {
		return ConfigInfo{}, nil
	}
	return f.config(ctx)
}

func (f *fakeData) DashboardAudit(ctx context.Context, limit int) ([]observability.AuditEvent, error) {
	if f.audit == nil {
		return nil, nil
	}
	return f.audit(ctx, limit)
}

func (f *fakeData) DashboardUsage(ctx context.Context, query UsageQuery) (model.UsageSummary, error) {
	if f.usage == nil {
		return model.UsageSummary{}, nil
	}
	return f.usage(ctx, query)
}

func newTestDashboard(t *testing.T, data Data) *Dashboard {
	t.Helper()
	dashboard, err := New(Options{Data: data})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return dashboard
}

func request(t *testing.T, handler http.Handler, method, path string, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func decodeBody[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(recorder.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return value
}

func TestStaticAssetsAreEmbeddedAndHardened(t *testing.T) {
	dashboard := newTestDashboard(t, &fakeData{})

	for _, path := range []string{"/", "/index.html", "/app.js", "/style.css"} {
		recorder := request(t, dashboard.StaticHandler(), http.MethodGet, path, "", nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, recorder.Code)
		}
		if recorder.Body.Len() == 0 {
			t.Errorf("GET %s returned an empty body", path)
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s Cache-Control = %q", path, got)
		}
		if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q", path, got)
		}
		csp := recorder.Header().Get("Content-Security-Policy")
		for _, directive := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, directive) {
				t.Errorf("GET %s CSP %q missing %q", path, csp, directive)
			}
		}
	}

	index := request(t, dashboard.StaticHandler(), http.MethodGet, "/", "", nil)
	if !strings.Contains(index.Body.String(), "Shelton Dashboard") {
		t.Errorf("index does not contain the dashboard title: %s", index.Body.String())
	}
	if !strings.Contains(index.Body.String(), `src="app.js"`) {
		t.Errorf("index does not load app.js")
	}

	if recorder := request(t, dashboard.StaticHandler(), http.MethodGet, "/missing.js", "", nil); recorder.Code != http.StatusNotFound {
		t.Errorf("GET /missing.js status = %d, want 404", recorder.Code)
	}
	if recorder := request(t, dashboard.StaticHandler(), http.MethodPost, "/", "", nil); recorder.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST / status = %d, want 405", recorder.Code)
	}
}

func TestDashboardUsesSinglePageShell(t *testing.T) {
	dashboard := newTestDashboard(t, &fakeData{})
	index := request(t, dashboard.StaticHandler(), http.MethodGet, "/", "", nil).Body.String()
	for _, want := range []string{
		`role="tablist"`, `role="tab"`, `aria-controls="tab-sessions"`,
		`class="sessions-split"`, `id="session-empty"`, `class="overview-grid"`,
		`id="sidebar"`, `class="sidebar-nav"`, `id="sidebar-new-chat"`,
		`class="bottom-nav"`, `id="drawer-backdrop"`, `id="sidebar-recent"`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("dashboard shell missing %q", want)
		}
	}
	css := request(t, dashboard.StaticHandler(), http.MethodGet, "/style.css", "", nil).Body.String()
	for _, want := range []string{".panel[hidden]", "height: 100dvh", ".sessions-split", ".chat-panel .chat-log"} {
		if !strings.Contains(css, want) {
			t.Errorf("dashboard CSS missing %q", want)
		}
	}
	js := request(t, dashboard.StaticHandler(), http.MethodGet, "/app.js", "", nil).Body.String()
	for _, want := range []string{"tabFromHash", "history.pushState", "hashchange", "syncHash", "markdownBody", "markdownBlocks", "resumeSessionFromDashboard", "forkSessionFromDashboard", "archiveSessionFromDashboard"} {
		if !strings.Contains(js, want) {
			t.Errorf("dashboard JS missing %q", want)
		}
	}
}

func TestChatShellUsesSafeRenderingAndLocalEndpoints(t *testing.T) {
	dashboard := newTestDashboard(t, &fakeData{})

	index := request(t, dashboard.StaticHandler(), http.MethodGet, "/", "", nil).Body.String()
	for _, want := range []string{
		`data-tab="chat"`, `id="tab-chat"`, `id="chat-input"`, `id="chat-log"`,
		`value="web:local:default"`, `id="chat-queue"`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("chat shell missing %q", want)
		}
	}
	for _, forbidden := range []string{"innerHTML", "http://", "https://"} {
		if strings.Contains(index, forbidden) {
			t.Errorf("chat shell contains forbidden %q", forbidden)
		}
	}

	js := request(t, dashboard.StaticHandler(), http.MethodGet, "/app.js", "", nil).Body.String()
	for _, forbidden := range []string{
		"innerHTML", "insertAdjacentHTML", "outerHTML", "document.write",
		"localStorage", "document.cookie", "EventSource", "?token=", "&token=",
	} {
		if strings.Contains(js, forbidden) {
			t.Errorf("chat script contains forbidden %q", forbidden)
		}
	}
	for _, want := range []string{
		"sessionStorage", "web:local:default", "/local/sessions/",
		"/local/events?session=", "/commands", "/local/approvals/",
		"control_plane", "Authorization",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("chat script missing %q", want)
		}
	}
}

func TestSessionsAndDetailLimits(t *testing.T) {
	var gotLimit int
	var gotSessionLimit int
	data := &fakeData{
		sessions: func(_ context.Context, limit int) ([]SessionInfo, error) {
			gotLimit = limit
			return []SessionInfo{{ID: "s1", Status: "active"}}, nil
		},
		session: func(_ context.Context, id string, limit int) (SessionDetail, error) {
			gotSessionLimit = limit
			return SessionDetail{
				SessionInfo: SessionInfo{ID: id},
				Messages:    []MessageInfo{{ID: "m1", Role: "user", Text: "hello"}},
			}, nil
		},
	}
	dashboard := newTestDashboard(t, data)

	recorder := request(t, dashboard.APIHandler(), http.MethodGet, "/sessions?limit=9999", "", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /sessions status = %d body=%s", recorder.Code, recorder.Body)
	}
	if gotLimit != maxSessionLimit {
		t.Errorf("session limit = %d, want clamp to %d", gotLimit, maxSessionLimit)
	}
	sessions := decodeBody[[]SessionInfo](t, recorder)
	if len(sessions) != 1 || sessions[0].ID != "s1" {
		t.Errorf("sessions = %+v", sessions)
	}

	recorder = request(t, dashboard.APIHandler(), http.MethodGet, "/sessions/s1?limit=2", "", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /sessions/s1 status = %d body=%s", recorder.Code, recorder.Body)
	}
	if gotSessionLimit != 2 {
		t.Errorf("session history limit = %d, want 2", gotSessionLimit)
	}
	detail := decodeBody[SessionDetail](t, recorder)
	if detail.ID != "s1" || len(detail.Messages) != 1 || detail.Messages[0].Text != "hello" {
		t.Errorf("detail = %+v", detail)
	}

	recorder = request(t, dashboard.APIHandler(), http.MethodGet, "/sessions?limit=0", "", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /sessions?limit=0 status = %d", recorder.Code)
	}
	if gotLimit != defaultSessionLimit {
		t.Errorf("invalid limit fallback = %d, want %d", gotLimit, defaultSessionLimit)
	}
}

func TestCronActionRequiresConfirmationAndSameOrigin(t *testing.T) {
	data := &fakeData{
		cronAction: func(_ context.Context, action, ref string) (CronJobInfo, error) {
			return CronJobInfo{ID: ref, Name: "nightly", Paused: action == "pause"}, nil
		},
	}
	dashboard := newTestDashboard(t, data)
	handler := dashboard.APIHandler()

	body := `{"confirm":true}`
	tests := []struct {
		name    string
		headers map[string]string
		body    string
		want    int
	}{
		{name: "missing dashboard header", headers: map[string]string{"Content-Type": "application/json"}, body: body, want: http.StatusForbidden},
		{name: "cross-site fetch", headers: map[string]string{
			"Content-Type": "application/json", "X-Shelton-Dashboard": "1", "Sec-Fetch-Site": "cross-site",
		}, body: body, want: http.StatusForbidden},
		{name: "origin mismatch", headers: map[string]string{
			"Content-Type": "application/json", "X-Shelton-Dashboard": "1", "Origin": "http://evil.example",
		}, body: body, want: http.StatusForbidden},
		{name: "origin scheme mismatch", headers: map[string]string{
			"Content-Type": "application/json", "X-Shelton-Dashboard": "1", "Origin": "file://example.com",
		}, body: body, want: http.StatusForbidden},
		{name: "missing confirmation", headers: map[string]string{
			"Content-Type": "application/json", "X-Shelton-Dashboard": "1",
		}, body: `{"confirm":false}`, want: http.StatusBadRequest},
		{name: "unknown field", headers: map[string]string{
			"Content-Type": "application/json", "X-Shelton-Dashboard": "1",
		}, body: `{"confirm":true,"command":"rm"}`, want: http.StatusBadRequest},
		{name: "confirmed same-origin", headers: map[string]string{
			"Content-Type": "application/json", "X-Shelton-Dashboard": "1",
			"Sec-Fetch-Site": "same-origin", "Origin": "http://example.com",
		}, body: body, want: http.StatusOK},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := request(t, handler, http.MethodPost, "/cron/job-1/pause", test.body, test.headers)
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, test.want, recorder.Body)
			}
		})
	}
	if data.lastAction != "pause" || data.lastActionRef != "job-1" {
		t.Errorf("action = %q ref = %q", data.lastAction, data.lastActionRef)
	}

	// GET requests must not be treated as mutations.
	recorder := request(t, handler, http.MethodGet, "/cron", "", nil)
	if recorder.Code != http.StatusOK {
		t.Errorf("GET /cron status = %d", recorder.Code)
	}
}

func TestUsageQueryParsing(t *testing.T) {
	var got UsageQuery
	data := &fakeData{
		usage: func(_ context.Context, query UsageQuery) (model.UsageSummary, error) {
			got = query
			return model.UsageSummary{Usage: model.Usage{InputTokens: 10, OutputTokens: 5}}, nil
		},
	}
	dashboard := newTestDashboard(t, data)

	recorder := request(t, dashboard.APIHandler(), http.MethodGet,
		"/usage?since=2026-12-01&until=2026-12-02T03%3A04%3A05Z&session=s1&model=local%2Ftest", "", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /usage status = %d body=%s", recorder.Code, recorder.Body)
	}
	if got.Since == nil || !got.Since.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("since = %v", got.Since)
	}
	if got.Until == nil || !got.Until.Equal(time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("until = %v", got.Until)
	}
	if got.SessionID != "s1" || got.Model != "local/test" {
		t.Errorf("query = %+v", got)
	}
	summary := decodeBody[model.UsageSummary](t, recorder)
	if summary.Usage.InputTokens != 10 {
		t.Errorf("summary = %+v", summary)
	}

	for _, raw := range []string{"yesterday", "2026-13-01", "1.5"} {
		recorder := request(t, dashboard.APIHandler(), http.MethodGet, "/usage?since="+raw, "", nil)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("since=%q status = %d, want 400", raw, recorder.Code)
		}
	}
}

func TestHandlerErrorMapping(t *testing.T) {
	data := &fakeData{
		session: func(context.Context, string, int) (SessionDetail, error) {
			return SessionDetail{}, model.NewError(model.CodeNotFound, "dashboard.test", "session not found")
		},
	}
	dashboard := newTestDashboard(t, data)
	recorder := request(t, dashboard.APIHandler(), http.MethodGet, "/sessions/missing", "", nil)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
	body := decodeBody[errorBody](t, recorder)
	if body.Error.Code != string(model.CodeNotFound) || !strings.Contains(body.Error.Message, "not found") {
		t.Errorf("error body = %+v", body)
	}
}

func TestConfigNeverContainsSecrets(t *testing.T) {
	data := &fakeData{
		config: func(context.Context) (ConfigInfo, error) {
			return ConfigInfo{
				Model: ModelInfo{Default: "local/test"},
				Providers: []ProviderInfo{{
					Name: "local", Type: "openai_chat", KeyEnv: []string{"LOCAL_API_KEY"},
					HasKey: true, KeyCount: 1,
				}},
			}, nil
		},
	}
	dashboard := newTestDashboard(t, data)
	recorder := request(t, dashboard.APIHandler(), http.MethodGet, "/config", "", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /config status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, forbidden := range []string{"sk-", "api_key\":", "api_key="} {
		if strings.Contains(body, forbidden) {
			t.Errorf("config response contains %q: %s", forbidden, body)
		}
	}
	config := decodeBody[ConfigInfo](t, recorder)
	if len(config.Providers) != 1 || !config.Providers[0].HasKey {
		t.Errorf("config providers = %+v", config.Providers)
	}
}
