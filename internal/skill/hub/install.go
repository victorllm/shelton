package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/security"
	"shelton/internal/skill"
	"shelton/internal/skill/importer"
)

var (
	supportReferencePattern = regexp.MustCompile(`(?:references|templates|scripts|assets|examples)(?:/[A-Za-z0-9._/-]+|/)`)
	categoryPattern         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	supportDirs             = map[string]bool{
		"references": true,
		"templates":  true,
		"scripts":    true,
		"examples":   true,
		"assets":     true,
	}
)

// lockedFile is one hashed file in an installed skill.
type lockedFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type scanRecord struct {
	Version  string   `json:"version"`
	Clean    bool     `json:"clean"`
	Findings []string `json:"findings,omitempty"`
}

type lockEntry struct {
	Name        string       `json:"name"`
	Path        string       `json:"path"`
	Source      string       `json:"source"`
	Kind        string       `json:"kind"`
	SHA256      string       `json:"sha256"`
	Files       []lockedFile `json:"files"`
	Scanner     scanRecord   `json:"scanner"`
	InstalledAt time.Time    `json:"installed_at"`
}

func (i *Installer) installQuarantined(ctx context.Context, spec sourceSpec, request InstallRequest, quarantine string) (InstallResult, error) {
	if err := ctx.Err(); err != nil {
		return InstallResult{}, &Error{Code: CodeCanceled, Message: "install canceled", Err: err}
	}
	raw, err := readQuarantineFile(quarantine, "SKILL.md")
	if err != nil {
		return InstallResult{}, err
	}
	normalized, err := importer.Normalize(raw)
	if err != nil {
		code := skill.CodeInvalidContent
		if strings.Contains(err.Error(), "rejected") {
			code = skill.CodeRejected
		}
		return InstallResult{}, &Error{Code: code, Message: err.Error()}
	}
	canonicalRaw := normalized.CanonicalRaw
	document, err := skill.ParseDocument(string(canonicalRaw))
	if err != nil {
		return InstallResult{}, err
	}
	name := document.Metadata.Name
	category := strings.TrimSpace(request.Category)
	if category == "uncategorized" {
		category = ""
	}
	frontmatterCategory := document.Metadata.Metadata.Shelton.Category
	if category != "" && frontmatterCategory != "" && category != frontmatterCategory {
		return InstallResult{}, &Error{
			Code:    skill.CodeInvalidContent,
			Message: "category must match frontmatter metadata.shelton.category",
		}
	}
	if category == "" {
		category = frontmatterCategory
	}
	if category == "" {
		category = "hub"
	}
	if len(category) > 64 || !categoryPattern.MatchString(category) {
		return InstallResult{}, &Error{Code: skill.CodeInvalidContent, Message: "category is invalid"}
	}

	references := referencedSupportFiles(document.Body)
	supportFiles, missing, err := collectSupportFiles(quarantine, references)
	if err != nil {
		return InstallResult{}, err
	}

	staging := filepath.Join(quarantine, ".stage")
	if err := os.Mkdir(staging, 0o700); err != nil {
		return InstallResult{}, &Error{Code: skill.CodeIO, Message: "create staging directory", Err: err}
	}
	files := make([]lockedFile, 0, len(supportFiles)+1)
	selected := append([]string{"SKILL.md"}, supportFiles...)
	var totalBytes int64
	for _, relative := range selected {
		data, err := readQuarantineFile(quarantine, relative)
		if err != nil {
			return InstallResult{}, err
		}
		if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
			return InstallResult{}, &Error{
				Code:    skill.CodeInvalidContent,
				Message: fmt.Sprintf("skill file %q is not valid UTF-8 text", relative),
			}
		}
		if scan := security.ScanSkill(string(data)); !scan.Clean() {
			return InstallResult{}, &Error{
				Code:    skill.CodeRejected,
				Message: fmt.Sprintf("skill file %q rejected: %s", relative, scan.Summary()),
			}
		}
		totalBytes += int64(len(data))
		if totalBytes > maxExtractedBytes {
			return InstallResult{}, &Error{Code: skill.CodeLimitExceeded, Message: "skill is too large"}
		}
		hash := sha256.Sum256(data)
		files = append(files, lockedFile{
			Path:   relative,
			SHA256: hex.EncodeToString(hash[:]),
			Size:   int64(len(data)),
		})
		if err := writeStagedFile(staging, relative, data); err != nil {
			return InstallResult{}, err
		}
	}
	sort.Slice(files, func(a, b int) bool { return files[a].Path < files[b].Path })
	tree := treeHash(files)

	relativeDest := name
	if category != "" {
		relativeDest = category + "/" + name
	}
	destination := filepath.Join(i.skillsDir, filepath.FromSlash(relativeDest))
	if !within(i.skillsDir, destination) {
		return InstallResult{}, &Error{Code: skill.CodeInvalidPath, Message: "install destination escapes the skills directory"}
	}

	existing, err := i.localSkillDirs()
	if err != nil {
		return InstallResult{}, err
	}
	if err := i.checkExternalConflicts(name); err != nil {
		return InstallResult{}, err
	}
	oldDir := ""
	if current, ok := existing[name]; ok {
		if !request.Force {
			return InstallResult{}, &Error{
				Code:    skill.CodeAlreadyExists,
				Message: fmt.Sprintf("skill %q already exists", name),
			}
		}
		oldDir = current
	}
	if info, err := os.Lstat(destination); err == nil {
		if oldDir == "" || !samePath(oldDir, destination) {
			if !info.IsDir() {
				return InstallResult{}, &Error{Code: skill.CodeAlreadyExists, Message: "install destination already exists"}
			}
			return InstallResult{}, &Error{
				Code:    skill.CodeAlreadyExists,
				Message: "install destination already exists and does not belong to this skill",
			}
		}
	} else if !os.IsNotExist(err) {
		return InstallResult{}, &Error{Code: skill.CodeIO, Message: "stat install destination", Err: err}
	}
	if oldDir != "" && within(oldDir, destination) {
		return InstallResult{}, &Error{Code: skill.CodeInvalidPath, Message: "install destination is inside the existing skill"}
	}
	if err := ensureRealDirs(i.skillsDir, filepath.Dir(destination)); err != nil {
		return InstallResult{}, err
	}

	if oldDir != "" {
		backup := filepath.Join(i.hubDir, "replaced-"+quarantineBase(quarantine))
		if err := os.Rename(oldDir, backup); err != nil {
			return InstallResult{}, &Error{Code: skill.CodeIO, Message: "move existing skill aside", Err: err}
		}
		if err := os.Rename(staging, destination); err != nil {
			_ = os.Rename(backup, oldDir)
			return InstallResult{}, &Error{Code: skill.CodeIO, Message: "install skill directory", Err: err}
		}
		if err := os.RemoveAll(backup); err != nil {
			return InstallResult{}, &Error{Code: skill.CodeIO, Message: "remove replaced skill backup", Err: err}
		}
	} else if err := os.Rename(staging, destination); err != nil {
		return InstallResult{}, &Error{Code: skill.CodeIO, Message: "install skill directory", Err: err}
	}

	source := safeAuditSource(spec.Raw)
	entry := lockEntry{
		Name:   name,
		Path:   filepath.ToSlash(relativeDest),
		Source: source,
		Kind:   string(spec.Kind),
		SHA256: tree,
		Files:  files,
		Scanner: scanRecord{
			Version: ScannerVersion,
			Clean:   true,
		},
		InstalledAt: i.now().UTC(),
	}
	if err := i.updateLock(ctx, entry); err != nil {
		return InstallResult{}, err
	}
	if err := i.auditCompleted(entry); err != nil {
		return InstallResult{}, err
	}
	fileNames := make([]string, 0, len(files))
	for _, file := range files {
		fileNames = append(fileNames, file.Path)
	}
	return InstallResult{
		Name:      name,
		Path:      entry.Path,
		Source:    source,
		Kind:      string(spec.Kind),
		SHA256:    tree,
		Files:     fileNames,
		Missing:   missing,
		ScanClean: true,
	}, nil
}

