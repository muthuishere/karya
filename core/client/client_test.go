package client

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/internal/fakeserver"
	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/wire"
)

func TestLocateNone(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	if _, _, err := Locate(context.Background(), t.TempDir()); !errors.Is(err, ErrNoServer) {
		t.Fatal(err)
	}
}

func TestLocateStaleRemoved(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := t.TempDir()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close() // nothing listens now
	portfile.Write(portfile.Info{V: wire.Version, PID: 99999, Addr: addr, Dir: dir})
	if _, _, err := Locate(context.Background(), dir); !errors.Is(err, ErrNoServer) {
		t.Fatal(err)
	}
	if _, _, err := portfile.Read(dir); !errors.Is(err, portfile.ErrNotFound) {
		t.Fatal("stale file kept")
	}
}

func TestEnsureSpawnsAndStampsFrames(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := t.TempDir()
	srvc := make(chan *fakeserver.Server, 1)
	got := make(chan wire.Frame, 4)
	spawn := func(d string) error {
		go func() {
			time.Sleep(50 * time.Millisecond) // server takes a moment to come up
			srvc <- fakeserver.Start(t, d, func(srv *fakeserver.Server, s *fakeserver.Session) {
				for {
					f, err := srv.Recv(s)
					if err != nil {
						return
					}
					got <- f
					s.Emit(wire.Frame{Kind: wire.KindDone, Status: wire.StatusOK})
				}
			})
		}()
		return nil
	}
	c, err := Ensure(context.Background(), dir, spawn, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	srv := <-srvc
	var last uint64
	for i := 1; i <= 2; i++ {
		seq, err := c.Send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x"})
		if err != nil || seq == 0 || i > 1 && seq != last+1 {
			t.Fatal(seq, err)
		}
		f := <-got
		if f.Token != srv.Token || f.Seq != seq || f.V != wire.Version {
			t.Fatalf("bad stamp %+v", f)
		}
		last = seq
		r, err := c.Recv()
		if err != nil || r.Kind != wire.KindDone {
			t.Fatal(r, err)
		}
	}
}

// Every client of a session sees reply_to, so two of them must not use the
// same numbers.
func TestClientsNumberApart(t *testing.T) {
	first := func() uint64 {
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		go wire.NewDecoder(b).Decode()
		seq, err := NewConn(a, "tok").Send(wire.Frame{Kind: wire.KindQuery, Query: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	if a, b := first(), first(); a == b {
		t.Fatalf("two clients both start at %d", a)
	}
}

func TestRecvDropsReplays(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := t.TempDir()
	fakeserver.Start(t, dir, func(srv *fakeserver.Server, s *fakeserver.Session) {
		s.Out.Send(wire.Frame{Kind: wire.KindText, Session: "a", Seq: 1, Text: "1"})
		s.Out.Send(wire.Frame{Kind: wire.KindText, Session: "a", Seq: 1, Text: "dup"})
		s.Out.Send(wire.Frame{Kind: wire.KindText, Session: "a", Seq: 2, Text: "2"})
	})
	c, err := Ensure(context.Background(), dir, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	a, _ := c.Recv()
	b, _ := c.Recv()
	if a.Text != "1" || b.Text != "2" {
		t.Fatal(a.Text, b.Text)
	}
}
