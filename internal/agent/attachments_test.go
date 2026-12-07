package agent_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"

	"shelton/internal/agent"
	"shelton/internal/attachment"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/provider/fake"
	"shelton/internal/store/sqlite"
)

type testAttachmentResolver struct {
	store *attachment.Store
}

func (r testAttachmentResolver) ResolveAttachment(ctx context.Context, ref string) (agent.ResolvedAttachment, error) {
	resolved, err := r.store.Resolve(ctx, ref)
	if err != nil {
		return agent.ResolvedAttachment{}, err
	}
	return agent.ResolvedAttachment{
		Ref: resolved.Ref, Name: resolved.Name, MIMEType: resolved.MIMEType,
		Type: resolved.Kind, Data: resolved.Data,
	}, nil
}

func testImage(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{G: 255, A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buffer.Bytes()
}

func newVisionRunner(t *testing.T, store *sqlite.Store, vision bool, p provider.Provider,
	resolver agent.AttachmentResolver,
) *agent.Runner {
	t.Helper()
	info := testModelInfo()
	info.SupportsVision = vision
	runner, err := agent.NewRunner(store, provider.Target{
		Provider: p, ProviderName: "test", Model: testModelID, Info: info,
	}, agent.Options{Logger: discardLogger(), Attachments: resolver})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	return runner
}

func TestRunnerVisionAttachmentAndNonVisionRejection(t *testing.T) {
	store := newTestStore(t)
	attachmentStore, err := attachment.NewStore(t.TempDir(), attachment.Limits{
		MaxImageBytes: 1 << 20, MaxFileBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("attachment store: %v", err)
	}
	part, err := attachmentStore.ImportBytes(context.Background(), testImage(t), "shot.png", "image/png", "cli")
	if err != nil {
		t.Fatalf("import image: %v", err)
	}
	resolver := testAttachmentResolver{store: attachmentStore}
	fakeProvider := fake.New("fake", provider.Response{Message: model.AssistantMessage("seen")})
	runner := newVisionRunner(t, store, true, fakeProvider, resolver)
	if _, err := runner.RunTurn(context.Background(), agent.TurnInput{
		SessionID: testSessionID, Text: "what is this?", Attachments: []model.ContentPart{part},
	}); err != nil {
		t.Fatalf("vision RunTurn: %v", err)
	}
	requests := fakeProvider.Requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	user := requests[0].Messages[len(requests[0].Messages)-1]
	if user.Role != model.RoleUser || len(user.Content) < 2 || user.Content[1].Type != model.ContentImage ||
		user.Content[1].Data == "" || user.Content[1].Ref != "" {
		t.Fatalf("provider user content = %+v", user.Content)
	}

	blank := fake.New("fake")
	noVision := newVisionRunner(t, store, false, blank, resolver)
	if _, err := noVision.RunTurn(context.Background(), agent.TurnInput{
		SessionID: testSessionID, Text: "what is this?", Attachments: []model.ContentPart{part},
	}); err == nil {
		t.Fatal("non-vision image turn succeeded, want rejection")
	}
	if blank.Calls() != 0 {
		t.Fatalf("non-vision provider calls = %d, want 0", blank.Calls())
	}
}

func TestRunnerNonVisionHistoryUsesPlaceholder(t *testing.T) {
	store := newTestStore(t)
	attachmentStore, err := attachment.NewStore(t.TempDir(), attachment.Limits{MaxImageBytes: 1 << 20})
	if err != nil {
		t.Fatalf("attachment store: %v", err)
	}
	part, err := attachmentStore.ImportBytes(context.Background(), testImage(t), "shot.png", "image/png", "cli")
	if err != nil {
		t.Fatalf("import image: %v", err)
	}
	resolver := testAttachmentResolver{store: attachmentStore}
	vision := newVisionRunner(t, store, true,
		fake.New("fake", provider.Response{Message: model.AssistantMessage("seen")}), resolver)
	if _, err := vision.RunTurn(context.Background(), agent.TurnInput{
		SessionID: testSessionID, Text: "remember this image", Attachments: []model.ContentPart{part},
	}); err != nil {
		t.Fatalf("vision turn: %v", err)
	}
	blank := fake.New("fake", provider.Response{Message: model.AssistantMessage("text only")})
	noVision := newVisionRunner(t, store, false, blank, resolver)
	if _, err := noVision.RunTurn(context.Background(), agent.TurnInput{
		SessionID: testSessionID, Text: "continue",
	}); err != nil {
		t.Fatalf("non-vision history turn: %v", err)
	}
	requests := blank.Requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	for _, message := range requests[0].Messages {
		for _, content := range message.Content {
			if content.Type == model.ContentImage {
				t.Fatalf("history sent an image to a non-vision model: %+v", content)
			}
		}
	}
}
