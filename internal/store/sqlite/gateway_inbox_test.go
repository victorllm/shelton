package sqlite

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

func testInboxRecord(fill byte, key string) model.GatewayInbox {
	return model.GatewayInbox{
		ID:             testGatewayID("gwi_", fill),
		EventID:        testGatewayID("gwe_", fill),
		IdempotencyKey: key,
		Direction:      model.GatewayDirectionInbound,
		Kind:           model.GatewayKindMessage,
		Channel:        "telegram",
		PrincipalID:    testGatewayID("gwp_", 'a'),
		BindingID:      testGatewayID("gwb_", 'a'),
		SessionKey:     "gw:telegram:private:100",
		Envelope:       []byte(`{"ok":true}`),
		Status:         model.GatewayInboxReceived,
		Priority:       50, // InboxPriorityMessage; store must not import gateway.
		MaxAttempts:    8,
		ReceivedAt:     testGatewayTime(),
		UpdatedAt:      testGatewayTime(),
	}
}

func openInboxTestStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, ctx
}

func transitionInbox(t *testing.T, store *Store, ctx context.Context, id, from, to, owner string) model.GatewayInbox {
	t.Helper()
	item, err := store.TransitionGatewayInbox(ctx, id, model.GatewayInboxTransition{
		From:       from,
		To:         to,
		LeaseOwner: owner,
	}, testGatewayTime().Add(time.Minute))
	if err != nil {
		t.Fatalf("transition %s -> %s: %v", from, to, err)
	}
	return item
}

func TestGatewayInboxRepositoryLifecycle(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	record := testInboxRecord('a', "dedupe-a")
	created, duplicate, err := store.CreateGatewayInbox(ctx, record, 10)
	if err != nil {
		t.Fatalf("create inbox: %v", err)
	}
	if duplicate || created.ID != record.ID || created.Status != model.GatewayInboxReceived {
		t.Fatalf("created = %+v, duplicate = %v", created, duplicate)
	}

	// A replay returns the canonical row and never creates a second entry.
	replay := testInboxRecord('b', "dedupe-a")
	replay.EventID = testGatewayID("gwe_", 'b')
	stored, duplicate, err := store.CreateGatewayInbox(ctx, replay, 10)
	if err != nil {
		t.Fatalf("replay inbox: %v", err)
	}
	if !duplicate || stored.ID != record.ID {
		t.Fatalf("replay = %+v, duplicate = %v, want canonical %s", stored, duplicate, record.ID)
	}
	depth, err := store.GatewayInboxDepth(ctx)
	if err != nil {
		t.Fatalf("depth: %v", err)
	}
	if depth != 1 {
		t.Fatalf("depth = %d, want 1", depth)
	}

	// The state machine rejects an illegal edge even when From is not current.
	if _, err := store.TransitionGatewayInbox(ctx, record.ID, model.GatewayInboxTransition{
		From: model.GatewayInboxReceived, To: model.GatewayInboxCompleted,
	}, testGatewayTime()); !model.IsCode(err, model.CodeInvalidTransition) {
		t.Fatalf("received -> completed error = %v, want invalid transition", err)
	}
	if _, err := store.TransitionGatewayInbox(ctx, record.ID, model.GatewayInboxTransition{
		From: model.GatewayInboxAdmitted, To: model.GatewayInboxQueued,
	}, testGatewayTime()); !model.IsCode(err, model.CodeInvalidTransition) {
		t.Fatalf("stale From error = %v, want invalid transition", err)
	}

	admitted := transitionInbox(t, store, ctx, record.ID, model.GatewayInboxReceived, model.GatewayInboxAdmitted, "")
	if admitted.Status != model.GatewayInboxAdmitted {
		t.Fatalf("admitted = %+v", admitted)
	}
	transitionInbox(t, store, ctx, record.ID, model.GatewayInboxAdmitted, model.GatewayInboxQueued, "")

	claimed, ok, err := store.ClaimGatewayInbox(ctx, "worker-1", testGatewayTime().Add(2*time.Minute), time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim = %+v, ok=%v, err=%v", claimed, ok, err)
	}
	if claimed.ID != record.ID || claimed.Status != model.GatewayInboxDispatched ||
		claimed.Attempts != 1 || claimed.LeaseOwner != "worker-1" {
		t.Fatalf("claimed = %+v", claimed)
	}
	if _, ok, err := store.ClaimGatewayInbox(ctx, "worker-2", testGatewayTime(), time.Minute); err != nil || ok {
		t.Fatalf("second claim ok=%v err=%v, want empty queue", ok, err)
	}
	transitionInbox(t, store, ctx, record.ID, model.GatewayInboxDispatched, model.GatewayInboxRunning, "worker-1")
	completed := transitionInbox(t, store, ctx, record.ID, model.GatewayInboxRunning, model.GatewayInboxCompleted, "worker-1")
	if completed.CompletedAt.IsZero() || completed.LeaseOwner != "" || !completed.LeaseUntil.IsZero() {
		t.Fatalf("completed = %+v", completed)
	}
	if !model.GatewayInboxTerminal(completed.Status) {
		t.Fatalf("completed status is not terminal")
	}

	// Terminal rows are immutable: completed -> failed is not an edge.
	if _, err := store.TransitionGatewayInbox(ctx, record.ID, model.GatewayInboxTransition{
		From: model.GatewayInboxCompleted, To: model.GatewayInboxFailed,
	}, testGatewayTime()); !model.IsCode(err, model.CodeInvalidTransition) {
		t.Fatalf("terminal transition error = %v, want invalid transition", err)
	}

	events, err := store.GatewayEvents(ctx, 100)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	wantTypes := []string{"gateway.inbound", "gateway.admitted", "gateway.dispatched"}
	if len(events) != len(wantTypes) {
		t.Fatalf("events = %+v, want %v", events, wantTypes)
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Errorf("event[%d] = %q, want %q", i, events[i].Type, want)
		}
	}
	if events[0].EventID != record.EventID || events[0].InboxID != record.ID {
		t.Errorf("inbound event projection = %+v", events[0])
	}
}

