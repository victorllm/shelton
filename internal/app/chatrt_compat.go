package app

import (
	"io"

	"shelton/internal/agent"
	"shelton/internal/app/chatrt"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	skillstore "shelton/internal/skill"
)

type streamRenderer struct{ inner *chatrt.Renderer }

func newStreamRenderer(out, errOut io.Writer) *streamRenderer {
	return &streamRenderer{inner: chatrt.NewRenderer(out, errOut)}
}
func (r *streamRenderer) handle(event model.Event) { r.inner.Handle(event) }
func (r *streamRenderer) finish()                  { r.inner.Finish() }
func (r *streamRenderer) reset()                   { r.inner.Reset() }
func (r *streamRenderer) activeTools() []string    { return r.inner.ActiveTools() }
func (r *streamRenderer) wroteText() bool          { return r.inner.WroteText() }

func toolLabel(event model.Event) string        { return chatrt.ToolLabel(event) }
func eventErrorMessage(err *model.Error) string { return chatrt.EventErrorMessage(err) }

func skillsListText(manager *skillstore.Manager) (string, error) {
	return chatrt.SkillsListText(manager)
}
func memorySummaryText(manager *memorystore.Manager) (string, []error, error) {
	return chatrt.MemorySummaryText(manager)
}
func compactSummaryText(result agent.CompactResult) (string, string) {
	return chatrt.CompactSummaryText(result)
}
func summarizeForStatus(value string, limit int) string {
	return chatrt.SummarizeForStatus(value, limit)
}

func onOff(value bool) string { return chatrt.OnOff(value) }
func writeHelp(w io.Writer)   { chatrt.WriteHelp(w) }
