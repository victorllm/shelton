package pairing

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// seqReader yields different bytes on every read so generated codes are
// deterministic and unique enough for table tests.
type seqReader struct {
	next byte
}

func (r *seqReader) Read(p []byte) (int, error) {
	for i := range p {
		r.next++
		p[i] = r.next
	}
	return len(p), nil
}

type testClock struct {
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }

func newTestStore(t *testing.T, options Options) (*Store, *testClock) {
	t.Helper()
	clock := &testClock{now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	options.Path = filepath.Join(t.TempDir(), "gateway", "pairings.json")
	options.Now = clock.Now
	if options.Rand == nil {
		options.Rand = &seqReader{}
	}
	store, err := New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return store, clock
}

func TestRequestCodeFormatAndFile(t *testing.T) {
	store, _ := newTestStore(t, Options{})
	ctx := context.Background()
	request, err := store.Request(ctx, "Telegram", "42", "alice")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if request.Platform != "telegram" {
		t.Errorf("Platform = %q, want telegram", request.Platform)
	}
	if len(request.Code) != CodeLength {
		t.Fatalf("code length = %d, want %d", len(request.Code), CodeLength)
	}
	for _, r := range request.Code {
		if !strings.ContainsRune(codeAlphabet, r) {
			t.Errorf("code %q contains %q outside the unambiguous alphabet", request.Code, r)
		}
		if strings.ContainsRune("0O1I", r) {
			t.Errorf("code %q contains ambiguous character %q", request.Code, r)
		}
	}
	if !request.ExpiresAt.Equal(request.CreatedAt.Add(time.Hour)) {
		t.Errorf("expiry = %s, want created+1h", request.ExpiresAt)
	}
	info, err := os.Stat(store.Path())
	if err != nil {
		t.Fatalf("stat pairing file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("pairing file mode = %o, want 600", info.Mode().Perm())
	}
	pending, approved, err := store.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(pending) != 1 || len(approved) != 0 {
		t.Fatalf("List = %d pending, %d approved; want 1,0", len(pending), len(approved))
	}
	if pending[0].UserID != "42" || pending[0].UserName != "alice" {
		t.Errorf("pending = %+v", pending[0])
	}
}

func TestRequestReusesCodeWithinInterval(t *testing.T) {
	store, clock := newTestStore(t, Options{})
	ctx := context.Background()
	first, err := store.Request(ctx, "telegram", "42", "alice")
	if err != nil {
		t.Fatalf("first Request: %v", err)
	}
	clock.now = clock.now.Add(5 * time.Minute)
	second, err := store.Request(ctx, "telegram", "42", "alice")
	if err != nil {
		t.Fatalf("second Request: %v", err)
	}
	if second.Code != first.Code {
		t.Errorf("re-request changed the code: %q != %q", second.Code, first.Code)
	}
}

func TestRequestRateLimitAfterExpiry(t *testing.T) {
	store, clock := newTestStore(t, Options{CodeTTL: time.Minute})
	ctx := context.Background()
	if _, err := store.Request(ctx, "telegram", "42", "alice"); err != nil {
		t.Fatalf("Request: %v", err)
	}
	clock.now = clock.now.Add(2 * time.Minute)
	_, err := store.Request(ctx, "telegram", "42", "alice")
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("Request = %v, want ErrRateLimited", err)
	}
	var retry *RetryError
	if !errors.As(err, &retry) || retry.RetryAfter <= 0 {
		t.Fatalf("error = %v, want a positive retry hint", err)
	}
}

func TestPendingLimit(t *testing.T) {
	store, _ := newTestStore(t, Options{MaxPending: 2})
	ctx := context.Background()
	if _, err := store.Request(ctx, "telegram", "1", ""); err != nil {
		t.Fatalf("Request 1: %v", err)
	}
	if _, err := store.Request(ctx, "telegram", "2", ""); err != nil {
		t.Fatalf("Request 2: %v", err)
	}
	if _, err := store.Request(ctx, "telegram", "3", ""); !errors.Is(err, ErrPendingLimit) {
		t.Fatalf("Request 3 = %v, want ErrPendingLimit", err)
	}
	// A different platform has its own pending budget.
	if _, err := store.Request(ctx, "webhook", "3", ""); err != nil {
		t.Fatalf("webhook Request: %v", err)
	}
}

func TestApproveAndRevoke(t *testing.T) {
	store, _ := newTestStore(t, Options{})
	ctx := context.Background()
	request, err := store.Request(ctx, "telegram", "42", "alice")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	approved, err := store.IsApproved(ctx, "telegram", "42")
	if err != nil || approved {
		t.Fatalf("IsApproved before approve = %v, %v; want false,nil", approved, err)
	}

	grant, err := store.Approve(ctx, "Telegram", strings.ToLower(request.Code))
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if grant.Platform != "telegram" || grant.UserID != "42" || grant.UserName != "alice" {
		t.Errorf("grant = %+v", grant)
	}
	approved, err = store.IsApproved(ctx, "telegram", "42")
	if err != nil || !approved {
		t.Fatalf("IsApproved after approve = %v, %v; want true,nil", approved, err)
	}
	pending, grants, err := store.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(pending) != 0 || len(grants) != 1 {
		t.Fatalf("List = %d pending, %d approved; want 0,1", len(pending), len(grants))
	}

	if _, err := store.Approve(ctx, "telegram", request.Code); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("second Approve = %v, want ErrInvalidCode", err)
	}
	if _, err := store.Request(ctx, "telegram", "42", "alice"); !errors.Is(err, ErrAlreadyApproved) {
		t.Fatalf("Request for approved user = %v, want ErrAlreadyApproved", err)
	}

	removed, err := store.Revoke(ctx, "telegram", "42")
	if err != nil || !removed {
		t.Fatalf("Revoke = %v, %v; want true,nil", removed, err)
	}
	removed, err = store.Revoke(ctx, "telegram", "42")
	if err != nil || removed {
		t.Fatalf("second Revoke = %v, %v; want false,nil", removed, err)
	}
	approved, err = store.IsApproved(ctx, "telegram", "42")
	if err != nil || approved {
		t.Fatalf("IsApproved after revoke = %v, %v; want false,nil", approved, err)
	}
}

