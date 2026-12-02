package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/skill/hub"
)

func runSkillsForTest(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	full := append([]string(nil), args...)
	insertAt := 1
	if len(full) > 1 && full[0] == "bundle" {
		insertAt = 2
	}
	if insertAt <= len(full) {
		withHome := make([]string, 0, len(full)+2)
		withHome = append(withHome, full[:insertAt]...)
		withHome = append(withHome, "--home", home)
		withHome = append(withHome, full[insertAt:]...)
		full = withHome
	}
	var out, errOut bytes.Buffer
	code := runSkills(full, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestSkillsCLIInstallLockVerifyAndBundles(t *testing.T) {
	home := t.TempDir()

	code, out, errOut := runSkillsForTest(t, home, "install", "official/skill-authoring", "--json")
	if code != 0 {
		t.Fatalf("install exit = %d, stderr = %s", code, errOut)
	}
	var result hub.InstallResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode install result: %v\n%s", err, out)
	}
	if result.Name != "skill-authoring" || result.Path != "meta/skill-authoring" || result.SHA256 == "" {
		t.Fatalf("install result = %+v", result)
	}

	code, out, _ = runSkillsForTest(t, home, "list")
	if code != 0 || !strings.Contains(out, "skill-authoring") {
		t.Fatalf("list exit = %d, out = %s", code, out)
	}

	code, out, errOut = runSkillsForTest(t, home, "lock", "--json")
	if code != 0 {
		t.Fatalf("lock exit = %d, stderr = %s", code, errOut)
	}
	var lock hub.LockFile
	if err := json.Unmarshal([]byte(out), &lock); err != nil {
		t.Fatalf("decode lock: %v\n%s", err, out)
	}
	if len(lock.Skills) != 1 || lock.Skills[0].Name != "skill-authoring" || lock.Skills[0].SHA256 != result.SHA256 {
		t.Fatalf("lock = %+v", lock)
	}

	code, out, errOut = runSkillsForTest(t, home, "verify")
	if code != 0 || !strings.Contains(out, "OK   skill-authoring") {
		t.Fatalf("verify exit = %d, out = %s, stderr = %s", code, out, errOut)
	}

	installed := filepath.Join(home, "skills", "meta", "skill-authoring", "SKILL.md")
	data, err := os.ReadFile(installed)
	if err != nil {
		t.Fatalf("read installed: %v", err)
	}
	if err := os.WriteFile(installed, append(data, []byte("\ntampered\n")...), 0o600); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	code, out, _ = runSkillsForTest(t, home, "verify", "--json")
	if code != 1 {
		t.Fatalf("tampered verify exit = %d, out = %s", code, out)
	}
	var results []hub.VerifyResult
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		t.Fatalf("decode verify: %v\n%s", err, out)
	}
	if len(results) != 1 || results[0].OK || len(results[0].Modified) == 0 {
		t.Fatalf("verify results = %+v", results)
	}

	code, out, errOut = runSkillsForTest(t, home, "bundle", "create", "--skill", "skill-authoring",
		"--description", "Research workflow", "research")
	if code != 0 {
		t.Fatalf("bundle create exit = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "Created bundle research") {
		t.Fatalf("bundle create out = %s", out)
	}

	code, out, _ = runSkillsForTest(t, home, "bundle", "list", "--json")
	if code != 0 {
		t.Fatalf("bundle list exit = %d", code)
	}
	var listed struct {
		Bundles []struct {
			Slug   string   `json:"slug"`
			Skills []string `json:"skills"`
		} `json:"bundles"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("decode bundle list: %v\n%s", err, out)
	}
	if len(listed.Bundles) != 1 || listed.Bundles[0].Slug != "research" ||
		len(listed.Bundles[0].Skills) != 1 || listed.Bundles[0].Skills[0] != "skill-authoring" {
		t.Fatalf("bundles = %+v", listed)
	}

	code, out, errOut = runSkillsForTest(t, home, "bundle", "show", "research", "--json")
	if code != 0 {
		t.Fatalf("bundle show exit = %d, stderr = %s", code, errOut)
	}
	var bundle struct {
		Slug        string `json:"slug"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatalf("decode bundle: %v\n%s", err, out)
	}
	if bundle.Slug != "research" || bundle.Description != "Research workflow" {
		t.Fatalf("bundle = %+v", bundle)
	}

	code, _, _ = runSkillsForTest(t, home, "bundle", "delete", "research")
	if code != 0 {
		t.Fatalf("bundle delete exit = %d", code)
	}
	code, out, _ = runSkillsForTest(t, home, "bundle", "list")
	if code != 0 || !strings.Contains(out, "No bundles defined.") {
		t.Fatalf("bundle list after delete = %d, %s", code, out)
	}
}

func TestSkillsCLIInstallsEmbeddedOfficialSkill(t *testing.T) {
	home := t.TempDir()
	code, out, errOut := runSkillsForTest(t, home, "install", "official/skill-authoring")
	if code != 0 {
		t.Fatalf("official install exit = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "skill-authoring") || !strings.Contains(out, "meta/skill-authoring") {
		t.Fatalf("official install out = %s", out)
	}
	installed := filepath.Join(home, "skills", "meta", "skill-authoring", "SKILL.md")
	if _, err := os.Stat(installed); err != nil {
		t.Fatalf("official skill not installed: %v", err)
	}
}

func TestSkillsCLIUsageAndErrors(t *testing.T) {
	home := t.TempDir()
	if code, _, _ := runSkillsForTest(t, home); code != 2 {
		t.Fatalf("no arguments exit = %d", code)
	}
	if code, out, _ := runSkillsForTest(t, home, "help"); code != 0 || !strings.Contains(out, "shelton skills install") {
		t.Fatalf("help exit = %d, out = %s", code, out)
	}
	if code, _, _ := runSkillsForTest(t, home, "unknown"); code != 2 {
		t.Fatalf("unknown exit = %d", code)
	}
	if code, _, errOut := runSkillsForTest(t, home, "install", "not a source"); code != 1 {
		t.Fatalf("invalid source exit = %d, stderr = %s", code, errOut)
	} else if !strings.Contains(errOut, "invalid_input") && !strings.Contains(errOut, "source must be") {
		t.Fatalf("invalid source stderr = %s", errOut)
	}
	if code, _, _ := runSkillsForTest(t, home, "bundle", "create", "empty"); code != 2 {
		t.Fatalf("bundle without skills exit = %d", code)
	}
}
