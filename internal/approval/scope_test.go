package approval

import (
	"context"
	"testing"
)

func TestWithSession(t *testing.T) {
	t.Parallel()

	if got := SessionFromContext(nil); got != "" {
		t.Fatalf("SessionFromContext(nil) = %q", got)
	}
	if ctx := WithSession(nil, "session-1"); ctx != nil {
		t.Fatalf("WithSession(nil) = %v, want nil", ctx)
	}
	if got := SessionFromContext(context.Background()); got != "" {
		t.Fatalf("SessionFromContext(background) = %q", got)
	}

	ctx := WithSession(context.Background(), "session-1")
	if got := SessionFromContext(ctx); got != "session-1" {
		t.Fatalf("SessionFromContext = %q, want session-1", got)
	}
	//nolint:staticcheck // the empty session id is a valid "unset" value.
	cleared := WithSession(ctx, "")
	if got := SessionFromContext(cleared); got != "" {
		t.Fatalf("SessionFromContext(cleared) = %q, want empty", got)
	}
}
