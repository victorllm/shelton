package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/security"
)

const (
	// separator is a standalone line between entries.
	separator = "§"
	// maxFileBytes bounds reads so a manually corrupted memory file cannot
	// exhaust memory before the character limit is checked.
	maxFileBytes = 1 << 20
)

// ErrorCode classifies memory failures for the memory tool and callers.
type ErrorCode string

const (
	CodeInvalidTarget  ErrorCode = "invalid_target"
	CodeInvalidContent ErrorCode = "invalid_content"
	CodeDuplicateEntry ErrorCode = "duplicate_entry"
	CodeEntryNotFound  ErrorCode = "entry_not_found"
	CodeAmbiguousMatch ErrorCode = "ambiguous_match"
	CodeLimitExceeded  ErrorCode = "memory_limit_exceeded"
	CodeRejected       ErrorCode = "memory_rejected"
	CodeIO             ErrorCode = "memory_io_error"
)

// Target identifies one bounded memory file.
type Target string

const (
	// TargetMemory is the agent's own durable memory (MEMORY.md).
	TargetMemory Target = "memory"
	// TargetUser is the user profile memory (USER.md).
	TargetUser Target = "user"
)

// Valid reports whether the target is known.
func (t Target) Valid() bool {
	_, ok := targetSpecs[t]
	return ok
}

// Usage is the live capacity of one memory file. Chars counts Unicode code
// points in the serialized entries, including separator lines and newlines.
type Usage struct {
	Chars     int `json:"chars"`
	Limit     int `json:"limit"`
	Remaining int `json:"remaining"`
	Percent   int `json:"percent"`
}

// State is the current entries and usage for one target. It is returned by
// every mutation so the tool can show live capacity to the model.
type State struct {
	Target  Target   `json:"target"`
	Entries []string `json:"entries"`
	Usage   Usage    `json:"usage"`
}

// Error is a typed memory error. State is optional and carries the current
// entries so the tool can help the model correct an over-limit or ambiguous
// write without a separate read operation.
type Error struct {
	Code    ErrorCode
	Message string
	State   *State
	Err     error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	message := string(e.Code)
	if e.Message != "" {
		message += ": " + e.Message
	}
	if e.Err != nil {
		message += ": " + e.Err.Error()
	}
	return message
}

func (e *Error) Unwrap() error { return e.Err }

// CodeOf returns the memory error code, or CodeIO for non-memory errors.
func CodeOf(err error) ErrorCode {
	var memoryErr *Error
	if errors.As(err, &memoryErr) {
		return memoryErr.Code
	}
	return CodeIO
}

// StateOf returns a copy of the state attached to err, if any.
func StateOf(err error) (State, bool) {
	var memoryErr *Error
	if errors.As(err, &memoryErr) && memoryErr.State != nil {
		state := *memoryErr.State
		state.Entries = cloneEntries(state.Entries)
		return state, true
	}
	return State{}, false
}

// Options configures a Manager.
type Options struct {
	// Dir is the profile's memories directory.
	Dir string
	// MemoryLimit is MEMORY.md's limit in Unicode code points.
	MemoryLimit int
	// UserLimit is USER.md's limit in Unicode code points.
	UserLimit int
}

type targetSpec struct {
	file  string
	title string
	limit int
}

var targetSpecs = map[Target]targetSpec{
	TargetMemory: {file: "MEMORY.md", title: "MEMORY (your personal notes)"},
	TargetUser:   {file: "USER.md", title: "USER PROFILE"},
}

// Manager owns the two memory files. The mutex serializes reads, writes and
// snapshots within this process; the single-runtime invariant means there is no
// second writer per profile.
type Manager struct {
	guard       *security.PathGuard
	memoryLimit int
	userLimit   int
	// mu is shared by every Manager rooted at the same directory. A process
	// can construct more than one Manager for a profile (for example an
	// in-process test helper), and per-instance locks would lose updates.
	mu *sync.Mutex
}

// processLocks is keyed by canonical memory directory. Entries live for the
// process lifetime; the number of profiles in one runtime is small.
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

// New creates a Manager rooted at opts.Dir and ensures the directory exists.
func New(opts Options) (*Manager, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return nil, &Error{Code: CodeInvalidTarget, Message: "memory directory is empty"}
	}
	if opts.MemoryLimit <= 0 {
		return nil, &Error{Code: CodeInvalidTarget, Message: "memory limit must be positive"}
	}
	if opts.UserLimit <= 0 {
		return nil, &Error{Code: CodeInvalidTarget, Message: "user memory limit must be positive"}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, &Error{Code: CodeIO, Message: "create memory directory", Err: err}
	}
	// The memory directory is a dedicated root. Disable the default protected
	// path list: ~/.shelton/memories is intentionally outside the workspace,
	// and the file tools' guard never receives this root.
	guard, err := security.NewPathGuard(dir, []string{})
	if err != nil {
		return nil, &Error{Code: CodeIO, Message: "initialize memory path guard", Err: err}
	}
	return &Manager{
		guard:       guard,
		memoryLimit: opts.MemoryLimit,
		userLimit:   opts.UserLimit,
		mu:          lockFor(guard.Root()),
	}, nil
}

