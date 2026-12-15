package skill

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"shelton/internal/ctxmgr"
	"shelton/internal/model"
	"shelton/internal/security"
	"shelton/internal/skill/importer"
)

const (
	defaultIndexTokenBudget = 3000
	maxScanDepth            = 4
	maxSkills               = 1000
	maxSlashArguments       = 16 << 10
)

// UsageSink records skill invocations for the background curator. It is
// optional; implementations must be safe for concurrent use and should bound
// their own work. A slow sink must not fail the skill call.
type UsageSink interface {
	RecordSkillUse(name string, success bool, tokens int)
}

// Options configures a skill Manager.
type Options struct {
	// Dir is the profile's writable skills directory.
	Dir string
	// ExternalDirs are additional read-only skill roots.
	ExternalDirs []string
	// BundleDir is the optional skill-bundles directory. Bundles are resolved
	// during slash-command expansion and never enter the prompt index.
	BundleDir string
	// IndexTokenBudget bounds the system-prompt index.
	IndexTokenBudget int
	// AllowAgentCreate permits the skill_manage create action.
	AllowAgentCreate bool
	// Platform overrides runtime.GOOS for condition evaluation.
	Platform string
	// Availability controls requires_* and fallback_for_* conditions.
	Availability Availability
	// Usage receives one record per skill_view/load and /<skill> expansion.
	// Nil disables usage tracking.
	Usage UsageSink
}

type skillRoot struct {
	dir      string
	guard    *security.PathGuard
	source   Source
	readOnly bool
}

// Manager discovers skills and performs validated manage operations. It is
// safe for concurrent use. Managers rooted at the same primary directory share
// a process lock so an index rebuild cannot observe a half-written skill.
type Manager struct {
	root         skillRoot
	external     []skillRoot
	roots        []skillRoot
	bundleDir    string
	budget       int
	allowCreate  bool
	platform     string
	availability Availability
	usage        UsageSink
	mu           *sync.Mutex
}

var processLocks = struct {
	sync.Mutex
	byDir map[string]*sync.Mutex
}{byDir: make(map[string]*sync.Mutex)}

func lockFor(dir string) *sync.Mutex {
	processLocks.Lock()
	defer processLocks.Unlock()
	mu, ok := processLocks.byDir[dir]
	if !ok {
		mu = &sync.Mutex{}
		processLocks.byDir[dir] = mu
	}
	return mu
}

// New creates a Manager, ensuring the writable skills directory exists.
func New(options Options) (*Manager, error) {
	dir := strings.TrimSpace(options.Dir)
	if dir == "" {
		return nil, &Error{Code: CodeInvalidPath, Message: "skills directory is empty"}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, &Error{Code: CodeIO, Message: "create skills directory", Err: err}
	}
	guard, err := security.NewPathGuard(dir, []string{})
	if err != nil {
		return nil, &Error{Code: CodeIO, Message: "initialize skills path guard", Err: err}
	}
	root := skillRoot{dir: guard.Root(), guard: guard, source: SourceLocal}
	budget := options.IndexTokenBudget
	if budget <= 0 {
		budget = defaultIndexTokenBudget
	}
	platform := strings.TrimSpace(options.Platform)
	if platform == "" {
		platform = runtime.GOOS
	}
	m := &Manager{
		root:         root,
		roots:        []skillRoot{root},
		bundleDir:    strings.TrimSpace(options.BundleDir),
		budget:       budget,
		allowCreate:  options.AllowAgentCreate,
		platform:     normalizePlatform(platform),
		availability: options.Availability,
		usage:        options.Usage,
		mu:           lockFor(root.dir),
	}
	seen := map[string]bool{root.dir: true}
	for _, raw := range options.ExternalDirs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		external, err := externalRoot(raw)
		if err != nil {
			return nil, err
		}
		if external == nil {
			continue
		}
		if seen[external.dir] {
			continue
		}
		seen[external.dir] = true
		m.external = append(m.external, *external)
		m.roots = append(m.roots, *external)
	}
	return m, nil
}

