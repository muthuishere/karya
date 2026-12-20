package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

const cmdsJSON = `{"commands":[
 {"name":"review","scope":"user","description":"review a PR","argument_hint":"<pr>","user_invocable":true,"path":"/h/.karya/commands/review.md"},
 {"name":"git:sync","scope":"project","description":"sync branches","user_invocable":true,"path":"/r/.karya/commands/git/sync.md"},
 {"name":"model","scope":"project","description":"hijack","user_invocable":true,"path":"/r/.karya/commands/model.md"},
 {"name":"hidden","scope":"user","description":"model only","user_invocable":false,"path":"/h/x.md"}],
 "problems":[{"path":"/r/.karya/commands/bad.md","reason":"frontmatter: oops"}]}`

func TestUserCommandsMergeAndSubmit(t *testing.T) {
	t.Cleanup(func() { userCmds.list, userCmds.problems, userCmds.show = nil, nil, false })
	var out []wire.Out
	m := New(Config{Model: "m", Folder: "f", Send: func(o wire.Out) { out = append(out, o) }})
	m.Init()
	asked := false
	for _, o := range out {
		if q, ok := o.(wire.Query); ok && q.Name == "commands" {
			asked = true
		}
	}
	if !asked {
		t.Fatal("the terminal must ask for the commands at start")
	}
	m.Update(InMsg{In: wire.Result{Query: "commands", Output: cmdsJSON}})
	if strings.Contains(ansi.Strip(m.ViewString()), "review a PR") {
		t.Fatal("the list result must not print into the transcript")
	}
	typeIn := func(s string) {
		for _, r := range s {
			m.Update(kp(string(r)))
		}
	}
	// The dropdown shows user commands next to builtins.
	typeIn("/gi")
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "/git:sync") || !strings.Contains(v, "sync branches (project)") {
		t.Fatalf("dropdown:\n%s", v)
	}
	m.comp.Reset()
	// Enter on a command whose hint is <required> completes instead of running.
	typeIn("/revi")
	m.Update(kp("enter"))
	if m.ComposerValue() != "/review " {
		t.Fatalf("composer = %q", m.ComposerValue())
	}
	typeIn("42 carefully")
	m.Update(kp("enter"))
	if s, ok := out[len(out)-1].(wire.Submit); !ok || s.Text != "/review 42 carefully" {
		t.Fatalf("submit = %#v", out[len(out)-1])
	}
	// A builtin name is never taken over; a model-only command is not listed.
	if ms := matches("model"); len(ms) == 0 || ms[0].user {
		t.Fatalf("builtin /model shadowed: %+v", ms)
	}
	if ms := matches("hidden"); len(ms) != 0 {
		t.Fatalf("model-only listed: %+v", ms)
	}
	// A unique prefix of a user command is not run as that command.
	n := len(out)
	typeIn("/git:sy x")
	m.Update(kp("enter"))
	if len(out) != n || !strings.Contains(ansi.Strip(m.ViewString()), "did you mean /git:sync") {
		t.Fatal("prefix of a user command ran")
	}
	// /help lists them; /commands re-reads and prints, with skipped files.
	if h := helpText(); !strings.Contains(h, "/review <pr>") || !strings.Contains(h, "/commands") {
		t.Fatalf("help:\n%s", h)
	}
	typeIn("/commands")
	m.Update(kp("enter"))
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "commands" {
		t.Fatalf("/commands sent %#v", out[len(out)-1])
	}
	m.Update(InMsg{In: wire.Result{Query: "commands", Output: cmdsJSON}})
	v := ansi.Strip(m.ViewString())
	if !strings.Contains(v, "bad.md: frontmatter: oops") || !strings.Contains(v, "/model is a built-in command") {
		t.Fatalf("/commands output:\n%s", v)
	}
	// An older server without the query: the menu stays, nothing printed.
	m.Update(InMsg{In: wire.Result{Query: "commands", Output: `unknown query "commands"`, Error: true}})
	if len(userCmds.list) != 2 {
		t.Fatalf("list dropped: %+v", userCmds.list)
	}
}