// MemorySnapshot formats both non-empty targets in the frozen system-prompt
// format from design.md §10.2. It reloads the files so a new session sees
// edits made since the previous session, including human edits.
func (m *Manager) MemorySnapshot() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var blocks []string
	for _, target := range []Target{TargetMemory, TargetUser} {
		state, err := m.loadLocked(target)
		if err != nil {
			return "", err
		}
		if len(state.Entries) == 0 {
			continue
		}
		blocks = append(blocks, formatSnapshot(state))
	}
	return strings.Join(blocks, "\n\n"), nil
}

// State returns the live entries and usage for target.
func (m *Manager) State(target Target) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !target.Valid() {
		return State{}, invalidTarget()
	}
	return m.loadLocked(target)
}

// Add appends content as a new entry after rejecting exact duplicates and
// writes that would exceed the target limit.
func (m *Manager) Add(target Target, content string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	spec, ok := m.specFor(target)
	if !ok {
		return State{}, invalidTarget()
	}
	state, err := m.loadLocked(target)
	if err != nil {
		return State{}, err
	}
	entry, err := normalizeContent(content)
	if err != nil {
		return State{}, attachState(err, state)
	}
	if err := checkText(spec.file, entry); err != nil {
		return State{}, attachState(err, state)
	}
	for _, existing := range state.Entries {
		if existing == entry {
			return State{}, attachState(&Error{
				Code:    CodeDuplicateEntry,
				Message: "an identical entry already exists",
			}, state)
		}
	}

	entries := append(cloneEntries(state.Entries), entry)
	next := newState(target, entries, spec.limit)
	if next.Usage.Chars > spec.limit {
		return State{}, attachState(&Error{
			Code: CodeLimitExceeded,
			Message: fmt.Sprintf("entry would use %d/%d characters; merge or remove entries first",
				next.Usage.Chars, spec.limit),
		}, state)
	}
	if err := m.writeLocked(target, entries); err != nil {
		return State{}, attachState(err, state)
	}
	return next, nil
}

// Replace replaces the single entry containing oldText with content. oldText
// must occur exactly once across all entries.
func (m *Manager) Replace(target Target, oldText, content string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	spec, ok := m.specFor(target)
	if !ok {
		return State{}, invalidTarget()
	}
	state, err := m.loadLocked(target)
	if err != nil {
		return State{}, err
	}
	oldText, err = normalizeOldText(oldText)
	if err != nil {
		return State{}, attachState(err, state)
	}
	entry, err := normalizeContent(content)
	if err != nil {
		return State{}, attachState(err, state)
	}
	if err := checkText(spec.file, entry); err != nil {
		return State{}, attachState(err, state)
	}
	index, _, err := findUnique(state.Entries, oldText)
	if err != nil {
		return State{}, attachState(err, state)
	}
	updated := strings.TrimSpace(strings.Replace(state.Entries[index], oldText, entry, 1))
	if updated == "" {
		return State{}, attachState(&Error{
			Code:    CodeInvalidContent,
			Message: "replacement would produce an empty entry",
		}, state)
	}
	for i, existing := range state.Entries {
		if i != index && existing == updated {
			return State{}, attachState(&Error{
				Code:    CodeDuplicateEntry,
				Message: "replacement duplicates another entry",
			}, state)
		}
	}
	if updated == state.Entries[index] {
		return state, nil
	}

	entries := cloneEntries(state.Entries)
	entries[index] = updated
	next := newState(target, entries, spec.limit)
	if next.Usage.Chars > spec.limit {
		return State{}, attachState(&Error{
			Code: CodeLimitExceeded,
			Message: fmt.Sprintf("replacement would use %d/%d characters; shorten it or remove entries first",
				next.Usage.Chars, spec.limit),
		}, state)
	}
	if err := m.writeLocked(target, entries); err != nil {
		return State{}, attachState(err, state)
	}
	return next, nil
}

// Remove deletes the entry containing oldText. oldText must occur exactly once
// across all entries.
func (m *Manager) Remove(target Target, oldText string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	spec, ok := m.specFor(target)
	if !ok {
		return State{}, invalidTarget()
	}
	state, err := m.loadLocked(target)
	if err != nil {
		return State{}, err
	}
	oldText, err = normalizeOldText(oldText)
	if err != nil {
		return State{}, attachState(err, state)
	}
	index, _, err := findUnique(state.Entries, oldText)
	if err != nil {
		return State{}, attachState(err, state)
	}

	entries := append(cloneEntries(state.Entries[:index]), state.Entries[index+1:]...)
	next := newState(target, entries, spec.limit)
	if err := m.writeLocked(target, entries); err != nil {
		return State{}, attachState(err, state)
	}
	return next, nil
}

