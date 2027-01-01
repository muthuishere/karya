package link

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
	cw "github.com/muthuishere/karya/core/wire"
	"github.com/muthuishere/karya/term/internal/wire"
)

// fakeServer registers a port file for dir and answers one submit with a short
// scripted turn. It records every client frame it reads.
func fakeServer(t *testing.T, dir string) chan cw.Frame {
	t.Helper()
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	canon, _ := portfile.Canonical(dir)
	if _, err := portfile.Write(portfile.Info{V: cw.Version, PID: os.Getpid(), Addr: l.Addr().String(), Dir: canon, Token: "tok", Started: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got := make(chan cw.Frame, 16)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		enc, dec := cw.NewEncoder(c), cw.NewDecoder(c)
		seq := uint64(0)
		emit := func(f cw.Frame) {
			seq++
			f.V, f.Session, f.Seq = cw.Version, "s1", seq
			if f.Turn == 0 {
				f.Turn = 1
			}
			enc.Encode(f)
		}
		for {
			f, err := dec.Decode()
			if err != nil {
				return
			}
			got <- f
			switch {
			case f.Kind == cw.KindQuery:
				enc.Encode(cw.Frame{V: cw.Version, Kind: cw.KindResult, Session: f.Session, ReplyTo: f.Seq, Query: f.Query, Output: "q:" + f.Query + ":" + f.Session})
				if f.Query == "poke" { // a server-started event on s1, e.g. a watch firing
					emit(cw.Frame{Kind: cw.KindText, Text: "from s1"})
				}
			case f.Kind == cw.KindAttach && f.Session == "missing":
				enc.Encode(cw.Frame{V: cw.Version, Kind: cw.KindDone, Status: cw.StatusRejected, Error: `unknown session "missing"`, ReplyTo: f.Seq})
			case f.Kind == cw.KindAttach:
				enc.Encode(cw.Frame{V: cw.Version, Kind: cw.KindAttached, Session: "s1", ReplyTo: f.Seq})
			case f.Kind == cw.KindSubmit && f.Prompt == "again":
				// Our own submit refused while busy: correlated by reply_to.
				emit(cw.Frame{Kind: cw.KindDone, Turn: 3, Status: cw.StatusRejected, Error: cw.ReasonBusy, ReplyTo: f.Seq})
			case f.Kind == cw.KindSubmit:
				emit(cw.Frame{Kind: cw.KindText, Text: "hello"})
				emit(cw.Frame{Kind: cw.KindToolCall, ID: "c1", Tool: "bash", Args: []byte(`{"command":"ls -la"}`)})
				emit(cw.Frame{Kind: cw.KindToolResult, ID: "c1", Output: "ok"})
				emit(cw.Frame{Kind: cw.KindTodo, Todos: []cw.Todo{{Text: "t", Status: "in_progress"}}})
				emit(cw.Frame{Kind: cw.KindAsk, ID: "a1", Question: "go?", Options: []string{"yes", "no"}})
			case f.Kind == cw.KindAnswer:
				// Another client's refused submit: not ours, must not end turn 1.
				emit(cw.Frame{Kind: cw.KindDone, Turn: 2, Status: cw.StatusRejected, Error: cw.ReasonBusy, ReplyTo: f.Seq + 40})
				emit(cw.Frame{Kind: cw.KindText, Text: " still going"})
				emit(cw.Frame{Kind: cw.KindDone, Status: cw.StatusOK})
			}
		}
	}()
	return got
}

func TestLinkRoundTrip(t *testing.T) {
	dir := t.TempDir()
	got := fakeServer(t, dir)
	l, err := Dial(context.Background(), Options{Dir: dir, Continue: true, Spawn: func(string) error { t.Fatal("spawned"); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ins := make(chan wire.In, 16)
	go l.Run(func(in wire.In) { ins <- in })

	// -continue attaches before any submit; the submit then names the session.
	if at := <-got; at.Kind != cw.KindAttach || !at.Continue || at.Token != "tok" {
		t.Fatalf("attach frame = %+v", at)
	}
	time.Sleep(50 * time.Millisecond) // let attached arrive
	if err := l.Send(wire.Submit{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	sub := <-got
	if sub.Kind != cw.KindSubmit || sub.Continue || sub.Session != "s1" || sub.Prompt != "hi" {
		t.Fatalf("submit frame = %+v", sub)
	}
	next := func() wire.In {
		select {
		case in := <-ins:
			return in
		case <-time.After(2 * time.Second):
			t.Fatal("timeout")
			return nil
		}
	}
	if h, ok := next().(wire.History); !ok || h.Session != "s1" {
		t.Fatalf("attached at start = %+v", h)
	}
	if in := next().(wire.Text); in.Delta != "hello" || in.Session != "s1" || in.Turn != "1" {
		t.Fatalf("text = %+v", in)
	}
	if in := next().(wire.ToolCall); in.Name != "bash" || in.Summary != "ls -la" {
		t.Fatalf("tool call = %+v", in)
	}
	if in := next().(wire.ToolResult); !in.OK || in.Output != "ok" {
		t.Fatalf("tool result = %+v", in)
	}
	if in := next().(wire.Todo); in.Items[0].Status != "active" {
		t.Fatalf("todo = %+v", in)
	}
	ask := next().(wire.Ask)
	if err := l.Send(wire.Answer{AskID: ask.ID, Text: "yes"}); err != nil {
		t.Fatal(err)
	}
	ans := <-got
	if ans.Kind != cw.KindAnswer || ans.ID != "a1" || ans.Answer != "yes" || ans.Session != "s1" || ans.Turn != 1 {
		t.Fatalf("answer frame = %+v", ans)
	}
	// The foreign rejection is dropped: the turn keeps streaming and ends
	// with its own done.
	if in, ok := next().(wire.Text); !ok || in.Delta != " still going" {
		t.Fatalf("want text after a foreign rejection, got %+v", in)
	}
	if in := next().(wire.Done); in.Reason != "ok" || in.Turn != "1" {
		t.Fatalf("done = %+v", in)
	}
	// A later submit reuses the session, not continue.
	l.Send(wire.Submit{Text: "again"})
	if f := <-got; f.Continue || f.Session != "s1" {
		t.Fatalf("second submit = %+v", f)
	}
	// Our own rejection is delivered, bound to our submit.
	if in := next().(wire.Done); in.Reason != "rejected: busy" || in.Turn != "3" {
		t.Fatalf("rejected done = %+v", in)
	}
	l.mu.Lock()
	turn := l.turn
	l.mu.Unlock()
	if turn != 1 {
		t.Fatalf("rejected turn adopted: %d", turn)
	}
}

func TestLinkQueryAndNewSessionLeavesOldEvents(t *testing.T) {
	dir := t.TempDir()
	fakeServer(t, dir)
	l, err := Dial(context.Background(), Options{Dir: dir, Continue: true, Spawn: func(string) error { t.Fatal("spawned"); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	in := make(chan wire.In, 16)
	go l.Run(func(m wire.In) { in <- m })
	next := func() wire.In {
		t.Helper()
		select {
		case m := <-in:
			return m
		case <-time.After(5 * time.Second):
			t.Fatal("timeout")
		}
		return nil
	}
	next() // the history of the attach at start: the session is s1
	l.Send(wire.Query{Name: "tools"})
	if r, ok := next().(wire.Result); !ok || r.Output != "q:tools:s1" {
		t.Fatalf("result = %#v", r)
	}
	l.Send(wire.Query{Name: "poke"})
	next() // result
	if tx, ok := next().(wire.Text); !ok || tx.Delta != "from s1" {
		t.Fatalf("live s1 event = %#v", tx)
	}
	l.Send(wire.NewSession{})
	l.Send(wire.Query{Name: "poke"})
	if r, ok := next().(wire.Result); !ok || r.Output != "q:poke:" {
		t.Fatalf("result after clear = %#v", r)
	}
	l.Send(wire.Resume{ID: "missing"})
	if r, ok := next().(wire.Result); !ok || !r.Error || !strings.Contains(r.Output, "unknown session") {
		t.Fatalf("bad resume = %#v", r)
	}
	l.Send(wire.Query{Name: "end"})
	if r, ok := next().(wire.Result); !ok || r.Query != "end" {
		t.Fatalf("old session's event leaked after /clear: %#v", r)
	}
}

// A server that dies after taking a submit and comes back empty has lost the
// turn: the link must say so instead of leaving the UI waiting.
func TestLinkReportsTurnLostInServerRestart(t *testing.T) {
	lostTurnWait = 200 * time.Millisecond
	dir := t.TempDir()
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	canon, _ := portfile.Canonical(dir)
	serve := func(l net.Listener, dieOnSubmit bool) {
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			enc, dec := cw.NewEncoder(c), cw.NewDecoder(c)
			for {
				f, err := dec.Decode()
				if err != nil {
					return
				}
				switch {
				case f.Kind == cw.KindAttach:
					enc.Encode(cw.Frame{V: cw.Version, Kind: cw.KindAttached, Session: "s1", ReplyTo: f.Seq})
				case f.Kind == cw.KindSubmit && dieOnSubmit:
					c.Close()
					l.Close()
					return
				}
			}
		}()
	}
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := portfile.Write(portfile.Info{V: cw.Version, PID: os.Getpid(), Addr: l.Addr().String(), Dir: canon, Token: "tok", Started: time.Now()}); err != nil {
			t.Fatal(err)
		}
		return l
	}
	serve(listen(), true)
	spawn := func(string) error { // the "restarted" server: knows the session, has no turn
		l := listen()
		t.Cleanup(func() { l.Close() })
		serve(l, false)
		return nil
	}
	l, err := Dial(context.Background(), Options{Dir: dir, Continue: true, Spawn: spawn})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ins := make(chan wire.In, 8)
	go l.Run(func(in wire.In) { ins <- in })
	time.Sleep(100 * time.Millisecond) // attached
	if err := l.Send(wire.Submit{Text: "are you there"}); err != nil {
		t.Fatal(err)
	}
	sawNotice := false
	for {
		select {
		case in := <-ins:
			if _, ok := in.(wire.History); ok {
				continue
			}
			if n, ok := in.(wire.Notice); ok {
				sawNotice = strings.Contains(n.Text, "reconnected")
				continue
			}
			d, ok := in.(wire.Done)
			if !ok || !strings.Contains(d.Reason, "send your message again") || !sawNotice {
				t.Fatalf("got %#v (notice %v)", in, sawNotice)
			}
			return
		case <-time.After(15 * time.Second):
			t.Fatal("no report: the UI would wait forever")
		}
	}
}

// A fresh window (no session yet) whose server dies on the first submit must
// also be told, not left waiting.
func TestLinkReportsFirstSubmitLostWithoutSession(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	canon, _ := portfile.Canonical(dir)
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		portfile.Write(portfile.Info{V: cw.Version, PID: os.Getpid(), Addr: l.Addr().String(), Dir: canon, Token: "tok", Started: time.Now()})
		return l
	}
	l1 := listen()
	go func() { // takes the submit, then dies without a word
		c, err := l1.Accept()
		if err != nil {
			return
		}
		cw.NewDecoder(c).Decode()
		c.Close()
		l1.Close()
	}()
	spawn := func(string) error {
		l := listen()
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() { cw.NewDecoder(c).Decode() }()
			}
		}()
		return nil
	}
	l, err := Dial(context.Background(), Options{Dir: dir, Spawn: spawn})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ins := make(chan wire.In, 8)
	go l.Run(func(in wire.In) { ins <- in })
	l.Send(wire.Submit{Text: "first"})
	for {
		select {
		case in := <-ins:
			if d, ok := in.(wire.Done); ok {
				if !strings.Contains(d.Reason, "send your message again") {
					t.Fatalf("done = %+v", d)
				}
				return
			}
		case <-time.After(15 * time.Second):
			t.Fatal("first submit lost and never reported")
		}
	}
}
