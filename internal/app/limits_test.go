package app

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/gateway"
)

func TestControlPlaneLimitsDefaultsMatchV12(t *testing.T) {
	got := controlPlaneLimitsFrom(config.ControlPlaneLimits{})
	if got.principalPerMinute != gateway.InboundPrincipalPerMinuteDefault {
		t.Errorf("principalPerMinute = %d, want %d",
			got.principalPerMinute, gateway.InboundPrincipalPerMinuteDefault)
	}
	if got.channelPerMinute != gateway.InboundChannelPerMinuteDefault {
		t.Errorf("channelPerMinute = %d, want %d",
			got.channelPerMinute, gateway.InboundChannelPerMinuteDefault)
	}
	if got.limiterMaxKeys != gateway.InboundLimiterMaxKeysDefault {
		t.Errorf("limiterMaxKeys = %d, want %d",
			got.limiterMaxKeys, gateway.InboundLimiterMaxKeysDefault)
	}
	if got.inboxCapacity != gateway.InboxDefaultCapacity {
		t.Errorf("inboxCapacity = %d, want %d",
			got.inboxCapacity, gateway.InboxDefaultCapacity)
	}
	if got.outboxCapacity != gateway.OutboxDefaultCapacity {
		t.Errorf("outboxCapacity = %d, want %d",
			got.outboxCapacity, gateway.OutboxDefaultCapacity)
	}
	if got.backlogWarn != healthQueueWarn {
		t.Errorf("backlogWarn = %d, want %d", got.backlogWarn, healthQueueWarn)
	}
	if got.oldestPendingWarn != healthOldestWarn {
		t.Errorf("oldestPendingWarn = %s, want %s", got.oldestPendingWarn, healthOldestWarn)
	}
	if want := gateway.DefaultRetentionPolicy(); got.retention != want {
		t.Errorf("retention = %+v, want %+v", got.retention, want)
	}
}

func TestControlPlaneLimitsFromConfig(t *testing.T) {
	got := controlPlaneLimitsFrom(config.ControlPlaneLimits{
		PrincipalPerMinute:          30,
		ChannelPerMinute:            90,
		LimiterMaxKeys:              500,
		InboxCapacity:               250,
		OutboxCapacity:              350,
		BacklogWarn:                 200,
		OldestPendingWarnSeconds:    45,
		InboxTerminalRetentionDays:  3,
		InboxUnknownRetentionDays:   14,
		OutboxSentRetentionDays:     5,
		OutboxTerminalRetentionDays: 21,
		EventRetentionDays:          9,
		EventMaxRows:                5000,
	})
	if got.principalPerMinute != 30 || got.channelPerMinute != 90 {
		t.Errorf("rates = %d/%d, want 30/90", got.principalPerMinute, got.channelPerMinute)
	}
	if got.limiterMaxKeys != 500 {
		t.Errorf("limiterMaxKeys = %d, want 500", got.limiterMaxKeys)
	}
	if got.inboxCapacity != 250 || got.outboxCapacity != 350 {
		t.Errorf("capacities = %d/%d, want 250/350", got.inboxCapacity, got.outboxCapacity)
	}
	if got.backlogWarn != 200 {
		t.Errorf("backlogWarn = %d, want 200", got.backlogWarn)
	}
	if got.oldestPendingWarn != 45*time.Second {
		t.Errorf("oldestPendingWarn = %s, want 45s", got.oldestPendingWarn)
	}
	want := gateway.RetentionPolicy{
		InboxTerminal:  3 * 24 * time.Hour,
		InboxUnknown:   14 * 24 * time.Hour,
		OutboxSent:     5 * 24 * time.Hour,
		OutboxTerminal: 21 * 24 * time.Hour,
		EventAge:       9 * 24 * time.Hour,
		EventMaxRows:   5000,
	}
	if got.retention != want {
		t.Errorf("retention = %+v, want %+v", got.retention, want)
	}
}

// TestLocalCommandPlaneUsesConfiguredLimits proves the config values reach the
// shared inbound limiter rather than only being parsed.
func TestLocalCommandPlaneUsesConfiguredLimits(t *testing.T) {
	home := t.TempDir()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
gateway:
  control_plane:
    enabled: true
    limits:
      principal_per_minute: 1
      channel_per_minute: 1
      limiter_max_keys: 2
`, "http://127.0.0.1:1")
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	runtime := openTestRuntime(t, home)
	if got := runtime.controlPlaneLimits(); got.principalPerMinute != 1 ||
		got.channelPerMinute != 1 || got.limiterMaxKeys != 2 {
		t.Fatalf("runtime limits = %+v, want configured 1/1/2", got)
	}
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	if plane.limiter == nil {
		t.Fatal("local command plane has no limiter")
	}

	// A per-minute budget of 1 with a burst of 1 admits exactly one message
	// for the principal within the same minute.
	first := plane.limiter.AllowInbound("local", "principal-one")
	if !first.Allowed {
		t.Fatalf("first inbound denied: %+v", first)
	}
	second := plane.limiter.AllowInbound("local", "principal-one")
	if second.Allowed {
		t.Fatalf("second inbound allowed with principal_per_minute=1: %+v", second)
	}
	stats := plane.limiter.Stats()
	if stats.Allowed != 1 {
		t.Errorf("allowed = %d, want 1", stats.Allowed)
	}
	if stats.DeniedPrincipal == 0 && stats.DeniedChannel == 0 {
		t.Errorf("denial not counted: %+v", stats)
	}
}