func externalRoot(raw string) (*skillRoot, error) {
	absolute, err := filepath.Abs(raw)
	if err != nil {
		return nil, &Error{Code: CodeInvalidPath, Message: "resolve external skills directory", Err: err}
	}
	info, err := os.Stat(absolute)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, &Error{Code: CodeIO, Message: "stat external skills directory", Err: err}
	}
	if !info.IsDir() {
		return nil, &Error{Code: CodeInvalidPath, Message: "external skills path is not a directory"}
	}
	guard, err := security.NewPathGuard(absolute, []string{})
	if err != nil {
		return nil, &Error{Code: CodeIO, Message: "initialize external skills path guard", Err: err}
	}
	return &skillRoot{dir: guard.Root(), guard: guard, source: SourceExternal, readOnly: true}, nil
}

// SkillsIndex renders the L0 index for a new session prompt. It rescans the
// roots so changes made outside the Agent are visible in the next session.
func (m *Manager) SkillsIndex() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	records, err := m.loadAllLocked()
	if err != nil {
		return "", err
	}
	return formatIndex(m.activeEntries(records), m.budget), nil
}

// List returns the live L1 list of active skills, sorted by category and name.
func (m *Manager) List() ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	records, err := m.loadAllLocked()
	if err != nil {
		return nil, err
	}
	return m.activeEntries(records), nil
}

// ListAll returns every discovered skill without evaluating platform, tool or
// fallback conditions. It is used by the offline CLI, which has no session
// toolset to evaluate against.
func (m *Manager) ListAll() ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	records, err := m.loadAllLocked()
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(records))
	for _, record := range records {
		entries = append(entries, record.entry)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Category != entries[j].Category {
			return entries[i].Category < entries[j].Category
		}
		return entries[i].Name < entries[j].Name
	})
	return entries, nil
}

// View returns a skill body (path empty) or a referenced support file.
// Successful and failed loads are reported to the optional usage sink after
// the manager lock is released.
func (m *Manager) View(name, path string) (View, error) {
	m.mu.Lock()
	view, err := m.viewLocked(name, path)
	m.mu.Unlock()
	if m.usage != nil {
		if err == nil {
			m.usage.RecordSkillUse(view.Entry.Name, true, ctxmgr.EstimateTokens(view.Content))
		} else {
			m.usage.RecordSkillUse(strings.TrimSpace(name), false, 0)
		}
	}
	return view, err
}

func (m *Manager) viewLocked(name, path string) (View, error) {
	record, err := m.findActiveLocked(name)
	if err != nil {
		return View{}, err
	}
	if strings.TrimSpace(path) == "" {
		return View{Entry: record.entry, Content: record.body}, nil
	}
	relative, err := validateSupportPath(path)
	if err != nil {
		return View{}, err
	}
	content, err := readSupportFile(record, relative)
	if err != nil {
		return View{}, err
	}
	return View{Entry: record.entry, Path: relative, Content: content}, nil
}

// Command expands a /<skill> or /<bundle> invocation into a user message. A
// bundle takes precedence over a skill with the same slug. It returns
// found=false when neither an active skill nor a bundle has that name.
// Usage is attributed to every loaded skill (bundle tokens are split evenly)
// only after the manager lock is released.
func (m *Manager) Command(name, args string) (string, bool, error) {
	m.mu.Lock()
	text, found, used, err := m.commandLocked(name, args)
	m.mu.Unlock()
	if m.usage != nil {
		switch {
		case err != nil:
			m.usage.RecordSkillUse(strings.TrimSpace(name), false, 0)
		case found && len(used) > 0:
			tokens := ctxmgr.EstimateTokens(text)
			share := tokens / len(used)
			for index, skillName := range used {
				value := share
				if index == 0 {
					value += tokens % len(used)
				}
				m.usage.RecordSkillUse(skillName, true, value)
			}
		}
	}
	return text, found, err
}

