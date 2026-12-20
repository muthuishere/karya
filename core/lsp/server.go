package lsp

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// State of a server process.
type State string

const (
	StateStopped  State = "stopped"
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateError    State = "error"
)

// maxOpenDocs bounds the documents kept open per server; the least recently
// used is closed first.
const maxOpenDocs = 50

// contentModifiedRetries is how often a request that failed with
// ContentModified is sent again (backoff, 2×backoff, 4×backoff).
const contentModifiedRetries = 3

// Server is one language-server process, started on first use.
type Server struct {
	cfg     ServerConfig
	root    string
	onDiag  func(*Server, publishParams)
	backoff time.Duration
	stderr  io.Writer

	mu       sync.Mutex
	state    State
	conn     *Conn
	cmd      *exec.Cmd
	starting chan struct{}
	restarts int
	lastErr  error
	closed   bool
	spawned  *exec.Cmd // a process still in initialize, so Shutdown can kill it

	dmu  sync.Mutex
	docs map[string]*doc // uri -> open document
	lru  *list.List      // of uri, front = most recent

	// versions mirrors each open document's version under its own lock:
	// the read loop checks it for every publish and must never wait on dmu,
	// which Sync holds while writing to the server.
	vmu      sync.Mutex
	versions map[string]int
}

type doc struct {
	version int
	text    string
	el      *list.Element
}

func newServer(cfg ServerConfig, root string, onDiag func(*Server, publishParams)) *Server {
	return &Server{cfg: cfg, root: root, onDiag: onDiag, backoff: 500 * time.Millisecond,
		stderr: io.Discard, state: StateStopped, docs: map[string]*doc{}, lru: list.New(), versions: map[string]int{}}
}

// Name is the server's declared name.
func (s *Server) Name() string { return s.cfg.Name }

// State is the process state.
func (s *Server) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *Server) startupTimeout() time.Duration {
	if s.cfg.StartupTimeout > 0 {
		return time.Duration(s.cfg.StartupTimeout) * time.Millisecond
	}
	return 30 * time.Second
}

func (s *Server) requestTimeout() time.Duration {
	if s.cfg.RequestTimeout > 0 {
		return time.Duration(s.cfg.RequestTimeout) * time.Millisecond
	}
	return 60 * time.Second
}

// ensure returns a running connection, starting the process if needed.
func (s *Server) ensure(ctx context.Context) (*Conn, error) {
	s.mu.Lock()
	for {
		if s.closed {
			s.mu.Unlock()
			return nil, fmt.Errorf("%s: server is shut down", s.cfg.Name)
		}
		switch s.state {
		case StateRunning:
			c := s.conn
			s.mu.Unlock()
			return c, nil
		case StateError:
			err := s.lastErr
			s.mu.Unlock()
			return nil, err
		case StateStarting:
			ch := s.starting
			s.mu.Unlock()
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			s.mu.Lock()
		default: // stopped
			if s.cfg.Missing != "" {
				s.state, s.lastErr = StateError, fmt.Errorf("%s: server not available: %s", s.cfg.Name, s.cfg.Missing)
				continue
			}
			s.state, s.starting = StateStarting, make(chan struct{})
			s.mu.Unlock()
			conn, cmd, err := s.start()
			s.mu.Lock()
			close(s.starting)
			if err == nil && s.closed {
				killProcGroup(cmd)
				err = fmt.Errorf("%s: server is shut down", s.cfg.Name)
			}
			if err == nil {
				select {
				case <-conn.Done(): // died right after initialize; exited() could not see it yet
					err = fmt.Errorf("%s: server exited right after starting", s.cfg.Name)
				default:
				}
			}
			if err != nil {
				s.restarts++
				s.lastErr = err
				var se *startError
				if errors.As(err, &se) || s.restarts > s.cfg.maxRestarts() {
					s.state = StateError
				} else {
					s.state = StateStopped
				}
				s.mu.Unlock()
				return nil, err
			}
			s.state, s.conn, s.cmd = StateRunning, conn, cmd
		}
	}
}

// startError is a spawn failure that retrying cannot fix.
type startError struct{ err error }

func (e *startError) Error() string { return e.err.Error() }
func (e *startError) Unwrap() error { return e.err }

