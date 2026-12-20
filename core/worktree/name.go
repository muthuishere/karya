// Package worktree runs a session in its own git worktree: `karya
// --worktree [name]`. It creates the worktree next to the repository
// (<parent>/<repo>-wt-<name>, branch <name>), registers it per machine so a
// resumed session can check it still exists, reaps old clean ones, and
// removes or keeps it when the session ends.
//
// Stdlib only (plus portfile): the terminal imports it and must not link the
// engine. git runs as a child process with a sanitized environment.
package worktree

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// maxName bounds a worktree name (it becomes a branch and a directory name).
const maxName = 64

var (
	prRef   = regexp.MustCompile(`^(?:#|pr[-/]?|pull[-/]|mr[-/]?|!)(\d+)$`)
	prPath  = regexp.MustCompile(`/(?:pull|pulls|merge_requests|pull-requests)/(\d+)(?:/|$)`)
	badRune = regexp.MustCompile(`[^a-z0-9._-]+`)
	dashes  = regexp.MustCompile(`-{2,}`)
)

// Normalize turns what the user typed after --worktree into a worktree name.
// Empty means a generated id. A pull-request reference ("#12", "pr/12",
// "pull/12", or a PR/MR URL) becomes "pr-12". Anything else that looks like
// a URL or ref is slugged: lower case, [a-z0-9._-], single dashes. The
// result is validated with Validate.
func Normalize(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Generate(), nil
	}
	low := strings.ToLower(raw)
	if m := prRef.FindStringSubmatch(low); m != nil {
		return prName(m[1])
	}
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
		if m := prPath.FindStringSubmatch(u.Path); m != nil {
			return prName(m[1])
		}
		low = strings.ToLower(strings.Trim(u.Path, "/"))
		if i := strings.LastIndex(low, "/"); i >= 0 {
			low = low[i+1:]
		}
		low = strings.TrimSuffix(low, ".git")
	}
	s := badRune.ReplaceAllString(low, "-")
	s = dashes.ReplaceAllString(s, "-")
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", ".")
	}
	if len(s) > maxName {
		s = s[:maxName]
	}
	// Trim until stable: cutting ".lock" or the length can leave a
	// trailing "." or "-" (or another ".lock") behind.
	for prev := ""; prev != s; {
		prev = s
		s = strings.TrimSuffix(strings.Trim(s, "-."), ".lock")
	}
	if s == "" {
		return "", fmt.Errorf("worktree name %q has nothing usable in it", raw)
	}
	return s, Validate(s)
}

// prName is the name for pull request digits: leading zeros dropped (but
// "0" kept), validated like any other name.
func prName(digits string) (string, error) {
	n := strings.TrimLeft(digits, "0")
	if n == "" {
		n = "0"
	}
	name := "pr-" + n
	return name, Validate(name)
}

// Validate checks that name is safe as both a branch and a single directory
// component: [A-Za-z0-9._-], at most 64 bytes, no leading dash or dot, no
// "..", not ending in ".lock" or ".".
func Validate(name string) error {
	switch {
	case name == "" || len(name) > maxName:
		return fmt.Errorf("worktree name must be 1-%d characters", maxName)
	case strings.HasPrefix(name, "-") || strings.HasPrefix(name, "."):
		return fmt.Errorf("worktree name %q must not start with %q", name, name[:1])
	case strings.Contains(name, ".."), strings.HasSuffix(name, "."), strings.HasSuffix(name, ".lock"):
		return fmt.Errorf("worktree name %q is not a valid branch name", name)
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return fmt.Errorf("worktree name %q: only letters, digits, '.', '_' and '-' are allowed", name)
		}
	}
	return nil
}

var (
	adjectives = []string{"amber", "brisk", "calm", "deft", "eager", "fleet", "keen", "lucid", "nimble", "quiet", "rapid", "steady", "swift", "vivid"}
	nouns      = []string{"otter", "heron", "falcon", "lynx", "marten", "osprey", "badger", "wren", "ibex", "kestrel", "crane", "finch"}
)

// Generate returns a fresh readable id such as "brisk-heron-3f2a".
func Generate() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return adjectives[int(b[0])%len(adjectives)] + "-" + nouns[int(b[1])%len(nouns)] + "-" + hex.EncodeToString(b[2:])
}
