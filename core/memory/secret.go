package memory

import (
	"regexp"
	"strings"
)

// Shapes of secret values. Memory holds references (sec:NAME, env:NAME,
// "the key is in the team vault"), never values; anything matching is
// refused with content_secret. The server adds the values it actually holds
// (the provider key) on top of these.
var secretShapes = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bsk-(?:ant-|proj-|or-)?[A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{40,}`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
	regexp.MustCompile(`://[^/\s:@]+:[^/\s@]{6,}@`), // credentials in a URL
}

// assignment is "password = value" and the like; the value is checked
// separately so references and placeholders pass. The name may end an
// environment-style name (DB_PASSWORD, GITHUB_TOKEN, AWS_SECRET_ACCESS_KEY):
// "_" is a word character, so a plain \b would not match there.
var assignment = regexp.MustCompile(`(?i)(?:\b|_)(?:api[_-]?key|secret|token|passw(?:or)?d|pwd|private[_-]?key|access[_-]?key)\b["']?\s*[:=]\s*["']?([^\s"'<>,;]+)`)

// LooksSecret reports whether s appears to contain a secret value.
func LooksSecret(s string) bool {
	for _, re := range secretShapes {
		if re.MatchString(s) {
			return true
		}
	}
	for _, m := range assignment.FindAllStringSubmatch(s, -1) {
		if valueLike(m[1]) {
			return true
		}
	}
	return false
}

// valueLike: long, mixed letters and digits, and not a reference.
func valueLike(v string) bool {
	lv := strings.ToLower(v)
	for _, p := range []string{"sec:", "env:", "keychain:", "$", "{{", "${", "<", "%"} {
		if strings.HasPrefix(lv, p) {
			return false
		}
	}
	if len(v) < 16 {
		return false
	}
	letter, digit := false, false
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			letter = true
		}
	}
	return letter && digit
}
