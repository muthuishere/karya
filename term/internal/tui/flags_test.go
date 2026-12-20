package tui

import (
	"io"
	"os"
	"strings"
	"testing"
)

// mainStderr runs Main on args that must return before any server, UI or
// file system work, and returns its exit code and stderr.
func mainStderr(t *testing.T, args ...string) (int, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	code := Main(args)
	os.Stderr = old
	w.Close()
	b, _ := io.ReadAll(r)
	return code, string(b)
}

// Every flag the usage lists parses; the --tmux check (which needs
// --worktree) is then what stops the run, before anything starts.
func TestFlagsParseInCombination(t *testing.T) {
	for _, args := range [][]string{
		{"-c"},
		{"--continue"},
		{"-n", "fix login"},
		{"--name", "🚀 launch"},
		{"--name=x"},
		{"-n=x", "-c", "--bypass"},
		{"--resume", "abc", "--bypass"},
		{"--file", "f1:a.txt", "--file", "f2:b.txt"},
		{"--model", "a/b", "-fake", "-rate", "5"},
	} {
		code, errOut := mainStderr(t, append(args, "--tmux")...)
		if code != 2 || !strings.Contains(errOut, "--tmux needs --worktree") {
			t.Errorf("%v: code %d stderr %q", args, code, errOut)
		}
	}
}

// Unknown flags and missing values are usage errors (exit 2).
func TestFlagErrors(t *testing.T) {
	for args, want := range map[string]string{
		"--nope":   "flag provided but not defined: -nope",
		"-n":       "flag needs an argument: -n",
		"--resume": "flag needs an argument: -resume",
		"--file":   "flag needs an argument: -file",
		"-rate x":  "invalid value",
		"-p":       "flag provided but not defined: -p", // -p is the binary's, never the UI's
	} {
		code, errOut := mainStderr(t, strings.Fields(args)...)
		if code != 2 || !strings.Contains(errOut, want) {
			t.Errorf("%q: code %d stderr %q", args, code, errOut)
		}
	}
}

// Bad --file arguments stop the launch with exit 2 before the screen.
func TestFileFlagErrors(t *testing.T) {
	many := []string{}
	for i := 0; i < 21; i++ {
		many = append(many, "--file", "f:x")
	}
	for _, args := range [][]string{{"--file", "nocolon"}, {"--file", "../id:x"}, {"--file", ":x"}, many} {
		code, errOut := mainStderr(t, args...)
		if code != 2 || !strings.Contains(errOut, "--file") {
			t.Errorf("%v: code %d stderr %q", args[:2], code, errOut)
		}
	}
}

// stageFiles notes say what happened to each file; a missing one is a note,
// not an error.
func TestStageFilesNotes(t *testing.T) {
	store := t.TempDir()
	t.Setenv("KARYA_FILESTORE", store)
	os.WriteFile(store+"/f1", []byte("x"), 0o600)
	dir := t.TempDir()
	os.WriteFile(dir+"/a.txt", []byte("mine"), 0o600)
	notes, err := stageFiles(t.Context(), dir, []string{"f1:a.txt", "f1:b.txt", "gone:c.txt"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--file f1: saved as a-1.txt (a.txt already exists)", "--file f1: saved as b.txt", "--file gone: not staged:"}
	if len(notes) != 3 {
		t.Fatalf("notes %q", notes)
	}
	for i, w := range want {
		if !strings.HasPrefix(notes[i], w) {
			t.Errorf("note %d = %q, want prefix %q", i, notes[i], w)
		}
	}
}

// multiFlag keeps every value in order.
func TestMultiFlag(t *testing.T) {
	var f multiFlag
	f.Set("a:1")
	f.Set("b:2")
	if f.String() != "a:1,b:2" || len(f) != 2 {
		t.Fatal(f.String())
	}
}

// --worktree's optional value never swallows a following flag, and both
// spellings of --tmux are taken out.
func TestSplitWorktreeFlagsMore(t *testing.T) {
	args, f := splitWorktreeFlags([]string{"-n", "x", "--worktree", "-c", "-tmux", "--bypass"})
	if !f.on || f.name != "" || !f.tmux || strings.Join(args, " ") != "-n x -c --bypass" {
		t.Fatalf("%v %+v", args, f)
	}
	args, f = splitWorktreeFlags([]string{"--worktree=#12", "--", "--tmux"})
	if f.name != "#12" || f.tmux || strings.Join(args, " ") != "-- --tmux" {
		t.Fatalf("%v %+v", args, f)
	}
	args, f = splitWorktreeFlags([]string{"--worktree", "feat/ü", "--resume", "id"})
	if f.name != "feat/ü" || strings.Join(args, " ") != "--resume id" {
		t.Fatalf("%v %+v", args, f)
	}
}
