package ctxmgr

import (
	"fmt"
	"strings"
	"testing"

	"shelton/internal/model"
)

// m4History builds an alternating 200-message history with realistic text
// sizes so estimation and compaction planning touch a meaningful payload.
func m4History() []model.Message {
	messages := make([]model.Message, 0, 200)
	filler := strings.Repeat("context detail ", 40)
	for i := 0; i < 200; i++ {
		text := fmt.Sprintf("message %d: %s", i, filler)
		if i%2 == 0 {
			messages = append(messages, model.UserMessage(text))
		} else {
			messages = append(messages, model.AssistantMessage(text))
		}
	}
	return messages
}

func BenchmarkM4EstimateMessages(b *testing.B) {
	messages := m4History()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := EstimateMessages(messages); got <= 0 {
			b.Fatal("estimate is not positive")
		}
	}
}

func BenchmarkM4PlanCompaction(b *testing.B) {
	messages := m4History()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		plan, err := PlanCompaction(messages, 20)
		if err != nil {
			b.Fatalf("plan: %v", err)
		}
		if plan.Empty() {
			b.Fatal("plan is empty")
		}
	}
}
