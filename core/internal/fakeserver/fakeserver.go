// Package fakeserver is an in-process stand-in for core/server used by
// client tests. It speaks wire, registers a port file, and hands each
// connection to a scripted handler.
package fakeserver

import (
	"net"
	"os"
	"sync"
	"testing"

	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/wire"
)

// Session is one accepted connection.
type Session struct {
	Dec *wire.Decoder
	Out *wire.Writer
	seq uint64
	ID  string
}

// Emit sends a server event, stamping session and the next seq.
func (s *Session) Emit(f wire.Frame) error {
	s.seq++
	f.Seq = s.seq
	if f.Session == "" {
		f.Session = s.ID
	}
	return s.Out.Send(f)
}

// Server is a running fake.
type Server struct {
	L     net.Listener
	Token string
	Dir   string
	mu    sync.Mutex
	Got   []wire.Frame // every client frame the handler read via Recv
}

// Recv reads one client frame and records it.
func (srv *Server) Recv(s *Session) (wire.Frame, error) {
	f, err := s.Dec.Decode()
	if err == nil {
		srv.mu.Lock()
		srv.Got = append(srv.Got, f)
		srv.mu.Unlock()
	}
	return f, err
}

// Frames returns a copy of recorded client frames.
func (srv *Server) Frames() []wire.Frame {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return append([]wire.Frame(nil), srv.Got...)
}

// Start listens on 127.0.0.1:0, writes the port file for dir (the caller
// must point KARYA_RUNTIME_DIR somewhere temporary) and serves handler per
// connection. Stopped at test cleanup.
func Start(t testing.TB, dir string, handler func(srv *Server, s *Session)) *Server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{L: l, Token: portfile.NewToken(), Dir: dir}
	if _, err := portfile.Write(portfile.Info{V: wire.Version, PID: os.Getpid(), Addr: l.Addr().String(), Dir: dir, Token: srv.Token}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				s := &Session{Dec: wire.NewDecoder(c), Out: wire.NewWriter(c, 1024), ID: "sess-1"}
				handler(srv, s)
				s.Out.Close()
			}()
		}
	}()
	t.Cleanup(func() { l.Close(); wg.Wait() })
	return srv
}
