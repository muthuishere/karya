package loader

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestEnvironment(t *testing.T) {
	dir := t.TempDir()
	got := Environment(dir, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	if !strings.Contains(got, "date: 2026-11-02") || strings.Contains(got, "git branch") || !strings.Contains(got, "git repository: no") {
		t.Fatalf("plain dir: %s", got)
	}
	if exec.Command("git", "-C", dir, "init", "-q", "-b", "main").Run() != nil {
		t.Skip("no git")
	}
	got = Environment(dir, time.Now())
	if !strings.Contains(got, "git branch: main") || !strings.Contains(got, "git status: clean") {
		t.Fatalf("git dir: %s", got)
	}
}