func TestGatewayInboxLeaseOwnership(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	record := testInboxRecord('c', "dedupe-lease")
	if _, _, err := store.CreateGatewayInbox(ctx, record, 10); err != nil {
		t.Fatalf("create: %v", err)
	}
	transitionInbox(t, store, ctx, record.ID, model.GatewayInboxReceived, model.GatewayInboxAdmitted, "")
	transitionInbox(t, store, ctx, record.ID, model.GatewayInboxAdmitted, model.GatewayInboxQueued, "")

	now := testGatewayTime().Add(5 * time.Minute)
	if _, ok, err := store.ClaimGatewayInbox(ctx, "worker-1", now, time.Minute); err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if err := store.RenewGatewayInboxLease(ctx, record.ID, "worker-2", now, time.Minute); !model.IsCode(err, model.CodeLeaseLost) {
		t.Fatalf("foreign renew error = %v, want lease lost", err)
	}
	if err := store.RenewGatewayInboxLease(ctx, record.ID, "worker-1", now, time.Minute); err != nil {
		t.Fatalf("owner renew: %v", err)
	}
	loaded, err := store.GatewayInbox(ctx, record.ID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !loaded.LeaseUntil.Equal(now.Add(time.Minute)) {
		t.Fatalf("lease until = %v, want %v", loaded.LeaseUntil, now.Add(time.Minute))
	}
	if _, err := store.TransitionGatewayInbox(ctx, record.ID, model.GatewayInboxTransition{
		From: model.GatewayInboxDispatched, To: model.GatewayInboxRunning,
		LeaseOwner: "worker-2",
	}, now); !model.IsCode(err, model.CodeLeaseLost) {
		t.Fatalf("foreign transition error = %v, want lease lost", err)
	}
	transitionInbox(t, store, ctx, record.ID, model.GatewayInboxDispatched, model.GatewayInboxRunning, "worker-1")

	expired, err := store.ExpireGatewayInboxLeases(ctx, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("expire leases: %v", err)
	}
	if expired != 1 {
		t.Fatalf("expired = %d, want 1", expired)
	}
	unknown, err := store.GatewayInbox(ctx, record.ID)
	if err != nil {
		t.Fatalf("load unknown: %v", err)
	}
	if unknown.Status != model.GatewayInboxUnknown || unknown.LeaseOwner != "" ||
		unknown.ErrorCode != "lease_expired" {
		t.Fatalf("unknown = %+v", unknown)
	}
	if err := store.RenewGatewayInboxLease(ctx, record.ID, "worker-1", now.Add(3*time.Minute), time.Minute); !model.IsCode(err, model.CodeLeaseLost) {
		t.Fatalf("late renew error = %v, want lease lost", err)
	}

	// Unknown can be reconciled into a terminal state without replay.
	reconciled := transitionInbox(t, store, ctx, record.ID, model.GatewayInboxUnknown, model.GatewayInboxCompleted, "")
	if reconciled.Status != model.GatewayInboxCompleted {
		t.Fatalf("reconciled = %+v", reconciled)
	}
}

func TestGatewayInboxCapacityTimeoutAndRecovery(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	received := testInboxRecord('a', "capacity-received")
	admitted := testInboxRecord('c', "capacity-admitted")
	queued := testInboxRecord('d', "capacity-queued")
	for _, record := range []model.GatewayInbox{received, admitted, queued} {
		if _, _, err := store.CreateGatewayInbox(ctx, record, 3); err != nil {
			t.Fatalf("create %s: %v", record.IdempotencyKey, err)
		}
	}
	if _, err := store.TransitionGatewayInbox(ctx, admitted.ID, model.GatewayInboxTransition{
		From: model.GatewayInboxReceived, To: model.GatewayInboxAdmitted,
	}, testGatewayTime()); err != nil {
		t.Fatalf("admit: %v", err)
	}
	for _, target := range []struct{ from, to string }{
		{model.GatewayInboxReceived, model.GatewayInboxAdmitted},
		{model.GatewayInboxAdmitted, model.GatewayInboxQueued},
	} {
		if _, err := store.TransitionGatewayInbox(ctx, queued.ID, model.GatewayInboxTransition{
			From: target.from, To: target.to,
		}, testGatewayTime()); err != nil {
			t.Fatalf("queue %s -> %s: %v", target.from, target.to, err)
		}
	}

	full := testInboxRecord('e', "capacity-full")
	if _, _, err := store.CreateGatewayInbox(ctx, full, 3); !model.IsCode(err, model.CodeQueueFull) {
		t.Fatalf("full create error = %v, want queue full", err)
	}
	// Dedupe wins over capacity: a replay is not new work.
	if _, duplicate, err := store.CreateGatewayInbox(ctx, received, 3); err != nil || !duplicate {
		t.Fatalf("duplicate at capacity duplicate=%v err=%v", duplicate, err)
	}

	now := testGatewayTime().Add(25 * time.Hour)
	recovery, err := store.RecoverGatewayInbox(ctx, now, 24*time.Hour)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovery.Unknown != 0 || recovery.Expired != 2 {
		t.Fatalf("recovery = %+v, want unknown=0 expired=2", recovery)
	}
	for _, id := range []string{admitted.ID, queued.ID} {
		item, err := store.GatewayInbox(ctx, id)
		if err != nil {
			t.Fatalf("load expired %s: %v", id, err)
		}
		if item.Status != model.GatewayInboxExpired || item.CompletedAt.IsZero() ||
			item.ErrorCode != "queue_timeout" {
			t.Errorf("expired row = %+v", item)
		}
	}
	untouched, err := store.GatewayInbox(ctx, received.ID)
	if err != nil {
		t.Fatalf("load received: %v", err)
	}
	if untouched.Status != model.GatewayInboxReceived {
		t.Fatalf("received row = %+v, want received (no silent loss)", untouched)
	}
}

func TestGatewayInboxStartupRecovery(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	first := testInboxRecord('a', "recover-dispatch")
	second := testInboxRecord('c', "recover-run")
	for _, record := range []model.GatewayInbox{first, second} {
		if _, _, err := store.CreateGatewayInbox(ctx, record, 10); err != nil {
			t.Fatalf("create: %v", err)
		}
		for _, edge := range [][2]string{
			{model.GatewayInboxReceived, model.GatewayInboxAdmitted},
			{model.GatewayInboxAdmitted, model.GatewayInboxQueued},
		} {
			if _, err := store.TransitionGatewayInbox(ctx, record.ID, model.GatewayInboxTransition{
				From: edge[0], To: edge[1],
			}, testGatewayTime()); err != nil {
				t.Fatalf("prepare %s: %v", record.IdempotencyKey, err)
			}
		}
	}
	now := testGatewayTime().Add(time.Minute)
	if _, ok, err := store.ClaimGatewayInbox(ctx, "worker-1", now, time.Minute); err != nil || !ok {
		t.Fatalf("claim first ok=%v err=%v", ok, err)
	}
	if _, ok, err := store.ClaimGatewayInbox(ctx, "worker-1", now, time.Minute); err != nil || !ok {
		t.Fatalf("claim second ok=%v err=%v", ok, err)
	}
	if _, err := store.TransitionGatewayInbox(ctx, second.ID, model.GatewayInboxTransition{
		From: model.GatewayInboxDispatched, To: model.GatewayInboxRunning,
		LeaseOwner: "worker-1",
	}, now); err != nil {
		t.Fatalf("run second: %v", err)
	}

	recovery, err := store.RecoverGatewayInbox(ctx, now.Add(time.Minute), 24*time.Hour)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovery.Unknown != 2 || recovery.Expired != 0 {
		t.Fatalf("recovery = %+v, want unknown=2", recovery)
	}
	for _, record := range []model.GatewayInbox{first, second} {
		item, err := store.GatewayInbox(ctx, record.ID)
		if err != nil {
			t.Fatalf("load recovered: %v", err)
		}
		if item.Status != model.GatewayInboxUnknown || item.LeaseOwner != "" ||
			item.ErrorCode != "recovery_unknown" {
			t.Errorf("recovered row = %+v", item)
		}
	}
}

func TestGatewayInboxConcurrentClaim(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	const count = 8
	for i := 0; i < count; i++ {
		record := testInboxRecord(byte('0'+i), fmt.Sprintf("concurrent-%d", i))
		record.ReceivedAt = testGatewayTime().Add(time.Duration(i) * time.Second)
		record.UpdatedAt = record.ReceivedAt
		if _, _, err := store.CreateGatewayInbox(ctx, record, count); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		for _, edge := range [][2]string{
			{model.GatewayInboxReceived, model.GatewayInboxAdmitted},
			{model.GatewayInboxAdmitted, model.GatewayInboxQueued},
		} {
			if _, err := store.TransitionGatewayInbox(ctx, record.ID, model.GatewayInboxTransition{
				From: edge[0], To: edge[1],
			}, testGatewayTime()); err != nil {
				t.Fatalf("prepare %d: %v", i, err)
			}
		}
	}

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ids = make(map[string]bool)
	)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			item, ok, err := store.ClaimGatewayInbox(ctx, fmt.Sprintf("worker-%d", index),
				testGatewayTime().Add(time.Minute), time.Minute)
			if err != nil {
				t.Errorf("claim %d: %v", index, err)
				return
			}
			if !ok {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if ids[item.ID] {
				t.Errorf("item %s claimed twice", item.ID)
			}
			ids[item.ID] = true
		}(i)
	}
	wg.Wait()
	if len(ids) != count {
		t.Fatalf("unique claims = %d, want %d", len(ids), count)
	}
	if _, ok, err := store.ClaimGatewayInbox(ctx, "worker-extra", testGatewayTime(), time.Minute); err != nil || ok {
		t.Fatalf("extra claim ok=%v err=%v", ok, err)
	}
}

