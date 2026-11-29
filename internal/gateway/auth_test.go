package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"shelton/internal/gateway/pairing"
)

type fakePairingStore struct {
	approved    bool
	approvedErr error
	request     pairing.Request
	requestErr  error
	requested   int
}

func (f *fakePairingStore) IsApproved(ctx context.Context, platform, userID string) (bool, error) {
	return f.approved, f.approvedErr
}

func (f *fakePairingStore) Request(ctx context.Context, platform, userID, userName string) (pairing.Request, error) {
	f.requested++
	if f.requestErr != nil {
		return pairing.Request{}, f.requestErr
	}
	request := f.request
	if request.Code == "" {
		request.Code = "ABCDEFGH"
	}
	if request.Platform == "" {
		request.Platform = platform
	}
	if request.UserID == "" {
		request.UserID = userID
	}
	if request.ExpiresAt.IsZero() {
		request.ExpiresAt = time.Now().Add(time.Hour)
	}
	return request, nil
}

func privateEvent(userID string) MessageEvent {
	return MessageEvent{
		Platform: PlatformTelegram, ChatType: ChatPrivate, ChatID: "100",
		UserID: userID, UserName: "alice", MessageID: "1",
	}
}

func TestAuthorizeOrder(t *testing.T) {
	tests := []struct {
		name       string
		options    AuthOptions
		store      *fakePairingStore
		event      MessageEvent
		wantAllow  bool
		wantReason string
	}{
		{
			name:       "platform allow all",
			options:    AuthOptions{AllowAllUsers: true},
			event:      privateEvent("1"),
			wantAllow:  true,
			wantReason: "platform_allow_all",
		},
		{
			name:       "pairing approved",
			options:    AuthOptions{PairingEnabled: true},
			store:      &fakePairingStore{approved: true},
			event:      privateEvent("1"),
			wantAllow:  true,
			wantReason: "pairing",
		},
		{
			name:       "platform allowlist id",
			options:    AuthOptions{AllowedUsers: []string{"42"}},
			event:      privateEvent("42"),
			wantAllow:  true,
			wantReason: "platform_allowlist",
		},
		{
			name:       "platform allowlist username",
			options:    AuthOptions{AllowedUsers: []string{"@Alice"}},
			event:      privateEvent("42"),
			wantAllow:  true,
			wantReason: "platform_allowlist",
		},
		{
			name:       "global scoped allowlist",
			options:    AuthOptions{GlobalAllowedUsers: []string{"telegram:42"}},
			event:      privateEvent("42"),
			wantAllow:  true,
			wantReason: "global_allowlist",
		},
		{
			name:       "global scoped allowlist other platform",
			options:    AuthOptions{GlobalAllowedUsers: []string{"webhook:42"}},
			event:      privateEvent("42"),
			wantAllow:  false,
			wantReason: "denied",
		},
		{
			name:       "global bare allowlist",
			options:    AuthOptions{GlobalAllowedUsers: []string{"42"}},
			event:      privateEvent("42"),
			wantAllow:  true,
			wantReason: "global_allowlist",
		},
		{
			name:       "global allow all",
			options:    AuthOptions{GlobalAllowAllUsers: true},
			event:      privateEvent("1"),
			wantAllow:  true,
			wantReason: "global_allow_all",
		},
		{
			name:       "denied private",
			event:      privateEvent("1"),
			wantAllow:  false,
			wantReason: "denied",
		},
		{
			name:       "denied group stays silent",
			options:    AuthOptions{},
			event:      MessageEvent{Platform: PlatformTelegram, ChatType: ChatGroup, ChatID: "-1", UserID: "1", MessageID: "2"},
			wantAllow:  false,
			wantReason: "denied",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var store PairingStore
			if test.store != nil {
				store = test.store
			}
			authorizer := NewAuthorizer(test.options, store)
			decision := authorizer.Authorize(context.Background(), test.event)
			if decision.Allowed != test.wantAllow {
				t.Fatalf("Allowed = %v, want %v (reason %q, cause %v)",
					decision.Allowed, test.wantAllow, decision.Reason, decision.Cause)
			}
			if decision.Reason != test.wantReason {
				t.Errorf("Reason = %q, want %q", decision.Reason, test.wantReason)
			}
			if !decision.Allowed && test.event.ChatType == ChatGroup && decision.Reply != "" {
				t.Errorf("group denial leaked a reply: %q", decision.Reply)
			}
			if !decision.Allowed && test.event.ChatType == ChatPrivate && decision.Reply == "" &&
				test.options.PairingEnabled {
				t.Errorf("private denial without pairing has no reply")
			}
		})
	}
}

