package kernel

import (
	"context"
	"testing"
)

func TestSessionLifecycleMessagesReadPath(t *testing.T) {
	svc := NewSessionLifecycle(fakeResolver{})
	msgs, err := svc.Messages(context.Background(), "sess-1")
	if err != nil || len(msgs) != 0 {
		t.Fatalf("Messages = %+v, %v", msgs, err)
	}
}
