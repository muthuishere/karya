package serve

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestKaryaStateStaysOutOfGitStatus(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	root := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(git, append([]string{"-C", root}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q")
	put := func(p string) {
		t.Helper()
		p = filepath.Join(root, ".karya", p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"karyad.log", "karyad.log.1", "sessions/s.jsonl", "prompts/s.json", "session-models.json", "HANDOVER.md"} {
		put(p)
	}
	if err := ignoreState(root); err != nil {
		t.Fatal(err)
	}
	if out := run("status", "--porcelain", "-uall"); out != "" {
		t.Fatalf("git still shows Karya's state:\n%s", out)
	}
	put("karya.json") // shared on purpose
	put("agents/reviewer.md")
	if out := run("status", "--porcelain", "-uall"); !strings.Contains(out, "karya.json") || !strings.Contains(out, "agents/reviewer.md") {
		t.Fatalf("shared files are hidden:\n%s", out)
	}
	mine := filepath.Join(root, ".karya", ".gitignore")
	if err := os.WriteFile(mine, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ignoreState(root); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(mine); string(b) != "mine\n" {
		t.Fatalf("the user's file was replaced: %q", b)
	}
}