func readQuarantineFile(root, relative string) ([]byte, error) {
	if !validRelativeParts(strings.Split(relative, "/")) {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "quarantine path is invalid"}
	}
	target := filepath.Join(root, filepath.FromSlash(relative))
	if !within(root, target) {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "quarantine path escapes its root"}
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &Error{Code: skill.CodeNotFound, Message: fmt.Sprintf("skill file %q was not found", relative)}
		}
		return nil, &Error{Code: skill.CodeIO, Message: "stat skill file", Err: err}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "skill file is not a regular file"}
	}
	if info.Size() > maxSupportFileSize {
		return nil, &Error{Code: skill.CodeLimitExceeded, Message: fmt.Sprintf("skill file %q is too large", relative)}
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return nil, &Error{Code: skill.CodeIO, Message: "read skill file", Err: err}
	}
	return data, nil
}

func writeStagedFile(staging, relative string, data []byte) error {
	target := filepath.Join(staging, filepath.FromSlash(relative))
	if !within(staging, target) {
		return &Error{Code: skill.CodeInvalidPath, Message: "staged path escapes its root"}
	}
	if err := ensureRealDirs(staging, filepath.Dir(target)); err != nil {
		return err
	}
	if err := os.WriteFile(target, data, 0o600); err != nil {
		return &Error{Code: skill.CodeIO, Message: "write staged skill file", Err: err}
	}
	return nil
}

