package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

func TestMentionToken(t *testing.T) {
	for _, c := range []struct {
		in, q string
		ok    bool
	}{
		{"@ma", "ma", true},
		{"look at @", "", true},
		{"look at @src/m", "src/m", true},
		{"line\n@x", "x", true},
		{"mail a@b", "", false},
		{"@done ", "", false},
		{"plain", "", false},
	} {
		if q, ok := mentionToken(c.in); q != c.q || ok != c.ok {
			t.Errorf("mentionToken(%q) = %q, %v; want %q, %v", c.in, q, ok, c.q, c.ok)
		}
	}
}

func TestMatchFiles(t *testing.T) {
	files := []string{"cmd/domain/x.go", "docs/remain.md", "main.go", "internal/main_test.go", "Makefile", "m/a/i/n.txt", "README.md"}
	for _, c := range []struct {
		q    string
		want []string
	}{
		// name prefix, then name substring, then path substring, then letters in order
		{"main", []string{"main.go", "internal/main_test.go", "docs/remain.md", "cmd/domain/x.go", "m/a/i/n.txt"}},
		{"MAKE", []string{"Makefile"}},
		{"rdm", []string{"README.md"}},
		{"zzz", nil},
	} {
		got := matchFiles(files, c.q)
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("matchFiles(%q) = %v; want %v", c.q, got, c.want)
		}
	}
	if got := matchFiles(files, ""); len(got) != len(files) {
		t.Errorf("an empty query lists every file: %v", got)
	}
}

func TestListFilesWalkSkips(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"main.go", "sub/a.txt", ".git/config", "node_modules/p/index.js", ".cache/x", "sub/.hidden/y"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644)
	}
	t.Setenv("GIT_DIR", filepath.Join(dir, "nope")) // not a repository: the walk
	got := listFiles(dir)
	if want := []string{"main.go", "sub/a.txt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("listFiles = %v; want %v", got, want)
	}
}

func TestListFilesSkipsKaryaDir(t *testing.T) {
	seed := func(t *testing.T, dir string) {
		t.Helper()
		for _, f := range []string{".karya/karyad.log", ".karya/sessions/.lock", "src/main.go"} {
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("git", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not in PATH")
		}
		dir := t.TempDir()
		if out, err := exec.Command("git", "-C", dir, "init").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		seed(t, dir)
		got := listFiles(dir)
		if want := []string{"src/main.go"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("listFiles (git) = %v; want %v", got, want)
		}
	})
	t.Run("walk", func(t *testing.T) {
		dir := t.TempDir()
		seed(t, dir)
		t.Setenv("GIT_DIR", filepath.Join(dir, "nope"))
		got := listFiles(dir)
		if want := []string{"src/main.go"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("listFiles (walk) = %v; want %v", got, want)
		}
	})
}

func TestMentionComposerFlow(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"main.go", "manual.md", "pkg/util.go"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644)
	}
	t.Setenv("GIT_DIR", filepath.Join(dir, "nope"))
	var out []wire.Out
	m := New(Config{Model: "m", Folder: "f", Dir: dir, Send: func(o wire.Out) { out = append(out, o) }})
	m.Init()
	typeIn := func(s string) {
		for _, r := range s {
			m.Update(kp(string(r)))
			if m.at.loading {
				m.Update(mentionFilesMsg{m.at.id, listFiles(dir)})
			}
		}
	}
	typeIn("read @ma")
	if mn := m.CtlMenu(); mn.Kind != "mention" || !reflect.DeepEqual(mn.Items, []string{"@main.go", "@manual.md"}) {
		t.Fatalf("menu %+v", mn)
	}
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "@main.go") || !strings.Contains(v, "@manual.md") {
		t.Fatalf("dropdown:\n%s", v)
	}
	// Down moves, tab inserts the highlighted path and closes the menu.
	m.Update(kp("down"))
	m.Update(kp("tab"))
	if m.ComposerValue() != "read @manual.md " {
		t.Fatalf("composer = %q", m.ComposerValue())
	}
	if mn := m.CtlMenu(); mn.Kind != "none" {
		t.Fatalf("menu still open: %+v", mn)
	}
	// Enter on the menu inserts; it does not send.
	sent := len(out)
	typeIn("and @util")
	m.Update(kp("enter"))
	if m.ComposerValue() != "read @manual.md and @pkg/util.go " || len(out) != sent {
		t.Fatalf("composer = %q, sent %d", m.ComposerValue(), len(out)-sent)
	}
	// The next enter sends the prompt as typed.
	m.Update(kp("enter"))
	if s, ok := out[len(out)-1].(wire.Submit); !ok || s.Text != "read @manual.md and @pkg/util.go" {
		t.Fatalf("submit = %#v", out[len(out)-1])
	}
	// Esc closes the menu and keeps the text; enter then sends it.
	typeIn("@ma")
	m.Update(kp("esc"))
	if mn := m.CtlMenu(); mn.Kind != "none" || m.ComposerValue() != "@ma" {
		t.Fatalf("after esc: %+v %q", mn, m.ComposerValue())
	}
	typeIn("i")
	if mn := m.CtlMenu(); mn.Kind != "none" {
		t.Fatalf("esc must hold while the same word is typed: %+v", mn)
	}
	m.Update(kp("enter"))
	if s, ok := out[len(out)-1].(wire.Submit); !ok || s.Text != "@mai" {
		t.Fatalf("submit = %#v", out[len(out)-1])
	}
	// No match: no menu, enter sends.
	typeIn("@zzzz")
	if mn := m.CtlMenu(); mn.Kind != "none" {
		t.Fatalf("no match: %+v", mn)
	}
}
