package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeBundleFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func TestLoadBundles(t *testing.T) {
	dir := t.TempDir()
	writeBundleFile(t, dir, "backend.yaml", `
name: Backend Dev
description: Backend feature work
skills: [review, tests]
instruction: Start with a failing test.
`)
	writeBundleFile(t, dir, "release.yml", `
skills:
  - review
`)
	writeBundleFile(t, dir, "broken.yaml", "skills: []\n")
	writeBundleFile(t, dir, "unknown.yaml", "skills: [review]\nunknown: true\n")
	writeBundleFile(t, dir, "notes.txt", "ignored")

	bundles, issues, err := LoadBundles(dir)
	if err != nil {
		t.Fatalf("LoadBundles() error = %v", err)
	}
	if len(bundles) != 2 {
		t.Fatalf("bundles = %d, want 2 (%+v)", len(bundles), bundles)
	}
	backend, ok := FindBundle(bundles, "backend-dev")
	if !ok {
		t.Fatalf("backend-dev bundle not found: %+v", bundles)
	}
	if backend.Name != "Backend Dev" || backend.Slug != "backend-dev" {
		t.Errorf("bundle = %+v, want display name and slug", backend)
	}
	if backend.Description != "Backend feature work" {
		t.Errorf("description = %q", backend.Description)
	}
	if len(backend.Skills) != 2 || backend.Skills[0] != "review" || backend.Skills[1] != "tests" {
		t.Errorf("skills = %v", backend.Skills)
	}
	if !strings.Contains(backend.Instruction, "failing test") {
		t.Errorf("instruction = %q", backend.Instruction)
	}
	release, ok := FindBundle(bundles, "release")
	if !ok || release.Name != "release" {
		t.Fatalf("release bundle = %+v, found=%v", release, ok)
	}
	if len(issues) != 2 {
		t.Fatalf("issues = %d, want 2 (%+v)", len(issues), issues)
	}
	for _, issue := range issues {
		if !strings.Contains(issue.Message, "non-empty skills") && !strings.Contains(issue.Message, "field unknown") {
			t.Errorf("unexpected issue: %+v", issue)
		}
	}
}

