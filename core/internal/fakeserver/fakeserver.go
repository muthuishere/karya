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
	// Untrusted is the answer to karya-p's "mcp_untrusted" query ("": no
	// project MCP server held back). Recv answers that query and "mcp"
	// itself, as the real server does before a submit, and records them in
	// MCP instead of Got.
	Untrusted string
	MCP       []wire.Frame
}

// Recv reads one client frame and records it. The project MCP queries are
// answered here and skipped (see Untrusted).
func (srv *Server) Recv(s *Session) (wire.Frame, error) {
	for {
		f, err := s.Dec.Decode()
		if err != nil {
			return f, err
		}
		srv.mu.Lock()
		if f.Kind == wire.KindQuery && (f.Query == "mcp_untrusted" || f.Query == "mcp") {
			srv.MCP = append(srv.MCP, f)
			out := srv.Untrusted
			if f.Query == "mcp" {
				out = "started"
			}
			srv.mu.Unlock()
			s.Emit(wire.Frame{Kind: wire.KindResult, ReplyTo: f.Seq, Query: f.Query, Output: out})
			continue
		}
		srv.Got = append(srv.Got, f)
		srv.mu.Unlock()
		return f, nil
	}
}

// MCPFrames returns a copy of the project MCP queries Recv answered.
func (srv *Server) MCPFrames() []wire.Frame {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return append([]wire.Frame(nil), srv.MCP...)
}

// SetUntrusted sets the answer to "mcp_untrusted".
func (srv *Server) SetUntrusted(note string) {
	srv.mu.Lock()
	srv.Untrusted = note
	srv.mu.Unlock()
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
