package link

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	cw "github.com/muthuishere/karya/core/wire"
	"github.com/muthuishere/karya/term/internal/wire"
)

// Every frame kind the terminal shows maps to its UI message, headers
// included; kinds it does not show map to nil.
func TestTranslateAllKinds(t *testing.T) {
	base := cw.Frame{V: cw.Version, Session: "s", Seq: 7, Turn: 3}
	with := func(f cw.Frame) cw.Frame {
		f.V, f.Session, f.Seq, f.Turn = base.V, base.Session, base.Seq, base.Turn
		return f
	}
	if in := translate(with(cw.Frame{Kind: cw.KindText, Text: "héllo 🙂"}), false, true).(wire.Text); in.Delta != "héllo 🙂" || in.Session != "s" || in.Seq != 7 || in.Turn != "3" || !in.Replay {
		t.Fatalf("text %+v", in)
	}
	if in := translate(with(cw.Frame{Kind: cw.KindText, Text: "c", Parent: "task-1"}), false, false).(wire.ChildText); in.Parent != "task-1" || in.Text != "c" {
		t.Fatalf("child text %+v", in)
	}
	if in := translate(with(cw.Frame{Kind: cw.KindThought, Text: "hm"}), false, false).(wire.Thought); in.Delta != "hm" {
		t.Fatalf("thought %+v", in)
	}
	if in := translate(with(cw.Frame{Kind: cw.KindToolResult, ID: "1", IsError: true, Output: "boom", Tool: "bash", Parent: "p"}), false, false).(wire.ToolResult); in.OK || in.Output != "boom" || in.Name != "bash" || in.Parent != "p" {
		t.Fatalf("tool result %+v", in)
	}
	if in := translate(with(cw.Frame{Kind: cw.KindAsk, ID: "a", Question: "ok?", Options: []string{"y"}}), false, false).(wire.Ask); in.Prompt != "ok?" || in.ID != "a" || len(in.Options) != 1 {
		t.Fatalf("ask %+v", in)
	}
	todo := translate(with(cw.Frame{Kind: cw.KindTodo, Todos: []cw.Todo{{Text: "a", Status: "in_progress"}, {Text: "b", Status: "done"}, {Text: "c", Status: "pending"}}}), false, false).(wire.Todo)
	if todo.Items[0].Status != "active" || todo.Items[1].Status != "done" || todo.Items[2].Status != "pending" {
		t.Fatalf("todo %+v", todo)
	}
	if in := translate(with(cw.Frame{Kind: cw.KindTodo}), false, false).(wire.Todo); len(in.Items) != 0 {
		t.Fatal("empty todo")
	}
	if in := translate(with(cw.Frame{Kind: cw.KindUsage}), false, false); in != nil {
		t.Fatalf("usage without usage = %#v", in)
	}
	u := translate(with(cw.Frame{Kind: cw.KindUsage, Usage: &cw.Usage{Model: "a/b", InputTokens: 10, OutputTokens: 5, ContextTokens: 900, ContextWindow: 1000}}), false, false).(wire.Usage)
	if u.Model != "a/b" || u.Input != 10 || u.Output != 5 || u.Context != 900 || u.Window != 1000 {
		t.Fatalf("usage %+v", u)
	}
	for f, want := range map[*cw.Frame]string{
		{Kind: cw.KindDone, Status: "ok"}:                             "ok",
		{Kind: cw.KindDone, Status: "error", Error: "HTTP 429"}:       "error: HTTP 429",
		{Kind: cw.KindDone, Status: cw.StatusRejected, Error: "busy"}: "rejected: busy",
	} {
		if in := translate(with(*f), false, false).(wire.Done); in.Reason != want {
			t.Errorf("done %q want %q", in.Reason, want)
		}
	}
	if in := translate(with(cw.Frame{Kind: cw.KindCompacted, Summary: "sum"}), false, false).(wire.Compacted); in.Summary != "sum" {
		t.Fatal("compacted")
	}
	if in := translate(with(cw.Frame{Kind: cw.KindNotice, Text: "n"}), false, false).(wire.Notice); in.Text != "n" {
		t.Fatal("notice")
	}
	if in := translate(with(cw.Frame{Kind: cw.KindQueued, Position: 2, Text: "p"}), true, false).(wire.Queued); in.Position != 2 || in.Prompt != "p" || !in.Mine {
		t.Fatalf("queued %+v", in)
	}
	for _, k := range []cw.Kind{cw.KindAttached, cw.KindResult, "something-new"} {
		if in := translate(with(cw.Frame{Kind: k}), false, false); in != nil {
			t.Errorf("%s -> %#v", k, in)
		}
	}
	// No turn: the header carries none (not "0").
	if in := translate(cw.Frame{Kind: cw.KindText}, false, false).(wire.Text); in.Turn != "" {
		t.Fatalf("turn %q", in.Turn)
	}
}