func TestAuthorizePairingRequestReply(t *testing.T) {
	store := &fakePairingStore{}
	authorizer := NewAuthorizer(AuthOptions{PairingEnabled: true}, store)
	decision := authorizer.Authorize(context.Background(), privateEvent("42"))
	if decision.Allowed {
		t.Fatal("unknown private user was authorized")
	}
	if decision.Reason != "pairing_required" {
		t.Errorf("Reason = %q", decision.Reason)
	}
	for _, want := range []string{"ABCDEFGH", "shelton pairing approve telegram ABCDEFGH", "1 hour"} {
		if !strings.Contains(decision.Reply, want) {
			t.Errorf("reply missing %q:\n%s", want, decision.Reply)
		}
	}
	if store.requested != 1 {
		t.Errorf("Request calls = %d, want 1", store.requested)
	}
}

func TestAuthorizePairingOnlyForPrivateChats(t *testing.T) {
	store := &fakePairingStore{}
	authorizer := NewAuthorizer(AuthOptions{PairingEnabled: true}, store)
	group := MessageEvent{Platform: PlatformTelegram, ChatType: ChatGroup, ChatID: "-1", UserID: "42", MessageID: "2"}
	decision := authorizer.Authorize(context.Background(), group)
	if decision.Allowed || decision.Reason != "denied" || decision.Reply != "" {
		t.Fatalf("group decision = %+v", decision)
	}
	if store.requested != 0 {
		t.Errorf("group chat requested pairing %d times", store.requested)
	}
}

func TestAuthorizePairingFailClosed(t *testing.T) {
	store := &fakePairingStore{approvedErr: errors.New("disk error"), requestErr: errors.New("disk error")}
	authorizer := NewAuthorizer(AuthOptions{PairingEnabled: true}, store)
	decision := authorizer.Authorize(context.Background(), privateEvent("42"))
	if decision.Allowed {
		t.Fatal("pairing store failure authorized the user")
	}
	if decision.Cause == nil {
		t.Error("Cause is nil; the failure should be reportable")
	}
	if decision.Reason != "pairing_error" {
		t.Errorf("Reason = %q, want pairing_error", decision.Reason)
	}
}

func TestAuthorizePairingErrorStillAllowsAllowlist(t *testing.T) {
	store := &fakePairingStore{approvedErr: errors.New("disk error")}
	authorizer := NewAuthorizer(AuthOptions{
		PairingEnabled: true,
		AllowedUsers:   []string{"42"},
	}, store)
	decision := authorizer.Authorize(context.Background(), privateEvent("42"))
	if !decision.Allowed || decision.Reason != "allowlist_after_pairing_error" {
		t.Fatalf("decision = %+v", decision)
	}
	if decision.Cause == nil {
		t.Error("Cause should record the degraded pairing lookup")
	}
}

func TestAuthorizePairingErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		reason string
		reply  string
	}{
		{
			name:   "rate limited",
			err:    &pairing.RetryError{Kind: pairing.ErrRateLimited, RetryAfter: 5 * time.Minute},
			reason: "pairing_rate_limited",
			reply:  "5 minutes",
		},
		{
			name:   "pending limit",
			err:    pairing.ErrPendingLimit,
			reason: "pairing_pending_limit",
			reply:  "too many requests",
		},
		{
			name:   "locked",
			err:    &pairing.RetryError{Kind: pairing.ErrLocked, RetryAfter: time.Hour},
			reason: "pairing_locked",
			reply:  "1 hour",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			authorizer := NewAuthorizer(AuthOptions{PairingEnabled: true},
				&fakePairingStore{requestErr: test.err})
			decision := authorizer.Authorize(context.Background(), privateEvent("42"))
			if decision.Allowed || decision.Reason != test.reason {
				t.Fatalf("decision = %+v", decision)
			}
			if !strings.Contains(decision.Reply, test.reply) {
				t.Errorf("reply %q missing %q", decision.Reply, test.reply)
			}
		})
	}
}

func TestAuthorizePairingUnavailable(t *testing.T) {
	authorizer := NewAuthorizer(AuthOptions{PairingEnabled: true}, nil)
	decision := authorizer.Authorize(context.Background(), privateEvent("42"))
	if decision.Allowed || decision.Reason != "pairing_unavailable" {
		t.Fatalf("decision = %+v", decision)
	}
	if !strings.Contains(decision.Reply, "unavailable") {
		t.Errorf("reply = %q", decision.Reply)
	}
}