// Restore replaces all entries for target with entries. It is used by the
// curator to roll back a previously applied suggestion and preserves the
// original entry order exactly. Every entry is normalized and scanned, exact
// duplicates and over-limit states are rejected, and the file is written
// atomically under the shared process lock.
func (m *Manager) Restore(target Target, entries []string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	spec, ok := m.specFor(target)
	if !ok {
		return State{}, invalidTarget()
	}
	normalized := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		value, err := normalizeContent(entry)
		if err != nil {
			return State{}, attachState(err, newState(target, normalized, spec.limit))
		}
		if err := checkText(spec.file, value); err != nil {
			return State{}, attachState(err, newState(target, normalized, spec.limit))
		}
		if _, exists := seen[value]; exists {
			return State{}, attachState(&Error{
				Code:    CodeDuplicateEntry,
				Message: "restored entries contain an exact duplicate",
			}, newState(target, normalized, spec.limit))
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}
	next := newState(target, normalized, spec.limit)
	if next.Usage.Chars > spec.limit {
		return State{}, attachState(&Error{
			Code: CodeLimitExceeded,
			Message: fmt.Sprintf("restored entries would use %d/%d characters",
				next.Usage.Chars, spec.limit),
		}, next)
	}
	current, err := m.loadLocked(target)
	if err != nil {
		return State{}, err
	}
	if err := m.writeLocked(target, normalized); err != nil {
		return State{}, attachState(err, current)
	}
	return next, nil
}

func (m *Manager) loadLocked(target Target) (State, error) {
	spec, ok := m.specFor(target)
	if !ok {
		return State{}, invalidTarget()
	}
	entries, err := m.readLocked(spec)
	if err != nil {
		return State{}, err
	}
	body := strings.Join(entries, "\n"+separator+"\n")
	if scan := security.ScanMemory(body); !scan.Clean() {
		return State{}, &Error{
			Code:    CodeRejected,
			Message: fmt.Sprintf("%s rejected: %s", spec.file, scan.Summary()),
		}
	}
	return newState(target, entries, spec.limit), nil
}

func (m *Manager) readLocked(spec targetSpec) ([]string, error) {
	resolved, err := m.guard.Resolve(spec.file, security.ReadPath)
	if err != nil {
		if model.IsCode(err, model.CodeNotFound) {
			return []string{}, nil
		}
		return nil, &Error{
			Code:    CodeIO,
			Message: fmt.Sprintf("read %s", spec.file),
			Err:     err,
		}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, &Error{
			Code:    CodeIO,
			Message: fmt.Sprintf("stat %s", spec.file),
			Err:     err,
		}
	}
	if info.Size() > maxFileBytes {
		return nil, &Error{
			Code:    CodeIO,
			Message: fmt.Sprintf("%s exceeds %d bytes", spec.file, maxFileBytes),
		}
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, &Error{
			Code:    CodeIO,
			Message: fmt.Sprintf("read %s", spec.file),
			Err:     err,
		}
	}
	text, err := normalizeFileText(data, spec.file)
	if err != nil {
		return nil, err
	}
	return parseEntries(text), nil
}

func (m *Manager) writeLocked(target Target, entries []string) error {
	spec, ok := m.specFor(target)
	if !ok {
		return invalidTarget()
	}
	resolved, err := m.guard.Resolve(spec.file, security.WritePath)
	if err != nil {
		return &Error{
			Code:    CodeIO,
			Message: fmt.Sprintf("write %s", spec.file),
			Err:     err,
		}
	}
	if err := atomicWrite(resolved, []byte(serializeEntries(entries))); err != nil {
		return &Error{
			Code:    CodeIO,
			Message: fmt.Sprintf("write %s", spec.file),
			Err:     err,
		}
	}
	return nil
}

func (m *Manager) specFor(target Target) (targetSpec, bool) {
	spec, ok := targetSpecs[target]
	if !ok {
		return targetSpec{}, false
	}
	switch target {
	case TargetMemory:
		spec.limit = m.memoryLimit
	case TargetUser:
		spec.limit = m.userLimit
	}
	return spec, true
}

func invalidTarget() error {
	return &Error{
		Code:    CodeInvalidTarget,
		Message: fmt.Sprintf("target must be %q or %q", TargetMemory, TargetUser),
	}
}