func TestLoadBundlesDuplicateSlugAndMissingDir(t *testing.T) {
	bundles, issues, err := LoadBundles(filepath.Join(t.TempDir(), "missing"))
	if err != nil || bundles != nil || issues != nil {
		t.Fatalf("missing dir = %v, %v, %v", bundles, issues, err)
	}

	dir := t.TempDir()
	writeBundleFile(t, dir, "a.yaml", "name: same\nskills: [review]\n")
	writeBundleFile(t, dir, "b.yaml", "name: Same\nskills: [review]\n")
	bundles, issues, err = LoadBundles(dir)
	if err != nil {
		t.Fatalf("LoadBundles() error = %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("bundles = %d, want 1", len(bundles))
	}
	if len(issues) != 1 || !strings.Contains(issues[0].Message, "duplicate") {
		t.Fatalf("issues = %+v, want duplicate issue", issues)
	}
}

func TestBundleCommandTakesPrecedenceAndSkipsMissing(t *testing.T) {
	root := t.TempDir()
	bundleDir := filepath.Join(t.TempDir(), "skill-bundles")
	writeSkillFile(t, root, "research", testSkill("research", "Skill called research", nil,
		"## Procedure\nSingle-skill body."))
	writeSkillFile(t, root, "review", testSkill("review", "Review work", nil,
		"## Procedure\nReview body."))
	writeSkillFile(t, root, "tests", testSkill("tests", "Write tests", nil,
		"## Procedure\nTest body."))
	writeBundleFile(t, bundleDir, "research.yaml", `
name: research
description: Research bundle
skills: [review, tests, missing-skill]
instruction: Read the sources first.
`)
	manager := newTestManager(t, root, Options{BundleDir: bundleDir})

	text, found, err := manager.Command("research", "check auth")
	if err != nil {
		t.Fatalf("Command() error = %v", err)
	}
	if !found {
		t.Fatal("bundle command was not found")
	}
	for _, want := range []string{
		`<bundle name="research">`,
		"Read the sources first.",
		`<skill name="review">`,
		"Review body.",
		`<skill name="tests">`,
		"Test body.",
		"Skills not installed or not available: missing-skill",
		"User arguments: check auth",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("expanded bundle is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Single-skill body.") {
		t.Error("bundle expansion used the same-named skill instead of the bundle")
	}

	text, found, err = manager.Command("review", "")
	if err != nil || !found {
		t.Fatalf("review command = %q, %v, %v", text, found, err)
	}
	if !strings.Contains(text, "Review body.") {
		t.Errorf("plain skill expansion changed: %q", text)
	}
}

func TestBundleAllSkillsMissingStillReturnsMessage(t *testing.T) {
	root := t.TempDir()
	bundleDir := t.TempDir()
	writeBundleFile(t, bundleDir, "empty.yaml", "skills: [not-installed]\n")
	manager := newTestManager(t, root, Options{BundleDir: bundleDir})

	text, found, err := manager.Command("empty", "arg")
	if err != nil || !found {
		t.Fatalf("Command() = %q, %v, %v", text, found, err)
	}
	for _, want := range []string{"<bundle name=\"empty\">", "not-installed", "User arguments: arg"} {
		if !strings.Contains(text, want) {
			t.Errorf("message is missing %q: %q", want, text)
		}
	}
}

func TestBundleDoesNotChangeSkillIndexOrManagePermissions(t *testing.T) {
	root := t.TempDir()
	bundleDir := t.TempDir()
	writeSkillFile(t, root, "review", testSkill("review", "Review work", nil, "## Procedure\nReview."))
	writeBundleFile(t, bundleDir, "review-bundle.yaml", "name: Review Bundle\nskills: [review]\n")
	manager := newTestManager(t, root, Options{BundleDir: bundleDir})

	before, err := manager.SkillsIndex()
	if err != nil {
		t.Fatalf("SkillsIndex() error = %v", err)
	}
	if _, _, err := manager.Command("review-bundle", "x"); err != nil {
		t.Fatalf("Command() error = %v", err)
	}
	after, err := manager.SkillsIndex()
	if err != nil {
		t.Fatalf("SkillsIndex() error = %v", err)
	}
	if before != after {
		t.Fatalf("bundle invocation changed the skill index:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if strings.Contains(before, "review-bundle") {
		t.Error("bundle leaked into the skill index")
	}

	if _, err := manager.Manage(ActionDelete, ManageRequest{Name: "review-bundle"}); err == nil {
		t.Error("bundle resolved as a manageable skill")
	}
}

func TestCreateAndDeleteBundle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skill-bundles")
	bundle, err := CreateBundle(dir, "Backend Dev", "desc", "instruction", []string{"review", "tests"}, false)
	if err != nil {
		t.Fatalf("CreateBundle() error = %v", err)
	}
	if bundle.Slug != "backend-dev" {
		t.Fatalf("slug = %q", bundle.Slug)
	}
	path := filepath.Join(dir, "backend-dev.yaml")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat bundle: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("bundle mode = %o, want 0600", info.Mode().Perm())
	}
	if _, err := CreateBundle(dir, "Backend Dev", "", "", []string{"review"}, false); CodeOf(err) != CodeAlreadyExists {
		t.Fatalf("duplicate error = %v, want already_exists", err)
	}
	if _, err := CreateBundle(dir, "Backend Dev", "new desc", "", []string{"review"}, true); err != nil {
		t.Fatalf("force CreateBundle() error = %v", err)
	}
	if err := DeleteBundle(dir, "backend-dev"); err != nil {
		t.Fatalf("DeleteBundle() error = %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("bundle still exists after delete: %v", err)
	}
	if CodeOf(DeleteBundle(dir, "backend-dev")) != CodeNotFound {
		t.Error("deleting a missing bundle did not return not_found")
	}
}

func TestBundleValidationRejectsUnsafeInput(t *testing.T) {
	dir := t.TempDir()
	writeBundleFile(t, dir, "escape.yaml",
		"name: ../escape\nskills: [review]\n")
	writeBundleFile(t, dir, "control.yaml",
		"skills: [review]\ninstruction: \"bad\\u0007\"\n")
	writeBundleFile(t, dir, "bad-skill.yaml",
		"skills: [\"../etc/passwd\"]\n")
	writeBundleFile(t, dir, "huge.yaml",
		"skills: [review]\ninstruction: \""+strings.Repeat("x", maxBundleInstructionRunes+1)+"\"\n")
	writeBundleFile(t, dir, "two-docs.yaml",
		"skills: [review]\n---\nskills: [review]\n")

	bundles, issues, err := LoadBundles(dir)
	if err != nil {
		t.Fatalf("LoadBundles() error = %v", err)
	}
	if len(bundles) != 0 {
		t.Fatalf("bundles = %+v, want none", bundles)
	}
	if len(issues) != 5 {
		t.Fatalf("issues = %d, want 5 (%+v)", len(issues), issues)
	}
}
