package skill

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"shelton/internal/security"
)

// Manage actions supported by skill_manage.
const (
	ActionCreate     = "create"
	ActionPatch      = "patch"
	ActionEdit       = "edit"
	ActionDelete     = "delete"
	ActionWriteFile  = "write_file"
	ActionRemoveFile = "remove_file"
)

var supportDirs = map[string]bool{
	"references": true,
	"templates":  true,
	"scripts":    true,
	"examples":   true,
	"assets":     true,
}

// ManageRequest is one validated skill_manage operation.
type ManageRequest struct {
	Name      string
	Category  string
	Content   string
	OldString string
	NewString string
	Path      string
}

// ManageResult reports the skill and file affected by a manage action.
type ManageResult struct {
	Action string `json:"action"`
	Name   string `json:"name"`
	Path   string `json:"path,omitempty"`
}

// Manage applies one skill_manage action against the writable primary root.
// External skills are read-only.
func (m *Manager) Manage(action string, request ManageRequest) (ManageResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch action {
	case ActionCreate:
		return m.createLocked(request)
	case ActionPatch:
		return m.patchLocked(request)
	case ActionEdit:
		return m.editLocked(request)
	case ActionDelete:
		return m.deleteLocked(request)
	case ActionWriteFile:
		return m.writeFileLocked(request)
	case ActionRemoveFile:
		return m.removeFileLocked(request)
	default:
		return ManageResult{}, &Error{
			Code:    CodeInvalidContent,
			Message: "action must be create, patch, edit, delete, write_file or remove_file",
		}
	}
}

func (m *Manager) createLocked(request ManageRequest) (ManageResult, error) {
	if !m.allowCreate {
		return ManageResult{}, &Error{Code: CodeDisabled, Message: "agent skill creation is disabled"}
	}
	name := strings.TrimSpace(request.Name)
	if err := validateName(name); err != nil {
		return ManageResult{}, err
	}
	if len(request.Content) > maxSkillFileBytes {
		return ManageResult{}, &Error{Code: CodeLimitExceeded, Message: "skill content is too large"}
	}
	document, err := ParseDocument(request.Content)
	if err != nil {
		return ManageResult{}, err
	}
	if document.Metadata.Name != name {
		return ManageResult{}, &Error{
			Code:    CodeInvalidName,
			Message: "frontmatter name must match the requested name",
		}
	}
	category := strings.TrimSpace(request.Category)
	if category == "uncategorized" {
		category = ""
	}
	if category != "" && (len(category) > maxCategoryLength || !categoryPattern.MatchString(category)) {
		return ManageResult{}, &Error{Code: CodeInvalidContent, Message: "category is invalid"}
	}
	frontmatterCategory := document.Metadata.Metadata.Shelton.Category
	if category != "" && frontmatterCategory != "" && category != frontmatterCategory {
		return ManageResult{}, &Error{
			Code:    CodeInvalidContent,
			Message: "category must match frontmatter metadata.shelton.category",
		}
	}
	if category == "" {
		category = frontmatterCategory
	}

	if existing, err := m.findAnyLocked(name); err == nil {
		message := fmt.Sprintf("skill %q already exists", name)
		if existing.entry.ReadOnly {
			message = fmt.Sprintf("skill %q already exists in a read-only directory", name)
		}
		return ManageResult{}, &Error{Code: CodeAlreadyExists, Message: message}
	}

	parts := []string{name}
	if category != "" {
		parts = []string{category, name}
	}
	if _, err := ensureDir(m.root.dir, parts...); err != nil {
		return ManageResult{}, err
	}
	relative := filepath.ToSlash(filepath.Join(append(parts, "SKILL.md")...))
	resolved, err := m.root.guard.Resolve(filepath.FromSlash(relative), security.WritePath)
	if err != nil {
		return ManageResult{}, &Error{Code: CodeInvalidPath, Message: "skill path is invalid", Err: err}
	}
	if _, err := os.Lstat(resolved); err == nil {
		return ManageResult{}, &Error{Code: CodeAlreadyExists, Message: "SKILL.md already exists"}
	} else if !os.IsNotExist(err) {
		return ManageResult{}, &Error{Code: CodeIO, Message: "stat SKILL.md", Err: err}
	}
	if err := atomicWrite(resolved, []byte(document.Raw)); err != nil {
		return ManageResult{}, &Error{Code: CodeIO, Message: "write SKILL.md", Err: err}
	}
	return ManageResult{Action: ActionCreate, Name: name, Path: relative}, nil
}

