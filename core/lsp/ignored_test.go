package lsp

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
)

// Git quotes and escapes such a name in its plain output (and every absolute
// path on Windows, for its backslashes).
func TestGitIgnoredNamesGitQuotes(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Skipf("git: %v %s", err, out)
	}
	writeFile(t, filepath.Join(root, ".gitignore"), "ignored/\n")
	ignored, kept := filepath.Join(root, "ignored", "größe 1.go"), filepath.Join(root, "größe 2.go")
	writeFile(t, ignored, "x")
	writeFile(t, kept, "x")
	got := gitIgnored(context.Background(), root, []string{ignored, kept})
	if !got[Canonical(ignored)] || len(got) != 1 {
		t.Fatalf("ignored: %v", got)
	}
}