// Tool calls: arguments parsed, the telling field first, ACP titles split.
func TestToolCallSummaries(t *testing.T) {
	for _, c := range []struct {
		tool, args, name, sum string
	}{
		{"bash", `{"command":"ls","path":"/x"}`, "bash", "ls"},
		{"read", `{"file_path":"/a/b.go","limit":3}`, "read", "/a/b.go"},
		{"grep", `{"pattern":"TODO","path":""}`, "grep", "TODO"},
		{"x", `{"b":2,"a":"1"}`, "x", "a=1 b=2"},
		{"x", `not json`, "x", "not json"},
		{"x", ``, "x", ""},
		{"Write /path/x.py", `{}`, "Write", "/path/x.py"},
		{"Terminal: ls -la", `null`, "Terminal", "ls -la"},
		{"Write /path/x.py", `{"path":"/real"}`, "Write", "/real"},
		{"Edit ", `{}`, "Edit ", ""},
	} {
		in := translate(cw.Frame{Kind: cw.KindToolCall, Tool: c.tool, Args: json.RawMessage(c.args)}, false, false).(wire.ToolCall)
		if in.Name != c.name || in.Summary != c.sum {
			t.Errorf("%q %q -> %q %q, want %q %q", c.tool, c.args, in.Name, in.Summary, c.name, c.sum)
		}
	}
}

// Send maps every UI message to its frame: bypass from the option or the
// submit, a query's argument, cancel; an unknown message is an error and a
// resume of the current session sends nothing.
func TestSendFrames(t *testing.T) {
	dir := t.TempDir()
	got := fakeServer(t, dir)
	l, err := Dial(context.Background(), Options{Dir: dir, Bypass: true, Spawn: func(string) error { t.Fatal("spawned"); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go l.Run(func(wire.In) {})
	recv := func() cw.Frame {
		t.Helper()
		select {
		case f := <-got:
			return f
		case <-time.After(3 * time.Second):
			t.Fatal("timeout")
		}
		return cw.Frame{}
	}
	l.Send(wire.Query{Name: "model", Arg: "a/b c"})
	if f := recv(); f.Kind != cw.KindQuery || f.Query != "model" || f.Text != "a/b c" || f.Turn != 0 {
		t.Fatalf("query %+v", f)
	}
	l.Send(wire.Submit{Text: strings.Repeat("長", 50_000)})
	if f := recv(); f.Kind != cw.KindSubmit || f.Mode != "bypass" || len([]rune(f.Prompt)) != 50_000 {
		t.Fatalf("submit mode %q len %d", f.Mode, len(f.Prompt))
	}
	l.Send(wire.Cancel{})
	if f := recv(); f.Kind != cw.KindCancel {
		t.Fatalf("cancel %+v", f)
	}
	type bogus struct{ wire.Cancel }
	if err := l.Send(bogus{}); err == nil {
		t.Fatal("unknown message accepted")
	}
	sess := ""
	for i := 0; i < 100 && sess == ""; i++ { // the turn's frames name session s1
		time.Sleep(20 * time.Millisecond)
		l.mu.Lock()
		sess = l.session
		l.mu.Unlock()
	}
	if sess != "s1" {
		t.Fatalf("session %q", sess)
	}
	if err := l.Send(wire.Resume{ID: sess}); err != nil {
		t.Fatal(err)
	}
	l.Send(wire.Query{Name: "end"})
	if f := recv(); f.Kind != cw.KindQuery || f.Query != "end" {
		t.Fatalf("resume of the current session sent %+v", f)
	}
}

// Without the option, only a bypass submit carries the mode.
func TestSendBypassPerSubmit(t *testing.T) {
	dir := t.TempDir()
	got := fakeServer(t, dir)
	l, err := Dial(context.Background(), Options{Dir: dir, Spawn: func(string) error { t.Fatal("spawned"); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go l.Run(func(wire.In) {})
	l.Send(wire.Submit{Text: "a"})
	if f := <-got; f.Mode != "" {
		t.Fatalf("default submit mode %q", f.Mode)
	}
	l.Send(wire.Submit{Text: "b", Bypass: true})
	if f := <-got; f.Mode != "bypass" {
		t.Fatalf("bypass submit mode %q", f.Mode)
	}
}
