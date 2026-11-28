package ctxmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"shelton/internal/model"
)

const (
	// DefaultMicroCompactChars matches context.micro_compact_chars.
	DefaultMicroCompactChars = 50000
	// microCompactTokenLimit is the second design threshold for tool output.
	microCompactTokenLimit = 8000
	// DefaultPreviewChars is kept from each end of a compacted tool result.
	DefaultPreviewChars = 2000
)

// MicroCompactor saves oversized tool results under the artifacts directory
// and replaces the inline content with a head/tail preview and the artifact
// path. It only rewrites the message passed to the provider; the persisted
// message remains the caller's source of truth until a tool loop chooses to
// store the preview.
type MicroCompactor struct {
	dir          string
	maxChars     int
	previewChars int
}

// NewMicroCompactor returns a compactor for dir. dir must be non-empty; the
// caller may choose to keep micro-compaction disabled instead by not creating
// one.
func NewMicroCompactor(dir string, maxChars int) (*MicroCompactor, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, model.NewError(model.CodeInvalidInput, "ctxmgr.micro", "artifacts directory is empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "ctxmgr.micro", err)
	}
	if maxChars <= 0 {
		maxChars = DefaultMicroCompactChars
	}
	return &MicroCompactor{dir: abs, maxChars: maxChars, previewChars: DefaultPreviewChars}, nil
}

// Dir returns the absolute artifact root.
func (m *MicroCompactor) Dir() string { return m.dir }

// CompactMessages returns a copy of messages with oversized tool results
// compacted into artifacts. It never mutates the input slice or its messages.
// Artifact paths are returned for logging.
func (m *MicroCompactor) CompactMessages(messages []model.Message, conversationID, turnID string) ([]model.Message, []string, error) {
	if m == nil || len(messages) == 0 {
		return messages, nil, nil
	}
	out := make([]model.Message, len(messages))
	copy(out, messages)
	var artifacts []string
	for i, message := range out {
		if message.Role != model.RoleTool {
			continue
		}
		compacted, changed, artifact, err := m.compactMessage(message, conversationID, turnID)
		if err != nil {
			return nil, nil, err
		}
		if !changed {
			continue
		}
		out[i] = compacted
		artifacts = append(artifacts, artifact)
	}
	return out, artifacts, nil
}

func (m *MicroCompactor) compactMessage(message model.Message, conversationID, turnID string) (model.Message, bool, string, error) {
	if !oversizedToolResult(message, m.maxChars) {
		return message, false, "", nil
	}
	content := toolResultText(message)
	if content == "" {
		return message, false, "", nil
	}

	artifactPath, err := m.artifactPath(conversationID, turnID, message.ToolCallID)
	if err != nil {
		return model.Message{}, false, "", err
	}
	if err := writeArtifact(artifactPath, []byte(content)); err != nil {
		return model.Message{}, false, "", err
	}

	preview := toolResultPreview(content, m.previewChars, artifactPath)
	compacted := message
	compacted.Content = []model.ContentPart{model.TextPart(preview)}
	compacted.Extras = cloneExtras(message.Extras)
	if compacted.Extras == nil {
		compacted.Extras = make(map[string]json.RawMessage)
	}
	artifacts := append([]string(nil), existingArtifacts(compacted.Extras)...)
	if !containsString(artifacts, artifactPath) {
		artifacts = append(artifacts, artifactPath)
	}
	raw, err := json.Marshal(artifacts)
	if err != nil {
		return model.Message{}, false, "", model.WrapError(model.CodeInternal, "ctxmgr.micro", err)
	}
	compacted.Extras["artifacts"] = raw
	if err := compacted.Validate(); err != nil {
		return model.Message{}, false, "", model.WrapError(model.CodeInternal, "ctxmgr.micro", err)
	}
	return compacted, true, artifactPath, nil
}

func oversizedToolResult(message model.Message, maxChars int) bool {
	text := toolResultText(message)
	if text == "" {
		return false
	}
	return utf8.RuneCountInString(text) > maxChars || EstimateTokens(text) > microCompactTokenLimit
}

func toolResultText(message model.Message) string {
	var out strings.Builder
	for _, part := range message.Content {
		if part.Type == model.ContentText {
			out.WriteString(part.Text)
		}
	}
	return out.String()
}

func toolResultPreview(content string, previewChars int, artifactPath string) string {
	runes := []rune(content)
	if previewChars <= 0 {
		previewChars = DefaultPreviewChars
	}
	if len(runes) <= previewChars*2 {
		return fmt.Sprintf("%s\n\n[Full output saved to artifact: %s]", content, artifactPath)
	}
	head := string(runes[:previewChars])
	tail := string(runes[len(runes)-previewChars:])
	return head +
		fmt.Sprintf("\n\n[... output truncated; full output saved to artifact: %s ...]\n\n", artifactPath) +
		tail
}

func (m *MicroCompactor) artifactPath(conversationID, turnID, toolCallID string) (string, error) {
	conversation := safeComponent(conversationID, "conversation")
	turn := safeComponent(turnID, "turn")
	call := safeComponent(toolCallID, "tool-call")
	path := filepath.Join(m.dir, conversation, turn, call+".txt")
	rel, err := filepath.Rel(m.dir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", model.NewError(model.CodeSecurity, "ctxmgr.micro", "artifact path escapes the artifact root")
	}
	return path, nil
}

func safeComponent(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	var out strings.Builder
	changed := false
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			out.WriteRune(r)
		default:
			out.WriteByte('_')
			changed = true
		}
	}
	cleaned := strings.Trim(out.String(), ".")
	if cleaned == "" {
		cleaned = fallback
		changed = true
	}
	if cleaned != value {
		changed = true
	}
	if changed {
		sum := sha256.Sum256([]byte(value))
		cleaned += "-" + hex.EncodeToString(sum[:4])
	}
	if len(cleaned) > 80 {
		cleaned = cleaned[:80]
	}
	return cleaned
}

func writeArtifact(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return model.WrapErrorf(model.CodeInternal, "ctxmgr.micro", err, "create artifact directory")
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".artifact-*")
	if err != nil {
		return model.WrapError(model.CodeInternal, "ctxmgr.micro", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeInternal, "ctxmgr.micro", err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeInternal, "ctxmgr.micro", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeInternal, "ctxmgr.micro", err)
	}
	if err := temp.Close(); err != nil {
		return model.WrapError(model.CodeInternal, "ctxmgr.micro", err)
	}
	if err := os.Rename(tempName, path); err != nil {
		return model.WrapError(model.CodeInternal, "ctxmgr.micro", err)
	}
	return nil
}

func cloneExtras(extras map[string]json.RawMessage) map[string]json.RawMessage {
	if len(extras) == 0 {
		return nil
	}
	cloned := make(map[string]json.RawMessage, len(extras))
	for key, value := range extras {
		cloned[key] = append(json.RawMessage(nil), value...)
	}
	return cloned
}

func existingArtifacts(extras map[string]json.RawMessage) []string {
	raw, ok := extras["artifacts"]
	if !ok {
		return nil
	}
	var artifacts []string
	if err := json.Unmarshal(raw, &artifacts); err != nil {
		return nil
	}
	return artifacts
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