func (s *Server) start() (*Conn, *exec.Cmd, error) {
	cmd := exec.Command(s.cfg.Command, s.cfg.Args...)
	cmd.Dir = s.root
	cmd.Env = os.Environ()
	for _, k := range sortedKeys(s.cfg.Env) {
		cmd.Env = append(cmd.Env, k+"="+s.cfg.Env[k])
	}
	setProcGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = s.stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, &startError{startFailure(s.cfg.Name, s.cfg.Command, err)}
	}
	s.mu.Lock()
	s.spawned = cmd
	closed := s.closed
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.spawned = nil
		s.mu.Unlock()
	}()
	if closed {
		killProcGroup(cmd)
	}
	conn := NewConn(stdout, stdin, Handlers{OnNotify: s.handleNotify, OnRequest: s.handleRequest})
	go func() {
		<-conn.Done() // read everything before Wait closes the pipe
		_ = cmd.Wait()
		s.exited(cmd)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.startupTimeout())
	defer cancel()
	var init struct {
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if err := conn.Call(ctx, "initialize", s.initializeParams(), &init); err != nil {
		killProcGroup(cmd)
		_ = stdin.Close()
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("no answer to initialize within %v", s.startupTimeout())
		}
		return nil, nil, fmt.Errorf("%s: start: %w", s.cfg.Name, err)
	}
	_ = conn.Notify("initialized", map[string]any{})
	if len(s.cfg.Settings) > 0 {
		_ = conn.Notify("workspace/didChangeConfiguration", map[string]any{"settings": s.cfg.Settings})
	}
	return conn, cmd, nil
}

// startFailure explains a spawn error by its errno.
func startFailure(name, command string, err error) error {
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s: server not available: %q not found (ENOENT)", name, command)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("%s: server not available: %q is not executable (EACCES)", name, command)
	}
	return fmt.Errorf("%s: start %q: %w", name, command, err)
}

// exited runs when the process ends. An unexpected exit counts against
// max_restarts; the next request starts it again, until the cap.
func (s *Server) exited(cmd *exec.Cmd) {
	s.mu.Lock()
	if s.cmd != cmd {
		s.mu.Unlock()
		return
	}
	s.conn, s.cmd = nil, nil
	if s.closed {
		s.state = StateStopped
	} else {
		s.restarts++
		if s.restarts > s.cfg.maxRestarts() {
			s.state = StateError
			s.lastErr = fmt.Errorf("%s: server failed: it crashed %d times (max_restarts %d)", s.cfg.Name, s.restarts, s.cfg.maxRestarts())
		} else {
			s.state = StateStopped
		}
	}
	s.mu.Unlock()
	s.dmu.Lock()
	s.docs, s.lru = map[string]*doc{}, list.New() // a new process knows no documents
	s.dmu.Unlock()
	s.vmu.Lock()
	s.versions = map[string]int{}
	s.vmu.Unlock()
}

func (s *Server) initializeParams() map[string]any {
	rootURI := PathToURI(s.root)
	return map[string]any{
		"processId":  os.Getpid(),
		"clientInfo": map[string]any{"name": "karya"},
		"rootUri":    rootURI,
		"rootPath":   s.root,
		"workspaceFolders": []any{
			map[string]any{"uri": rootURI, "name": filepath.Base(s.root)},
		},
		"initializationOptions": s.cfg.InitOptions,
		"capabilities": map[string]any{
			"general": map[string]any{"positionEncodings": []string{"utf-16"}},
			"workspace": map[string]any{
				"configuration":    true,
				"workspaceFolders": true,
				"symbol":           map[string]any{"dynamicRegistration": false},
			},
			"textDocument": map[string]any{
				"synchronization": map[string]any{"didSave": true, "dynamicRegistration": false},
				"publishDiagnostics": map[string]any{
					"relatedInformation": true, "versionSupport": true,
					"tagSupport": map[string]any{"valueSet": []int{1, 2}},
				},
				"hover":          map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
				"definition":     map[string]any{"linkSupport": true},
				"implementation": map[string]any{"linkSupport": true},
				"references":     map[string]any{},
				"documentSymbol": map[string]any{"hierarchicalDocumentSymbolSupport": true},
				"callHierarchy":  map[string]any{"dynamicRegistration": false},
			},
			"window": map[string]any{"workDoneProgress": true},
		},
	}
}

func (s *Server) handleNotify(method string, params json.RawMessage) {
	if method != "textDocument/publishDiagnostics" || !s.cfg.diagnostics() || s.onDiag == nil {
		return
	}
	var p publishParams
	if json.Unmarshal(params, &p) == nil {
		s.onDiag(s, p)
	}
}

// handleRequest answers every server-to-client request; one left
// unanswered can stall the server.
func (s *Server) handleRequest(method string, params json.RawMessage) (any, *RPCError) {
	switch method {
	case "workspace/configuration":
		var p struct {
			Items []struct {
				Section string `json:"section"`
			} `json:"items"`
		}
		_ = json.Unmarshal(params, &p)
		out := make([]any, len(p.Items))
		for i, it := range p.Items {
			out[i] = section(s.cfg.Settings, it.Section)
		}
		return out, nil
	case "workspace/workspaceFolders":
		return []any{map[string]any{"uri": PathToURI(s.root), "name": filepath.Base(s.root)}}, nil
	case "client/registerCapability", "client/unregisterCapability",
		"window/workDoneProgress/create", "window/showMessageRequest",
		"workspace/diagnostic/refresh", "workspace/semanticTokens/refresh",
		"workspace/inlayHint/refresh", "workspace/codeLens/refresh":
		return nil, nil
	case "workspace/applyEdit":
		return map[string]any{"applied": false, "failureReason": "karya's lsp tool is read-only"}, nil
	}
	return nil, &RPCError{Code: CodeMethodNotFound, Message: "karya: unsupported request " + method}
}