func (m *Manager) patchLocked(request ManageRequest) (ManageResult, error) {
	record, err := m.primaryRecordLocked(request.Name)
	if err != nil {
		return ManageResult{}, err
	}
	oldString := request.OldString
	if oldString == "" {
		return ManageResult{}, &Error{Code: CodeInvalidContent, Message: "patch requires old_string"}
	}
	raw, err := readPrimaryRaw(m.root, record)
	if err != nil {
		return ManageResult{}, err
	}
	switch strings.Count(raw, oldString) {
	case 0:
		return ManageResult{}, &Error{Code: CodeNotFound, Message: "old_string did not match SKILL.md"}
	case 1:
	default:
		return ManageResult{}, &Error{Code: CodeAmbiguousMatch, Message: "old_string matches more than once"}
	}
	updated := strings.Replace(raw, oldString, request.NewString, 1)
	document, err := ParseDocument(updated)
	if err != nil {
		return ManageResult{}, err
	}
	if document.Metadata.Name != record.entry.Name {
		return ManageResult{}, &Error{
			Code:    CodeInvalidName,
			Message: "frontmatter name must not change during patch",
		}
	}
	if err := writePrimaryRaw(m.root, record, updated); err != nil {
		return ManageResult{}, err
	}
	return ManageResult{Action: ActionPatch, Name: record.entry.Name, Path: "SKILL.md"}, nil
}

func (m *Manager) editLocked(request ManageRequest) (ManageResult, error) {
	record, err := m.primaryRecordLocked(request.Name)
	if err != nil {
		return ManageResult{}, err
	}
	if len(request.Content) > maxSkillFileBytes {
		return ManageResult{}, &Error{Code: CodeLimitExceeded, Message: "skill content is too large"}
	}
	document, err := ParseDocument(request.Content)
	if err != nil {
		return ManageResult{}, err
	}
	if document.Metadata.Name != record.entry.Name {
		return ManageResult{}, &Error{
			Code:    CodeInvalidName,
			Message: "frontmatter name must not change during edit",
		}
	}
	if err := writePrimaryRaw(m.root, record, document.Raw); err != nil {
		return ManageResult{}, err
	}
	return ManageResult{Action: ActionEdit, Name: record.entry.Name, Path: "SKILL.md"}, nil
}

func (m *Manager) deleteLocked(request ManageRequest) (ManageResult, error) {
	record, err := m.primaryRecordLocked(request.Name)
	if err != nil {
		return ManageResult{}, err
	}
	if record.dir == m.root.dir || !within(m.root.dir, record.dir) {
		return ManageResult{}, &Error{Code: CodeInvalidPath, Message: "refusing to delete outside the skills directory"}
	}
	if err := os.RemoveAll(record.dir); err != nil {
		return ManageResult{}, &Error{Code: CodeIO, Message: "delete skill directory", Err: err}
	}
	return ManageResult{Action: ActionDelete, Name: record.entry.Name}, nil
}

func (m *Manager) writeFileLocked(request ManageRequest) (ManageResult, error) {
	record, err := m.primaryRecordLocked(request.Name)
	if err != nil {
		return ManageResult{}, err
	}
	relative, err := validateSupportPath(request.Path)
	if err != nil {
		return ManageResult{}, err
	}
	if len(request.Content) > maxSkillFileBytes {
		return ManageResult{}, &Error{Code: CodeLimitExceeded, Message: "skill file is too large"}
	}
	if !utf8.ValidString(request.Content) || strings.ContainsRune(request.Content, 0) {
		return ManageResult{}, &Error{Code: CodeInvalidContent, Message: "skill file must be valid UTF-8 text"}
	}
	if scan := security.ScanSkill(request.Content); !scan.Clean() {
		return ManageResult{}, &Error{Code: CodeRejected, Message: "skill file rejected: " + scan.Summary()}
	}

	parts := strings.Split(relative, "/")
	if err := ensureDirValidated(record.dir, parts[:len(parts)-1]...); err != nil {
		return ManageResult{}, err
	}
	guard, err := security.NewPathGuard(record.dir, []string{})
	if err != nil {
		return ManageResult{}, &Error{Code: CodeInvalidPath, Message: "initialize skill path guard", Err: err}
	}
	resolved, err := guard.Resolve(filepath.FromSlash(relative), security.WritePath)
	if err != nil {
		return ManageResult{}, &Error{Code: CodeInvalidPath, Message: "skill file path is invalid", Err: err}
	}
	if err := atomicWrite(resolved, []byte(request.Content)); err != nil {
		return ManageResult{}, &Error{Code: CodeIO, Message: "write skill file", Err: err}
	}
	return ManageResult{Action: ActionWriteFile, Name: record.entry.Name, Path: relative}, nil
}

func (m *Manager) removeFileLocked(request ManageRequest) (ManageResult, error) {
	record, err := m.primaryRecordLocked(request.Name)
	if err != nil {
		return ManageResult{}, err
	}
	relative, err := validateSupportPath(request.Path)
	if err != nil {
		return ManageResult{}, err
	}
	guard, err := security.NewPathGuard(record.dir, []string{})
	if err != nil {
		return ManageResult{}, &Error{Code: CodeInvalidPath, Message: "initialize skill path guard", Err: err}
	}
	resolved, err := guard.Resolve(filepath.FromSlash(relative), security.ReadPath)
	if err != nil {
		return ManageResult{}, &Error{Code: CodeInvalidPath, Message: "skill file path is invalid", Err: err}
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		if os.IsNotExist(err) {
			return ManageResult{}, &Error{Code: CodeNotFound, Message: "skill file was not found"}
		}
		return ManageResult{}, &Error{Code: CodeIO, Message: "stat skill file", Err: err}
	}
	if !info.Mode().IsRegular() {
		return ManageResult{}, &Error{Code: CodeInvalidPath, Message: "skill file is not a regular file"}
	}
	if err := os.Remove(resolved); err != nil {
		return ManageResult{}, &Error{Code: CodeIO, Message: "remove skill file", Err: err}
	}
	return ManageResult{Action: ActionRemoveFile, Name: record.entry.Name, Path: relative}, nil
}

