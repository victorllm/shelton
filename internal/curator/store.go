package curator

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
)

const (
	stateVersion     = 1
	maxSkillNameRune = 200
	maxAuditBytes    = 8 << 20
	maxAuditDetail   = 500
)

// Store persists usage, suggestions and the audit log under one directory.
// JSON files are replaced atomically; mutations take a cross-process file lock
// so a running serve process and an offline CLI can share the profile.
type Store struct {
	dir string
}

// NewStore creates the curator directory when missing. It does not read the
// state files; corruption is reported by the first Load call so a broken
// curator file cannot block runtime startup.
func NewStore(dir string) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, model.NewError(model.CodeInvalidInput, "curator.store", "curator directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, model.WrapError(model.CodeStore, "curator.store", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, model.WrapError(model.CodeStore, "curator.store", err)
	}
	return &Store{dir: dir}, nil
}

// Dir returns the curator state directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) usagePath() string       { return filepath.Join(s.dir, "usage.json") }
func (s *Store) suggestionsPath() string { return filepath.Join(s.dir, "suggestions.json") }
func (s *Store) auditPath() string       { return filepath.Join(s.dir, "audit.jsonl") }
func (s *Store) lockPath() string        { return filepath.Join(s.dir, "state.lock") }

type usageFile struct {
	Version   int         `json:"version"`
	UpdatedAt time.Time   `json:"updated_at"`
	Skills    []SkillStat `json:"skills"`
}

type suggestionsFile struct {
	Version     int          `json:"version"`
	UpdatedAt   time.Time    `json:"updated_at"`
	Suggestions []Suggestion `json:"suggestions"`
}

// LoadUsage reads the persisted usage table. A missing file returns an empty
// table.
func (s *Store) LoadUsage(ctx context.Context) ([]SkillStat, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	var file usageFile
	if err := readJSON(s.usagePath(), &file); err != nil {
		return nil, err
	}
	stats := make([]SkillStat, 0, len(file.Skills))
	for _, stat := range file.Skills {
		normalized, err := normalizeStat(stat)
		if err != nil {
			return nil, model.WrapErrorf(model.CodeStore, "curator.store.usage", err,
				"invalid skill usage record")
		}
		stats = append(stats, normalized)
	}
	if len(stats) > MaxTrackedSkills {
		stats = stats[:MaxTrackedSkills]
	}
	return stats, nil
}

// SaveUsage replaces the usage table atomically under the state lock.
func (s *Store) SaveUsage(ctx context.Context, stats []SkillStat) error {
	normalized := make([]SkillStat, 0, len(stats))
	for _, stat := range stats {
		value, err := normalizeStat(stat)
		if err != nil {
			continue
		}
		normalized = append(normalized, value)
	}
	sort.Slice(normalized, func(i, j int) bool { return normalized[i].Name < normalized[j].Name })
	if len(normalized) > MaxTrackedSkills {
		normalized = normalized[:MaxTrackedSkills]
	}
	file := usageFile{Version: stateVersion, UpdatedAt: time.Now().UTC(), Skills: normalized}
	return s.writeLocked(ctx, s.usagePath(), file)
}

// ListSuggestions reads every persisted suggestion.
func (s *Store) ListSuggestions(ctx context.Context) ([]Suggestion, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	var file suggestionsFile
	if err := readJSON(s.suggestionsPath(), &file); err != nil {
		return nil, err
	}
	suggestions := make([]Suggestion, 0, len(file.Suggestions))
	for _, suggestion := range file.Suggestions {
		if err := validateStoredSuggestion(suggestion); err != nil {
			return nil, err
		}
		suggestions = append(suggestions, suggestion)
	}
	return suggestions, nil
}

// GetSuggestion returns one suggestion by id.
func (s *Store) GetSuggestion(ctx context.Context, id string) (Suggestion, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Suggestion{}, model.NewError(model.CodeInvalidInput, "curator.store", "suggestion id is empty")
	}
	suggestions, err := s.ListSuggestions(ctx)
	if err != nil {
		return Suggestion{}, err
	}
	for _, suggestion := range suggestions {
		if suggestion.ID == id {
			return suggestion, nil
		}
	}
	return Suggestion{}, model.NewError(model.CodeNotFound, "curator.store",
		fmt.Sprintf("suggestion %q was not found", id))
}

