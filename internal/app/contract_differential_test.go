package app

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"shelton/internal/localapi"
)

func TestLocalAPIContractMatchesRuntime(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	server, err := localapi.NewServer(localapi.Options{
		Runtime:         runtime,
		ContractSession: runtime.ContractSessionService(),
		ContractModel:   runtime.ContractModelService(),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "")
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	key := "cli:local:differential"
	opened, err := client.OpenSession(ctx, key, "")
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	direct, err := runtime.SessionStatus(ctx, key)
	if err != nil {
		t.Fatalf("runtime SessionStatus: %v", err)
	}
	if opened.SessionID != direct.SessionID || opened.Key != direct.Key ||
		opened.ConversationID != "" || opened.ActiveSessionID != "" {
		t.Fatalf("contract status = %+v, runtime = %+v", opened, direct)
	}
	state, err := client.SessionModel(ctx, key)
	if err != nil {
		t.Fatalf("SessionModel: %v", err)
	}
	directState, err := runtime.SessionModelState(ctx, key)
	if err != nil {
		t.Fatalf("SessionModelState: %v", err)
	}
	if state.Model != directState.Model || state.Provider != directState.Provider || state.Source != directState.Source {
		t.Fatalf("contract model state = %+v, runtime = %+v", state, directState)
	}
	catalog, err := client.ModelCatalog(ctx)
	if err != nil {
		t.Fatalf("ModelCatalog: %v", err)
	}
	directCatalog, err := runtime.ModelCatalog(ctx)
	if err != nil {
		t.Fatalf("runtime ModelCatalog: %v", err)
	}
	if catalog.Default != directCatalog.Default || len(catalog.Models) != len(directCatalog.Models) {
		t.Fatalf("contract catalog = %+v, runtime = %+v", catalog, directCatalog)
	}
}