// referencedSupportFiles extracts relative support paths explicitly mentioned
// in the SKILL.md body. Bare directory references copy the whole directory;
// URLs and prose words that merely resemble a path are ignored.
func referencedSupportFiles(body string) []string {
	matches := supportReferencePattern.FindAllStringIndex(body, -1)
	seen := make(map[string]bool, len(matches))
	refs := make([]string, 0, len(matches))
	for _, match := range matches {
		start, end := match[0], match[1]
		if start > 0 {
			switch body[start-1] {
			case '/', '\\', ':', '@', '#', '-', '_':
				continue
			default:
				if isAlphaNumeric(body[start-1]) {
					continue
				}
			}
		}
		token := strings.TrimRight(body[start:end], ".,;:!?)]}\"'")
		token = strings.TrimSuffix(token, "/")
		token = strings.TrimPrefix(token, "./")
		if !validSupportReference(token) || seen[token] {
			continue
		}
		seen[token] = true
		refs = append(refs, token)
	}
	sort.Strings(refs)
	return refs
}

func validSupportReference(relative string) bool {
	parts := strings.Split(relative, "/")
	if len(parts) == 0 || !supportDirs[parts[0]] {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, `\`) {
			return false
		}
		for _, char := range part {
			if char < 0x20 || char == 0x7f {
				return false
			}
		}
	}
	return true
}

func collectSupportFiles(quarantine string, refs []string) ([]string, []string, error) {
	files := make(map[string]bool, len(refs))
	missing := make([]string, 0)
	for _, ref := range refs {
		target := filepath.Join(quarantine, filepath.FromSlash(ref))
		if !within(quarantine, target) {
			return nil, nil, &Error{Code: skill.CodeInvalidPath, Message: "support reference escapes the skill directory"}
		}
		info, err := os.Lstat(target)
		if err != nil {
			if os.IsNotExist(err) {
				missing = append(missing, ref)
				continue
			}
			return nil, nil, &Error{Code: skill.CodeIO, Message: "stat referenced skill file", Err: err}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, nil, &Error{Code: skill.CodeInvalidPath, Message: "referenced skill file is a symlink"}
		}
		if info.IsDir() {
			walkErr := filepath.WalkDir(target, func(current string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if current == target {
					return nil
				}
				if entry.Type()&os.ModeSymlink != 0 {
					return nil
				}
				if entry.IsDir() {
					return nil
				}
				if !entry.Type().IsRegular() {
					return nil
				}
				relative, err := filepath.Rel(quarantine, current)
				if err != nil {
					return err
				}
				relative = filepath.ToSlash(relative)
				if !validSupportReference(relative) {
					return nil
				}
				files[relative] = true
				if len(files) > maxInstallFiles {
					return &Error{Code: skill.CodeLimitExceeded, Message: "skill has too many support files"}
				}
				return nil
			})
			if walkErr != nil {
				if _, ok := walkErr.(*Error); ok {
					return nil, nil, walkErr
				}
				return nil, nil, &Error{Code: skill.CodeIO, Message: "walk referenced support directory", Err: walkErr}
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return nil, nil, &Error{Code: skill.CodeInvalidPath, Message: "referenced skill path is not a regular file"}
		}
		relative, err := filepath.Rel(quarantine, target)
		if err != nil {
			return nil, nil, &Error{Code: skill.CodeInvalidPath, Message: "resolve referenced skill file", Err: err}
		}
		files[filepath.ToSlash(relative)] = true
	}
	list := make([]string, 0, len(files))
	for file := range files {
		list = append(list, file)
	}
	sort.Strings(list)
	return list, missing, nil
}

func treeHash(files []lockedFile) string {
	digest := sha256.New()
	for _, file := range files {
		_, _ = digest.Write([]byte(file.Path))
		_, _ = digest.Write([]byte{'\n'})
		_, _ = digest.Write([]byte(file.SHA256))
		_, _ = digest.Write([]byte{'\n'})
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// localSkillDirs maps skill names to their directories under the writable root.
func (i *Installer) localSkillDirs() (map[string]string, error) {
	return scanSkillNames(i.skillsDir)
}

func (i *Installer) checkExternalConflicts(name string) error {
	for _, dir := range i.externalDirs {
		names, err := scanSkillNames(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if _, ok := names[name]; ok {
			return &Error{
				Code:    skill.CodeReadOnly,
				Message: fmt.Sprintf("skill %q already exists in a read-only external directory", name),
			}
		}
	}
	return nil
}

func scanSkillNames(root string) (map[string]string, error) {
	names := make(map[string]string)
	root = strings.TrimSpace(root)
	if root == "" {
		return names, nil
	}
	info, err := os.Stat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return names, nil
		}
		return nil, &Error{Code: skill.CodeIO, Message: "stat skills directory", Err: err}
	}
	if !info.IsDir() {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "skills root is not a directory"}
	}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if depth > 4 {
			return nil
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			current := filepath.Join(dir, entry.Name())
			info, err := os.Lstat(current)
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			skillPath := filepath.Join(current, "SKILL.md")
			if fileInfo, err := os.Lstat(skillPath); err == nil &&
				fileInfo.Mode().IsRegular() && fileInfo.Size() <= maxSupportFileSize {
				data, err := os.ReadFile(skillPath)
				if err == nil {
					if document, err := skill.ParseDocument(string(data)); err == nil {
						if _, exists := names[document.Metadata.Name]; !exists {
							names[document.Metadata.Name] = current
						}
					}
				}
				continue
			}
			if err := walk(current, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root, 1); err != nil {
		return nil, &Error{Code: skill.CodeIO, Message: "scan skills directory", Err: err}
	}
	return names, nil
}

func within(root, target string) bool {
	relative, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func samePath(left, right string) bool {
	leftAbsolute, err := filepath.Abs(left)
	if err != nil {
		return false
	}
	rightAbsolute, err := filepath.Abs(right)
	if err != nil {
		return false
	}
	return leftAbsolute == rightAbsolute
}

func quarantineBase(quarantine string) string {
	return filepath.Base(filepath.Clean(quarantine))
}

func isAlphaNumeric(char byte) bool {
	return (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9')
}
