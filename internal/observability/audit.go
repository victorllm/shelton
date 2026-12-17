package observability

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// auditDetailRunes bounds free-form audit detail. Structured fields keep
	// their own limits; this is a final safeguard against oversized payloads.
	auditDetailRunes = 2000
	auditFileMode    = 0o600
	auditDirMode     = 0o700
)

// AuditEvent is one line in the JSONL audit log. It is deliberately flat and
// free of raw commands/arguments: callers pass already-redacted summaries and
// the writer redacts Detail again as defense in depth.
type AuditEvent struct {
	Time                time.Time `json:"time"`
	Type                string    `json:"type"`
	SessionID           string    `json:"session_id,omitempty"`
	ConversationID      string    `json:"conversation_id,omitempty"`
	TurnID              string    `json:"turn_id,omitempty"`
	ToolCallID          string    `json:"tool_call_id,omitempty"`
	ToolName            string    `json:"tool_name,omitempty"`
	ApprovalID          string    `json:"approval_id,omitempty"`
	DecisionID          string    `json:"decision_id,omitempty"`
	Decision            string    `json:"decision,omitempty"`
	RuleID              string    `json:"rule_id,omitempty"`
	ReasonCode          string    `json:"reason_code,omitempty"`
	RequestHash         string    `json:"request_hash,omitempty"`
	BackendKind         string    `json:"backend_kind,omitempty"`
	Toolset             string    `json:"toolset,omitempty"`
	Status              string    `json:"status,omitempty"`
	JobID               string    `json:"job_id,omitempty"`
	Platform            string    `json:"platform,omitempty"`
	DurationMS          int64     `json:"duration_ms,omitempty"`
	ConfigRevision      uint64    `json:"config_revision,omitempty"`
	ToolSnapshotVersion uint64    `json:"tool_snapshot_version,omitempty"`
	RuntimeStartedAt    time.Time `json:"runtime_started_at,omitempty"`
	Detail              string    `json:"detail,omitempty"`
}

// AuditLog appends redacted JSONL audit events to daily files under dir.
// Daily rotation follows the event time so tests and replayed events produce
// deterministic file names. The file name is <prefix>-YYYY-MM-DD.jsonl; the
// configured base file (for example logs/audit.jsonl) supplies dir and prefix.
type AuditLog struct {
	dir    string
	prefix string

	mu sync.Mutex
}

// AuditBase resolves the directory and daily-file prefix for a configured
// audit file. "logs/audit.jsonl" yields dir "logs" and prefix "audit", so the
// writer and retention code agree on the exact file names.
func AuditBase(baseFile string) (dir, prefix string, err error) {
	baseFile = strings.TrimSpace(baseFile)
	if baseFile == "" {
		return "", "", fmt.Errorf("observability: audit file is empty")
	}
	abs, err := filepath.Abs(baseFile)
	if err != nil {
		return "", "", fmt.Errorf("observability: resolve audit file: %w", err)
	}
	dir = filepath.Dir(abs)
	prefix = strings.TrimSuffix(filepath.Base(abs), filepath.Ext(abs))
	if prefix == "" || prefix == "." {
		prefix = "audit"
	}
	return dir, prefix, nil
}

// NewAuditLog creates the audit directory if needed and returns a writer.
// baseFile is a file path whose directory and base name select the daily
// files; "logs/audit.jsonl" writes "logs/audit-YYYY-MM-DD.jsonl".
func NewAuditLog(baseFile string) (*AuditLog, error) {
	dir, prefix, err := AuditBase(baseFile)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, auditDirMode); err != nil {
		return nil, fmt.Errorf("observability: create audit directory: %w", err)
	}
	return &AuditLog{dir: dir, prefix: prefix}, nil
}

// PruneAuditLogs removes daily audit files older than keepDays calendar days,
// inclusive of today. Only files shaped exactly like the writer's output
// (<prefix>-YYYY-MM-DD.jsonl) are considered; the current day's file and any
// other file in the directory are never removed. A keepDays value <= 0
// disables pruning.
func PruneAuditLogs(baseFile string, keepDays int, now time.Time) (int, error) {
	if keepDays <= 0 {
		return 0, nil
	}
	dir, prefix, err := AuditBase(baseFile)
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("observability: read audit directory: %w", err)
	}
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	cutoff := today.AddDate(0, 0, 1-keepDays)
	filePrefix := prefix + "-"
	deleted := 0
	var firstErr error
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, filePrefix) || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		stamp := strings.TrimSuffix(strings.TrimPrefix(name, filePrefix), ".jsonl")
		fileDate, err := time.Parse("2006-01-02", stamp)
		if err != nil {
			continue
		}
		if !fileDate.Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		deleted++
	}
	return deleted, firstErr
}

// Path returns the audit directory.
func (l *AuditLog) Path() string {
	if l == nil {
		return ""
	}
	return l.dir
}

// Write appends one event as a JSON line. Writes are serialized and the file
// is reopened per event so a crash cannot lose an already-written line and a
// long-idle process does not hold an extra descriptor.
func (l *AuditLog) Write(event AuditEvent) error {
	if l == nil {
		return nil
	}
	if strings.TrimSpace(event.Type) == "" {
		return fmt.Errorf("observability: audit event type is empty")
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	} else {
		event.Time = event.Time.UTC()
	}
	event.Detail = truncateAuditDetail(RedactString(event.Detail))

	line, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("observability: encode audit event: %w", err)
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	path := filepath.Join(l.dir, l.prefix+"-"+event.Time.Format("2006-01-02")+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, auditFileMode)
	if err != nil {
		return fmt.Errorf("observability: open audit file: %w", err)
	}
	defer func() { _ = file.Close() }()
	if err := file.Chmod(auditFileMode); err != nil {
		return fmt.Errorf("observability: set audit file permissions: %w", err)
	}
	if _, err := file.Write(line); err != nil {
		return fmt.Errorf("observability: write audit event: %w", err)
	}
	return nil
}

func truncateAuditDetail(value string) string {
	if utf8.RuneCountInString(value) <= auditDetailRunes {
		return value
	}
	return string([]rune(value)[:auditDetailRunes]) + "..."
}
