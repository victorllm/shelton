package sqlite

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
)

func testOutboxRecord(fill byte, key string) model.GatewayOutbox {
	return model.GatewayOutbox{
		ID:             testGatewayID("gwo_", fill),
		IdempotencyKey: key,
		EventID:        testGatewayID("gwe_", fill),
		Channel:        "telegram",
		PeerID:         "100",
		BindingID:      testGatewayID("gwb_", 'a'),
		SessionKey:     "gw:telegram:private:100",
		Payload:        []byte(`{"ok":true}`),
		Status:         model.GatewayOutboxPending,
		Priority:       50, // OutboxPriorityMessage; store must not import gateway.
		MaxAttempts:    8,
		Receipt:        []byte("{}"),
		CreatedAt:      testGatewayTime(),
		UpdatedAt:      testGatewayTime(),
	}
}

func openOutboxTestStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, ctx
}

func transitionOutbox(t *testing.T, store *Store, ctx context.Context, id, from, to, owner string) model.GatewayOutbox {
	t.Helper()
	item, err := store.TransitionGatewayOutbox(ctx, id, model.GatewayOutboxTransition{
		From:       from,
		To:         to,
		LeaseOwner: owner,
	}, testGatewayTime().Add(time.Minute))
	if err != nil {
		t.Fatalf("transition %s -> %s: %v", from, to, err)
	}
	return item
}

func TestGatewayOutboxTransitionTable(t *testing.T) {
	allowed := map[string][]string{
		model.GatewayOutboxPending:   {model.GatewayOutboxSending, model.GatewayOutboxCancelled},
		model.GatewayOutboxSending:   {model.GatewayOutboxSent, model.GatewayOutboxRetryWait, model.GatewayOutboxFailed, model.GatewayOutboxUnknown},
		model.GatewayOutboxRetryWait: {model.GatewayOutboxPending, model.GatewayOutboxCancelled},
		model.GatewayOutboxUnknown:   {model.GatewayOutboxSent, model.GatewayOutboxFailed, model.GatewayOutboxDead},
	}
	statuses := []string{
		model.GatewayOutboxPending, model.GatewayOutboxSending,
		model.GatewayOutboxRetryWait, model.GatewayOutboxSent,
		model.GatewayOutboxFailed, model.GatewayOutboxDead,
		model.GatewayOutboxCancelled, model.GatewayOutboxUnknown,
	}
	for _, from := range statuses {
		for _, to := range statuses {
			want := false
			for _, next := range allowed[from] {
				if next == to {
					want = true
				}
			}
			if got := model.GatewayOutboxTransitionAllowed(from, to); got != want {
				t.Errorf("%s -> %s allowed = %v, want %v", from, to, got, want)
			}
		}
	}
	for _, status := range statuses {
		wantTerminal := status == model.GatewayOutboxSent ||
			status == model.GatewayOutboxFailed ||
			status == model.GatewayOutboxDead ||
			status == model.GatewayOutboxCancelled
		if got := model.GatewayOutboxTerminal(status); got != wantTerminal {
			t.Errorf("%s terminal = %v, want %v", status, got, wantTerminal)
		}
	}
}

func TestGatewayOutboxEventTypesMatchDesign(t *testing.T) {
	// design.md §26.14 names the delivery projection gateway.delivery.*. Keep
	// failed/dead/unknown distinct so operators can alert without parsing the
	// summary; sending/cancelled/reconciled cover the remaining state edges.
	tests := []struct {
		from string
		to   string
		want string
	}{
		{model.GatewayOutboxPending, model.GatewayOutboxSending, "gateway.delivery.sending"},
		{model.GatewayOutboxSending, model.GatewayOutboxSent, "gateway.delivery.sent"},
		{model.GatewayOutboxSending, model.GatewayOutboxRetryWait, "gateway.delivery.retry"},
		{model.GatewayOutboxSending, model.GatewayOutboxFailed, "gateway.delivery.failed"},
		{model.GatewayOutboxSending, model.GatewayOutboxDead, "gateway.delivery.dead"},
		{model.GatewayOutboxSending, model.GatewayOutboxUnknown, "gateway.delivery.unknown"},
		{model.GatewayOutboxPending, model.GatewayOutboxCancelled, "gateway.delivery.cancelled"},
		{model.GatewayOutboxUnknown, model.GatewayOutboxSent, "gateway.delivery.reconciled"},
		{model.GatewayOutboxUnknown, model.GatewayOutboxDead, "gateway.delivery.reconciled"},
	}
	for _, test := range tests {
		if got := gatewayOutboxEventType(test.from, test.to); got != test.want {
			t.Errorf("event %s -> %s = %q, want %q", test.from, test.to, got, test.want)
		}
	}
}

