package app

import "shelton/internal/app/sessiontitles"

type titleGeneratorOptions = sessiontitles.Options
type titleGenerator = sessiontitles.Generator

func newTitleGenerator(opts titleGeneratorOptions) *titleGenerator {
	return sessiontitles.New(opts)
}
func cleanConversationTitle(raw string) string {
	return sessiontitles.CleanConversationTitle(raw)
}
func deterministicConversationTitle(userText string) string {
	return sessiontitles.DeterministicConversationTitle(userText)
}
