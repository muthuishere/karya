// Package ctl is the control socket of a running terminal UI: scripts and
// other agents use it (through `karya ctl`) to type, press keys, answer
// prompts and read the screen exactly as a person would.
//
// Each UI listens on a unix socket ~/.karya/run/ui-<pid>.sock (mode 0600,
// directory 0700) and writes ui-<pid>.json next to it. The protocol is
// newline-delimited JSON: one Request per line, one Response per line.
// There is no TCP listener. KARYA_CTL=off turns it off.
package ctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Request is one command. Cmd is type, send, key, menu, select, answer,
// read or session; Arg is its text, key name or menu target.
type Request struct {
	Cmd    string `json:"cmd"`
	Arg    string `json:"arg,omitempty"`
	Allow  bool   `json:"allow,omitempty"`  // answer: approve (else deny)
	Always bool   `json:"always,omitempty"` // answer: approve always
	Queue  bool   `json:"queue,omitempty"`  // send: only behind a running turn
}

// Response is the answer: OK with Data, or an Error.
type Response struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// Reply builds an OK response holding v.
func Reply(v any) Response {
	if v == nil {
		return Response{OK: true}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return Fail(err)
	}
	return Response{OK: true, Data: b}
}

// Fail builds an error response.
func Fail(err error) Response { return Response{Error: err.Error()} }

// Entry is a running UI's registry record.
type Entry struct {
	PID     int       `json:"pid"`
	Folder  string    `json:"folder"`
	Session string    `json:"session"`
	Name    string    `json:"session_name,omitempty"`
	Started time.Time `json:"started"`
	Socket  string    `json:"socket"`
}

// Enabled reports whether the control socket is on (KARYA_CTL != off).
func Enabled() bool { return !strings.EqualFold(os.Getenv("KARYA_CTL"), "off") }

// Dir is where the sockets and entries live: ~/.karya/run.
func Dir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, ".karya", "run")
}

// maxSocketPath is the longest unix socket path every supported system takes
// (macOS: 104 bytes with the final zero).
const maxSocketPath = 103

// CheckDir says whether a UI started now could open its control socket. It
// creates nothing in a folder that is not there yet.
func CheckDir() (detail string, err error) {
	if !Enabled() {
		return "off (KARYA_CTL=off)", nil
	}
	dir := Dir()
	if n := len(filepath.Join(dir, "ui-9999999.sock")); n > maxSocketPath {
		return "", fmt.Errorf("%s is too long for a unix socket (%d bytes, limit %d): use a shorter home folder", dir, n, maxSocketPath)
	}
	st, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return dir + " (created when a UI starts)", nil
	}
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	sock := filepath.Join(dir, "doctor-"+strconv.Itoa(os.Getpid())+".sock")
	os.Remove(sock)
	ln, err := listen(sock)
	if err != nil {
		return "", err
	}
	ln.Close()
	os.Remove(sock)
	return dir, nil
}

// Server is a listening control socket.
type Server struct {
	ln     net.Listener
	mu     sync.Mutex
	entry  Entry
	file   string
	done   chan struct{}
	closed bool
}

// Done is closed when the server closes.
func (s *Server) Done() <-chan struct{} { return s.done }

// Listen opens the socket for this process and writes its entry. handle
// answers each request; it runs on the connection's goroutine.
func Listen(folder string, handle func(Request) Response) (*Server, error) {
	dir := Dir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	os.Chmod(dir, 0o700)
	pid := os.Getpid()
	sock := filepath.Join(dir, "ui-"+strconv.Itoa(pid)+".sock")
	os.Remove(sock) // a leftover from a crashed process with our pid
	ln, err := listen(sock)
	if err != nil {
		return nil, err
	}
	os.Chmod(sock, 0o600)
	s := &Server{ln: ln, entry: Entry{PID: pid, Folder: folder, Started: time.Now().UTC(), Socket: sock},
		file: filepath.Join(dir, "ui-"+strconv.Itoa(pid)+".json"), done: make(chan struct{})}
	if err := s.write(); err != nil {
		ln.Close()
		os.Remove(sock)
		return nil, err
	}
	go s.serve(handle)
	return s, nil
}

// SetSession records the session id and name as they change.
func (s *Server) SetSession(id, name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || (id == s.entry.Session && name == s.entry.Name) {
		return
	}
	s.entry.Session, s.entry.Name = id, name
	s.write()
}

func (s *Server) write() error {
	b, _ := json.MarshalIndent(s.entry, "", "  ")
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

// Close stops listening and removes the socket and the entry.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	close(s.done)
	s.ln.Close()
	os.Remove(s.entry.Socket)
	os.Remove(s.file)
}

func (s *Server) serve(handle func(Request) Response) {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go Serve(c, handle)
	}
}

// Serve answers newline-delimited requests on c until it closes.
func Serve(c io.ReadWriteCloser, handle func(Request) Response) {
	defer c.Close()
	dec := json.NewDecoder(c)
	enc := json.NewEncoder(c) // Encode ends each value with a newline
	for {
		var req Request
		if err := dec.Decode(&req); err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				enc.Encode(Fail(fmt.Errorf("bad request: %w", err)))
			}
			return
		}
		if err := enc.Encode(handle(req)); err != nil {
			return
		}
	}
}

// Call sends one request to the socket and returns the response.
func Call(sock string, req Request, timeout time.Duration) (Response, error) {
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return Response{}, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return Response{}, err
	}
	var r Response
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		return Response{}, err
	}
	return r, nil
}

// List returns the live UIs, oldest first. An entry whose socket does not
// answer is stale: it is skipped, and its files removed once its process is
// gone.
func List() []Entry {
	files, _ := filepath.Glob(filepath.Join(Dir(), "ui-*.json"))
	var out []Entry
	for _, f := range files {
		b, err := os.ReadFile(f)
		var e Entry
		if err != nil || json.Unmarshal(b, &e) != nil || e.Socket == "" {
			continue
		}
		c, err := net.DialTimeout("unix", e.Socket, time.Second)
		if err != nil {
			if !alive(e.PID) {
				os.Remove(f)
				os.Remove(e.Socket)
			}
			continue
		}
		c.Close()
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// listen opens a unix-domain socket. Windows 10 and later have AF_UNIX too,
// so one implementation serves every platform.
func listen(path string) (net.Listener, error) { return net.Listen("unix", path) }
