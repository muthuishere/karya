package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A project extension's hooks are folder hooks: they do not run until the
// folder is trusted. A user extension's hooks need no trust.
func TestExtensionHooksFollowFolderTrust(t *testing.T) {
	const cfg = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`
	put := func(base string) {
		dir := filepath.Join(base, ".karya", "extensions", "pack")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "karya.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	uses := func(c *Config, base string) bool {
		for _, s := range c.Sources {
			if strings.HasPrefix(s, filepath.Join(base, ".karya", "extensions")) {
				return true
			}
		}
		return false
	}

	home, root := t.TempDir(), t.TempDir()
	put(root)
	if c := Load(home, root); !c.Untrusted || uses(c, root) {
		t.Fatalf("project extension hooks loaded without trust: untrusted=%v sources=%v", c.Untrusted, c.Sources)
	}

	home, root = t.TempDir(), t.TempDir()
	put(home)
	if c := Load(home, root); c.Untrusted || !uses(c, home) {
		t.Fatalf("user extension hooks not loaded: untrusted=%v sources=%v problems=%v", c.Untrusted, c.Sources, c.Problems)
	}
}

// /hooks trust must trust what Load withholds: a project extension's hooks
// too, and a change to them asks again.
func TestTrustCoversProjectExtensionHooks(t *testing.T) {
	t.Setenv("KARYA_SETTINGS", "")
	t.Setenv("KARYA_HOOKS", "")
	pol := PolicyPath
	PolicyPath = func() string { return filepath.Join(t.TempDir(), "none.json") }
	t.Cleanup(func() { PolicyPath = pol })
	const one = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`
	const two = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"false"}]}]}}`
	ext := func(root, body string) {
		t.Helper()
		dir := filepath.Join(root, ".karya", "extensions", "pack")
		os.MkdirAll(dir, 0o700)
		if err := os.WriteFile(filepath.Join(dir, "karya.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, withFolder := range []bool{false, true} {
		home, root := t.TempDir(), t.TempDir()
		ext(root, one)
		want := 1
		if withFolder {
			os.MkdirAll(filepath.Join(root, ".karya"), 0o700)
			os.WriteFile(filepath.Join(root, ".karya", "karya.json"), []byte(one), 0o600)
			want = 2
		}
		if c := Load(home, root); !c.Untrusted || c.Count(Stop) != 0 {
			t.Fatalf("folder=%v: ran before trust: untrusted=%v count=%d", withFolder, c.Untrusted, c.Count(Stop))
		}
		if n, err := Trust(home, root); err != nil || n != want {
			t.Fatalf("folder=%v: trust = %d %v, want %d", withFolder, n, err, want)
		}
		if c := Load(home, root); c.Untrusted || c.Count(Stop) != want {
			t.Fatalf("folder=%v: after /hooks trust: untrusted=%v count=%d problems=%v", withFolder, c.Untrusted, c.Count(Stop), c.Problems)
		}
		ext(root, two)
		if c := Load(home, root); !c.Untrusted || c.Count(Stop) != 0 {
			t.Fatalf("folder=%v: a changed extension hook kept the old trust", withFolder)
		}
	}
}
