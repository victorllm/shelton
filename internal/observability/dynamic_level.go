package observability

import (
	"log/slog"
	"sync/atomic"
)

// DynamicLeveler is a concurrency-safe slog.Leveler that can change at runtime.
type DynamicLeveler struct {
	level atomic.Int32
}

func NewDynamicLeveler(level slog.Level) *DynamicLeveler {
	l := &DynamicLeveler{}
	l.level.Store(int32(level))
	return l
}

func (l *DynamicLeveler) Level() slog.Level {
	if l == nil {
		return slog.LevelInfo
	}
	return slog.Level(l.level.Load())
}

func (l *DynamicLeveler) Set(level slog.Level) {
	if l != nil {
		l.level.Store(int32(level))
	}
}

// ParseLevel exposes the config log-level parser for dynamic reload.
func ParseLevel(value string) (slog.Level, error) { return parseLevel(value) }