// AddSuggestions validates, deduplicates and persists new pending suggestions.
// It returns only the suggestions that were actually added.
func (s *Store) AddSuggestions(ctx context.Context, incoming []Suggestion) ([]Suggestion, error) {
	if len(incoming) == 0 {
		return nil, nil
	}
	now := time.Now().UTC()
	prepared := make([]Suggestion, 0, len(incoming))
	for _, suggestion := range incoming {
		value, err := prepareSuggestion(suggestion, now)
		if err != nil {
			return nil, err
		}
		prepared = append(prepared, value)
	}

	var added []Suggestion
	err := s.withLock(ctx, func() error {
		var file suggestionsFile
		if err := readJSON(s.suggestionsPath(), &file); err != nil {
			return err
		}
		existing := make(map[string]bool, len(file.Suggestions))
		perKey := make(map[string]int)
		for _, suggestion := range file.Suggestions {
			if suggestion.Status != StatusPending {
				continue
			}
			existing[fingerprint(suggestion)] = true
			perKey[suggestionKey(suggestion)]++
		}
		for _, suggestion := range prepared {
			key := fingerprint(suggestion)
			if existing[key] {
				continue
			}
			if perKey[suggestionKey(suggestion)] >= MaxPendingPerKey {
				continue
			}
			existing[key] = true
			perKey[suggestionKey(suggestion)]++
			file.Suggestions = append(file.Suggestions, suggestion)
			added = append(added, suggestion)
		}
		if len(added) == 0 {
			return nil
		}
		file.Version = stateVersion
		file.UpdatedAt = now
		file.Suggestions = pruneSuggestions(file.Suggestions)
		return writeJSONAtomic(s.suggestionsPath(), file)
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

// UpdateSuggestion applies update to one suggestion under the state lock. The
// update function must check the current status; returning an error leaves the
// file untouched.
func (s *Store) UpdateSuggestion(ctx context.Context, id string, update func(*Suggestion) error) (Suggestion, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Suggestion{}, model.NewError(model.CodeInvalidInput, "curator.store", "suggestion id is empty")
	}
	if update == nil {
		return Suggestion{}, model.NewError(model.CodeInvalidInput, "curator.store", "update callback is nil")
	}
	var result Suggestion
	err := s.withLock(ctx, func() error {
		var file suggestionsFile
		if err := readJSON(s.suggestionsPath(), &file); err != nil {
			return err
		}
		for index := range file.Suggestions {
			if file.Suggestions[index].ID != id {
				continue
			}
			next := file.Suggestions[index]
			if err := update(&next); err != nil {
				return err
			}
			next.UpdatedAt = time.Now().UTC()
			file.Suggestions[index] = next
			file.Version = stateVersion
			file.UpdatedAt = next.UpdatedAt
			if err := writeJSONAtomic(s.suggestionsPath(), file); err != nil {
				return err
			}
			result = next
			return nil
		}
		return model.NewError(model.CodeNotFound, "curator.store",
			fmt.Sprintf("suggestion %q was not found", id))
	})
	if err != nil {
		return Suggestion{}, err
	}
	return result, nil
}

// AppendAudit appends one event to the JSONL audit log. Entry text never
// reaches the log; callers pass reasons or summaries only.
func (s *Store) AppendAudit(ctx context.Context, event AuditEvent) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	} else {
		event.Time = event.Time.UTC()
	}
	event.Detail = trimRunes(cleanLine(event.Detail), maxAuditDetail)
	data, err := json.Marshal(event)
	if err != nil {
		return model.WrapError(model.CodeInternal, "curator.store.audit", err)
	}
	data = append(data, '\n')
	return s.withLock(ctx, func() error {
		file, err := os.OpenFile(s.auditPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return model.WrapError(model.CodeStore, "curator.store.audit", err)
		}
		defer file.Close()
		if _, err := file.Write(data); err != nil {
			return model.WrapError(model.CodeStore, "curator.store.audit", err)
		}
		return nil
	})
}

