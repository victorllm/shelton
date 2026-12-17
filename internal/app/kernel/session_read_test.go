package kernel

import (
	"context"
	"testing"
)

func TestSessionLifecycleReadOnlyResolution(t *testing.T) {
	svc := NewSessionLifecycle(fakeResolver{})
	ctx := context.Background()
	state, err := svc.ResolveState(ctx, "cli:local:test")
	if err != nil || state.ID != "sess-root" || state.Key != "cli:local:test" {
		t.Fatalf("ResolveState = %+v, %v", state, err)
	}
	ref, err := svc.Resolve(ctx, "cli:local:test")
	if err != nil || ref.ID != "sess-root" || !ref.Active {
		t.Fatalf("Resolve = %+v, %v", ref, err)
	}
}
