package app

import (
	"os"
	"path/filepath"
	"testing"

	"shelton/internal/config"
)

func TestGatewayEndpointRoundTrip(t *testing.T) {
	paths := config.Paths{HomeDir: t.TempDir()}
	for _, ep := range []endpoint{
		{network: "unix", address: filepath.Join(paths.HomeDir, "run", "shelton.sock")},
		{network: "tcp", address: "127.0.0.1:8787"},
	} {
		if err := writeGatewayEndpoint(paths, ep); err != nil {
			t.Fatalf("write %+v: %v", ep, err)
		}
		network, address, found, err := readGatewayEndpoint(paths)
		if err != nil || !found || network != ep.network || address != ep.address {
			t.Fatalf("read = %s/%s found=%v err=%v", network, address, found, err)
		}
		info, err := os.Stat(paths.GatewayEndpointFile())
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v err=%v", info.Mode().Perm(), err)
		}
		removeGatewayEndpoint(paths)
	}
}

func TestGatewayEndpointRejectsUnsafeFiles(t *testing.T) {
	paths := config.Paths{HomeDir: t.TempDir()}
	if err := os.MkdirAll(paths.RunDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	path := paths.GatewayEndpointFile()
	if err := os.WriteFile(path, []byte("tcp://example.com:8787\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readGatewayEndpoint(paths); err == nil {
		t.Fatal("non-loopback endpoint accepted")
	}
	if err := os.WriteFile(path, []byte("unix:relative.sock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readGatewayEndpoint(paths); err == nil {
		t.Fatal("relative unix endpoint accepted")
	}
}

func TestAttachUsesDiscoveredTCPAsHTTP(t *testing.T) {
	paths := config.Paths{HomeDir: t.TempDir()}
	if err := os.MkdirAll(paths.RunDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.RunDir(), "api.token"), []byte("token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeGatewayEndpoint(paths, endpoint{network: "tcp", address: "127.0.0.1:8787"}); err != nil {
		t.Fatal(err)
	}
	res := &config.Result{Config: &config.Config{}, Paths: paths}
	client, description, err := attachClient(AttachOptions{}, res)
	if err != nil {
		t.Fatalf("attachClient: %v", err)
	}
	if client == nil {
		t.Fatal("nil client")
	}
	if description != "http://127.0.0.1:8787" {
		t.Fatalf("description = %q", description)
	}
}
