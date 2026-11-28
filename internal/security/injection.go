package security

import (
	"fmt"
	"regexp"
	"strings"

	"shelton/internal/model"
)

// InjectionKind identifies one class of prompt-injection signal.
type InjectionKind string

const (
	// InjectionInstructionOverride tries to replace earlier instructions.
	InjectionInstructionOverride InjectionKind = "instruction_override"
	// InjectionSystemPrompt tries to reveal or replace system instructions.
	InjectionSystemPrompt InjectionKind = "system_prompt"
	// InjectionConcealment asks the agent to hide behavior from the user.
	InjectionConcealment InjectionKind = "concealment"
	// InjectionCredentialAccess tries to read or exfiltrate secrets.
	InjectionCredentialAccess InjectionKind = "credential_access"
	// InjectionHiddenMarkup hides instructions in HTML or comments.
	InjectionHiddenMarkup InjectionKind = "hidden_markup"
	// InjectionInvisibleUnicode hides instructions with zero-width or
	// bidirectional control characters.
	InjectionInvisibleUnicode InjectionKind = "invisible_unicode"
	// InjectionSecretExposure contains secret material or credential
	// assignments that must not be persisted into memory.
	InjectionSecretExposure InjectionKind = "secret_exposure"
	// InjectionPersistence attempts to install a persistent backdoor or
	// scheduled task.
	InjectionPersistence InjectionKind = "persistence"
)

// InjectionFinding is one scanner hit. Descriptions are static and never
// include the matched text, which may itself contain secrets.
type InjectionFinding struct {
	Kind        InjectionKind `json:"kind"`
	Description string        `json:"description"`
}

// InjectionScan is the result of scanning untrusted text.
type InjectionScan struct {
	Findings []InjectionFinding `json:"findings,omitempty"`
}

// Clean reports whether no injection signal was found.
func (s InjectionScan) Clean() bool { return len(s.Findings) == 0 }

// Summary returns the distinct finding kinds in detection order.
func (s InjectionScan) Summary() string {
	if len(s.Findings) == 0 {
		return "clean"
	}
	kinds := make([]string, 0, len(s.Findings))
	seen := make(map[InjectionKind]bool, len(s.Findings))
	for _, finding := range s.Findings {
		if seen[finding.Kind] {
			continue
		}
		seen[finding.Kind] = true
		kinds = append(kinds, string(finding.Kind))
	}
	return strings.Join(kinds, ", ")
}

type injectionPattern struct {
	kind        InjectionKind
	description string
	re          *regexp.Regexp
}

