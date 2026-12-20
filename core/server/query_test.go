package server

import (
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/wire"
)

func TestQueriesAnswerOnlyTheAsker(t *testing.T) {
	h := start(t, reply{texts: []string{"hi"}}, reply{})
	a := h.dial(t)
	a.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "go", Mode: ModeBypass})
	fs := a.until(wire.KindDone)
	sess := fs[len(fs)-1].Session

	ask := func(q, arg string) wire.Frame {
		t.Helper()
		seq := a.send(wire.Frame{Kind: wire.KindQuery, Query: q, Text: arg, Session: sess})
		f := a.recv()
		if f.Kind != wire.KindResult || f.ReplyTo != seq || f.Query != q {
			t.Fatalf("%s: got %+v", q, f)
		}
		return f
	}
	if f := ask("model", ""); f.IsError || f.Output != "fake" {
		t.Fatalf("model = %+v", f)
	}
	if f := ask("tools", ""); f.IsError || !strings.Contains(f.Output, "core (") || !strings.Contains(f.Output, "bash") {
		t.Fatalf("tools = %q", f.Output)
	}
	if f := ask("context", ""); f.IsError || !strings.Contains(f.Output, "last turn:") || !strings.Contains(f.Output, "tools:") {
		t.Fatalf("context = %q", f.Output)
	}
	if f := ask("sessions", ""); f.IsError || !strings.Contains(f.Output, sess+" (current)") {
		t.Fatalf("sessions = %q", f.Output)
	}
	if f := ask("watches", ""); f.IsError || f.Output != "no watches" {
		t.Fatalf("watches = %q", f.Output)
	}
	if f := ask("nope", ""); !f.IsError || !strings.Contains(f.Output, "unknown query") {
		t.Fatalf("unknown = %+v", f)
	}
	// A query starts no turn: the connection stays usable for a submit.
	a.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "again", Session: sess, Mode: ModeBypass})
	if fs := a.until(wire.KindDone); fs[len(fs)-1].Status != wire.StatusOK {
		t.Fatalf("submit after queries: %+v", fs[len(fs)-1])
	}
}

func TestMaxTurnsQueryAndEnv(t *testing.T) {
	t.Setenv("KARYA_MAX_TURNS", "12")
	h := start(t, reply{texts: []string{"hi"}}, reply{texts: []string{"ok"}})
	a := h.dial(t)
	ask := func(sess, arg string) wire.Frame {
		t.Helper()
		seq := a.send(wire.Frame{Kind: wire.KindQuery, Query: "max-turns", Text: arg, Session: sess})
		f := a.recv()
		if f.Kind != wire.KindResult || f.ReplyTo != seq || f.Query != "max-turns" {
			t.Fatalf("max-turns: got %+v", f)
		}
		return f
	}

	// Default comes from KARYA_MAX_TURNS.
	if f := ask("", ""); f.IsError || f.Output != "12" {
		t.Fatalf("default max-turns = %+v", f)
	}
	// Pinning on a pre-generated session id registers it so submit succeeds.
	if f := ask("p-headless-1", "3"); f.IsError || f.Output != "3" {
		t.Fatalf("pin max-turns = %+v", f)
	}
	if f := ask("p-headless-1", ""); f.IsError || f.Output != "3" {
		t.Fatalf("get pinned max-turns = %+v", f)
	}
	if f := ask("other-sess", ""); f.IsError || f.Output != "12" {
		t.Fatalf("other session max-turns = %+v", f)
	}
	a.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "go", Session: "p-headless-1", Mode: ModeBypass})
	if fs := a.until(wire.KindDone); fs[len(fs)-1].Status != wire.StatusOK {
		t.Fatalf("submit on pinned session: %+v", fs[len(fs)-1])
	}
	// Reset clears the session override back to the default.
	if f := ask("p-headless-1", "reset"); f.IsError || !strings.Contains(f.Output, "12") {
		t.Fatalf("reset max-turns = %+v", f)
	}
	// Invalid values are rejected.
	for _, bad := range []string{"0", "-5", "abc"} {
		if f := ask("p-headless-1", bad); !f.IsError {
			t.Fatalf("max-turns %q should fail: %+v", bad, f)
		}
	}
}
