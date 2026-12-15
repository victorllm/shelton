package gatewaycp

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"shelton/internal/config"
	"shelton/internal/model"
)

const gatewayEndpointMaxBytes = 512

// Endpoint is one validated local listener endpoint.
type Endpoint struct {
	Network string
	Address string
}

// writeGatewayEndpoint atomically records the active listener. The file is
// intentionally one line and contains no credentials.
func WriteEndpoint(paths config.Paths, ep Endpoint) error {
	path := paths.GatewayEndpointFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return model.WrapError(model.CodeInternal, "app.gateway_endpoint", err)
	}
	value := ""
	switch ep.Network {
	case "unix":
		value = "unix:" + ep.Address
	case "tcp":
		value = "tcp://" + ep.Address
	default:
		return model.NewError(model.CodeInternal, "app.gateway_endpoint", "unsupported endpoint")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gateway.endpoint-*")
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.gateway_endpoint", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := io.WriteString(tmp, value+"\n"); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return model.WrapError(model.CodeInternal, "app.gateway_endpoint", err)
	}
	return nil
}

func RemoveEndpoint(paths config.Paths) {
	_ = os.Remove(paths.GatewayEndpointFile())
}

// readGatewayEndpoint returns the discovered transport. Missing files are not
// an error; malformed or unsafe files are rejected.
func ReadEndpoint(paths config.Paths) (network, address string, found bool, err error) {
	path := paths.GatewayEndpointFile()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", "", false, model.NewError(model.CodeInvalidInput, "app.gateway_endpoint",
			"discovery file is not a regular file")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", "", false, model.NewError(model.CodeInvalidInput, "app.gateway_endpoint",
			"discovery file permissions must be 0600")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", false, err
	}
	if len(raw) > gatewayEndpointMaxBytes {
		return "", "", false, model.NewError(model.CodeInvalidInput, "app.gateway_endpoint",
			"discovery file is too large")
	}
	value := strings.TrimSpace(string(raw))
	if strings.HasPrefix(value, "unix:") {
		socket := strings.TrimSpace(strings.TrimPrefix(value, "unix:"))
		if !filepath.IsAbs(socket) {
			return "", "", false, model.NewError(model.CodeInvalidInput, "app.gateway_endpoint",
				"discovery unix socket must be absolute")
		}
		return "unix", socket, true, nil
	}
	if strings.HasPrefix(value, "tcp://") {
		hostPort := strings.TrimSpace(strings.TrimPrefix(value, "tcp://"))
		host, _, splitErr := net.SplitHostPort(hostPort)
		if splitErr != nil {
			return "", "", false, model.WrapError(model.CodeInvalidInput, "app.gateway_endpoint", splitErr)
		}
		if !strings.EqualFold(host, "localhost") {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return "", "", false, model.NewError(model.CodeInvalidInput, "app.gateway_endpoint",
					"discovery tcp endpoint must be loopback")
			}
		}
		return "tcp", hostPort, true, nil
	}
	return "", "", false, model.NewError(model.CodeInvalidInput, "app.gateway_endpoint",
		"unsupported discovery endpoint")
}
