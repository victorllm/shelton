package session

import (
	"fmt"
	"strings"

	"shelton/internal/model"
)

const (
	maxKeyLength    = 200
	minKeyParts     = 2
	localCLIKind    = "cli"
	localCLISurface = "local"
	// DefaultLocalUser is the session-key user for a plain local CLI/TUI.
	DefaultLocalUser = "default"
)

// BuildKey joins validated session-key segments with colons. Callers must use
// this instead of hand-writing keys so the cli:/gw:/cron:/sub:/api: formats
// stay consistent (design.md §13.2).
func BuildKey(parts ...string) (string, error) {
	if len(parts) < minKeyParts {
		return "", model.NewError(model.CodeInvalidInput, "session.build_key",
			fmt.Sprintf("session key needs at least %d segments", minKeyParts))
	}
	clean := make([]string, len(parts))
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if err := validateKeyPart(part); err != nil {
			return "", model.WrapErrorf(model.CodeInvalidInput, "session.build_key", err,
				"segment %d", i+1)
		}
		clean[i] = part
	}
	key := strings.Join(clean, ":")
	if len(key) > maxKeyLength {
		return "", model.NewError(model.CodeInvalidInput, "session.build_key",
			fmt.Sprintf("session key exceeds %d bytes", maxKeyLength))
	}
	return key, nil
}

// ValidateKey checks a key received from a client. It accepts only the
// characters used by the documented key formats, so keys are safe in paths,
// logs and database lookups.
func ValidateKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return model.NewError(model.CodeInvalidInput, "session.validate_key", "session key is empty")
	}
	if len(key) > maxKeyLength {
		return model.NewError(model.CodeInvalidInput, "session.validate_key",
			fmt.Sprintf("session key exceeds %d bytes", maxKeyLength))
	}
	parts := strings.Split(key, ":")
	if len(parts) < minKeyParts {
		return model.NewError(model.CodeInvalidInput, "session.validate_key",
			fmt.Sprintf("session key needs at least %d segments", minKeyParts))
	}
	for i, part := range parts {
		if err := validateKeyPart(part); err != nil {
			return model.WrapErrorf(model.CodeInvalidInput, "session.validate_key", err,
				"segment %d", i+1)
		}
	}
	return nil
}

// LocalCLIKey builds the documented cli:local:<user> key. An empty user means
// DefaultLocalUser.
func LocalCLIKey(user string) (string, error) {
	user = strings.TrimSpace(user)
	if user == "" {
		user = DefaultLocalUser
	}
	return BuildKey(localCLIKind, localCLISurface, user)
}

func validateKeyPart(part string) error {
	if part == "" {
		return fmt.Errorf("empty segment")
	}
	for _, r := range part {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return fmt.Errorf("invalid character %q", r)
		}
	}
	return nil
}
