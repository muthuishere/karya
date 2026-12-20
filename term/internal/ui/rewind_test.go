package ui

import (
	"strings"
	"testing"

	"github.com/muthuishere/karya/term/internal/wire"
)

// /rewind [n] goes to the server as a query, and a good reply puts the
// dropped prompt back in the composer to edit and resend.
func TestRewindCommandSendsQueryAndRefillsComposer(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	typeIn(m, "/rewind 2")
	m.Update(kp("enter"))
	q := r.queries("rewind")
	if len(q) != 1 || strings.TrimSpace(q[0].Arg) != "2" {
		t.Fatalf("rewind query %#v", q)
	}
	m.Update(InMsg{wire.Result{Query: "rewind", Output: "rewound 2 prompt(s): 5 messages removed, 3 left. Files that tools changed are not restored.\n\nprompt: fix the bug in main.go"}})
	if got := m.ComposerValue(); got != "fix the bug in main.go" {
		t.Fatalf("composer = %q, want the dropped prompt", got)
	}
	if !strings.Contains(trText(m), "rewound 2 prompt(s)") {
		t.Fatalf("transcript should say what happened:\n%s", trText(m))
	}
}

func TestRewindErrorLeavesComposerAlone(t *testing.T) {
	m, r := newM(t, Config{}, 100, 30)
	typeIn(m, "/rewind")
	m.Update(kp("enter"))
	if len(r.queries("rewind")) != 1 {
		t.Fatal("no query sent")
	}
	m.Update(InMsg{wire.Result{Query: "rewind", Error: true, Output: "rewind: a turn is running; cancel it first (esc)"}})
	if m.ComposerValue() != "" {
		t.Fatalf("composer = %q", m.ComposerValue())
	}
	if !strings.Contains(trText(m), "a turn is running") {
		t.Fatalf("error not shown:\n%s", trText(m))
	}
}

func TestRewindClearsLastAssistant(t *testing.T) {
	m, _ := newM(t, Config{}, 100, 30)
	m.Update(InBatch{wire.Queued{Position: 0, Prompt: "hello"}, wire.Text{Delta: "stale answer"}, wire.Done{}})
	if got := m.CtlState().LastAssistant; got != "stale answer" {
		t.Fatalf("before rewind: last_assistant = %q, want %q", got, "stale answer")
	}

	// Failed rewind keeps last_assistant intact.
	m.Update(InMsg{wire.Result{Query: "rewind", Error: true, Output: "rewind: nothing to undo"}})
	if got := m.CtlState().LastAssistant; got != "stale answer" {
		t.Fatalf("after failed rewind: last_assistant = %q, want %q", got, "stale answer")
	}

	// Successful rewind clears last_assistant even though old lines stay on screen.
	m.Update(InMsg{wire.Result{Query: "rewind", Output: "rewound 1 prompt(s): 2 messages removed, 0 left.\n\nprompt: hello"}})
	if got := m.CtlState().LastAssistant; got != "" {
		t.Fatalf("after rewind: last_assistant = %q, want empty", got)
	}

	// A subsequent assistant reply becomes the new last_assistant.
	m.Update(InBatch{wire.Queued{Position: 0, Prompt: "hello again"}, wire.Text{Delta: "fresh answer"}, wire.Done{}})
	if got := m.CtlState().LastAssistant; got != "fresh answer" {
		t.Fatalf("after new turn: last_assistant = %q, want %q", got, "fresh answer")
	}
}
