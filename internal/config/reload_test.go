package config

import "testing"

func TestClassifyChangesHotAndRestart(t *testing.T) {
	old := Defaults(Paths{})
	newCfg := Defaults(Paths{})
	newCfg.Logging.Level = "debug"
	newCfg.Server.SessionCacheSize = 64
	newCfg.Approvals.Mode = "off"
	plan := ClassifyChanges(&old, &newCfg)
	if len(plan.Hot) != 1 || plan.Hot[0] != "Logging.Level" {
		t.Fatalf("hot=%v", plan.Hot)
	}
	if len(plan.RestartRequired) != 1 || plan.RestartRequired[0] != "Server.SessionCacheSize" {
		t.Fatalf("restart=%v", plan.RestartRequired)
	}
	if len(plan.Forbidden) != 1 || plan.Forbidden[0] != "Approvals.Mode" {
		t.Fatalf("forbidden=%v", plan.Forbidden)
	}
	if plan.CanApply() {
		t.Fatal("plan with restart/forbidden should not be applicable")
	}
}

func TestClassifyChangesHotOnly(t *testing.T) {
	old := Defaults(Paths{})
	newCfg := Defaults(Paths{})
	newCfg.Logging.Level = "debug"
	newCfg.Logging.AuditRetentionDays = 7
	plan := ClassifyChanges(&old, &newCfg)
	if !plan.CanApply() || len(plan.Hot) != 2 {
		t.Fatalf("plan=%+v", plan)
	}
}