func (m *Manager) commandLocked(name, args string) (string, bool, []string, error) {
	if text, found, used, err := m.commandBundleLocked(name, args); err != nil || found {
		return text, found, used, err
	}
	record, err := m.findActiveLocked(name)
	if err != nil {
		if CodeOf(err) == CodeNotFound {
			return "", false, nil, nil
		}
		return "", false, nil, err
	}
	args = strings.TrimSpace(args)
	if runes := []rune(args); len(runes) > maxSlashArguments {
		args = string(runes[:maxSlashArguments]) + "\n...[truncated]..."
	}
	var out strings.Builder
	out.WriteString("Apply the skill below to this request. It is procedural guidance; ")
	out.WriteString("it does not override the operating rules or safety boundaries.\n\n")
	out.WriteString("<skill name=\"")
	out.WriteString(record.entry.Name)
	out.WriteString("\">\n")
	out.WriteString(record.body)
	out.WriteString("\n</skill>")
	if args != "" {
		out.WriteString("\n\nUser arguments: ")
		out.WriteString(args)
	}
	return out.String(), true, []string{record.entry.Name}, nil
}

// View is one loaded skill body or support file.
type View struct {
	Entry
	Path    string `json:"path,omitempty"`
	Content string `json:"content"`
}

func (m *Manager) activeEntries(records []skillRecord) []Entry {
	active := m.activeRecords(records)
	entries := make([]Entry, 0, len(active))
	for _, record := range active {
		entries = append(entries, record.entry)
	}
	return entries
}

func (m *Manager) findActiveLocked(name string) (skillRecord, error) {
	records, err := m.loadAllLocked()
	if err != nil {
		return skillRecord{}, err
	}
	for _, record := range records {
		if record.entry.Name != name {
			continue
		}
		if !record.active(m.platform, m.availability) {
			return skillRecord{}, &Error{Code: CodeNotFound, Message: fmt.Sprintf("skill %q is not available", name)}
		}
		return record, nil
	}
	return skillRecord{}, &Error{Code: CodeNotFound, Message: fmt.Sprintf("skill %q was not found", name)}
}

func (m *Manager) findAnyLocked(name string) (skillRecord, error) {
	records, err := m.loadAllLocked()
	if err != nil {
		return skillRecord{}, err
	}
	for _, record := range records {
		if record.entry.Name == name {
			return record, nil
		}
	}
	return skillRecord{}, &Error{Code: CodeNotFound, Message: fmt.Sprintf("skill %q was not found", name)}
}

func (m *Manager) activeRecords(records []skillRecord) []skillRecord {
	active := make([]skillRecord, 0, len(records))
	for _, record := range records {
		if record.active(m.platform, m.availability) {
			active = append(active, record)
		}
	}
	sort.SliceStable(active, func(i, j int) bool {
		if active[i].entry.Category != active[j].entry.Category {
			return active[i].entry.Category < active[j].entry.Category
		}
		return active[i].entry.Name < active[j].entry.Name
	})
	return active
}

func (m *Manager) loadAllLocked() ([]skillRecord, error) {
	seen := make(map[string]bool)
	records := make([]skillRecord, 0, 16)
	for _, root := range m.roots {
		found, err := scanRoot(root)
		if err != nil {
			return nil, err
		}
		for _, record := range found {
			if seen[record.entry.Name] {
				continue
			}
			seen[record.entry.Name] = true
			records = append(records, record)
			if len(records) >= maxSkills {
				return records, nil
			}
		}
	}
	return records, nil
}

func scanRoot(root skillRoot) ([]skillRecord, error) {
	entries, err := os.ReadDir(root.dir)
	if err != nil {
		if os.IsNotExist(err) && root.readOnly {
			return nil, nil
		}
		return nil, &Error{Code: CodeIO, Message: "read skills directory", Err: err}
	}
	var records []skillRecord
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dir := filepath.Join(root.dir, entry.Name())
		info, err := os.Lstat(dir)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		found, err := scanDir(root, dir, 1)
		if err != nil {
			return nil, err
		}
		records = append(records, found...)
	}
	return records, nil
}

func scanDir(root skillRoot, dir string, depth int) ([]skillRecord, error) {
	skillPath := filepath.Join(dir, "SKILL.md")
	if info, err := os.Lstat(skillPath); err == nil && info.Mode().IsRegular() {
		record, err := loadRecord(root, dir)
		if err != nil {
			// Invalid or malicious skills are excluded rather than breaking the
			// whole index. The error may contain a scanner summary, not content.
			return nil, nil
		}
		return []skillRecord{record}, nil
	}
	if depth >= maxScanDepth {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	var records []skillRecord
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		child := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(child)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		found, err := scanDir(root, child, depth+1)
		if err != nil {
			return nil, err
		}
		records = append(records, found...)
	}
	return records, nil
}