// AuditTail returns up to limit newest audit events in chronological order.
func (s *Store) AuditTail(ctx context.Context, limit int) ([]AuditEvent, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	file, err := os.Open(s.auditPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, model.WrapError(model.CodeStore, "curator.store.audit", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, model.WrapError(model.CodeStore, "curator.store.audit", err)
	}
	offset := int64(0)
	if info.Size() > maxAuditBytes {
		offset = info.Size() - maxAuditBytes
	}
	if _, err := file.Seek(offset, 0); err != nil {
		return nil, model.WrapError(model.CodeStore, "curator.store.audit", err)
	}
	events := make([]AuditEvent, 0, limit)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	first := offset > 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if first {
			// The first line may be a partial record after seeking.
			first = false
			if offset > 0 {
				continue
			}
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event AuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		events = append(events, event)
		if len(events) > limit {
			events = events[1:]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, model.WrapError(model.CodeStore, "curator.store.audit", err)
	}
	return events, nil
}

func (s *Store) withLock(ctx context.Context, fn func() error) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	release, err := acquireFileLock(ctx, s.lockPath())
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

func (s *Store) writeLocked(ctx context.Context, path string, value any) error {
	return s.withLock(ctx, func() error { return writeJSONAtomic(path, value) })
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return model.WrapError(model.CodeStore, "curator.store.read", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(value); err != nil {
		return model.WrapErrorf(model.CodeStore, "curator.store.read", err,
			"curator state %s is corrupt", filepath.Base(path))
	}
	return nil
}

func writeJSONAtomic(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return model.WrapError(model.CodeInternal, "curator.store.write", err)
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data)
}

func writeFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".shelton-curator-*")
	if err != nil {
		return model.WrapError(model.CodeStore, "curator.store.write", err)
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
		return model.WrapError(model.CodeStore, "curator.store.write", err)
	}
	if err = temp.Chmod(0o600); err != nil {
		return model.WrapError(model.CodeStore, "curator.store.write", err)
	}
	if err = temp.Sync(); err != nil {
		return model.WrapError(model.CodeStore, "curator.store.write", err)
	}
	closeErr := temp.Close()
	closed = true
	if closeErr != nil {
		return model.WrapError(model.CodeStore, "curator.store.write", closeErr)
	}
	if err = os.Rename(tempName, path); err != nil {
		return model.WrapError(model.CodeStore, "curator.store.write", err)
	}
	return nil
}

func prepareSuggestion(suggestion Suggestion, now time.Time) (Suggestion, error) {
	if suggestion.Status == "" {
		suggestion.Status = StatusPending
	}
	if suggestion.Status != StatusPending {
		return Suggestion{}, model.NewError(model.CodeInvalidInput, "curator.suggestion",
			"new suggestions must be pending")
	}
	if suggestion.Source == "" {
		suggestion.Source = SourceDeterministic
	}
	if suggestion.CreatedAt.IsZero() {
		suggestion.CreatedAt = now
	}
	suggestion.UpdatedAt = now
	if suggestion.ID == "" {
		id, err := newID()
		if err != nil {
			return Suggestion{}, err
		}
		suggestion.ID = id
	}
	if err := normalizeSuggestion(&suggestion); err != nil {
		return Suggestion{}, err
	}
	return suggestion, nil
}

func normalizeSuggestion(suggestion *Suggestion) error {
	if !utf8.ValidString(suggestion.ID) || len(suggestion.ID) > 64 {
		return model.NewError(model.CodeInvalidInput, "curator.suggestion", "suggestion id is invalid")
	}
	if !utf8.ValidString(suggestion.Entry) || !utf8.ValidString(suggestion.NewEntry) {
		return model.NewError(model.CodeInvalidInput, "curator.suggestion", "suggestion text is not valid UTF-8")
	}
	suggestion.Entry = strings.TrimSpace(suggestion.Entry)
	suggestion.NewEntry = strings.TrimSpace(suggestion.NewEntry)
	suggestion.Reason = trimRunes(cleanLine(suggestion.Reason), maxReasonRunes)
	suggestion.Skill = trimRunes(cleanLine(suggestion.Skill), maxSkillNameRune)
	switch suggestion.Kind {
	case KindMemoryAdd, KindMemoryRemove:
		if suggestion.Target != targetMemory && suggestion.Target != targetUser {
			return invalidSuggestion("memory target must be memory or user")
		}
		if suggestion.Entry == "" {
			return invalidSuggestion("memory entry is empty")
		}
		if utf8.RuneCountInString(suggestion.Entry) > maxSuggestionEntry {
			return invalidSuggestion("memory entry is too long")
		}
		if suggestion.NewEntry != "" {
			return invalidSuggestion("unexpected replacement text")
		}
	case KindMemoryReplace:
		if suggestion.Target != targetMemory && suggestion.Target != targetUser {
			return invalidSuggestion("memory target must be memory or user")
		}
		if suggestion.Entry == "" || suggestion.NewEntry == "" {
			return invalidSuggestion("replacement requires both old and new text")
		}
		if utf8.RuneCountInString(suggestion.Entry) > maxSuggestionEntry ||
			utf8.RuneCountInString(suggestion.NewEntry) > maxSuggestionEntry {
			return invalidSuggestion("memory entry is too long")
		}
	case KindMemoryUsage:
		if suggestion.Target != targetMemory && suggestion.Target != targetUser {
			return invalidSuggestion("memory target must be memory or user")
		}
		if suggestion.Entry != "" || suggestion.NewEntry != "" {
			return invalidSuggestion("memory usage suggestions carry no entry text")
		}
	case KindSkillStale:
		if suggestion.Skill == "" {
			return invalidSuggestion("skill name is empty")
		}
		if suggestion.Entry != "" || suggestion.NewEntry != "" {
			return invalidSuggestion("skill suggestions carry no memory text")
		}
	default:
		return invalidSuggestion(fmt.Sprintf("unknown kind %q", suggestion.Kind))
	}
	if suggestion.Reason == "" {
		return invalidSuggestion("reason is empty")
	}
	switch suggestion.Source {
	case SourceDeterministic, SourceModel:
	default:
		return invalidSuggestion(fmt.Sprintf("unknown source %q", suggestion.Source))
	}
	switch suggestion.Status {
	case StatusPending, StatusApplied, StatusDismissed, StatusRolledBack:
	default:
		return invalidSuggestion(fmt.Sprintf("unknown status %q", suggestion.Status))
	}
	for index := range suggestion.PreviousEntries {
		entry := strings.TrimSpace(suggestion.PreviousEntries[index])
		if entry == "" || !utf8.ValidString(entry) {
			return invalidSuggestion("backup entry is invalid")
		}
		suggestion.PreviousEntries[index] = entry
	}
	return nil
}

