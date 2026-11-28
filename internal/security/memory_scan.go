package security

import "regexp"

// secretPatterns detect credential material that must not be persisted into
// durable files. They are shared by memory and skills.
var secretPatterns = []injectionPattern{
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
}

// persistencePatterns detect instructions that install durable access or
// scheduled execution. They are memory-specific because a skill about cron or
// system administration may discuss these commands legitimately.
var persistencePatterns = []injectionPattern{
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

// ScanMemory adds secret and persistence checks to the generic prompt-injection
// scan. Memory is copied into later system prompts, so it is stricter than
// ordinary skill content. It never returns matched text.
func ScanMemory(text string) InjectionScan {
	return scanWithPatterns(text, secretPatterns, persistencePatterns)
}

func scanWithPatterns(text string, groups ...[]injectionPattern) InjectionScan {
	scan := ScanInjection(text)
	for _, group := range groups {
		for _, pattern := range group {
			if pattern.re.MatchString(text) {
				scan.Findings = append(scan.Findings, InjectionFinding{
					Kind:        pattern.kind,
					Description: pattern.description,
				})
			}
		}
	}
	return scan
}
