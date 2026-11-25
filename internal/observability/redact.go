package observability

import (
	"regexp"
	"strings"
)

// Redacted replaces sensitive values in logs and tool output.
const Redacted = "[REDACTED]"

var (
	privateKeyRE = regexp.MustCompile(
		`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`,
	)
	authHeaderRE = regexp.MustCompile(
		`(?i)(\bauthorization\b\s*["']?\s*[:=]\s*)((?:"[^"]*"|'[^']*'|(?:bearer|basic|token|digest|negotiate|ntlm|apikey|bot)\s+[^\s,;}]+|[^\s,;}]+))`,
	)
	bearerRE = regexp.MustCompile(
		`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{6,}`,
	)
	// The key may have an environment-variable prefix such as OPENROUTER_ or
	// TELEGRAM_BOT_. Values may be quoted (including spaces) or unquoted.
	secretKVRE = regexp.MustCompile(
		`(?i)((?:[A-Za-z0-9]+[_-])*(?:api[_-]?key|access[_-]?token|refresh[_-]?token|bot[_-]?token|token|secret|password|passwd|private[_-]?key)\b\s*["']?\s*[:=]\s*)((?:"[^"]*"|'[^']*'|[^\s,;}]+))`,
	)
	knownKeyRE = regexp.MustCompile(
		`\b(?:sk-ant-[A-Za-z0-9_-]{16,}|sk-[A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{30,})\b`,
	)
	telegramTokenRE = regexp.MustCompile(
		`\b\d{6,12}:[A-Za-z0-9_-]{30,}\b`,
	)
	urlCredentialsRE = regexp.MustCompile(
		`(?i)(https?://[^/\s:@]+:)([^@\s/]+)(@)`,
	)
	secretKeyRE = regexp.MustCompile(
		`(?i)(?:^|[._-])(?:api[_-]?key|access[_-]?token|refresh[_-]?token|bot[_-]?token|token|secret|password|passwd|private[_-]?key|authorization)$`,
	)
)

// isSecretKey reports whether a structured log field name denotes a secret.
func isSecretKey(key string) bool {
	return secretKeyRE.MatchString(key)
}

// RedactString removes common secret patterns from a string. It is a
// best-effort defense, not a substitute for never logging secrets.
func RedactString(value string) string {
	if value == "" {
		return value
	}

	value = privateKeyRE.ReplaceAllString(value, "[REDACTED PRIVATE KEY]")
	value = replaceWithRedactedValue(value, authHeaderRE)
	value = bearerRE.ReplaceAllString(value, "${1}"+Redacted)
	value = replaceWithRedactedValue(value, secretKVRE)
	value = knownKeyRE.ReplaceAllString(value, Redacted)
	value = telegramTokenRE.ReplaceAllString(value, Redacted)
	value = urlCredentialsRE.ReplaceAllString(value, "${1}"+Redacted+"${3}")
	return value
}

func replaceWithRedactedValue(value string, re *regexp.Regexp) string {
	return re.ReplaceAllStringFunc(value, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		return sub[1] + preserveQuotes(sub[2])
	})
}

func preserveQuotes(value string) string {
	if len(value) >= 2 {
		switch {
		case value[0] == '"' && value[len(value)-1] == '"':
			return `"` + Redacted + `"`
		case value[0] == '\'' && value[len(value)-1] == '\'':
			return `'` + Redacted + `'`
		}
	}
	return Redacted
}

// RedactError returns a redacted error string without wrapping or exposing the
// original error value.
func RedactError(err error) string {
	if err == nil {
		return ""
	}
	return RedactString(err.Error())
}

// TrimForLog bounds a value before logging. It deliberately does not inspect
// secret patterns; the handler redacts after truncation.
func TrimForLog(value string, max int) string {
	if max <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return strings.TrimSpace(string(runes[:max])) + "…(truncated)"
}