func validateStoredSuggestion(suggestion Suggestion) error {
	if suggestion.ID == "" {
		return model.NewError(model.CodeStore, "curator.store.suggestions", "stored suggestion has no id")
	}
	if err := normalizeSuggestion(&suggestion); err != nil {
		return model.WrapErrorf(model.CodeStore, "curator.store.suggestions", err,
			"stored suggestion %q is invalid", suggestion.ID)
	}
	return nil
}

func invalidSuggestion(message string) error {
	return model.NewError(model.CodeInvalidInput, "curator.suggestion", message)
}

func fingerprint(suggestion Suggestion) string {
	switch suggestion.Kind {
	case KindMemoryAdd, KindMemoryRemove:
		return string(suggestion.Kind) + "|" + suggestion.Target + "|" + suggestion.Entry
	case KindMemoryReplace:
		return string(suggestion.Kind) + "|" + suggestion.Target + "|" + suggestion.Entry + "|" + suggestion.NewEntry
	case KindMemoryUsage:
		return string(suggestion.Kind) + "|" + suggestion.Target
	case KindSkillStale:
		return string(suggestion.Kind) + "|" + suggestion.Skill
	default:
		return string(suggestion.Kind)
	}
}

func suggestionKey(suggestion Suggestion) string {
	if suggestion.Kind == KindSkillStale {
		return "skill|" + suggestion.Skill
	}
	return "memory|" + suggestion.Target
}

func pruneSuggestions(suggestions []Suggestion) []Suggestion {
	if len(suggestions) <= MaxSuggestions {
		return suggestions
	}
	// Keep every pending suggestion; drop resolved ones oldest first.
	pending := make([]Suggestion, 0, len(suggestions))
	resolved := make([]Suggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.Status == StatusPending {
			pending = append(pending, suggestion)
		} else {
			resolved = append(resolved, suggestion)
		}
	}
	if len(pending) >= MaxSuggestions {
		return pending[:MaxSuggestions]
	}
	keep := MaxSuggestions - len(pending)
	if keep > len(resolved) {
		keep = len(resolved)
	}
	out := make([]Suggestion, 0, len(pending)+keep)
	out = append(out, resolved[len(resolved)-keep:]...)
	out = append(out, pending...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func normalizeStat(stat SkillStat) (SkillStat, error) {
	stat.Name = strings.TrimSpace(stat.Name)
	if stat.Name == "" || !utf8.ValidString(stat.Name) {
		return SkillStat{}, errors.New("skill name is empty or invalid")
	}
	stat.Name = trimRunes(stat.Name, maxSkillNameRune)
	if stat.Loads < 0 || stat.Successes < 0 || stat.Failures < 0 || stat.Tokens < 0 {
		return SkillStat{}, errors.New("skill counters must be non-negative")
	}
	if stat.Successes+stat.Failures > stat.Loads {
		// Repair counters rather than failing the whole file.
		if stat.Successes > stat.Loads {
			stat.Successes = stat.Loads
		}
		if stat.Successes+stat.Failures > stat.Loads {
			stat.Failures = stat.Loads - stat.Successes
			if stat.Failures < 0 {
				stat.Failures = 0
			}
		}
	}
	return stat, nil
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "curator", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "curator", err)
	}
	return nil
}

func newID() (string, error) {
	buffer := make([]byte, 8)
	if _, err := rand.Read(buffer); err != nil {
		return "", model.WrapError(model.CodeInternal, "curator.new_id", err)
	}
	return "cur_" + hex.EncodeToString(buffer), nil
}
