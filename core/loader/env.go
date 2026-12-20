package loader

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// MaxGitStatusLines caps the git status snapshot in the prompt.
const MaxGitStatusLines = 40

// envTools are the command-line tools worth telling the model about: it
// picks a different approach when, say, gh or rg is missing.
var envTools = []string{"git", "gh", "rg", "go", "node", "npm", "python3", "docker", "make", "task"}

// Environment is the body of the "# Environment" session section: where
// the agent runs (folder, platform, shell, OS version, date, CLIs on PATH)
// and a git snapshot. It is collected when a session starts and pinned for
// that session, so it sits after the static sections and never breaks the
// prefix that sessions share.
func Environment(root string, now time.Time) string {
	var b strings.Builder
	b.WriteString("Karya is running with this setup (collected when the session started):\n")
	fmt.Fprintf(&b, "working directory: %s\n", root)
	gitDir := git(root, "rev-parse", "--git-dir")
	if gitDir == "" {
		b.WriteString("git repository: no\n")
	} else {
		b.WriteString("git repository: yes\n")
		if common := git(root, "rev-parse", "--git-common-dir"); common != "" && filepath.Clean(abs(root, common)) != filepath.Clean(abs(root, gitDir)) {
			b.WriteString("git worktree: yes (a linked worktree, not the main checkout)\n")
		}
	}
	fmt.Fprintf(&b, "platform: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	if v := osVersion(); v != "" {
		fmt.Fprintf(&b, "os version: %s\n", v)
	}
	if sh := shellName(); sh != "" {
		fmt.Fprintf(&b, "shell: %s\n", sh)
	}
	fmt.Fprintf(&b, "date: %s\n", now.Format("2006-01-02"))
	var have []string
	for _, t := range envTools {
		if _, err := exec.LookPath(t); err == nil {
			have = append(have, t)
		}
	}
	if len(have) > 0 {
		fmt.Fprintf(&b, "tools on PATH: %s\n", strings.Join(have, ", "))
	}
	if gitDir != "" {
		gitSnapshot(&b, root)
	}
	return strings.TrimRight(b.String(), "\n")
}

func gitSnapshot(b *strings.Builder, root string) {
	if branch := git(root, "symbolic-ref", "--short", "-q", "HEAD"); branch != "" {
		fmt.Fprintf(b, "git branch: %s\n", branch)
		if def := strings.TrimPrefix(git(root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"), "origin/"); def != "" {
			fmt.Fprintf(b, "git default branch: %s\n", def)
		}
	}
	st := git(root, "status", "--short")
	lines := strings.Split(st, "\n")
	switch {
	case st == "":
		b.WriteString("git status: clean\n")
	case len(lines) > MaxGitStatusLines:
		fmt.Fprintf(b, "git status (first %d of %d, snapshot at session start):\n%s\n", MaxGitStatusLines, len(lines), strings.Join(lines[:MaxGitStatusLines], "\n"))
	default:
		fmt.Fprintf(b, "git status (snapshot at session start):\n%s\n", st)
	}
	if log := git(root, "log", "--oneline", "-5"); log != "" {
		fmt.Fprintf(b, "recent commits:\n%s\n", log)
	}
}

func abs(root, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(root, p)
}

// shellName is the user's shell (Unix $SHELL, Windows %ComSpec%), base name.
func shellName() string {
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = os.Getenv("ComSpec")
	}
	if sh == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(sh), ".exe")
}

// osVersion is a short OS release string, or "" when it cannot be read
// quickly.
func osVersion() string {
	switch runtime.GOOS {
	case "darwin":
		if v := run("sw_vers", "-productVersion"); v != "" {
			return "macOS " + v
		}
	case "linux":
		if b, err := os.ReadFile("/etc/os-release"); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
					return strings.Trim(v, `"`)
				}
			}
		}
		return run("uname", "-r")
	case "windows":
		return run("cmd", "/c", "ver")
	}
	return ""
}

func git(dir string, args ...string) string {
	return run("git", append([]string{"-C", dir}, args...)...)
}

func run(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
