package app

import (
	"os"
	"strings"

	"shelton/internal/config"
	"shelton/internal/localapi"
)

// LocalClientOptions selects the Local API endpoint for a thin client such as
// attach or the ACP bridge. Every field is optional; empty values fall back to
// the profile configuration and its default Unix socket.
type LocalClientOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	// Socket overrides the Unix socket path.
	Socket string
	// ServerURL selects a loopback TCP endpoint instead of the Unix socket.
	ServerURL string
	// Token is the TCP bearer token. Empty reads TokenFile.
	Token string
	// TokenFile overrides <profile>/run/api.token.
	TokenFile string
}

// OpenLocalClient loads the profile configuration and returns a client for the
// running resident runtime plus a human-readable endpoint description. It
// never opens SQLite, takes the profile lock or starts a runtime.
func OpenLocalClient(options LocalClientOptions) (*localapi.Client, string, error) {
	result, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return nil, "", err
	}
	return attachClient(AttachOptions{
		Socket:    strings.TrimSpace(options.Socket),
		ServerURL: strings.TrimSpace(options.ServerURL),
		Token:     strings.TrimSpace(options.Token),
		TokenFile: strings.TrimSpace(options.TokenFile),
	}, result)
}

// TerminationSignals reports the signals that trigger graceful shutdown for
// the long-running CLI frontends.
func TerminationSignals() []os.Signal {
	return terminationSignals()
}