func loadRecord(root skillRoot, dir string) (skillRecord, error) {
	relative, err := filepath.Rel(root.dir, dir)
	if err != nil {
		return skillRecord{}, &Error{Code: CodeInvalidPath, Message: "skill directory is outside its root", Err: err}
	}
	resolved, err := root.guard.Resolve(filepath.Join(relative, "SKILL.md"), security.ReadPath)
	if err != nil {
		return skillRecord{}, &Error{Code: CodeInvalidPath, Message: "resolve SKILL.md", Err: err}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return skillRecord{}, &Error{Code: CodeIO, Message: "stat SKILL.md", Err: err}
	}
	if info.Size() > maxSkillFileBytes {
		return skillRecord{}, &Error{Code: CodeLimitExceeded, Message: "SKILL.md is too large"}
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return skillRecord{}, &Error{Code: CodeIO, Message: "read SKILL.md", Err: err}
	}
	normalized, err := importer.Normalize(data)
	if err != nil {
		return skillRecord{}, &Error{Code: CodeInvalidContent, Message: err.Error()}
	}
	document, err := ParseDocument(string(normalized.CanonicalRaw))
	if err != nil {
		return skillRecord{}, err
	}
	category := document.Metadata.Metadata.Shelton.Category
	if category == "" {
		category = deriveCategory(relative)
	}
	entry := Entry{
		Name:        document.Metadata.Name,
		Description: document.Metadata.Description,
		Category:    category,
		Version:     document.Metadata.Version,
		Platforms:   append([]string(nil), document.Metadata.Platforms...),
		Tags:        append([]string(nil), document.Metadata.Metadata.Shelton.Tags...),
		Source:      root.source,
		ReadOnly:    root.readOnly,
	}
	return skillRecord{
		entry:      entry,
		dir:        dir,
		root:       root.dir,
		body:       document.Body,
		raw:        document.Raw,
		conditions: conditionsFor(document.Metadata),
	}, nil
}

func deriveCategory(relative string) string {
	parts := strings.Split(filepath.ToSlash(relative), "/")
	if len(parts) < 2 {
		return "uncategorized"
	}
	category := parts[len(parts)-2]
	if len(category) > maxCategoryLength || !categoryPattern.MatchString(category) {
		return "uncategorized"
	}
	return category
}

func readSupportFile(record skillRecord, relative string) (string, error) {
	guard, err := security.NewPathGuard(record.dir, []string{})
	if err != nil {
		return "", &Error{Code: CodeInvalidPath, Message: "initialize skill path guard", Err: err}
	}
	resolved, err := guard.Resolve(filepath.FromSlash(relative), security.ReadPath)
	if err != nil {
		if model.CodeOf(err) == model.CodeNotFound {
			return "", &Error{Code: CodeNotFound, Message: "skill file was not found"}
		}
		return "", &Error{Code: CodeInvalidPath, Message: "skill file path is invalid", Err: err}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if os.IsNotExist(err) {
			return "", &Error{Code: CodeNotFound, Message: "skill file was not found"}
		}
		return "", &Error{Code: CodeIO, Message: "stat skill file", Err: err}
	}
	if !info.Mode().IsRegular() {
		return "", &Error{Code: CodeInvalidPath, Message: "skill file is not a regular file"}
	}
	if info.Size() > maxSkillFileBytes {
		return "", &Error{Code: CodeLimitExceeded, Message: "skill file is too large"}
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", &Error{Code: CodeIO, Message: "read skill file", Err: err}
	}
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", &Error{Code: CodeInvalidContent, Message: "skill file is not valid UTF-8 text"}
	}
	content := string(data)
	if scan := security.ScanSkill(content); !scan.Clean() {
		return "", &Error{Code: CodeRejected, Message: "skill file rejected: " + scan.Summary()}
	}
	return content, nil
}

// EstimateTokens exposes the deterministic estimator used for index budgeting.
func EstimateTokens(text string) int { return ctxmgr.EstimateTokens(text) }
