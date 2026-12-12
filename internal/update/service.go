package update

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ServiceManager controls the local runtime service during an update.
type ServiceManager interface {
	Active(ctx context.Context) bool
	Stop(ctx context.Context) error
	Start(ctx context.Context) error
}

// SystemdUserService manages a systemd --user unit such as shelton.service.
type SystemdUserService struct {
	Name string
}

// Active reports whether the unit is currently active.
func (s SystemdUserService) Active(ctx context.Context) bool {
	name := strings.TrimSpace(s.Name)
	if name == "" {
		name = "shelton.service"
	}
	cmd := exec.CommandContext(ctx, "systemctl", "--user", "is-active", "--quiet", name)
	return cmd.Run() == nil
}

// Stop stops the unit, waiting for systemd to settle.
func (s SystemdUserService) Stop(ctx context.Context) error {
	name := strings.TrimSpace(s.Name)
	if name == "" {
		name = "shelton.service"
	}
	if !s.Active(ctx) {
		return nil
	}
	return runSystemctl(ctx, "stop", name)
}

// Start starts the unit.
func (s SystemdUserService) Start(ctx context.Context) error {
	name := strings.TrimSpace(s.Name)
	if name == "" {
		name = "shelton.service"
	}
	return runSystemctl(ctx, "start", name)
}

func runSystemctl(ctx context.Context, action, name string) error {
	cmd := exec.CommandContext(ctx, "systemctl", "--user", action, name)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl --user %s %s: %w: %s", action, name, err, strings.TrimSpace(output.String()))
	}
	return nil
}

// WaitInactive waits until the service reports inactive or the timeout ends.
func WaitInactive(ctx context.Context, service ServiceManager, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !service.Active(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("update: service did not stop within %s", timeout)
}
