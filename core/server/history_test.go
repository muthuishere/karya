package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/wire"
)

func past(f wire.Frame) string {
	var b strings.Builder
	for _, l := range f.Past {
		b.WriteString(l.Role + ": " + l.Text + "\n")
	}
	return b.String()
}

// attachHistory attaches a new client to id asking for the saved conversation,
// and returns the attached frame.
func attachHistory(t *testing.T, h *harness, id string) (*client, wire.Frame) {
	t.Helper()
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindAttach, Session: id, History: true})
	f := c.recv()
	if f.Kind != wire.KindAttached {
		t.Fatalf("attach = %+v", f)
	}
	return c, f
}

// restart is a second server over the same transcripts: nothing buffered.
func (h *harness) restart(t *testing.T) *harness {
	t.Helper()
	s := New("tok", TranscriptSessions(h.store))
	ln, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(0) })
	return &harness{srv: s, addr: ln.Addr().String(), store: h.store, root: h.root}
}

// After a restart the saved conversation is sent with attached, before the
// engine is ready, and saved tool calls are only text: nothing runs or asks.
func TestAttachSendsSavedHistoryAfterRestart(t *testing.T) {
	h := start(t, reply{tool: "glob", args: `{"pattern":"*.go"}`}, reply{texts: []string{"all done"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "list go files"})
	done := c.until(wire.KindDone)
	id := done[len(done)-1].Session

	h2 := h.restart(t)
	c2, a := attachHistory(t, h2, id)
	got := past(a)
	for _, w := range []string{"user: list go files", "tool: glob *.go", "assistant: all done"} {
		if !strings.Contains(got, w) {
			t.Fatalf("history lacks %q:\n%s", w, got)
		}
	}
	c2.send(wire.Frame{Kind: wire.KindAttach, Session: id})
	if f := c2.recv(); f.Kind != wire.KindAttached || len(f.Past) != 0 {
		t.Fatalf("plain attach = %+v (no history unless asked; nothing replayed)", f)
	}
}

// What the server still buffers is not sent a second time as history.
func TestAttachHistoryDoesNotRepeatBufferedTurns(t *testing.T) {
	h := start(t, reply{texts: []string{"the answer"}}, reply{texts: []string{"the answer"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "first question"})
	done := c.until(wire.KindDone)
	id := done[len(done)-1].Session

	// A new server, then one more turn: history holds the first, the buffer the second.
	h2 := h.restart(t)
	h2.srv.SetEngine(h.srv.engine, nil)
	c2 := h2.dial(t)
	c2.send(wire.Frame{Kind: wire.KindSubmit, Session: id, Prompt: "second question"})
	c2.until(wire.KindDone)

	c3, a := attachHistory(t, h2, id)
	all := past(a)
	for _, f := range c3.until(wire.KindDone) {
		switch f.Kind {
		case wire.KindQueued:
			all += "user: " + f.Text + "\n"
		case wire.KindText:
			all += f.Text
		}
	}
	for w, want := range map[string]int{"first question": 1, "second question": 1, "the answer": 2} {
		if n := strings.Count(all, w); n != want {
			t.Fatalf("%q shown %d times, want %d:\n%s", w, n, want, all)
		}
	}
}

func TestAttachUnknownSessionCreatesNothing(t *testing.T) {
	h := start(t, reply{texts: []string{"x"}}, reply{texts: []string{"x"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindAttach, Session: "20000101-000000-deadbeef", History: true})
	if f := c.recv(); f.Kind != wire.KindDone || !strings.Contains(f.Error, "unknown session") {
		t.Fatalf("frame = %+v", f)
	}
	ids, _ := h.srv.Sessions.IDs()
	if len(ids) != 0 || h.srv.lookup("20000101-000000-deadbeef") != nil {
		t.Fatalf("a session was made: %v", ids)
	}
}

// A long transcript sends only its end, in a small frame.
func TestAttachHistoryIsBounded(t *testing.T) {
	h := start(t, reply{texts: []string{"x"}}, reply{texts: []string{"x"}})
	var hist []any
	hist = append(hist, map[string]any{"role": "system", "content": "SYSTEM PROMPT"})
	for i := range 5000 {
		hist = append(hist,
			map[string]any{"role": "user", "content": fmt.Sprintf("question %d %s", i, strings.Repeat("q", 20000))},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "text", "text": fmt.Sprintf("answer %d", i)},
				map[string]any{"type": "tool_use", "id": "t", "name": "bash", "input": map[string]any{"command": "ls " + strings.Repeat("z", 5000)}},
			}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": "TOOL OUTPUT"}}},
			map[string]any{"role": "user", "content": "[meter] context 1%"},
		)
	}
	if err := h.store.Save("big", hist); err != nil {
		t.Fatal(err)
	}
	_, a := attachHistory(t, h, "big")
	got := past(a)
	if len(got) > 100_000 || len(a.Past) > pastLines+1 {
		t.Fatalf("history is %d bytes, %d lines", len(got), len(a.Past))
	}
	for _, w := range []string{"question 4999", "answer 4999", "tool: bash ls zzz", "earlier messages are not shown"} {
		if !strings.Contains(got, w) {
			t.Fatalf("history lacks %q", w)
		}
	}
	for _, w := range []string{"question 100 ", "SYSTEM PROMPT", "TOOL OUTPUT", "[meter]"} {
		if strings.Contains(got, w) {
			t.Fatalf("history has %q", w)
		}
	}
}

// OpenAI-style saved tool calls are one line each.
func TestPastOfOpenAIHistory(t *testing.T) {
	got := past(wire.Frame{Past: pastOf([]any{
		map[string]any{"role": "system", "content": summaryHead + "old things"},
		map[string]any{"role": "user", "content": "go"},
		map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"function": map[string]any{"name": "read", "arguments": `{"path":"a.txt"}`}}}},
		map[string]any{"role": "tool", "content": "SECRET FILE"},
		map[string]any{"role": "assistant", "content": "done"},
	})})
	want := "note: (earlier conversation was summarized)\nuser: go\ntool: read a.txt\nassistant: done\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}