func (m *Manager) primaryRecordLocked(name string) (skillRecord, error) {
	name = strings.TrimSpace(name)
	if err := validateName(name); err != nil {
		return skillRecord{}, err
	}
	record, err := m.findAnyLocked(name)
	if err != nil {
		return skillRecord{}, err
	}
	if record.entry.ReadOnly || record.root != m.root.dir {
		return skillRecord{}, &Error{Code: CodeReadOnly, Message: fmt.Sprintf("skill %q is in a read-only directory", name)}
	}
	return record, nil
}

func readPrimaryRaw(root skillRoot, record skillRecord) (string, error) {
	relative, err := filepath.Rel(root.dir, record.dir)
	if err != nil {
		return "", &Error{Code: CodeInvalidPath, Message: "skill directory is outside its root", Err: err}
	}
	resolved, err := root.guard.Resolve(filepath.Join(relative, "SKILL.md"), security.ReadPath)
	if err != nil {
		return "", &Error{Code: CodeInvalidPath, Message: "resolve SKILL.md", Err: err}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", &Error{Code: CodeIO, Message: "stat SKILL.md", Err: err}
	}
	if info.Size() > maxSkillFileBytes {
		return "", &Error{Code: CodeLimitExceeded, Message: "SKILL.md is too large"}
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", &Error{Code: CodeIO, Message: "read SKILL.md", Err: err}
	}
	return string(data), nil
}

func writePrimaryRaw(root skillRoot, record skillRecord, raw string) error {
	relative, err := filepath.Rel(root.dir, record.dir)
	if err != nil {
		return &Error{Code: CodeInvalidPath, Message: "skill directory is outside its root", Err: err}
	}
	resolved, err := root.guard.Resolve(filepath.Join(relative, "SKILL.md"), security.WritePath)
	if err != nil {
		return &Error{Code: CodeInvalidPath, Message: "resolve SKILL.md", Err: err}
	}
	if err := atomicWrite(resolved, []byte(raw)); err != nil {
		return &Error{Code: CodeIO, Message: "write SKILL.md", Err: err}
	}
	return nil
}

func validateSupportPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", &Error{Code: CodeInvalidPath, Message: "path is required"}
	}
	if !utf8.ValidString(path) || strings.ContainsRune(path, 0) || strings.Contains(path, "\\") {
		return "", &Error{Code: CodeInvalidPath, Message: "path contains invalid characters"}
	}
	for _, char := range path {
		if char < 0x20 || char == 0x7f {
			return "", &Error{Code: CodeInvalidPath, Message: "path contains control characters"}
		}
	}
	if strings.HasPrefix(path, "/") || filepath.IsAbs(path) {
		return "", &Error{Code: CodeInvalidPath, Message: "path must be relative to the skill directory"}
	}
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return "", &Error{Code: CodeInvalidPath, Message: "path must name a file under a support directory"}
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", &Error{Code: CodeInvalidPath, Message: "path must not contain empty, . or .. components"}
		}
	}
	if !supportDirs[parts[0]] {
		return "", &Error{
			Code:    CodeInvalidPath,
			Message: "path must be under references, templates, scripts, examples or assets",
		}
	}
	return strings.Join(parts, "/"), nil
}

func ensureDir(root string, parts ...string) (string, error) {
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, `/\`) {
			return "", &Error{Code: CodeInvalidPath, Message: "directory component is invalid"}
		}
	}
	if err := ensureDirValidated(root, parts...); err != nil {
		return "", err
	}
	return root, nil
}

func ensureDirValidated(root string, parts ...string) error {
	current := root
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, `/\`) {
			return &Error{Code: CodeInvalidPath, Message: "directory component is invalid"}
		}
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		switch {
		case err == nil:
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return &Error{Code: CodeInvalidPath, Message: "skill directory component is not a real directory"}
			}
		case os.IsNotExist(err):
			if err := os.Mkdir(next, 0o700); err != nil {
				return &Error{Code: CodeIO, Message: "create skill directory", Err: err}
			}
		default:
			return &Error{Code: CodeIO, Message: "stat skill directory", Err: err}
		}
		current = next
	}
	return nil
}

func within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func atomicWrite(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".shelton-skill-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		if err != nil {
			_ = os.Remove(tempName)
		}
	}()
	if _, err = temp.Write(data); err != nil {
		return err
	}
	if err = temp.Chmod(0o600); err != nil {
		return err
	}
	if err = temp.Sync(); err != nil {
		return err
	}
	closeErr := temp.Close()
	closed = true
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tempName, path)
}