func TestGatewayOutboxRepositoryLifecycle(t *testing.T) {
	store, ctx := openOutboxTestStore(t)
	record := testOutboxRecord('a', "dedupe-a")
	created, duplicate, err := store.CreateGatewayOutbox(ctx, record, 10)
	if err != nil {
		t.Fatalf("create outbox: %v", err)
	}
	if duplicate || created.ID != record.ID || created.Status != model.GatewayOutboxPending {
		t.Fatalf("created = %+v, duplicate = %v", created, duplicate)
	}

	// A replay returns the canonical row and never creates a second delivery.
	replay := testOutboxRecord('b', "dedupe-a")
	replay.EventID = testGatewayID("gwe_", 'b')
	stored, duplicate, err := store.CreateGatewayOutbox(ctx, replay, 10)
	if err != nil {
		t.Fatalf("replay outbox: %v", err)
	}
	if !duplicate || stored.ID != record.ID {
		t.Fatalf("replay = %+v, duplicate = %v, want canonical %s", stored, duplicate, record.ID)
	}
	depth, err := store.GatewayOutboxDepth(ctx)
	if err != nil {
		t.Fatalf("depth: %v", err)
	}
	if depth != 1 {
		t.Fatalf("depth = %d, want 1", depth)
	}

	// The state machine rejects an illegal edge even when From is not current.
	if _, err := store.TransitionGatewayOutbox(ctx, record.ID, model.GatewayOutboxTransition{
		From: model.GatewayOutboxPending, To: model.GatewayOutboxSent,
	}, testGatewayTime()); !model.IsCode(err, model.CodeInvalidTransition) {
		t.Fatalf("pending -> sent error = %v, want invalid transition", err)
	}
	if _, err := store.TransitionGatewayOutbox(ctx, record.ID, model.GatewayOutboxTransition{
		From: model.GatewayOutboxSending, To: model.GatewayOutboxSent,
	}, testGatewayTime()); !model.IsCode(err, model.CodeInvalidTransition) {
		t.Fatalf("stale From error = %v, want invalid transition", err)
	}

	claimed, ok, err := store.ClaimGatewayOutbox(ctx, "worker-a", testGatewayTime(), time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if claimed.Status != model.GatewayOutboxSending || claimed.Attempts != 1 ||
		claimed.LeaseOwner != "worker-a" ||
		!claimed.LeaseUntil.Equal(testGatewayTime().Add(time.Minute)) {
		t.Fatalf("claimed = %+v", claimed)
	}
	if err := store.RenewGatewayOutboxLease(ctx, claimed.ID, "worker-a",
		testGatewayTime().Add(30*time.Second), time.Minute); err != nil {
		t.Fatalf("renew: %v", err)
	}

	sentAt := testGatewayTime().Add(time.Minute)
	sent, err := store.TransitionGatewayOutbox(ctx, claimed.ID, model.GatewayOutboxTransition{
		From:       model.GatewayOutboxSending,
		To:         model.GatewayOutboxSent,
		LeaseOwner: "worker-a",
		Receipt:    []byte(`{"message_ids":["42"]}`),
	}, sentAt)
	if err != nil {
		t.Fatalf("sent: %v", err)
	}
	if sent.Status != model.GatewayOutboxSent || !sent.SentAt.Equal(sentAt) ||
		string(sent.Receipt) != `{"message_ids":["42"]}` || sent.LeaseOwner != "" {
		t.Fatalf("sent = %+v", sent)
	}
	// Repeating the same transition is idempotent.
	if repeated, err := store.TransitionGatewayOutbox(ctx, claimed.ID, model.GatewayOutboxTransition{
		From: model.GatewayOutboxSending, To: model.GatewayOutboxSent,
	}, sentAt); err != nil || repeated.Status != model.GatewayOutboxSent {
		t.Fatalf("repeat sent: %+v err=%v", repeated, err)
	}
	// A stale worker cannot renew after the terminal transition.
	if err := store.RenewGatewayOutboxLease(ctx, claimed.ID, "worker-a",
		sentAt, time.Minute); !model.IsCode(err, model.CodeLeaseLost) {
		t.Fatalf("renew after sent error = %v, want lease lost", err)
	}
	depth, err = store.GatewayOutboxDepth(ctx)
	if err != nil || depth != 0 {
		t.Fatalf("depth after sent = %d err=%v, want 0", depth, err)
	}
	counts, err := store.GatewayOutboxCounts(ctx)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	if counts[model.GatewayOutboxSent] != 1 || counts[model.GatewayOutboxPending] != 0 ||
		counts[model.GatewayOutboxDead] != 0 {
		t.Fatalf("counts = %v", counts)
	}
	if _, ok, err := store.ClaimGatewayOutbox(ctx, "worker-a", sentAt, time.Minute); err != nil || ok {
		t.Fatalf("claim empty: ok=%v err=%v", ok, err)
	}

	events, err := store.GatewayEvents(ctx, 100)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	wantTypes := []string{
		"gateway.delivery.pending",
		"gateway.delivery.sending",
		"gateway.delivery.sent",
	}
	if len(events) != len(wantTypes) {
		t.Fatalf("events = %+v, want %v", events, wantTypes)
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Errorf("event %d type = %q, want %q", i, events[i].Type, want)
		}
		if events[i].OutboxID != record.ID {
			t.Errorf("event %d outbox id = %q, want %q", i, events[i].OutboxID, record.ID)
		}
	}
}