func normalizeFileText(data []byte, name string) (string, error) {
	if !utf8.Valid(data) {
		return "", &Error{Code: CodeIO, Message: fmt.Sprintf("%s is not valid UTF-8", name)}
	}
	text := string(data)
	if strings.ContainsRune(text, 0) {
		return "", &Error{Code: CodeIO, Message: fmt.Sprintf("%s contains a NUL byte", name)}
	}
	// Editors commonly add a UTF-8 BOM and Windows line endings. Normalizing
	// them on read keeps the logical entry format stable without mutating the
	// human-editable file.
	text = strings.TrimPrefix(text, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text, nil
}

func normalizeContent(content string) (string, error) {
	if !utf8.ValidString(content) {
		return "", &Error{Code: CodeInvalidContent, Message: "content is not valid UTF-8"}
	}
	if strings.ContainsRune(content, 0) {
		return "", &Error{Code: CodeInvalidContent, Message: "content contains a NUL byte"}
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	content = strings.TrimSpace(content)
	if content == "" {
		return "", &Error{Code: CodeInvalidContent, Message: "content is empty"}
	}
	if hasSeparatorLine(content) {
		return "", &Error{
			Code:    CodeInvalidContent,
			Message: fmt.Sprintf("content must not contain a standalone %q line", separator),
		}
	}
	return content, nil
}

func normalizeOldText(oldText string) (string, error) {
	if !utf8.ValidString(oldText) {
		return "", &Error{Code: CodeInvalidContent, Message: "old_text is not valid UTF-8"}
	}
	if strings.ContainsRune(oldText, 0) {
		return "", &Error{Code: CodeInvalidContent, Message: "old_text contains a NUL byte"}
	}
	oldText = strings.ReplaceAll(oldText, "\r\n", "\n")
	oldText = strings.ReplaceAll(oldText, "\r", "\n")
	oldText = strings.TrimSpace(oldText)
	if oldText == "" {
		return "", &Error{Code: CodeInvalidContent, Message: "old_text is empty"}
	}
	return oldText, nil
}

func checkText(source, text string) error {
	scan := security.ScanMemory(text)
	if scan.Clean() {
		return nil
	}
	return &Error{
		Code:    CodeRejected,
		Message: fmt.Sprintf("%s rejected: %s", source, scan.Summary()),
	}
}

// findUnique returns the index of the only entry containing oldText and the
// number of occurrences. Substring matching is intentional: the model does
// not need to reproduce an entire multiline entry.
func findUnique(entries []string, oldText string) (int, int, error) {
	index := -1
	occurrences := 0
	for i, entry := range entries {
		count := strings.Count(entry, oldText)
		if count == 0 {
			continue
		}
		occurrences += count
		index = i
	}
	switch {
	case occurrences == 0:
		return -1, 0, &Error{Code: CodeEntryNotFound, Message: "old_text did not match any entry"}
	case occurrences > 1:
		return -1, occurrences, &Error{
			Code:    CodeAmbiguousMatch,
			Message: "old_text matches more than one entry or occurs more than once",
		}
	default:
		return index, occurrences, nil
	}
}

func parseEntries(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return []string{}
	}
	entries := make([]string, 0, 4)
	var current []string
	flush := func() {
		if len(current) == 0 {
			return
		}
		entry := strings.TrimSpace(strings.Join(current, "\n"))
		if entry != "" {
			entries = append(entries, entry)
		}
		current = nil
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == separator {
			flush()
			continue
		}
		current = append(current, line)
	}
	flush()
	return entries
}

func serializeEntries(entries []string) string {
	if len(entries) == 0 {
		return ""
	}
	return strings.Join(entries, "\n"+separator+"\n") + "\n"
}

func newState(target Target, entries []string, limit int) State {
	copied := cloneEntries(entries)
	chars := utf8.RuneCountInString(strings.Join(copied, "\n"+separator+"\n"))
	percent := 0
	if limit > 0 {
		percent = (chars*100 + limit/2) / limit
	}
	return State{
		Target:  target,
		Entries: copied,
		Usage: Usage{
			Chars:     chars,
			Limit:     limit,
			Remaining: limit - chars,
			Percent:   percent,
		},
	}
}

func cloneEntries(entries []string) []string {
	copied := make([]string, len(entries))
	copy(copied, entries)
	return copied
}

func attachState(err error, state State) error {
	if err == nil {
		return nil
	}
	var memoryErr *Error
	if errors.As(err, &memoryErr) {
		if memoryErr.State != nil {
			return err
		}
		cloned := *memoryErr
		stateCopy := state
		cloned.State = &stateCopy
		return &cloned
	}
	stateCopy := state
	return &Error{
		Code:    CodeIO,
		Message: err.Error(),
		State:   &stateCopy,
		Err:     err,
	}
}

func hasSeparatorLine(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == separator {
			return true
		}
	}
	return false
}

// atomicWrite writes data to a temporary file in the target directory, fsyncs
// it and renames it into place. The temporary file is created 0600, so the
// final file never exists with broader permissions.
func atomicWrite(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".shelton-memory-*")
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
