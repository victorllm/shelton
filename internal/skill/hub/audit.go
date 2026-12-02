package hub

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"

	"shelton/internal/observability"
	"shelton/internal/skill"
)

const (
	maxAuditField   = 512
	maxAuditReason  = 300
	rejectedMarker  = "rejected: "
	auditLogVersion = 1
)

type auditEvent struct {
	Event      string   `json:"event"`
	Version    int      `json:"version"`
	Time       string   `json:"time"`
	Source     string   `json:"source,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Name       string   `json:"name,omitempty"`
	Path       string   `json:"path,omitempty"`
	SHA256     string   `json:"sha256,omitempty"`
	Code       string   `json:"code,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Findings   []string `json:"findings,omitempty"`
	Quarantine string   `json:"quarantine,omitempty"`
}

// auditStarted records the beginning of an import. Unlike later audit writes
// it is strict: an import must not proceed without its start event.
func (i *Installer) auditStarted(spec sourceSpec) error {
	if err := i.appendAudit(auditEvent{
		Event:   "install.started",
		Source:  safeAuditSource(spec.Raw),
		Kind:    string(spec.Kind),
		Version: auditLogVersion,
	}); err != nil {
		return err
	}
	return nil
}

// auditRejected is best-effort: the import has already failed, and a failed
// audit append must not replace the more useful rejection error.
func (i *Installer) auditRejected(spec sourceSpec, err error, quarantine string) {
	code, reason, findings := failureDetails(err)
	_ = i.appendAudit(auditEvent{
		Event:      "install.rejected",
		Source:     safeAuditSource(spec.Raw),
		Kind:       string(spec.Kind),
		Code:       code,
		Reason:     reason,
		Findings:   findings,
		Quarantine: quarantine,
		Version:    auditLogVersion,
	})
}

func (i *Installer) auditCompleted(entry lockEntry) error {
	return i.appendAudit(auditEvent{
		Event:   "install.completed",
		Source:  safeAuditSource(entry.Source),
		Kind:    entry.Kind,
		Name:    entry.Name,
		Path:    entry.Path,
		SHA256:  entry.SHA256,
		Version: auditLogVersion,
	})
}

func (i *Installer) appendAudit(event auditEvent) error {
	if event.Time == "" {
		event.Time = i.now().UTC().Format("2006-01-02T15:04:05Z")
	}
	data, err := json.Marshal(event)
	if err != nil {
		return &Error{Code: skill.CodeIO, Message: "encode audit event", Err: err}
	}
	data = append(data, '\n')
	file, err := os.OpenFile(i.auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return &Error{Code: skill.CodeIO, Message: "open audit log", Err: err}
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Write(data); err != nil {
		return &Error{Code: skill.CodeIO, Message: "append audit log", Err: err}
	}
	return nil
}

// safeAuditSource removes URL credentials, query strings and fragments before
// the source enters the append-only audit log.
func safeAuditSource(raw string) string {
	raw = strings.TrimSpace(raw)
	if parsed, err := url.Parse(raw); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") {
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.Fragment = ""
		raw = parsed.String()
	}
	raw = observability.RedactString(raw)
	return truncateRunes(raw, maxAuditField)
}

func failureDetails(err error) (string, string, []string) {
	code := string(CodeOf(err))
	message := code
	var hubErr *Error
	if errors.As(err, &hubErr) && hubErr.Message != "" {
		message = hubErr.Message
	}
	var skillErr *skill.Error
	if errors.As(err, &skillErr) && skillErr.Message != "" {
		message = skillErr.Message
	}
	message = truncateRunes(observability.RedactString(message), maxAuditReason)
	return code, message, scanFindings(message)
}

func scanFindings(message string) []string {
	index := strings.LastIndex(message, rejectedMarker)
	if index < 0 {
		return nil
	}
	tail := strings.TrimSpace(message[index+len(rejectedMarker):])
	if tail == "" {
		return nil
	}
	parts := strings.Split(tail, ",")
	findings := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			findings = append(findings, part)
		}
	}
	return findings
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "..."
}
