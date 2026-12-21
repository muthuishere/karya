// Package ctl is the control socket of a running terminal UI: scripts and
// other agents use it (through `karya ctl`) to type, press keys, answer
// prompts and read the screen exactly as a person would.
//
// Each UI listens on a unix socket ~/.karya/run/ui-<pid>.sock and writes
// ui-<pid>.json next to it. Only the user can enter that folder: mode 0700,
// or on Windows an access list naming nobody else. The protocol is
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
// read, status, session, commands, queue or wait; Arg is its text, key name,
// menu target or condition.
type Request struct {
	Cmd    string `json:"cmd"`
	Arg    string `json:"arg,omitempty"`
	Allow  bool   `json:"allow,omitempty"`   // answer: approve (else deny)
	Always bool   `json:"always,omitempty"`  // answer: approve always
	Queue  bool   `json:"queue,omitempty"`   // send: only behind a running turn
	WaitMS int    `json:"wait_ms,omitempty"` // wait: answer after this long at the latest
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

// Waited answers a wait request: whether the condition was met in time.
type Waited struct {
	Met bool `json:"met"`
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

// CheckDir says whether a UI started now could open its control socket. It
// creates nothing in a folder that is not there yet.
func CheckDir() (detail string, err error) {
	if !Enabled() {
		return "off (KARYA_CTL=off)", nil
	}
	dir := Dir()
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
	ln, sock, err := listenIn(dir, "doctor-"+strconv.Itoa(os.Getpid())+".sock")
	if err != nil {
		return "", err
	}
	ln.Close()                     // removes the socket too
	return filepath.Dir(sock), nil // not dir when dir's path is too long
}

// Server is a listening control socket.
type Server struct {
	ln      net.Listener
	mu      sync.Mutex
	entry   Entry
	file    string
	listed  bool // the entry on disk is current
	closed  bool
	closing sync.Once
	conns   map[net.Conn]bool // open connections; true while one's request is answered
}

// Listen opens the socket for this process. handle answers each request; it
// runs on the connection's goroutine. The UI is not listed until Publish.
func Listen(folder string, handle func(Request) Response) (*Server, error) {
	dir := Dir()
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	sweep(dir)
	name := "ui-" + strconv.Itoa(os.Getpid())
	remove(filepath.Join(dir, name+".json")) // a leftover from a crashed process with our pid
	ln, sock, err := listenIn(dir, name+".sock")
	if err != nil {
		return nil, err
	}
	os.Chmod(sock, 0o600)
	s := &Server{ln: ln, entry: Entry{PID: os.Getpid(), Folder: folder, Started: time.Now().UTC(), Socket: sock},
		file: filepath.Join(dir, name+".json"), conns: map[net.Conn]bool{}}
	go s.serve(handle)
	return s, nil
}

// Publish lists this UI for `karya ctl`, or updates its session id and name.
// Call it once the UI answers requests: a script uses a UI as soon as it is
// listed. After an error the same call can be repeated.
func (s *Server) Publish(id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || (s.listed && id == s.entry.Session && name == s.entry.Name) {
		return nil
	}
	s.entry.Session, s.entry.Name = id, name
	err := s.write()
	s.listed = err == nil
	return err
}

func (s *Server) write() error {
	b, _ := json.MarshalIndent(s.entry, "", "  ")
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	err := retry(func() error { return os.Rename(tmp, s.file) })
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// Close stops listening and removes the entry and the socket. Requests that
// are being answered get up to a second to finish, so the ctl whose key quit
// the UI still hears that it worked.
func (s *Server) Close() { s.closing.Do(s.close) }

func (s *Server) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	remove(s.file)
	s.ln.Close()
	remove(s.entry.Socket)
	for deadline := time.Now().Add(time.Second); s.answering() && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		c.Close()
	}
}

func (s *Server) answering() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, busy := range s.conns {
		if busy {
			return true
		}
	}
	return false
}

func (s *Server) serve(handle func(Request) Response) {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		mark := func(busy bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.conns[c] = busy
		}
		mark(false)
		go func() {
			serve(c, handle, mark)
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.conns, c)
		}()
	}
}

// Serve answers newline-delimited requests on c until it closes.
func Serve(c io.ReadWriteCloser, handle func(Request) Response) {
	serve(c, handle, func(bool) {})
}

// serve is Serve; busy hears when a request starts and when its answer is out.
func serve(c io.ReadWriteCloser, handle func(Request) Response, busy func(bool)) {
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
		busy(true)
		err := enc.Encode(handle(req))
		busy(false)
		if err != nil {
			return
		}
	}
}

// Conn is a connection to a UI. One serves any number of requests in turn.
type Conn struct {
	c   net.Conn
	enc *json.Encoder
	dec *json.Decoder
}

// Dial connects to a UI's socket.
func Dial(sock string) (*Conn, error) {
	c, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return nil, err
	}
	return &Conn{c: c, enc: json.NewEncoder(c), dec: json.NewDecoder(c)}, nil
}

// Close ends the connection.
func (c *Conn) Close() error { return c.c.Close() }

// Call sends one request and returns the response.
func (c *Conn) Call(req Request, timeout time.Duration) (Response, error) {
	c.c.SetDeadline(time.Now().Add(timeout))
	if err := c.enc.Encode(req); err != nil {
		return Response{}, err
	}
	var r Response
	err := c.dec.Decode(&r)
	return r, err
}

// Call sends one request to the socket and returns the response.
func Call(sock string, req Request, timeout time.Duration) (Response, error) {
	c, err := Dial(sock)
	if err != nil {
		return Response{}, err
	}
	defer c.Close()
	return c.Call(req, timeout)
}

// List returns the live UIs, oldest first. An entry whose socket does not
// answer is stale: it is skipped, and its files removed once its process is
// gone. The entries are checked at the same time, so a bad one costs no more
// than its own check.
func List() []Entry {
	files, _ := filepath.Glob(filepath.Join(Dir(), "ui-*.json"))
	found := make([]*Entry, len(files))
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Go(func() { found[i] = check(f) })
	}
	wg.Wait()
	var out []Entry
	for _, e := range found {
		if e != nil {
			out = append(out, *e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// check reads one entry; nil when no UI answers for it.
func check(file string) *Entry {
	var b []byte
	err := retry(func() (err error) { b, err = os.ReadFile(file); return err })
	var e Entry
	if err != nil || json.Unmarshal(b, &e) != nil || e.Socket == "" {
		return nil
	}
	c, err := Dial(e.Socket)
	if err != nil {
		if !alive(e.PID) {
			remove(file)
			remove(e.Socket)
		}
		return nil
	}
	c.Close()
	return &e
}