func TestGatewayOutboxCapacityAndRetrySchedule(t *testing.T) {
	store, ctx := openOutboxTestStore(t)
	first := testOutboxRecord('a', "first")
	if _, _, err := store.CreateGatewayOutbox(ctx, first, 1); err != nil {
		t.Fatalf("create first: %v", err)
	}
	if _, _, err := store.CreateGatewayOutbox(ctx, testOutboxRecord('b', "second"), 1); !model.IsCode(err, model.CodeQueueFull) {
		t.Fatalf("create over capacity error = %v, want queue full", err)
	}

	claimed, ok, err := store.ClaimGatewayOutbox(ctx, "worker-a", testGatewayTime(), time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	retryAt := testGatewayTime().Add(30 * time.Second)
	waiting, err := store.TransitionGatewayOutbox(ctx, claimed.ID, model.GatewayOutboxTransition{
		From:          model.GatewayOutboxSending,
		To:            model.GatewayOutboxRetryWait,
		LeaseOwner:    "worker-a",
		NextAttemptAt: retryAt,
		ErrorCode:     "retryable",
	}, testGatewayTime().Add(time.Second))
	if err != nil {
		t.Fatalf("retry_wait: %v", err)
	}
	if waiting.Status != model.GatewayOutboxRetryWait ||
		!waiting.NextAttemptAt.Equal(retryAt) || waiting.LeaseOwner != "" {
		t.Fatalf("waiting = %+v", waiting)
	}
	if _, ok, err := store.ClaimGatewayOutbox(ctx, "worker-b",
		testGatewayTime().Add(10*time.Second), time.Minute); err != nil || ok {
		t.Fatalf("claim before due: ok=%v err=%v", ok, err)
	}
	claimedAgain, ok, err := store.ClaimGatewayOutbox(ctx, "worker-b",
		retryAt, time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim at due: ok=%v err=%v", ok, err)
	}
	if claimedAgain.ID != first.ID || claimedAgain.Attempts != 2 ||
		claimedAgain.Status != model.GatewayOutboxSending {
		t.Fatalf("claimedAgain = %+v", claimedAgain)
	}
	// Promotion retry_wait -> pending preserved the last error for operators.
	if claimedAgain.ErrorCode != "retryable" {
		t.Fatalf("error code = %q, want retryable", claimedAgain.ErrorCode)
	}
	if _, err := store.TransitionGatewayOutbox(ctx, claimedAgain.ID, model.GatewayOutboxTransition{
		From:       model.GatewayOutboxSending,
		To:         model.GatewayOutboxSent,
		LeaseOwner: "worker-b",
		Receipt:    []byte(`{}`),
	}, retryAt.Add(time.Second)); err != nil {
		t.Fatalf("finish: %v", err)
	}
	// Terminating the first row frees capacity.
	if _, _, err := store.CreateGatewayOutbox(ctx, testOutboxRecord('b', "second"), 1); err != nil {
		t.Fatalf("create after terminal: %v", err)
	}
}

func TestGatewayOutboxPriorityOrdering(t *testing.T) {
	store, ctx := openOutboxTestStore(t)
	records := []model.GatewayOutbox{
		testOutboxRecord('a', "bulk"),
		testOutboxRecord('b', "message"),
		testOutboxRecord('c', "command"),
		testOutboxRecord('d', "approval"),
	}
	priorities := map[string]int{
		"bulk": 10, "message": 50, "command": 80, "approval": 100,
	}
	for _, record := range records {
		record.Priority = priorities[record.IdempotencyKey]
		if _, _, err := store.CreateGatewayOutbox(ctx, record, 10); err != nil {
			t.Fatalf("create %s: %v", record.IdempotencyKey, err)
		}
	}
	want := []string{"approval", "command", "message", "bulk"}
	for _, key := range want {
		claimed, ok, err := store.ClaimGatewayOutbox(ctx, "worker-a", testGatewayTime(), time.Minute)
		if err != nil || !ok {
			t.Fatalf("claim %s: ok=%v err=%v", key, ok, err)
		}
		if claimed.IdempotencyKey != key {
			t.Fatalf("claimed %q, want %q", claimed.IdempotencyKey, key)
		}
	}
}

func TestGatewayOutboxRecoveryAndReconcile(t *testing.T) {
	store, ctx := openOutboxTestStore(t)
	records := []model.GatewayOutbox{
		testOutboxRecord('a', "orphaned"),
		testOutboxRecord('b', "waiting"),
		testOutboxRecord('c', "retrying"),
	}
	for _, record := range records {
		if _, _, err := store.CreateGatewayOutbox(ctx, record, 10); err != nil {
			t.Fatalf("create %s: %v", record.IdempotencyKey, err)
		}
	}
	orphaned, ok, err := store.ClaimGatewayOutbox(ctx, "dead-worker", testGatewayTime(), time.Minute)
	if err != nil || !ok || orphaned.IdempotencyKey != "orphaned" {
		t.Fatalf("claim orphaned: %+v ok=%v err=%v", orphaned, ok, err)
	}
	waiting, ok, err := store.ClaimGatewayOutbox(ctx, "dead-worker", testGatewayTime(), time.Minute)
	if err != nil || !ok || waiting.IdempotencyKey != "waiting" {
		t.Fatalf("claim waiting: %+v ok=%v err=%v", waiting, ok, err)
	}
	// Return "waiting" to pending so only the orphaned row is in sending.
	if _, err := store.TransitionGatewayOutbox(ctx, waiting.ID, model.GatewayOutboxTransition{
		From: model.GatewayOutboxSending, To: model.GatewayOutboxRetryWait,
		LeaseOwner: "dead-worker", NextAttemptAt: testGatewayTime().Add(24 * time.Hour),
	}, testGatewayTime()); err != nil {
		t.Fatalf("retry waiting: %v", err)
	}

	recovery, err := store.RecoverGatewayOutbox(ctx, testGatewayTime().Add(time.Hour))
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovery.Unknown != 1 {
		t.Fatalf("recovery = %+v, want unknown=1", recovery)
	}
	recovered, err := store.GatewayOutbox(ctx, orphaned.ID)
	if err != nil {
		t.Fatalf("load orphaned: %v", err)
	}
	if recovered.Status != model.GatewayOutboxUnknown || recovered.ErrorCode != "recovery_unknown" {
		t.Fatalf("recovered = %+v", recovered)
	}
	retrying, err := store.GatewayOutbox(ctx, records[2].ID)
	if err != nil {
		t.Fatalf("load retrying: %v", err)
	}
	if retrying.Status != model.GatewayOutboxPending {
		t.Fatalf("recover promoted a future retry: %+v", retrying)
	}

	// Unknown resolves only into a terminal state.
	if _, err := store.TransitionGatewayOutbox(ctx, orphaned.ID, model.GatewayOutboxTransition{
		From: model.GatewayOutboxUnknown, To: model.GatewayOutboxPending,
	}, testGatewayTime()); !model.IsCode(err, model.CodeInvalidTransition) {
		t.Fatalf("unknown -> pending error = %v, want invalid transition", err)
	}
	resolved, err := store.TransitionGatewayOutbox(ctx, orphaned.ID, model.GatewayOutboxTransition{
		From:    model.GatewayOutboxUnknown,
		To:      model.GatewayOutboxSent,
		Receipt: []byte(`{"message_ids":["7"]}`),
	}, testGatewayTime().Add(2*time.Hour))
	if err != nil {
		t.Fatalf("resolve unknown: %v", err)
	}
	if resolved.Status != model.GatewayOutboxSent || resolved.SentAt.IsZero() {
		t.Fatalf("resolved = %+v", resolved)
	}

	// Expired live leases from a hung worker become unknown too.
	claimed, ok, err := store.ClaimGatewayOutbox(ctx, "hung-worker",
		testGatewayTime().Add(2*time.Hour), time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim hung: ok=%v err=%v", ok, err)
	}
	expired, err := store.ExpireGatewayOutboxLeases(ctx, testGatewayTime().Add(2*time.Hour+2*time.Minute))
	if err != nil || expired != 1 {
		t.Fatalf("expire leases = %d err=%v, want 1", expired, err)
	}
	hung, err := store.GatewayOutbox(ctx, claimed.ID)
	if err != nil {
		t.Fatalf("load hung: %v", err)
	}
	if hung.Status != model.GatewayOutboxUnknown || hung.ErrorCode != "lease_expired" {
		t.Fatalf("hung = %+v", hung)
	}
}

func TestGatewayOutboxValidationRejectsUnsafeRecords(t *testing.T) {
	base := testOutboxRecord('a', "validation")
	tests := []struct {
		name   string
		mutate func(*model.GatewayOutbox)
	}{
		{"bad id", func(o *model.GatewayOutbox) { o.ID = "gwo_short" }},
		{"bad event", func(o *model.GatewayOutbox) { o.EventID = "event-1" }},
		{"empty key", func(o *model.GatewayOutbox) { o.IdempotencyKey = "" }},
		{"bad channel", func(o *model.GatewayOutbox) { o.Channel = "Telegram!" }},
		{"empty peer", func(o *model.GatewayOutbox) { o.PeerID = "" }},
		{"bad binding", func(o *model.GatewayOutbox) { o.BindingID = "binding-1" }},
		{"empty session", func(o *model.GatewayOutbox) { o.SessionKey = "" }},
		{"empty payload", func(o *model.GatewayOutbox) { o.Payload = nil }},
		{"invalid payload", func(o *model.GatewayOutbox) { o.Payload = []byte("{") }},
		{"bad status", func(o *model.GatewayOutbox) { o.Status = "done" }},
		{"bad owner", func(o *model.GatewayOutbox) { o.LeaseOwner = "bad\nworker" }},
		{"negative attempts", func(o *model.GatewayOutbox) { o.Attempts = -1 }},
		{"zero max attempts", func(o *model.GatewayOutbox) { o.MaxAttempts = 0 }},
		{"invalid receipt", func(o *model.GatewayOutbox) { o.Receipt = []byte("{") }},
		{"control summary", func(o *model.GatewayOutbox) { o.ErrorSummary = "line\nbreak" }},
		{"non-utc created", func(o *model.GatewayOutbox) {
			o.CreatedAt = time.Now().In(time.FixedZone("offset", 3600))
		}},
		{"non-utc sent", func(o *model.GatewayOutbox) {
			o.SentAt = time.Now().In(time.FixedZone("offset", 3600))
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
		t.Fatalf("base record is invalid: %v", err)
	}
}

// TestGatewayOutboxCrashDurability re-executes the test binary as a writer,
// kills it with SIGKILL, and verifies that committed outbox rows survived and
// that startup recovery classified an in-flight send as unknown.
func TestGatewayOutboxCrashDurability(t *testing.T) {
	if os.Getenv("SHELTON_OUTBOX_CRASH_HELPER") == "1" {
		runGatewayOutboxCrashHelper()
		return
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	readyPath := filepath.Join(dir, "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestGatewayOutboxCrashDurability$")
	cmd.Env = append(os.Environ(),
		"SHELTON_OUTBOX_CRASH_HELPER=1",
		"SHELTON_OUTBOX_CRASH_DB="+dbPath,
		"SHELTON_OUTBOX_CRASH_READY="+readyPath,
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
	recovery, err := store.RecoverGatewayOutbox(ctx, testGatewayTime().Add(time.Hour))
	if err != nil {
		t.Fatalf("recover after kill: %v", err)
	}
	if recovery.Unknown != 1 {
		t.Fatalf("recovery = %+v, want unknown=1", recovery)
	}
	want := map[string]string{
		"crash-pending": model.GatewayOutboxPending,
		"crash-sending": model.GatewayOutboxUnknown,
		"crash-retry":   model.GatewayOutboxRetryWait,
		"crash-sent":    model.GatewayOutboxSent,
	}
	for key, status := range want {
		item, err := store.GatewayOutboxByIdempotencyKey(ctx, key)
		if err != nil {
			t.Fatalf("lost outbox row %q after kill -9: %v", key, err)
		}
		if item.Status != status {
			t.Errorf("%s status = %q, want %q", key, item.Status, status)
		}
	}
	// Pending rows are dispatchable again after restart; unknown rows need an
	// explicit reconciliation instead of an automatic resend.
	claimed, ok, err := store.ClaimGatewayOutbox(ctx, "restarted-worker",
		testGatewayTime().Add(time.Hour), time.Minute)
	if err != nil || !ok || claimed.IdempotencyKey != "crash-pending" {
		t.Fatalf("claim after restart = %+v ok=%v err=%v", claimed, ok, err)
	}
	sending, err := store.GatewayOutboxByIdempotencyKey(ctx, "crash-sending")
	if err != nil {
		t.Fatalf("load sending: %v", err)
	}
	resolved, err := store.TransitionGatewayOutbox(ctx, sending.ID, model.GatewayOutboxTransition{
		From:         model.GatewayOutboxUnknown,
		To:           model.GatewayOutboxFailed,
		ErrorCode:    "reconciled",
		ErrorSummary: "confirmed not delivered after restart",
	}, testGatewayTime().Add(time.Hour))
	if err != nil {
		t.Fatalf("reconcile unknown: %v", err)
	}
	if resolved.Status != model.GatewayOutboxFailed {
		t.Fatalf("resolved = %+v", resolved)
	}
}

func runGatewayOutboxCrashHelper() {
	ctx := context.Background()
	dbPath := os.Getenv("SHELTON_OUTBOX_CRASH_DB")
	readyPath := os.Getenv("SHELTON_OUTBOX_CRASH_READY")
	store, err := Open(ctx, dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper open:", err)
		os.Exit(1)
	}
	records := []struct {
		fill byte
		key  string
	}{
		{'a', "crash-sending"},
		{'b', "crash-retry"},
		{'c', "crash-sent"},
		{'d', "crash-pending"},
	}
	now := testGatewayTime()
	items := make([]model.GatewayOutbox, 0, len(records))
	for _, record := range records {
		item := testOutboxRecord(record.fill, record.key)
		if _, _, err := store.CreateGatewayOutbox(ctx, item, 10); err != nil {
			fmt.Fprintln(os.Stderr, "helper create:", err)
			os.Exit(1)
		}
		items = append(items, item)
	}
	// Claims follow created_at then id, which matches the creation order here.
	for index := 0; index < 3; index++ {
		claimed, ok, err := store.ClaimGatewayOutbox(ctx, "crash-worker", now, time.Minute)
		if err != nil || !ok {
			fmt.Fprintln(os.Stderr, "helper claim:", err)
			os.Exit(1)
		}
		items[index] = claimed
	}
	// items[0] remains sending with its lease. items[1] waits on a future
	// retry. items[2] completed before the crash. items[3] stays pending.
	if _, err := store.TransitionGatewayOutbox(ctx, items[1].ID, model.GatewayOutboxTransition{
		From: model.GatewayOutboxSending, To: model.GatewayOutboxRetryWait,
		LeaseOwner: "crash-worker", NextAttemptAt: now.Add(24 * time.Hour),
	}, now); err != nil {
		fmt.Fprintln(os.Stderr, "helper retry:", err)
		os.Exit(1)
	}
	if _, err := store.TransitionGatewayOutbox(ctx, items[2].ID, model.GatewayOutboxTransition{
		From: model.GatewayOutboxSending, To: model.GatewayOutboxSent,
		LeaseOwner: "crash-worker", Receipt: []byte(`{"message_ids":["9"]}`),
	}, now); err != nil {
		fmt.Fprintln(os.Stderr, "helper sent:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(readyPath, []byte("ready"), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "helper ready:", err)
		os.Exit(1)
	}
	// Wait to be killed; the parent asserts that committed rows survive.
	time.Sleep(time.Hour)
}
