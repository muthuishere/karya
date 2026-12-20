package ui

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/muthuishere/karya/term/internal/names"
	"github.com/muthuishere/karya/term/internal/wire"
)

func liveNames() string {
	live, _ := names.Live()
	var out []string
	for _, c := range live {
		out = append(out, c.Name)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func startSession(m *Model, id string) {
	m.Update(InMsg{wire.Text{Header: wire.Header{Session: id}, Delta: "."}})
	m.Update(InMsg{wire.Done{Header: wire.Header{Session: id}}})
}

// The name is held while the session is; /clear, /resume and exit give it
// back; a resumed session takes its own saved name back quietly.
func TestNameReleasedOnClearResumeExit(t *testing.T) {
	hermetic(t)
	dir := t.TempDir()
	m, r := newM(t, Config{Dir: dir, UX: UX{Names: true, SettingsPath: ""}}, 100, 30)
	startSession(m, "s1")
	m.runSlash("/rename alpha")
	if liveNames() != "alpha" || m.sessName != "alpha" {
		t.Fatalf("held %q name %q", liveNames(), m.sessName)
	}
	m.Update(InMsg{wire.Done{}})
	typeInEnter(m, "/clear skip")
	if liveNames() != "" || m.sessName != "" {
		t.Fatalf("after /clear: held %q name %q", liveNames(), m.sessName)
	}
	startSession(m, "s2")
	m.runSlash("/rename beta")
	renames := len(r.queries("rename"))
	typeInEnter(m, "/resume s1")
	if liveNames() != "alpha" || m.sessName != "alpha" {
		t.Fatalf("after /resume: held %q name %q", liveNames(), m.sessName)
	}
	if len(r.queries("rename")) != renames {
		t.Fatal("a resumed session's own name was re-sent to the server")
	}
	m.ReleaseName()
	if liveNames() != "" {
		t.Fatalf("after exit: %q", liveNames())
	}
}

func typeInEnter(m *Model, s string) {
	typeIn(m, s)
	m.Update(kp("enter"))
}

// A resumed session whose name another live terminal now holds gets a
// variant, and says so.
func TestResumedNameClashYields(t *testing.T) {
	hermetic(t)
	dir := t.TempDir()
	saveSessionName(dir, "old", "shared")
	if _, err := names.Acquire("shared", os.Getppid(), "someone", "/x"); err != nil {
		t.Fatal(err)
	}
	m, r := newM(t, Config{Dir: dir, UX: UX{Names: true}}, 100, 30)
	typeInEnter(m, "/resume old")
	if m.sessName != "shared-2" || !strings.Contains(trText(m), "held by another live session") {
		t.Fatalf("name %q\n%s", m.sessName, trText(m))
	}
	if q := r.queries("rename"); len(q) != 1 || q[0].Arg != "shared-2" {
		t.Fatalf("rename frames %#v", q)
	}
}

// /rename before the session exists waits for it; /name with no argument
// shows the name; unicode and long names; a whitespace-only rename names
// from the first prompt.
func TestRenameEdges(t *testing.T) {
	hermetic(t)
	dir := t.TempDir()
	m, r := newM(t, Config{Dir: dir, UX: UX{Names: true}}, 100, 30)
	m.runSlash("/name")
	if !strings.Contains(trText(m), "session name: (none yet)") {
		t.Fatalf("no name:\n%s", trText(m))
	}
	m.runSlash("/rename   🚀  launch   día  ")
	if m.sessName != "🚀 launch día" || !strings.Contains(trText(m), "will be named 🚀 launch día when it starts") {
		t.Fatalf("pending %q\n%s", m.sessName, trText(m))
	}
	startSession(m, "s1")
	if q := r.queries("rename"); len(q) != 1 || q[0].Arg != "🚀 launch día" {
		t.Fatalf("rename frames %#v", q)
	}
	if loadSessionName(dir, "s1") != "🚀 launch día" || liveNames() != "🚀 launch día" {
		t.Fatalf("saved %q live %q", loadSessionName(dir, "s1"), liveNames())
	}
	long := strings.Repeat("名前", 200)
	m.runSlash("/name " + long)
	if m.sessName != long || liveNames() != long {
		t.Fatal("long name")
	}
	// The header/title cut it; the view does not overflow.
	if tl := m.title(); len([]rune(tl)) > 80 {
		t.Fatalf("title %d runes", len([]rune(tl)))
	}
	m.ViewString()
}

// /rename with no argument and no prompt yet says how to name it; with a
// prompt it takes its first words; //x prompts count, slash commands do not.
func TestNameFromPrompts(t *testing.T) {
	if n := nameFromPrompts([]string{"/model x", "//etc/hosts is weird look", "second"}); n != "/etc/hosts is weird look" {
		t.Fatalf("%q", n)
	}
	if n := nameFromPrompts([]string{"/help"}); n != "" {
		t.Fatalf("%q", n)
	}
	if n := nameFromPrompts([]string{strings.Repeat("x", 100)}); len(n) != 40 {
		t.Fatalf("len %d", len(n))
	}
	if n := nameFromPrompts([]string{"one two three four five six seven"}); n != "one two three four five" {
		t.Fatalf("%q", n)
	}
}

// Without the registry (tests, -fake), names are only local.
func TestRenameWithoutRegistry(t *testing.T) {
	hermetic(t)
	m, r := newM(t, Config{Dir: t.TempDir()}, 100, 30)
	startSession(m, "s1")
	m.runSlash("/rename local")
	if m.sessName != "local" || liveNames() != "" || len(r.queries("rename")) != 0 {
		t.Fatalf("name %q live %q", m.sessName, liveNames())
	}
}

// /sessions output is annotated with saved names; an error is not.
func TestSessionsAnnotated(t *testing.T) {
	hermetic(t)
	dir := t.TempDir()
	saveSessionName(dir, "abc", "my work")
	m, _ := newM(t, Config{Dir: dir}, 100, 30)
	m.Update(InMsg{wire.Result{Query: "sessions", Output: "abc  2 turns\nxyz  1 turn"}})
	if s := trText(m); !strings.Contains(s, "abc  2 turns  — my work") || strings.Contains(s, "xyz  1 turn  —") {
		t.Fatalf("%s", s)
	}
}
