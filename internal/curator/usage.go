package curator

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// Recorder aggregates skill usage in memory and persists it on Flush. It
// implements the skill manager's UsageSink; RecordSkillUse never performs disk
// IO, so a slow disk cannot stall a tool call.
type Recorder struct {
	store *Store
	now   func() time.Time

	mu      sync.Mutex
	stats   map[string]*SkillStat
	dirty   bool
	lastErr error
}

// NewRecorder returns an empty recorder backed by store.
func NewRecorder(store *Store) *Recorder {
	return &Recorder{store: store, now: time.Now, stats: make(map[string]*SkillStat)}
}

// Load reads persisted usage. Corrupt state is returned to the caller; the
// runtime logs it and continues with an empty table.
func (r *Recorder) Load(ctx context.Context) error {
	if r == nil || r.store == nil {
		return nil
	}
	stats, err := r.store.LoadUsage(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.lastErr = err
		return err
	}
	r.stats = make(map[string]*SkillStat, len(stats))
	for index := range stats {
		stat := stats[index]
		r.stats[stat.Name] = &stat
	}
	return nil
}

// RecordSkillUse adds one load record. Empty names and negative token counts
// are ignored. The tracked table is bounded by evicting the least recently
// used skill when a new name arrives at capacity.
func (r *Recorder) RecordSkillUse(name string, success bool, tokens int) {
	if r == nil {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	if len([]rune(name)) > maxSkillNameRune {
		name = trimRunes(name, maxSkillNameRune)
	}
	if tokens < 0 {
		tokens = 0
	}
	if tokens > 1_000_000 {
		tokens = 1_000_000
	}
	now := r.now().UTC()

	r.mu.Lock()
	defer r.mu.Unlock()
	stat, ok := r.stats[name]
	if !ok {
		if len(r.stats) >= MaxTrackedSkills {
			r.evictOldestLocked()
		}
		stat = &SkillStat{Name: name}
		r.stats[name] = stat
	}
	stat.Loads++
	if success {
		stat.Successes++
	} else {
		stat.Failures++
	}
	stat.Tokens += int64(tokens)
	stat.LastUsedAt = now
	r.dirty = true
}

func (r *Recorder) evictOldestLocked() {
	var oldestName string
	var oldest time.Time
	for name, stat := range r.stats {
		if oldestName == "" || stat.LastUsedAt.Before(oldest) {
			oldestName = name
			oldest = stat.LastUsedAt
		}
	}
	if oldestName != "" {
		delete(r.stats, oldestName)
	}
}

// Stats returns a sorted copy of the in-memory table.
func (r *Recorder) Stats() []SkillStat {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	stats := make([]SkillStat, 0, len(r.stats))
	for _, stat := range r.stats {
		stats = append(stats, *stat)
	}
	sort.Slice(stats, func(i, j int) bool { return stats[i].Name < stats[j].Name })
	return stats
}

// Flush persists the table when it changed since the last successful save.
func (r *Recorder) Flush(ctx context.Context) error {
	if r == nil || r.store == nil {
		return nil
	}
	r.mu.Lock()
	if !r.dirty {
		stats := make([]SkillStat, 0, len(r.stats))
		for _, stat := range r.stats {
			stats = append(stats, *stat)
		}
		err := r.lastErr
		r.mu.Unlock()
		return err
	}
	stats := make([]SkillStat, 0, len(r.stats))
	for _, stat := range r.stats {
		stats = append(stats, *stat)
	}
	// Clear dirty before the write: a record added while SaveUsage runs sets it
	// again and will be persisted by the next flush instead of being lost.
	r.dirty = false
	r.mu.Unlock()

	if err := r.store.SaveUsage(ctx, stats); err != nil {
		r.mu.Lock()
		r.lastErr = err
		r.dirty = true
		r.mu.Unlock()
		return err
	}
	r.mu.Lock()
	r.lastErr = nil
	r.mu.Unlock()
	return nil
}

// Err returns the most recent persistence error, if any.
func (r *Recorder) Err() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastErr
}
