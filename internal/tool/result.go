package tool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"shelton/internal/observability"
)

// artifactPreviewRunes bounds each side of an artifact preview. The design
// keeps the first and last 2k characters inline so the model can judge what
// the full output contains without paying for all of it.
const artifactPreviewRunes = 2_000

type sessionScopeKey struct{}

// WithSession attaches a session id to ctx for tools and execution-time
// identity checks. The central policy gate reads it to build the trusted scope.
func WithSession(ctx context.Context, sessionID string) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, sessionScopeKey{}, strings.TrimSpace(sessionID))
}

// SessionFromContext returns the session id attached by WithSession, or "".
func SessionFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sessionID, _ := ctx.Value(sessionScopeKey{}).(string)
	return sessionID
}

// TurnFromContext returns the turn id from the result scope, if present.
func TurnFromContext(ctx context.Context) string {
	return resultScopeFromContext(ctx).turnID
}

type resultScopeKey struct{}

// WithResultScope attaches the conversation and turn identifiers used to group
// spilled tool output. Tool execution sets this before calling a registry so
// Registry finalization can write artifacts without knowing agent internals.
func WithResultScope(ctx context.Context, conversationID, turnID string) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, resultScopeKey{}, resultScope{
		conversationID: strings.TrimSpace(conversationID),
		turnID:         strings.TrimSpace(turnID),
	})
}

type resultScope struct {
	conversationID string
	turnID         string
}

func resultScopeFromContext(ctx context.Context) resultScope {
	if ctx == nil {
		return resultScope{}
	}
	scope, _ := ctx.Value(resultScopeKey{}).(resultScope)
	return scope
}

// ConversationFromContext returns the conversation attached by
// WithResultScope, or "" outside an agent tool call. Tools that create child
// sessions use it to find the parent conversation.
func ConversationFromContext(ctx context.Context) string {
	return resultScopeFromContext(ctx).conversationID
}

type availableToolsKey struct{}

// WithAvailableTools attaches the names in the frozen tool snapshot used for
// the current turn. A delegating tool passes this list to child sessions so
// children inherit their parent's tools instead of the whole registry.
func WithAvailableTools(ctx context.Context, names []string) context.Context {
	if ctx == nil {
		return ctx
	}
	copied := append([]string(nil), names...)
	return context.WithValue(ctx, availableToolsKey{}, copied)
}

// AvailableToolsFromContext returns the frozen tool names attached by
// WithAvailableTools. It returns nil outside an agent tool call.
func AvailableToolsFromContext(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	names, _ := ctx.Value(availableToolsKey{}).([]string)
	return append([]string(nil), names...)
}

// finalizeResult applies the unified result policy: redact secrets, spill
// oversized output to an artifact with a head/tail preview, bound everything
// else, and guarantee structured content for errors. Artifact failures degrade
// to inline truncation; they never fail the tool call.
func finalizeResult(ctx context.Context, options Options, call Call, result Result) Result {
	result.CallID = call.ID
	result.Name = call.Name
	result.Content = observability.RedactString(result.Content)
	if result.IsError && strings.TrimSpace(result.Content) == "" {
		result.Content = errorContent(CodeToolError, "tool failed", false)
	}

	limit := options.MaxResultRunes
	if limit <= 0 {
		limit = DefaultMaxResultRunes
	}
	if resultRunes(result.Content) <= limit {
		return result
	}

	if strings.TrimSpace(options.ArtifactsDir) != "" {
		if path, err := writeResultArtifact(options.ArtifactsDir, ctx, call, result.Content); err == nil {
			result.Content = artifactPreview(result.Content, path, limit)
			if !containsString(result.Artifacts, path) {
				result.Artifacts = append(result.Artifacts, path)
			}
			return result
		} else if options.Logger != nil {
			options.Logger.Warn("tool result artifact write failed; truncating inline",
				observability.Component(componentName),
				observability.ToolName(call.Name),
				observability.ToolCallID(call.ID),
				observability.Err(err))
		}
	}
	result.Content = truncateRunes(result.Content, limit)
	return result
}

func resultRunes(value string) int {
	return len([]rune(value))
}

func artifactPreview(content, path string, limit int) string {
	if limit <= 0 {
		return content
	}
	// Reserve room for the marker itself; tiny limits get a marker-only body.
	marker := fmt.Sprintf("\n\n[... output truncated; full output saved to artifact: %s ...]\n\n", path)
	if resultRunes(marker) >= limit {
		return truncateRunes(marker, limit)
	}
	budget := limit - resultRunes(marker)
	head := budget * 3 / 5
	tail := budget - head
	runes := []rune(content)
	if len(runes) <= budget {
		return content
	}
	if head > artifactPreviewRunes {
		head = artifactPreviewRunes
	}
	if tail > artifactPreviewRunes {
		tail = artifactPreviewRunes
	}
	// Unused preview room stays with the tail; the marker still fits.
	if head+tail > budget {
		tail = budget - head
	}
	return string(runes[:head]) + marker + string(runes[len(runes)-tail:])
}

func writeResultArtifact(root string, ctx context.Context, call Call, content string) (string, error) {
	scope := resultScopeFromContext(ctx)
	conversation := safeResultComponent(scope.conversationID, "conversation")
	turn := safeResultComponent(scope.turnID, "turn")
	callID := safeResultComponent(call.ID, "tool-call")
	path := filepath.Join(root, conversation, turn, callID+".txt")

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve artifact root: %w", err)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve artifact path: %w", err)
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("artifact path escapes the artifact root")
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
		return "", fmt.Errorf("create artifact directory: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(absPath), ".tool-result-*")
	if err != nil {
		return "", fmt.Errorf("create artifact: %w", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return "", fmt.Errorf("chmod artifact: %w", err)
	}
	if _, err := temp.WriteString(content); err != nil {
		_ = temp.Close()
		return "", fmt.Errorf("write artifact: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return "", fmt.Errorf("sync artifact: %w", err)
	}
	if err := temp.Close(); err != nil {
		return "", fmt.Errorf("close artifact: %w", err)
	}
	if err := os.Rename(tempName, absPath); err != nil {
		return "", fmt.Errorf("install artifact: %w", err)
	}
	return absPath, nil
}

// safeResultComponent mirrors ctxmgr's artifact component sanitization so a
// tool call id supplied by a model can never escape the artifact directory.
func safeResultComponent(value, fallback string) string {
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
