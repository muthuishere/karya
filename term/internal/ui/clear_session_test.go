package ui

import (
	"testing"

	"github.com/muthuishere/karya/term/internal/wire"
)

// /clear tells the server the old session ended (it closes that session's
// scripts) before leaving it, and the answer shows nothing.
func TestClearEndsTheSessionOnTheServer(t *testing.T) {
	hermetic(t)
	m, r := newM(t, Config{Dir: t.TempDir()}, 100, 30)
	typeInEnter(m, "/clear skip")
	if n := len(r.queries("session_end")); n != 0 {
		t.Fatalf("no session yet, but %d session_end queries", n)
	}
	startSession(m, "s1")
	m.Update(InMsg{wire.Done{}})
	typeInEnter(m, "/clear skip")
	if n := len(r.queries("session_end")); n != 1 {
		t.Fatalf("session_end queries = %d", n)
	}
	end, leave := -1, -1
	for i, o := range r.out {
		switch v := o.(type) {
		case wire.Query:
			if v.Name == "session_end" {
				end = i
			}
		case wire.NewSession:
			leave = i
		}
	}
	if end < 0 || leave < end {
		t.Fatalf("session_end at %d, new session at %d: the query must go while the old session is current", end, leave)
	}
	before := len(m.tr.blocks)
	m.Update(InMsg{wire.Result{Query: "session_end"}})
	if len(m.tr.blocks) != before {
		t.Fatal("the session_end answer showed in the transcript")
	}
}
