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

// attachServer answers every attach with reply, and passes on what it got.
func attachServer(t *testing.T, dir string, reply func(cw.Frame) []cw.Frame) chan cw.Frame {
	t.Helper()
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	canon, _ := portfile.Canonical(dir)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if _, err := portfile.Write(portfile.Info{V: cw.Version, PID: os.Getpid(), Addr: ln.Addr().String(), Dir: canon, Token: "tok", Started: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got := make(chan cw.Frame, 32)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				dec, enc := cw.NewDecoder(c), cw.NewEncoder(c)
				for {
					f, err := dec.Decode()
					if err != nil {
						return
					}
					got <- f
					if f.Kind == cw.KindAttach {
						for _, r := range reply(f) {
							r.V, r.ReplyTo = cw.Version, f.Seq
							enc.Encode(r)
						}
					}
				}
			}()
		}
	}()
	return got
}

func attachedWithPast(f cw.Frame) []cw.Frame {
	return []cw.Frame{{Kind: cw.KindAttached, Session: "s9", Past: []cw.Line{{Role: "user", Text: "old prompt"}}}}
}

func dialIn(t *testing.T, o Options) (*Link, error) {
	t.Helper()
	o.Spawn = func(string) error { t.Fatal("spawned"); return nil }
	return Dial(context.Background(), o)
}

func firstIn(t *testing.T, l *Link) wire.In {
	t.Helper()
	ins := make(chan wire.In, 16)
	go l.Run(func(in wire.In) { ins <- in })
	select {
	case in := <-ins:
		return in
	case <-time.After(3 * time.Second):
		t.Fatal("nothing delivered")
		return nil
	}
}

func TestResumeDeliversSessionAndHistoryAtStart(t *testing.T) {
	dir := t.TempDir()
	got := attachServer(t, dir, attachedWithPast)
	l, err := dialIn(t, Options{Dir: dir, Resume: "s9"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if a := <-got; !a.History || a.Session != "s9" {
		t.Fatalf("attach = %+v", a)
	}
	if l.Resumed() != "s9" {
		t.Fatalf("resumed = %q", l.Resumed())
	}
	h, ok := firstIn(t, l).(wire.History)
	if !ok || h.Session != "s9" || len(h.Lines) != 1 || !strings.Contains(h.Note, "resumed session s9") {
		t.Fatalf("history = %+v", h)
	}
}

func TestResumeUnknownSessionFails(t *testing.T) {
	dir := t.TempDir()
	attachServer(t, dir, func(cw.Frame) []cw.Frame {
		return []cw.Frame{{Kind: cw.KindDone, Status: cw.StatusRejected, Error: `unknown session "nope"`}}
	})
	l, err := dialIn(t, Options{Dir: dir, Resume: "nope"})
	if err == nil {
		l.Close()
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), `unknown session "nope"`) {
		t.Fatal(err)
	}
}

// -c with nothing to continue says so, and the first prompt starts a session.
func TestContinueWithNoSessionStartsANewOne(t *testing.T) {
	dir := t.TempDir()
	got := attachServer(t, dir, func(cw.Frame) []cw.Frame {
		return []cw.Frame{{Kind: cw.KindDone, Status: cw.StatusRejected, Error: "no session to continue"}}
	})
	l, err := dialIn(t, Options{Dir: dir, Continue: true})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	<-got
	if l.Resumed() != "" {
		t.Fatal("nothing was resumed")
	}
	if n, ok := firstIn(t, l).(wire.Notice); !ok || !strings.Contains(n.Text, "no earlier session") {
		t.Fatalf("notice = %#v", n)
	}
	if err := l.Send(wire.Submit{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if s := <-got; s.Continue || s.Session != "" {
		t.Fatalf("submit = %+v", s)
	}
}

// /resume asks for the history too.
func TestSlashResumeAsksForHistory(t *testing.T) {
	dir := t.TempDir()
	got := attachServer(t, dir, attachedWithPast)
	l, err := dialIn(t, Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.Send(wire.Resume{ID: "s9"}); err != nil {
		t.Fatal(err)
	}
	if a := <-got; !a.History {
		t.Fatalf("attach = %+v", a)
	}
	h, ok := firstIn(t, l).(wire.History)
	if !ok || h.Note != "" || len(h.Lines) != 1 {
		t.Fatalf("history = %+v", h)
	}
}
