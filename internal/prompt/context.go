package prompt

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/security"
)

const (
	// maxPromptFileChars bounds one SOUL or project context contribution.
	maxPromptFileChars = 20_000
	// promptHeadChars and promptTailChars split the retained text 70/20, as
	// specified by design.md §7.4. The middle 10% is dropped.
	promptHeadChars = 14_000
	promptTailChars = 4_000
	// maxPromptFileBytes bounds how much of a file is read before truncation.
	// Larger files are rejected instead of silently partially scanned.
	maxPromptFileBytes = 2 << 20
)

// projectContextNames are checked in priority order. Only one project file is
// loaded per session (design.md §7.4).
var projectContextNames = []string{
	".shelton.md",
	".hermes.md",
	"AGENTS.md",
	"CLAUDE.md",
	".cursorrules",
}

type contextDocument struct {
	Name      string
	Text      string
	Truncated bool
}

// loadProjectContext finds the project root, then loads the highest-priority
// root-level context file. Subdirectory files are intentionally ignored so the
// system prompt stays stable; they are injected as tool results later.
func loadProjectContext(workspace string) (contextDocument, bool, error) {
	if strings.TrimSpace(workspace) == "" {
		return contextDocument{}, false, nil
	}
	root, err := findProjectRoot(workspace)
	if err != nil {
		return contextDocument{}, false, err
	}
	guard, err := security.NewPathGuard(root, nil)
	if err != nil {
		return contextDocument{}, false, model.WrapErrorf(model.CodeInvalidInput,
			"prompt.context", err, "project root %q", root)
	}

	for _, name := range projectContextNames {
		text, found, err := loadContextFile(guard, name)
		if err != nil {
			return contextDocument{}, false, err
		}
		if !found {
			continue
		}
		truncatedText, truncated := truncatePromptText(text)
		return contextDocument{Name: name, Text: truncatedText, Truncated: truncated}, true, nil
	}

	document, found, err := loadCursorRules(guard, root)
	if err != nil || !found {
		return document, found, err
	}
	return document, true, nil
}

func loadCursorRules(guard *security.PathGuard, root string) (contextDocument, bool, error) {
	matches, err := filepath.Glob(filepath.Join(root, ".cursor", "rules", "*.mdc"))
	if err != nil {
		return contextDocument{}, false, model.WrapErrorf(model.CodeInvalidInput,
			"prompt.context", err, "glob cursor rules")
	}
	sort.Strings(matches)
	if len(matches) == 0 {
		return contextDocument{}, false, nil
	}

	parts := make([]string, 0, len(matches))
	for _, match := range matches {
		relative, err := filepath.Rel(root, match)
		if err != nil {
			return contextDocument{}, false, model.WrapErrorf(model.CodeInvalidInput,
				"prompt.context", err, "resolve cursor rule %q", match)
		}
		relative = filepath.ToSlash(relative)
		text, found, err := loadContextFile(guard, relative)
		if err != nil {
			return contextDocument{}, false, err
		}
		if !found {
			continue
		}
		parts = append(parts, "### "+relative+"\n"+text)
	}
	if len(parts) == 0 {
		return contextDocument{}, false, nil
	}
	combined := strings.Join(parts, "\n\n")
	if err := security.CheckInjection("prompt.context", ".cursor/rules/*.mdc", combined); err != nil {
		return contextDocument{}, false, err
	}
	truncatedText, truncated := truncatePromptText(combined)
	return contextDocument{
		Name:      ".cursor/rules/*.mdc",
		Text:      truncatedText,
		Truncated: truncated,
	}, true, nil
}

// loadContextFile reads one project file inside guard. A missing file is not an
// error; every other failure (symlink escape, protected path, invalid UTF-8,
// injection signal) fails the prompt build.
func loadContextFile(guard *security.PathGuard, relative string) (string, bool, error) {
	resolved, err := guard.Resolve(relative, security.ReadPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return readPromptFile(resolved, relative)
}

// loadSoul reads only <home>/SOUL.md. A missing file or home is fine; a symlink
// escaping the home or malicious content fails closed.
func loadSoul(home string) (string, bool, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", false, nil
	}
	absolute, err := filepath.Abs(home)
	if err != nil {
		return "", false, model.WrapErrorf(model.CodeInvalidInput, "prompt.soul", err,
			"resolve home %q", home)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, model.WrapErrorf(model.CodeInvalidInput, "prompt.soul", err,
			"stat home %q", absolute)
	}
	if !info.IsDir() {
		return "", false, model.NewError(model.CodeInvalidInput, "prompt.soul",
			fmt.Sprintf("home %q is not a directory", absolute))
	}

	guard, err := security.NewPathGuard(absolute, []string{})
	if err != nil {
		return "", false, model.WrapErrorf(model.CodeInvalidInput, "prompt.soul", err,
			"home %q", absolute)
	}
	resolved, err := guard.Resolve("SOUL.md", security.ReadPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	text, found, err := readPromptFile(resolved, "SOUL.md")
	if err != nil || !found {
		return "", found, err
	}
	return text, true, nil
}

// readPromptFile normalizes and scans a file. The returned text is not yet
// truncated, so the scanner sees the whole retained file.
func readPromptFile(path, display string) (string, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", false, model.WrapErrorf(model.CodeInvalidInput, "prompt.file", err,
			"open %q", display)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return "", false, model.WrapErrorf(model.CodeInvalidInput, "prompt.file", err,
			"stat %q", display)
	}
	if info.Size() > maxPromptFileBytes {
		return "", false, model.NewError(model.CodeInvalidInput, "prompt.file",
			fmt.Sprintf("%s exceeds %d bytes", display, maxPromptFileBytes))
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPromptFileBytes+1))
	if err != nil {
		return "", false, model.WrapErrorf(model.CodeInvalidInput, "prompt.file", err,
			"read %q", display)
	}
	if len(data) > maxPromptFileBytes {
		return "", false, model.NewError(model.CodeInvalidInput, "prompt.file",
			fmt.Sprintf("%s exceeds %d bytes", display, maxPromptFileBytes))
	}
	if !utf8.Valid(data) {
		return "", false, model.NewError(model.CodeSecurity, "prompt.file",
			fmt.Sprintf("%s is not valid UTF-8", display))
	}

	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false, nil
	}
	if err := security.CheckInjection("prompt.file", display, text); err != nil {
		return "", false, err
	}
	return text, true, nil
}

// truncatePromptText keeps the head and tail of a long file. It never splits a
// UTF-8 rune and reports how many characters were omitted.
func truncatePromptText(text string) (string, bool) {
	runes := []rune(text)
	if len(runes) <= maxPromptFileChars {
		return text, false
	}
	head := string(runes[:promptHeadChars])
	tail := string(runes[len(runes)-promptTailChars:])
	omitted := len(runes) - promptHeadChars - promptTailChars
	return fmt.Sprintf("%s\n\n[... truncated %d characters ...]\n\n%s", head, omitted, tail), true
}

// findProjectRoot walks up from workspace to the nearest directory containing
// a .git entry. Without a repository, the workspace itself is the root.
func findProjectRoot(workspace string) (string, error) {
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "prompt.context", err,
			"resolve workspace %q", workspace)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "prompt.context", err,
			"resolve workspace %q", workspace)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "prompt.context", err,
			"stat workspace %q", workspace)
	}
	if !info.IsDir() {
		return "", model.NewError(model.CodeInvalidInput, "prompt.context",
			fmt.Sprintf("workspace %q is not a directory", workspace))
	}

	for dir := resolved; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return resolved, nil
		}
	}
}
