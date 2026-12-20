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
