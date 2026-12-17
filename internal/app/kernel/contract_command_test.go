package kernel

import (
	"context"
	"errors"
	"testing"

	"shelton/internal/contract"
)

type fakeCommandPlane struct {
	calls    int
	gotKey   string
	gotText  string
	gotQueue bool
	result   CommandPlaneResult
	err      error
}

func (f *fakeCommandPlane) Command(_ context.Context, key, text string, queue bool) (CommandPlaneResult, error) {
	f.calls++
	f.gotKey, f.gotText, f.gotQueue = key, text, queue
	return f.result, f.err
}

type fakePlaneProvider struct {
	plane CommandPlane
	err   error
	calls int
}

func (p *fakePlaneProvider) CommandPlane() (CommandPlane, error) {
	p.calls++
	return p.plane, p.err
}

type fakePublicID struct {
	id  string
	key string
	err error
}

func (f *fakePublicID) PublicSessionID(_ context.Context, key string) (string, error) {
	f.key = key
	return f.id, f.err
}

func TestContractCommandServiceExecuteAndFieldMapping(t *testing.T) {
	plane := &fakeCommandPlane{result: CommandPlaneResult{
		SessionID: "sess-1", Outcome: "rejected", Text: "nope", Name: "queue",
		Rejection: "busy", ErrorCode: "E_BUSY", QueueMode: true, Queued: true, RetryAfterMS: 12,
	}}
	provider := &fakePlaneProvider{plane: plane}
	svc := NewContractCommandService(provider, &fakePublicID{id: "unused"})
	got, err := svc.Execute(context.Background(), contract.CommandRequest{
		Session: contract.SessionRef{Key: "cli:local:k"}, Text: "/queue hi", Queue: true,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got.Outcome != contract.CommandRejected || got.ID != "sess-1" || got.Text != "nope" ||
		got.Name != "queue" || got.Rejection != "busy" || got.ErrorCode != "E_BUSY" ||
		!got.QueueMode || !got.Queued || got.RetryAfterMS != 12 {
		t.Fatalf("result = %+v", got)
	}
	if plane.calls != 1 || plane.gotKey != "cli:local:k" || plane.gotText != "/queue hi" || !plane.gotQueue {
		t.Fatalf("plane call = %+v", plane)
	}
}

func TestContractCommandServiceKeyAndStableIDFallbacks(t *testing.T) {
	plane := &fakeCommandPlane{result: CommandPlaneResult{Outcome: "handled", Key: "cli:local:id"}}
	publicID := &fakePublicID{id: "sess-stable"}
	provider := &fakePlaneProvider{plane: plane}
	svc := NewContractCommandService(provider, publicID)
	got, err := svc.Execute(context.Background(), contract.CommandRequest{
		Session: contract.SessionRef{ID: "cli:local:id"}, Text: "/help",
	})
	if err != nil || got.ID != "sess-stable" {
		t.Fatalf("Execute = %+v, %v", got, err)
	}
	if plane.gotKey != "cli:local:id" || publicID.key != "cli:local:id" {
		t.Fatalf("key fallback plane=%q public=%q", plane.gotKey, publicID.key)
	}
	if _, err := svc.Execute(context.Background(), contract.CommandRequest{Session: contract.SessionRef{Key: "k"}, Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider initialized %d times, want 1", provider.calls)
	}
}

func TestContractCommandServicePlaneErrors(t *testing.T) {
	sentinel := errors.New("plane init failed")
	svc := NewContractCommandService(&fakePlaneProvider{err: sentinel}, nil)
	if _, err := svc.Execute(context.Background(), contract.CommandRequest{}); !errors.Is(err, sentinel) {
		t.Fatalf("init error = %v", err)
	}
	if _, err := svc.Execute(context.Background(), contract.CommandRequest{}); !errors.Is(err, sentinel) {
		t.Fatalf("cached init error = %v", err)
	}
	svc = NewContractCommandService(nil, nil)
	if _, err := svc.Execute(context.Background(), contract.CommandRequest{}); err == nil {
		t.Fatal("nil provider accepted")
	}
	svc = NewContractCommandService(&fakePlaneProvider{plane: &fakeCommandPlane{err: errors.New("boom")}}, nil)
	if _, err := svc.Execute(context.Background(), contract.CommandRequest{}); err == nil {
		t.Fatal("plane error ignored")
	}
}