// TestGatewayInboxCrashDurability re-executes the test binary as a writer, kills
// it with SIGKILL, and verifies that every committed inbox row survived and that
// startup recovery classified orphaned work as unknown.
func TestGatewayInboxCrashDurability(t *testing.T) {
	if os.Getenv("SHELTON_INBOX_CRASH_HELPER") == "1" {
		runGatewayInboxCrashHelper()
		return
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	readyPath := filepath.Join(dir, "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestGatewayInboxCrashDurability$")
	cmd.Env = append(os.Environ(),
		"SHELTON_INBOX_CRASH_HELPER=1",
		"SHELTON_INBOX_CRASH_DB="+dbPath,
		"SHELTON_INBOX_CRASH_READY="+readyPath,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper did not become ready: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	_ = cmd.Wait()

	ctx := context.Background()
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open after kill: %v", err)
	}
	defer func() { _ = store.Close() }()
	recovery, err := store.RecoverGatewayInbox(ctx,
		testGatewayTime().Add(time.Hour), 24*time.Hour)
	if err != nil {
		t.Fatalf("recover after kill: %v", err)
	}
	if recovery.Unknown != 2 || recovery.Expired != 0 {
		t.Fatalf("recovery = %+v, want unknown=2", recovery)
	}
	want := map[string]string{
		"crash-received":   model.GatewayInboxReceived,
		"crash-admitted":   model.GatewayInboxAdmitted,
		"crash-dispatched": model.GatewayInboxUnknown,
		"crash-running":    model.GatewayInboxUnknown,
	}
	for key, status := range want {
		item, err := store.GatewayInboxByIdempotencyKey(ctx, key)
		if err != nil {
			t.Fatalf("lost inbox row %q after kill -9: %v", key, err)
		}
		if item.Status != status {
			t.Errorf("%s status = %q, want %q", key, item.Status, status)
		}
	}
}

func runGatewayInboxCrashHelper() {
	ctx := context.Background()
	dbPath := os.Getenv("SHELTON_INBOX_CRASH_DB")
	readyPath := os.Getenv("SHELTON_INBOX_CRASH_READY")
	store, err := Open(ctx, dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper open:", err)
		os.Exit(1)
	}
	now := testGatewayTime()
	records := []struct {
		fill byte
		key  string
	}{
		{'a', "crash-received"},
		{'c', "crash-admitted"},
		{'d', "crash-dispatched"},
		{'e', "crash-running"},
	}
	items := make([]model.GatewayInbox, 0, len(records))
	for _, record := range records {
		item := testInboxRecord(record.fill, record.key)
		if _, _, err := store.CreateGatewayInbox(ctx, item, 10); err != nil {
			fmt.Fprintln(os.Stderr, "helper create:", err)
			os.Exit(1)
		}
		items = append(items, item)
	}
	// items[1] waits in admitted; items[2] and items[3] are queued and claimed.
	if _, err := store.TransitionGatewayInbox(ctx, items[1].ID, model.GatewayInboxTransition{
		From: model.GatewayInboxReceived, To: model.GatewayInboxAdmitted,
	}, now); err != nil {
		fmt.Fprintln(os.Stderr, "helper admit:", err)
		os.Exit(1)
	}
	for _, index := range []int{2, 3} {
		for _, edge := range [][2]string{
			{model.GatewayInboxReceived, model.GatewayInboxAdmitted},
			{model.GatewayInboxAdmitted, model.GatewayInboxQueued},
		} {
			if _, err := store.TransitionGatewayInbox(ctx, items[index].ID, model.GatewayInboxTransition{
				From: edge[0], To: edge[1],
			}, now); err != nil {
				fmt.Fprintln(os.Stderr, "helper queue:", err)
				os.Exit(1)
			}
		}
	}
	if _, ok, err := store.ClaimGatewayInbox(ctx, "crash-worker", now, time.Minute); err != nil || !ok {
		fmt.Fprintln(os.Stderr, "helper claim dispatched:", err)
		os.Exit(1)
	}
	claimed, ok, err := store.ClaimGatewayInbox(ctx, "crash-worker", now, time.Minute)
	if err != nil || !ok {
		fmt.Fprintln(os.Stderr, "helper claim running:", err)
		os.Exit(1)
	}
	if _, err := store.TransitionGatewayInbox(ctx, claimed.ID, model.GatewayInboxTransition{
		From: model.GatewayInboxDispatched, To: model.GatewayInboxRunning,
		LeaseOwner: "crash-worker",
	}, now); err != nil {
		fmt.Fprintln(os.Stderr, "helper run:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(readyPath, []byte("ready"), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "helper ready:", err)
		os.Exit(1)
	}
	// Wait to be killed; the parent asserts that committed rows survive.
	time.Sleep(time.Hour)
}

func TestGatewayInboxValidationRejectsUnsafeRecords(t *testing.T) {
	base := testInboxRecord('a', "validation")
	tests := []struct {
		name   string
		mutate func(*model.GatewayInbox)
	}{
		{"bad id", func(i *model.GatewayInbox) { i.ID = "gwi_short" }},
		{"bad event", func(i *model.GatewayInbox) { i.EventID = "event-1" }},
		{"empty key", func(i *model.GatewayInbox) { i.IdempotencyKey = "" }},
		{"bad direction", func(i *model.GatewayInbox) { i.Direction = "sideways" }},
		{"bad kind", func(i *model.GatewayInbox) { i.Kind = "unknown" }},
		{"bad channel", func(i *model.GatewayInbox) { i.Channel = "Telegram!" }},
		{"bad principal", func(i *model.GatewayInbox) { i.PrincipalID = "user-1" }},
		{"bad binding", func(i *model.GatewayInbox) { i.BindingID = "binding-1" }},
		{"empty session", func(i *model.GatewayInbox) { i.SessionKey = "" }},
		{"empty envelope", func(i *model.GatewayInbox) { i.Envelope = nil }},
		{"invalid envelope", func(i *model.GatewayInbox) { i.Envelope = []byte("{") }},
		{"bad status", func(i *model.GatewayInbox) { i.Status = "done" }},
		{"bad owner", func(i *model.GatewayInbox) { i.LeaseOwner = "bad\nworker" }},
		{"negative attempts", func(i *model.GatewayInbox) { i.Attempts = -1 }},
		{"zero max attempts", func(i *model.GatewayInbox) { i.MaxAttempts = 0 }},
		{"control summary", func(i *model.GatewayInbox) { i.ErrorSummary = "line\nbreak" }},
		{"non-utc", func(i *model.GatewayInbox) {
			i.ReceivedAt = time.Now().In(time.FixedZone("offset", 3600))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			item := base
			test.mutate(&item)
			if err := item.Validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("baseline record is invalid: %v", err)
	}
}
