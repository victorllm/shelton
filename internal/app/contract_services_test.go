package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"shelton/internal/contract"
)

func TestContractSessionEventAndModelServices(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sessions := runtime.ContractSessionService()
	key := "cli:local:contract"

	ref, err := sessions.Open(ctx, key, "")
	if err != nil || ref.Key != key || ref.ID == "" || ref.SessionID == "" {
		t.Fatalf("Open = %+v err=%v", ref, err)
	}
	if ref.ID != ref.SessionID {
		t.Fatalf("Open ID = %q, session = %q, want same initial root", ref.ID, ref.SessionID)
	}
	stream, err := sessions.Subscribe(ctx, key)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer stream.Close()
	if _, err := sessions.Submit(ctx, key, contract.SessionInput{Text: "contract hello"}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	finished := false
	deadline := time.After(10 * time.Second)
	for !finished {
		select {
		case event, ok := <-stream.Events():
			if !ok {
				t.Fatal("event stream closed early")
			}
			if event.Type == contract.EventTurnFinished {
				finished = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for turn.finished")
		}
	}
	status, err := sessions.Status(ctx, key)
	if err != nil || status.ID != ref.ID || status.SessionID == "" {
		t.Fatalf("Status = %+v err=%v, want ID %q", status, err, ref.ID)
	}
	messages, err := sessions.Messages(ctx, key, 20)
	if err != nil || len(messages.Messages) == 0 {
		t.Fatalf("Messages = %+v err=%v", messages, err)
	}

	deadlineIdle := time.Now().Add(5 * time.Second)
	for {
		st, stErr := runtime.SessionStatus(ctx, key)
		if stErr == nil && st.State == "idle" {
			break
		}
		if time.Now().After(deadlineIdle) {
			t.Fatalf("session did not become idle: %+v err=%v", st, stErr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	forked, err := sessions.Fork(ctx, status.ID, contract.ForkRequest{Key: "cli:local:contract-fork"})
	if err != nil || forked.Key != "cli:local:contract-fork" || forked.ID == "" || forked.ID == status.ID {
		t.Fatalf("Fork = %+v err=%v", forked, err)
	}
	archived, err := sessions.Archive(ctx, forked.ID, contract.ArchiveRequest{Reason: "test"})
	if err != nil || !archived.Archived || archived.ID != forked.ID {
		t.Fatalf("Archive = %+v err=%v", archived, err)
	}
	unarchived, err := sessions.Unarchive(ctx, forked.ID)
	if err != nil || unarchived.Archived || unarchived.ID != forked.ID {
		t.Fatalf("Unarchive = %+v err=%v", unarchived, err)
	}
	resumed, err := sessions.Resume(ctx, status.ID, contract.ResumeRequest{Key: "cli:local:contract-resumed", Switch: false})
	if err != nil || resumed.ID != status.ID || resumed.Key != "cli:local:contract-resumed" {
		t.Fatalf("Resume = %+v err=%v, want stable ID %q", resumed, err, status.ID)
	}

	models := runtime.ContractModelService()
	catalog, err := models.Catalog(ctx)
	if err != nil || catalog.Default != "local/test-model" {
		t.Fatalf("Catalog = %+v err=%v", catalog, err)
	}
	state, err := models.State(ctx, key)
	if err != nil || state.Model != "local/test-model" || state.Provider != "local" {
		t.Fatalf("State = %+v err=%v", state, err)
	}
	switched, err := models.Switch(ctx, key, "local/other-model")
	if err != nil || switched.Model != "local/other-model" {
		t.Fatalf("Switch = %+v err=%v", switched, err)
	}
}

func TestContractCommandServiceStatusAndUnknown(t *testing.T) {
	home := t.TempDir()
	writeControlPlaneCommandConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	commands := runtime.ContractCommandService()
	ref, err := runtime.ContractSessionService().Open(ctx, "cli:local:contract-cmd", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	result, err := commands.Execute(ctx, contract.CommandRequest{Session: ref, Text: "/status"})
	if err != nil || result.Outcome != contract.CommandHandled || !strings.Contains(result.Text, "state") {
		t.Fatalf("status = %+v err=%v", result, err)
	}
	unknown, err := commands.Execute(ctx, contract.CommandRequest{Session: ref, Text: "/definitely-unknown"})
	if err != nil || unknown.Outcome != contract.CommandRejected {
		t.Fatalf("unknown = %+v err=%v", unknown, err)
	}
}