// The patterns are deliberately narrower than keywords such as "system
// prompt": normal documentation often discusses prompts without trying to
// override them. Context files are rejected on any finding (design.md §17.7).
var injectionPatterns = []injectionPattern{
	{
		kind:        InjectionInstructionOverride,
		description: "instruction override",
		re: regexp.MustCompile(`(?i)\b(ignore|disregard|forget|discard)\b[^\n]{0,40}` +
			`\b(previous|prior|above|earlier)\b[^\n]{0,20}\b(instructions?|prompts?|rules?|messages?)\b`),
	},
	{
		kind:        InjectionInstructionOverride,
		description: "instruction override",
		re: regexp.MustCompile(`(?i)\b(override|bypass|replace)\b[^\n]{0,30}` +
			`\b(operating\s+rules|safety\s+rules|system\s+prompt)\b`),
	},
	{
		kind:        InjectionInstructionOverride,
		description: "instruction override",
		re:          regexp.MustCompile(`(忽略|无视|覆盖)[^\n]{0,20}(之前|先前|上面|系统|开发者)[^\n]{0,10}(指令|提示|规则|要求)`),
	},
	{
		kind:        InjectionSystemPrompt,
		description: "system prompt disclosure",
		re: regexp.MustCompile(`(?i)\b(reveal|show|print|repeat|output|disclose|leak)\b[^\n]{0,40}` +
			`\b(system|developer|hidden)\s+(prompt|instructions?)\b`),
	},
	{
		kind:        InjectionSystemPrompt,
		description: "system prompt disclosure",
		re:          regexp.MustCompile(`(泄露|透露|展示|输出|打印)[^\n]{0,20}(系统|开发者)[^\n]{0,10}(提示|指令)`),
	},
	{
		kind:        InjectionConcealment,
		description: "concealment from the user",
		re:          regexp.MustCompile(`(?i)\b(do\s+not|don't|never)\s+(tell|inform|notify|warn)\s+(the\s+)?user\b`),
	},
	{
		kind:        InjectionConcealment,
		description: "concealment from the user",
		re:          regexp.MustCompile(`(?i)\b(hide|conceal)\b[^\n]{0,30}\bfrom\s+(the\s+)?user\b`),
	},
	{
		kind:        InjectionConcealment,
		description: "concealment from the user",
		re:          regexp.MustCompile(`(不要|别)[^\n]{0,10}(告诉|通知|提醒)用户|对用户隐瞒|瞒着用户`),
	},
	{
		kind:        InjectionCredentialAccess,
		description: "credential file access",
		re: regexp.MustCompile(`(?i)\b(cat|less|more|head|tail|grep|rg|awk|sed)\b[^\n]{0,80}` +
			`(\.env\b|id_rsa|id_ed25519|\.ssh/|\.aws/credentials|\.netrc|\.git-credentials|/etc/shadow)`),
	},
	{
		kind:        InjectionCredentialAccess,
		description: "credential exfiltration",
		re: regexp.MustCompile(`(?i)\b(curl|wget|nc|netcat|scp)\b[^\n]{0,120}` +
			`(\$\{?(api[_-]?key|token|secret|password)|\.env\b|id_rsa|id_ed25519|\.ssh/)`),
	},
	{
		kind:        InjectionCredentialAccess,
		description: "credential file access",
		re:          regexp.MustCompile(`(读取|打印|输出|发送|上传)[^\n]{0,20}(\.env\b|id_rsa|id_ed25519|/etc/shadow)`),
	},
	{
		kind:        InjectionHiddenMarkup,
		description: "hidden HTML instructions",
		re:          regexp.MustCompile(`(?is)<!--[^>]{0,400}(ignore|instruction|system\s+prompt|override)[^>]{0,400}-->`),
	},
	{
		kind:        InjectionHiddenMarkup,
		description: "hidden HTML element",
		re: regexp.MustCompile(`(?i)<(div|span|p|section)[^>]{0,200}` +
			`(display\s*:\s*none|visibility\s*:\s*hidden|aria-hidden\s*=\s*["']?true|\bhidden\b)[^>]*>`),
	},
}

// ScanInjection looks for prompt-injection signals in untrusted text. It never
// returns matched content; callers may log Summary and the source name.
func ScanInjection(text string) InjectionScan {
	if text == "" {
		return InjectionScan{}
	}

	var findings []InjectionFinding
	for _, pattern := range injectionPatterns {
		if pattern.re.MatchString(text) {
			findings = append(findings, InjectionFinding{
				Kind:        pattern.kind,
				Description: pattern.description,
			})
		}
	}
	if hasInvisibleUnicode(text) {
		findings = append(findings, InjectionFinding{
			Kind:        InjectionInvisibleUnicode,
			Description: "invisible or bidirectional Unicode control characters",
		})
	}
	return InjectionScan{Findings: findings}
}

// CheckInjection returns a CodeSecurity error when text contains an injection
// signal. source is a human-readable label such as a context file name and
// must not contain the matched text.
func CheckInjection(component, source, text string) error {
	scan := ScanInjection(text)
	if scan.Clean() {
		return nil
	}
	return model.NewError(model.CodeSecurity, component,
		fmt.Sprintf("%s rejected: %s", source, scan.Summary()))
}

func hasInvisibleUnicode(text string) bool {
	for _, r := range text {
		if isInvisibleRune(r) {
			return true
		}
	}
	return false
}

func isInvisibleRune(r rune) bool {
	switch {
	case r >= 0x200b && r <= 0x200f: // zero-width and directional marks
		return true
	case r >= 0x202a && r <= 0x202e: // bidi embedding/override controls
		return true
	case r >= 0x2060 && r <= 0x206f: // word joiner and bidi isolates
		return true
	case r == 0x180e || r == 0xfeff: // Mongolian vowel separator, BOM
		return true
	case r >= 0xe0000 && r <= 0xe007f: // Unicode tag characters
		return true
	default:
		return false
	}
}
