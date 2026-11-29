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
	Time           time.Time `json:"time"`
	Type           string    `json:"type"`
	SessionID      string    `json:"session_id,omitempty"`
	ConversationID string    `json:"conversation_id,omitempty"`
	TurnID         string    `json:"turn_id,omitempty"`
	ToolCallID     string    `json:"tool_call_id,omitempty"`
	ToolName       string    `json:"tool_name,omitempty"`
	ApprovalID     string    `json:"approval_id,omitempty"`
	Decision       string    `json:"decision,omitempty"`
	Status         string    `json:"status,omitempty"`
	JobID          string    `json:"job_id,omitempty"`
	Platform       string    `json:"platform,omitempty"`
	DurationMS     int64     `json:"duration_ms,omitempty"`
	Detail         string    `json:"detail,omitempty"`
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

// NewAuditLog creates the audit directory if needed and returns a writer.
// baseFile is a file path whose directory and base name select the daily
// files; "logs/audit.jsonl" writes "logs/audit-YYYY-MM-DD.jsonl".
func NewAuditLog(baseFile string) (*AuditLog, error) {
	baseFile = strings.TrimSpace(baseFile)
	if baseFile == "" {
		return nil, fmt.Errorf("observability: audit file is empty")
	}
	abs, err := filepath.Abs(baseFile)
	if err != nil {
		return nil, fmt.Errorf("observability: resolve audit file: %w", err)
	}
	dir := filepath.Dir(abs)
	prefix := strings.TrimSuffix(filepath.Base(abs), filepath.Ext(abs))
	if prefix == "" || prefix == "." {
		prefix = "audit"
	}
	if err := os.MkdirAll(dir, auditDirMode); err != nil {
		return nil, fmt.Errorf("observability: create audit directory: %w", err)
	}
	return &AuditLog{dir: dir, prefix: prefix}, nil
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
