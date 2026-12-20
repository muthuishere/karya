package ui

import (
	"strings"
	"testing"

	"github.com/muthuishere/karya/term/internal/wire"
)

// The footer shows whether Code Mode is on for this session, so the user does
// not have to run /codemode to find out.
func TestFooterShowsCodeModeState(t *testing.T) {
	m, r := newM(t, Config{}, 140, 30)
	m.Init()
	if len(r.queries("codemode")) == 0 {
		t.Fatal("the terminal never asks the server for the Code Mode state")
	}
	m.Update(InMsg{wire.Result{Query: "codemode", Output: "code mode: off (not enabled for this model)\nmodel: anthropic/claude-sonnet-5-5"}})
	if f := footer(m); !strings.Contains(f, "code off") {
		t.Fatalf("footer should say code off: %q", f)
	}
	m.Update(InMsg{wire.Result{Query: "codemode", Output: "code mode: on (session override)"}})
	if f := footer(m); !strings.Contains(f, "code on") {
		t.Fatalf("footer should say code on: %q", f)
	}
}

// The footer's own question must not put an error in the transcript (there is
// no session before the first message).
func TestCodeModeFooterQueryErrorIsSilent(t *testing.T) {
	m, _ := newM(t, Config{}, 140, 30)
	m.Init()
	m.Update(InMsg{wire.Result{Query: "codemode", Error: true, Output: "no session yet: send a message first"}})
	if strings.Contains(trText(m), "no session yet") {
		t.Fatalf("footer query error leaked into the transcript:\n%s", trText(m))
	}
	if f := footer(m); strings.Contains(f, "code on") || strings.Contains(f, "code off") {
		t.Fatalf("footer should show nothing when the state is unknown: %q", f)
	}
}

// A turn can flip it (Code Mode falls back to normal tools after failures), so
// the terminal asks again when a turn ends.
func TestCodeModeStateRefreshedAfterTurn(t *testing.T) {
	m, r := newM(t, Config{}, 140, 30)
	m.Init()
	n := len(r.queries("codemode"))
	m.Update(InMsg{wire.Done{}})
	if len(r.queries("codemode")) <= n {
		t.Fatal("no refresh after the turn ended")
	}
}

// The user's own /codemode still prints its full status, and moves the footer.
func TestUserCodeModeCommandStillPrintsAndUpdatesFooter(t *testing.T) {
	m, r := newM(t, Config{}, 140, 30)
	typeIn(m, "/codemode on")
	m.Update(kp("enter"))
	if q := r.queries("codemode"); len(q) == 0 || strings.TrimSpace(q[len(q)-1].Arg) != "on" {
		t.Fatalf("queries %#v", q)
	}
	m.Update(InMsg{wire.Result{Query: "codemode", Output: "code mode: on (session override)\nmodel: x\napplies from the next message"}})
	if !strings.Contains(trText(m), "applies from the next message") {
		t.Fatalf("status not printed:\n%s", trText(m))
	}
	if f := footer(m); !strings.Contains(f, "code on") {
		t.Fatalf("footer: %q", f)
	}
}
