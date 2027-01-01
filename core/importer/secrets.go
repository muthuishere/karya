package importer

// What looks like a literal credential. It errs towards yes: a server or a
// file left out can be added by hand, a copied key cannot be taken back. No
// function here returns the value it matched.

import (
	"net/url"
	"regexp"
	"strings"
)

// knownKeys are the shapes providers give their keys.
var knownKeys = regexp.MustCompile(strings.Join([]string{
	`\bsk-[A-Za-z0-9_-]{16,}`,
	`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`,
	`\bgithub_pat_[A-Za-z0-9_]{20,}`,
	`\bglpat-[A-Za-z0-9_-]{16,}`,
	`\bxox[abprs]-[A-Za-z0-9-]{10,}`,
	`\bAKIA[0-9A-Z]{16}\b`,
	`\bAIza[0-9A-Za-z_-]{30,}`,
	`\bhf_[A-Za-z0-9]{20,}`,
	`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]+`,
	`-----BEGIN [A-Z ]*PRIVATE KEY-----`,
}, "|"))

var (
	secretName = regexp.MustCompile(`(?i)(key|token|secret|passw|passwd|pwd|auth|credential|cookie|bearer|session|dsn)`)
	pathName   = regexp.MustCompile(`(?i)(file|path|dir|home|credentials|socket|sock)`)
	// a whole reference: ${NAME}, $NAME, {env:NAME}, with an optional scheme word
	reference = regexp.MustCompile(`^(?:(?i:bearer|basic|token)\s+)?(?:\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Za-z_][A-Za-z0-9_]*|\{env:[A-Za-z_][A-Za-z0-9_]*\})$`)
	envName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	opaque    = regexp.MustCompile(`^[A-Za-z0-9+_=-]{20,}$`)
)

// looksRandom: a long unbroken run with both letters and digits.
func looksRandom(v string) bool {
	return opaque.MatchString(v) && strings.ContainsAny(v, "0123456789") &&
		strings.IndexFunc(v, func(r rune) bool { return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' }) >= 0
}

// secretValue reports whether v, stored under name, is a literal secret.
func secretValue(name, v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || reference.MatchString(v) {
		return false
	}
	if knownKeys.MatchString(v) || secretURL(v) {
		return true
	}
	if secretName.MatchString(name) {
		isPath := pathName.MatchString(name) && (strings.HasPrefix(v, "/") || strings.HasPrefix(v, "~"))
		switch strings.ToLower(v) {
		case "true", "false", "0", "1", "none", "oauth":
			return false
		}
		return !isPath
	}
	if _, rest, ok := strings.Cut(v, " "); ok {
		lead := strings.ToLower(strings.Fields(v)[0])
		if (lead == "bearer" || lead == "basic") && !reference.MatchString(strings.TrimSpace(rest)) {
			return true
		}
	}
	return looksRandom(v)
}

// secretURL: a password, or a key in the query or the path.
func secretURL(v string) bool {
	if !strings.Contains(v, "://") {
		return false
	}
	u, err := url.Parse(v)
	if err != nil {
		return true // cannot tell what is in it
	}
	if u.User != nil {
		if p, ok := u.User.Password(); ok && !reference.MatchString(p) {
			return true
		}
		if looksRandom(u.User.Username()) {
			return true
		}
	}
	for k, vs := range u.Query() {
		for _, x := range vs {
			if x != "" && !reference.MatchString(x) && (secretName.MatchString(k) || looksRandom(x)) {
				return true
			}
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if looksRandom(seg) {
			return true
		}
	}
	return false
}

// secretArgs says which argument holds a literal secret (1-based), 0 = none.
func secretArgs(argv []string) int {
	named := "" // the flag before, when it names a secret
	for i, a := range argv {
		name, value, hasValue := strings.Cut(a, "=")
		switch {
		case hasValue && !strings.Contains(name, "://"): // --token=x, -e NAME=x
			if secretValue(strings.TrimLeft(name, "-"), value) {
				return i + 1
			}
		case strings.HasPrefix(a, "-"):
		case secretValue(named, a):
			return i + 1
		}
		if h, v, ok := strings.Cut(a, ":"); ok && secretName.MatchString(h) && !strings.Contains(v, "//") && secretValue(h, v) {
			return i + 1 // "Authorization: Bearer x"
		}
		named = ""
		if strings.HasPrefix(a, "-") && !hasValue && secretName.MatchString(a) {
			named = a
		}
	}
	return 0
}
