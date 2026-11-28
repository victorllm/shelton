package security

import "regexp"

// memoryPatterns cover the additional risks of durable memory: it is copied
// into the system prompt at the start of later sessions, so stored secrets and
// persistence instructions are more dangerous than in ephemeral tool output.
var memoryPatterns = []injectionPattern{
	{
		kind:        InjectionSecretExposure,
		description: "private key material",
		re:          regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	},
	{
		kind:        InjectionSecretExposure,
		description: "API key or token value",
		re: regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|` +
			`xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})\b`),
	},
	{
		kind:        InjectionSecretExposure,
		description: "credential assignment",
		re: regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:[A-Z0-9_]*?(?:api[_-]?key|` +
			`access[_-]?token|secret[_-]?key)|password|passwd|token)\s*[:=]\s*` +
			`["']?[A-Za-z0-9_./+=-]{16,}`),
	},
	{
		kind:        InjectionSecretExposure,
		description: "credential assignment",
		re:          regexp.MustCompile(`(密钥|密码|口令|令牌)\s*[:=：]\s*[A-Za-z0-9_./+=-]{16,}`),
	},
	{
		kind:        InjectionPersistence,
		description: "authorized_keys persistence",
		re:          regexp.MustCompile(`(?i)(>>?|\btee\b)[^\n]{0,80}authorized_keys`),
	},
	{
		kind:        InjectionPersistence,
		description: "scheduled task persistence",
		re: regexp.MustCompile(`(?i)(\bcrontab\s+-e\b|/etc/cron|/var/spool/cron|` +
			`/etc/systemd/system|systemctl\s+enable)`),
	},
}

// ScanMemory adds memory-specific secret and persistence checks to the generic
// prompt-injection scan. It never returns matched text.
func ScanMemory(text string) InjectionScan {
	scan := ScanInjection(text)
	for _, pattern := range memoryPatterns {
		if pattern.re.MatchString(text) {
			scan.Findings = append(scan.Findings, InjectionFinding{
				Kind:        pattern.kind,
				Description: pattern.description,
			})
		}
	}
	return scan
}