func TestWrongCodeLockout(t *testing.T) {
	// The lockout must end before the code expires, which is the behavior the
	// final approval below exercises.
	store, clock := newTestStore(t, Options{MaxFailures: 3, Lockout: 5 * time.Minute})
	ctx := context.Background()
	request, err := store.Request(ctx, "telegram", "42", "alice")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	for attempt := 1; attempt < 3; attempt++ {
		if _, err := store.Approve(ctx, "telegram", "WRONGAAA"); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("attempt %d = %v, want ErrInvalidCode", attempt, err)
		}
	}
	if _, err := store.Approve(ctx, "telegram", "WRONGAAA"); !errors.Is(err, ErrLocked) {
		t.Fatalf("final attempt = %v, want ErrLocked", err)
	}
	if _, err := store.Approve(ctx, "telegram", request.Code); !errors.Is(err, ErrLocked) {
		t.Fatalf("Approve while locked = %v, want ErrLocked", err)
	}
	if _, err := store.Request(ctx, "telegram", "99", "bob"); !errors.Is(err, ErrLocked) {
		t.Fatalf("Request while locked = %v, want ErrLocked", err)
	}

	clock.now = clock.now.Add(5*time.Minute + time.Second)
	if _, err := store.Approve(ctx, "telegram", request.Code); err != nil {
		t.Fatalf("Approve after lockout: %v", err)
	}
}

func TestExpiredCodeRejected(t *testing.T) {
	store, clock := newTestStore(t, Options{CodeTTL: time.Minute})
	request, err := store.Request(context.Background(), "telegram", "42", "alice")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	clock.now = clock.now.Add(2 * time.Minute)
	if _, err := store.Approve(context.Background(), "telegram", request.Code); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("Approve expired = %v, want ErrInvalidCode", err)
	}
}

func TestCrossInstanceVisibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pairings.json")
	clock := &testClock{now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	first, err := New(Options{Path: path, Now: clock.Now, Rand: &seqReader{}})
	if err != nil {
		t.Fatalf("New first: %v", err)
	}
	request, err := first.Request(context.Background(), "telegram", "42", "alice")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	second, err := New(Options{Path: path, Now: clock.Now, Rand: &seqReader{}})
	if err != nil {
		t.Fatalf("New second: %v", err)
	}
	if approved, err := second.IsApproved(context.Background(), "telegram", "42"); err != nil || approved {
		t.Fatalf("IsApproved before approval = %v, %v", approved, err)
	}
	if _, err := second.Approve(context.Background(), "telegram", request.Code); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if approved, err := first.IsApproved(context.Background(), "telegram", "42"); err != nil || !approved {
		t.Fatalf("IsApproved across instances = %v, %v; want true,nil", approved, err)
	}
}

func TestCorruptFileRefusesReset(t *testing.T) {
	store, _ := newTestStore(t, Options{})
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	corrupt := []byte("{not json")
	if err := os.WriteFile(store.Path(), corrupt, 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	ctx := context.Background()
	if _, err := store.IsApproved(ctx, "telegram", "42"); err == nil {
		t.Fatal("IsApproved succeeded on corrupt state")
	}
	if _, err := store.Request(ctx, "telegram", "42", "alice"); err == nil {
		t.Fatal("Request succeeded on corrupt state")
	}
	after, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatalf("read corrupt file: %v", err)
	}
	if string(after) != string(corrupt) {
		t.Errorf("corrupt state was rewritten: %q", after)
	}
}

func TestCanceledContext(t *testing.T) {
	store, _ := newTestStore(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Request(ctx, "telegram", "42", "alice"); err == nil {
		t.Fatal("Request succeeded with a canceled context")
	}
	if _, err := store.Approve(ctx, "telegram", "CODE"); err == nil {
		t.Fatal("Approve succeeded with a canceled context")
	}
}

func TestRandomCodeDeterministic(t *testing.T) {
	reader := &seqReader{}
	first, err := randomCode(reader)
	if err != nil {
		t.Fatalf("randomCode: %v", err)
	}
	second, err := randomCode(reader)
	if err != nil {
		t.Fatalf("randomCode: %v", err)
	}
	if first == second {
		t.Fatalf("randomCode returned the same code twice: %q", first)
	}
	if _, err := randomCode(io.LimitReader(reader, 2)); err == nil {
		t.Fatal("randomCode accepted a short reader")
	}
}
