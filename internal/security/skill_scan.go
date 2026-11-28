package security

// ScanSkill adds secret checks to the generic prompt-injection scan for skill
// files. Skill content is untrusted and is loaded into tool results or user
// messages, so credentials must not be persisted in it. Persistence commands are
// not rejected here because system-administration skills may legitimately
// discuss them. It never returns matched text.
func ScanSkill(text string) InjectionScan {
	return scanWithPatterns(text, secretPatterns)
}
