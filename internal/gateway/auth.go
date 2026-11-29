package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelton/internal/gateway/pairing"
)

// PairingStore is the subset of the pairing store the authorizer needs.
type PairingStore interface {
	IsApproved(ctx context.Context, platform, userID string) (bool, error)
	Request(ctx context.Context, platform, userID, userName string) (pairing.Request, error)
}

// AuthOptions carries the authorization allowlists from config.
type AuthOptions struct {
	Platform string
	// AllowAllUsers authorizes every user on this platform.
	AllowAllUsers bool
	// AllowedUsers is the platform-specific allowlist.
	AllowedUsers []string
	// GlobalAllowAllUsers authorizes every user on every platform.
	GlobalAllowAllUsers bool
	// GlobalAllowedUsers is the cross-platform allowlist. Entries may be
	// "<platform>:<id>" or bare.
	GlobalAllowedUsers []string
	// PairingEnabled enables DM pairing for unknown private-chat users.
	PairingEnabled bool
}

// AuthDecision is the result of one authorization check.
type AuthDecision struct {
	Allowed bool
	// Reason is a stable diagnostic label. It never contains a pairing code.
	Reason string
	// Reply is sent to the user when non-empty. For pairing it contains the
	// code and must not be logged.
	Reply string
	// Cause is an internal error for logs. It is never sent verbatim.
	Cause error
}

// Authorizer applies the design.md §13.4 order and defaults to deny.
type Authorizer struct {
	options AuthOptions
	pairing PairingStore
	now     func() time.Time
}

// NewAuthorizer builds an authorizer. A nil pairing store disables pairing
// even when PairingEnabled is set; callers should treat that as a config
// error before routing messages.
func NewAuthorizer(options AuthOptions, store PairingStore) *Authorizer {
	return &Authorizer{options: options, pairing: store, now: time.Now}
}

// Authorize checks one inbound event. It never returns an error: pairing
// failures are reported in Cause and fail closed.
func (a *Authorizer) Authorize(ctx context.Context, event MessageEvent) AuthDecision {
	platform := string(event.Platform)
	if a.options.AllowAllUsers {
		return AuthDecision{Allowed: true, Reason: "platform_allow_all"}
	}

	// Pairing authorizes direct messages only. Group membership is governed
	// by the explicit allowlists below.
	if event.ChatType == ChatPrivate && a.options.PairingEnabled && a.pairing != nil {
		approved, err := a.pairing.IsApproved(ctx, platform, event.UserID)
		if err != nil {
			// Continue to the allowlists; the request path below reports the
			// failure if the user is not otherwise authorized.
			return a.afterPairingLookupError(ctx, event, err)
		}
		if approved {
			return AuthDecision{Allowed: true, Reason: "pairing"}
		}
	}

	if matchAllowlist(a.options.AllowedUsers, platform, event.UserID, event.UserName, false) {
		return AuthDecision{Allowed: true, Reason: "platform_allowlist"}
	}
	if matchAllowlist(a.options.GlobalAllowedUsers, platform, event.UserID, event.UserName, true) {
		return AuthDecision{Allowed: true, Reason: "global_allowlist"}
	}
	if a.options.GlobalAllowAllUsers {
		return AuthDecision{Allowed: true, Reason: "global_allow_all"}
	}

	if event.ChatType == ChatPrivate && a.options.PairingEnabled {
		if a.pairing == nil {
			return AuthDecision{Reason: "pairing_unavailable",
				Reply: "Pairing is enabled but unavailable. Ask the administrator to check the gateway configuration."}
		}
		return a.requestPairing(ctx, event)
	}

	decision := AuthDecision{Reason: "denied"}
	if event.ChatType == ChatPrivate {
		decision.Reply = "You are not authorized to use this bot. Ask the administrator to add your user id to the allowlist."
	}
	return decision
}

func (a *Authorizer) afterPairingLookupError(ctx context.Context, event MessageEvent, cause error) AuthDecision {
	if matchAllowlist(a.options.AllowedUsers, string(event.Platform), event.UserID, event.UserName, false) ||
		matchAllowlist(a.options.GlobalAllowedUsers, string(event.Platform), event.UserID, event.UserName, true) ||
		a.options.GlobalAllowAllUsers {
		// The allowlists still grant access even when the pairing file is
		// unreadable; log the cause from the router.
		return AuthDecision{Allowed: true, Reason: "allowlist_after_pairing_error", Cause: cause}
	}
	decision := a.requestPairing(ctx, event)
	if decision.Cause == nil {
		decision.Cause = cause
	}
	return decision
}

func (a *Authorizer) requestPairing(ctx context.Context, event MessageEvent) AuthDecision {
	request, err := a.pairing.Request(ctx, string(event.Platform), event.UserID, event.UserName)
	switch {
	case err == nil:
		return AuthDecision{
			Reason: "pairing_required",
			Reply: fmt.Sprintf(
				"You are not authorized yet. Pairing code: %s\n\n"+
					"Ask the administrator to run:\n"+
					"shelton pairing approve %s %s\n\n"+
					"The code expires in %s.",
				request.Code, event.Platform, request.Code,
				formatDuration(request.ExpiresAt.Sub(a.now()))),
		}
	case errors.Is(err, pairing.ErrAlreadyApproved):
		// The user was approved between the lookup and the request.
		return AuthDecision{Allowed: true, Reason: "pairing"}
	case errors.Is(err, pairing.ErrRateLimited):
		return AuthDecision{Reason: "pairing_rate_limited", Cause: err,
			Reply: "A pairing code was requested recently. Try again in " +
				retryText(err) + "."}
	case errors.Is(err, pairing.ErrPendingLimit):
		return AuthDecision{Reason: "pairing_pending_limit", Cause: err,
			Reply: "Pairing is temporarily unavailable because too many requests are pending. " +
				"Ask the administrator to approve or clear them."}
	case errors.Is(err, pairing.ErrLocked):
		return AuthDecision{Reason: "pairing_locked", Cause: err,
			Reply: "Pairing approvals are temporarily locked after too many failed attempts. Try again in " +
				retryText(err) + "."}
	default:
		return AuthDecision{Reason: "pairing_error", Cause: err,
			Reply: "Pairing is unavailable. Ask the administrator to check the gateway logs."}
	}
}

func retryText(err error) string {
	var retry *pairing.RetryError
	if errors.As(err, &retry) && retry.RetryAfter > 0 {
		return formatDuration(retry.RetryAfter)
	}
	return "a few minutes"
}

func formatDuration(duration time.Duration) string {
	if duration < time.Minute {
		return "less than a minute"
	}
	minutes := int(duration.Round(time.Minute) / time.Minute)
	if minutes < 60 {
		if minutes == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", minutes)
	}
	hours := int(duration.Round(time.Hour) / time.Hour)
	if hours == 1 {
		return "1 hour"
	}
	return fmt.Sprintf("%d hours", hours)
}

// matchAllowlist matches a user id or username. Global entries may be scoped
// with "<platform>:". Usernames compare case-insensitively with an optional
// leading @; ids compare exactly.
func matchAllowlist(entries []string, platform, userID, userName string, global bool) bool {
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if global {
			if prefix, rest, ok := strings.Cut(entry, ":"); ok {
				if !strings.EqualFold(strings.TrimSpace(prefix), platform) {
					continue
				}
				entry = strings.TrimSpace(rest)
			}
		}
		entry = strings.TrimPrefix(entry, "@")
		if entry == "" {
			continue
		}
		if entry == userID {
			return true
		}
		if userName != "" && strings.EqualFold(entry, strings.TrimPrefix(userName, "@")) {
			return true
		}
	}
	return false
}