// section looks a dotted section ("gopls" or "a.b.c") up in settings; ""
// is the whole object, a miss is null.
func section(settings map[string]any, name string) any {
	if name == "" {
		if settings == nil {
			return nil
		}
		return settings
	}
	var cur any = settings
	for _, part := range strings.Split(name, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if cur, ok = m[part]; !ok {
			return nil
		}
	}
	return cur
}

// Request sends one request. ContentModified (-32801) is retried
// three times with doubling backoff; each attempt has request_timeout.
func (s *Server) Request(ctx context.Context, method string, params, out any) error {
	for attempt := 0; ; attempt++ {
		conn, err := s.ensure(ctx)
		if err != nil {
			return err
		}
		rctx, cancel := context.WithTimeout(ctx, s.requestTimeout())
		err = conn.Call(rctx, method, params, out)
		cancel()
		var re *RPCError
		if errors.As(err, &re) && re.Code == CodeContentModified && attempt < contentModifiedRetries {
			select {
			case <-time.After(s.backoff << attempt):
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("%s: %s: no answer within %v", s.cfg.Name, method, s.requestTimeout())
		}
		if errors.Is(err, ErrClosed) {
			return fmt.Errorf("%s: %s: the server exited", s.cfg.Name, method)
		}
		return err
	}
}

// notify sends only to a healthy server; a dead one is not restarted for a
// notification.
func (s *Server) notify(method string, params any) {
	s.mu.Lock()
	c := s.conn
	ok := s.state == StateRunning
	s.mu.Unlock()
	if ok && c != nil {
		_ = c.Notify(method, params)
	}
}

// Sync makes the server's copy of path match the disk: didOpen the first
// time, a full-text didChange when it differs, and didSave when save is
// set. registered (may be nil) runs once the new version is fixed, before
// the server hears of it. A deleted file is closed.
func (s *Server) Sync(ctx context.Context, path, lang string, save bool, registered func()) error {
	if _, err := s.ensure(ctx); err != nil {
		return err
	}
	uri := PathToURI(path)
	b, err := os.ReadFile(path)
	s.dmu.Lock()
	defer s.dmu.Unlock()
	d := s.docs[uri]
	if err != nil {
		if d != nil {
			s.lru.Remove(d.el)
			delete(s.docs, uri)
			s.setVersion(uri, 0)
			s.notify("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": uri}})
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	text := string(b)
	switch {
	case d == nil:
		for len(s.docs) >= maxOpenDocs {
			old := s.lru.Back()
			ou := old.Value.(string)
			s.lru.Remove(old)
			delete(s.docs, ou)
			s.setVersion(ou, 0)
			s.notify("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": ou}})
		}
		d = &doc{version: 1, text: text}
		d.el = s.lru.PushFront(uri)
		s.docs[uri] = d
		s.setVersion(uri, d.version)
		if registered != nil {
			registered()
		}
		s.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
			"uri": uri, "languageId": lang, "version": d.version, "text": text}})
	case d.text != text:
		d.version++
		d.text = text
		s.setVersion(uri, d.version)
		s.lru.MoveToFront(d.el)
		if registered != nil {
			registered()
		}
		s.notify("textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": d.version},
			"contentChanges": []any{map[string]any{"text": text}}})
	default:
		s.lru.MoveToFront(d.el)
		if registered != nil {
			registered()
		}
	}
	if save {
		s.notify("textDocument/didSave", map[string]any{"textDocument": map[string]any{"uri": uri}, "text": text})
	}
	return nil
}

// docVersion is the open document's version (0 = not open).
func (s *Server) docVersion(uri string) int {
	s.vmu.Lock()
	defer s.vmu.Unlock()
	return s.versions[uri]
}

func (s *Server) setVersion(uri string, v int) {
	s.vmu.Lock()
	if v == 0 {
		delete(s.versions, uri)
	} else {
		s.versions[uri] = v
	}
	s.vmu.Unlock()
}

// docText is the open document's text, if open.
func (s *Server) docText(uri string) (string, bool) {
	s.dmu.Lock()
	defer s.dmu.Unlock()
	if d := s.docs[uri]; d != nil {
		return d.text, true
	}
	return "", false
}

// Shutdown asks the server to exit, then kills its process group.
func (s *Server) Shutdown() {
	s.mu.Lock()
	s.closed = true
	conn, cmd, spawned := s.conn, s.cmd, s.spawned
	s.mu.Unlock()
	if spawned != nil {
		killProcGroup(spawned) // stuck in initialize: start() then fails fast
	}
	if conn == nil || cmd == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	if conn.Call(ctx, "shutdown", nil, nil) == nil {
		_ = conn.Notify("exit", nil)
	}
	cancel()
	select {
	case <-conn.Done():
	case <-time.After(500 * time.Millisecond):
	}
	killProcGroup(cmd) // its children (gopls runs go list) go with it
}
