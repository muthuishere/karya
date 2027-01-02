// Package server is the per-folder background server: 127.0.0.1 TCP, NDJSON
// frames from core/wire, sessions, and one Toolnexus turn at a time per
// session.
//
// Rules it keeps:
//   - one active turn per session; a second submit gets done{rejected,busy}
//     with its own turn number and reply_to, and the active turn keeps going
//   - a bad token, a malformed frame or an unexpected kind closes that
//     connection only (logged here, nothing sent); a stale answer is dropped
//   - one writer goroutine per connection (wire.Writer); a client that stops
//     reading is dropped instead of blocking the turn
//   - closing a connection detaches it; the turn keeps running
//   - cancel is idempotent and cancels the turn's context, which Toolnexus
//     carries into the HTTP request and the running tool's process group
//   - done is sent only after Toolnexus saved the transcript (or failed)
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/wire"
)

// Sessions lists stored session ids, newest first. Continue takes the first.
type Sessions interface {
	IDs() ([]string, error)
}

// SessionsFunc adapts a function.
type SessionsFunc func() ([]string, error)

func (f SessionsFunc) IDs() ([]string, error) { return f() }

// Server serves one working directory.
type Server struct {
	Root     string   // the folder served (for relative watch paths and message labels)
	Token    string   // attach nonce from the port file; required on every frame
	Sessions Sessions // stored sessions for continue/resume
	NewID    func() string
	// QueueDepth is each connection's outbound frame queue; a client that lets
	// it fill is disconnected. 0 means 4096.
	QueueDepth int

	ready    chan struct{}
	engine   Engine
	readyErr error
	readyMu  sync.Once

	mu       sync.Mutex
	sessions map[string]*session
	conns    map[*conn]struct{}
	ln       net.Listener
	closed   bool
	turns    sync.WaitGroup
	running  int // active turns
	w        watches
	lastBusy time.Time // when the last connection or turn ended
	baseCtx  context.Context
	stopAll  context.CancelFunc
}

// New returns a server that accepts connections immediately and runs turns
// once SetEngine is called.
func New(token string, sessions Sessions) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{Token: token, Sessions: sessions, NewID: newID, ready: make(chan struct{}),
		sessions: map[string]*session{}, conns: map[*conn]struct{}{}, baseCtx: ctx, stopAll: cancel, lastBusy: time.Now()}
}

// SetEngine marks config ready. A non-nil err makes every turn finish with
// done/error carrying it (a configured backend that failed is never silently
// skipped). Only the first call counts.
func (s *Server) SetEngine(e Engine, err error) {
	s.readyMu.Do(func() {
		s.engine, s.readyErr = e, err
		if e == nil && err == nil {
			s.readyErr = errors.New("no engine")
		}
		close(s.ready)
	})
}

// Listen binds 127.0.0.1:0.
func Listen() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }

// Serve accepts until the listener closes.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()
	for {
		c, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			return err
		}
		go s.handle(c)
	}
}

// contextWindow is the engine's window, for the usage frame (0 = unknown).
func (s *Server) contextWindow(session string) int {
	eng := s.engineReady() // a /context query can arrive before the engine has started
	if w, ok := eng.(interface{ ContextWindowFor(string) int }); ok {
		return w.ContextWindowFor(session)
	}
	if w, ok := eng.(interface{ ContextWindow() int }); ok {
		return w.ContextWindow()
	}
	return 0
}

// contextParts is the engine's estimated split of the session's context.
func (s *Server) contextParts(session string) []wire.UsagePart {
	if w, ok := s.engineReady().(interface {
		ContextParts(string, int) []wire.UsagePart
	}); ok {
		return w.ContextParts(session, s.lastContext(session))
	}
	return nil
}

// lastContext is the context the session's newest model call sent, as the
// provider reported it (0 = unknown).
// turnUsage is session's turn usage summed per call by the engine, else
// ToolNexus's own sum (fallback).
func (s *Server) turnUsage(session string, fallback tn.Usage) tn.Usage {
	if w, ok := s.engineReady().(interface {
		TurnUsage(string) (tn.Usage, bool)
	}); ok {
		if u, ok := w.TurnUsage(session); ok {
			return u
		}
	}
	return fallback
}

func (s *Server) lastContext(session string) int {
	if w, ok := s.engineReady().(interface{ LastContext(string) int }); ok {
		return w.LastContext(session)
	}
	return 0
}

// IdleFor reports how long the server has had no connection and no running
// turn; 0 while anything is attached or running.
func (s *Server) IdleFor() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) > 0 || s.running > 0 || dreaming.Load() > 0 {
		return 0
	}
	if s.activeWatches() > 0 {
		return 0 // a watch is work in progress
	}
	return time.Since(s.lastBusy)
}

// Shutdown stops accepting, cancels every turn and waits up to timeout for
// them to end.
func (s *Server) Shutdown(timeout time.Duration) {
	s.mu.Lock()
	s.closed = true
	if s.ln != nil {
		s.ln.Close()
	}
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	s.stopAll()
	done := make(chan struct{})
	go func() { s.turns.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
	}
	for _, c := range conns {
		c.close()
	}
}

// ---- connections ----

type conn struct {
	nc           net.Conn
	out          *wire.Writer
	once         sync.Once
	mu           sync.Mutex
	sessions     map[string]struct{} // attached sessions
	threadFilter map[string]string   // session -> ThreadID filter ("" = all frames)
	last         string              // session of the latest submit
	planned      chan struct{}       // closed once every plan query so far took effect (read loop only)
}

func (c *conn) matchesThread(session, threadID string) bool {
	c.mu.Lock()
	want := c.threadFilter[session]
	c.mu.Unlock()
	return want == "" || want == threadID
}

func (c *conn) close() {
	c.once.Do(func() {
		c.nc.Close()
		go c.out.Close() // never wait on a stuck peer here
	})
}

func (s *Server) handle(nc net.Conn) {
	c := &conn{nc: nc, sessions: map[string]struct{}{}}
	depth := s.QueueDepth
	if depth == 0 {
		depth = 4096
	}
	c.out = wire.NewWriter(nc, depth)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		nc.Close()
		return
	}
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	defer s.detach(c)

	dec := wire.NewDecoder(nc)
	for {
		f, err := dec.Decode()
		if err != nil {
			if wire.Recoverable(err) {
				log.Printf("karyad: closing connection %s: %v", nc.RemoteAddr(), err)
				return
			}
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				log.Printf("karyad: connection read: %v", err)
			}
			return
		}
		if subtle.ConstantTimeCompare([]byte(f.Token), []byte(s.Token)) != 1 {
			log.Printf("karyad: closing connection %s: bad or missing token", nc.RemoteAddr()) // never log the token
			return
		}
		switch f.Kind {
		case wire.KindSubmit:
			if c.planned != nil { // a prompt runs in the mode set before it
				<-c.planned
				c.planned = nil
			}
			s.submit(c, f)
		case wire.KindCancel:
			s.cancel(c, f)
		case wire.KindAnswer:
			s.answer(c, f)
		case wire.KindAttach:
			s.attach(c, f)
		case wire.KindQuery:
			s.query(c, f)
		default:
			log.Printf("karyad: closing connection %s: unexpected kind %q from client", nc.RemoteAddr(), f.Kind)
			return
		}
	}
}

// send queues one frame; a full queue drops the connection (detach, not
// cancel).
func (c *conn) send(s *Server, f wire.Frame) {
	if err := c.out.Send(f); err != nil {
		if errors.Is(err, wire.ErrQueueFull) {
			log.Printf("karyad: session %s: dropping slow client", f.Session)
		}
		c.close()
	}
}

// detach removes c from every session. Turns keep running.
func (s *Server) detach(c *conn) {
	c.close()
	s.mu.Lock()
	delete(s.conns, c)
	s.lastBusy = time.Now()
	s.mu.Unlock()
	c.mu.Lock()
	ids := make([]string, 0, len(c.sessions))
	for id := range c.sessions {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	for _, id := range ids {
		if ss := s.lookup(id); ss != nil {
			ss.mu.Lock()
			delete(ss.subs, c)
			ss.mu.Unlock()
		}
	}
}

// ---- sessions and turns ----

type session struct {
	id     string
	mu     sync.Mutex
	subs   map[*conn]struct{}
	seq    uint64
	turnNo int64
	active *turn
	usage  *wire.Usage   // newest usage frame, for /context
	queue  []queued      // submits waiting behind active, oldest first
	retry  chan struct{} // /retry ends a rate-limit wait (fallback.go)
	state  string        // last state emitted (wire.StateIdle, ...); "" = idle, never ran

	// past is the saved conversation from before this process's first turn
	// here (history.go).
	past    []wire.Line
	pastSet bool

	// Replay buffer for attach: the newest emitted frames, bounded by count
	// and bytes. evicted is the seq of the newest frame dropped from it.
	buf      []wire.Frame
	bufBytes int
	evicted  uint64
}

// firstSeq is where a session's event numbers start in this process. Clients
// drop numbers they have already seen, so a restarted server must go on above
// every number the one before it used. The clock does that with nothing saved,
// and stays exact in a JSON number.
func firstSeq() uint64 { return uint64(time.Now().UnixMicro()) }

// Replay limits per session.
const (
	replayFrames = 2048 // below the default outbound queue (4096)
	replayBytes  = 16 << 20
)

func frameSize(f wire.Frame) int {
	return 256 + len(f.Text) + len(f.Args) + len(f.Output) + len(f.Patch) + len(f.Question) + len(f.Summary) + 64*len(f.Todos)
}

// remember appends f to the replay buffer; caller holds ss.mu.
func (ss *session) remember(f wire.Frame) {
	ss.buf = append(ss.buf, f)
	ss.bufBytes += frameSize(f)
	for len(ss.buf) > 1 && (len(ss.buf) > replayFrames || ss.bufBytes > replayBytes) {
		ss.bufBytes -= frameSize(ss.buf[0])
		ss.evicted = ss.buf[0].Seq
		ss.buf[0] = wire.Frame{}
		ss.buf = ss.buf[1:]
	}
}

// queued is a submit accepted while a turn was running.
type queued struct {
	no           int64
	seq          uint64 // the submitter's frame seq, 0 when not a submit
	prompt, mode string
	line         string       // the prompt as its sender wrote it, for the frames
	notes        []string     // said when the turn starts: images that could not be attached
	images       []string     // the files its sender, a person, named (TurnHooks.Images)
	cmd          *CommandTurn // a user command's narrowing and model (commands.go)
	end          func()       // see turn.end
}

// maxQueue bounds waiting submits per session; past it a submit is refused
// as busy.
const maxQueue = 8

type turn struct {
	no     int64
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	asks   map[string]chan tn.Answer // pending asks by id
	cmd    *CommandTurn              // set when the turn runs a user command
	notes  []string                  // notices the turn opens with
	images []string                  // TurnHooks.Images
	end    func()                    // runs when the turn is over (injectTurn)
}

func (s *Server) lookup(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *Server) sessionFor(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.sessions[id]
	if ss == nil {
		ss = &session{id: id, subs: map[*conn]struct{}{}, seq: firstSeq()}
		s.sessions[id] = ss
	}
	return ss
}

// emit stamps session, turn and the session seq and sends to every attached
// connection. Holding ss.mu keeps seq order equal to send order.
func (s *Server) emit(ss *session, f wire.Frame) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	s.emitLocked(ss, f)
}

// emitLocked is emit with ss.mu already held.
func (s *Server) emitLocked(ss *session, f wire.Frame) {
	ss.seq++
	f.Session, f.Seq = ss.id, ss.seq
	if f.Kind == wire.KindUsage && f.Usage != nil && f.Parent == "" { // a sub-agent's is not the session's context
		u := *f.Usage
		ss.usage = &u
	}
	ss.remember(f)
	for c := range ss.subs {
		if c.matchesThread(ss.id, f.ThreadID) {
			c.send(s, f)
		}
	}
}

// EmitThreadLifecycle broadcasts a thread lifecycle frame on session's stream.
func (s *Server) EmitThreadLifecycle(session, threadID string, kind wire.Kind, status, text string) {
	if s == nil || session == "" || !validID(session) {
		return
	}
	ss := s.sessionFor(session)
	s.emit(ss, wire.Frame{
		Kind:     kind,
		ThreadID: threadID,
		Status:   status,
		Text:     text,
	})
}

func (s *Server) resolve(f wire.Frame) (string, error) {
	switch {
	case f.Session != "":
		if !validID(f.Session) {
			return "", errors.New("invalid session id")
		}
		if s.lookup(f.Session) != nil {
			return f.Session, nil
		}
		ids, err := s.Sessions.IDs()
		if err != nil {
			return "", err
		}
		for _, id := range ids {
			if id == f.Session {
				return id, nil
			}
		}
		return "", fmt.Errorf("unknown session %q", f.Session)
	case f.Continue:
		ids, err := s.Sessions.IDs()
		if err != nil {
			return "", err
		}
		if len(ids) == 0 {
			return "", errors.New("no session to continue")
		}
		return ids[0], nil
	default:
		return s.NewID(), nil
	}
}

// reject answers a refused submit with done{rejected} to the submitter only,
// correlated by reply_to. It never touches a running turn.
func (s *Server) reject(c *conn, f wire.Frame, reason string) {
	c.send(s, wire.Frame{Kind: wire.KindDone, Status: wire.StatusRejected, Error: reason, ReplyTo: f.Seq})
}

func (s *Server) submit(c *conn, f wire.Frame) {
	if strings.TrimSpace(f.Prompt) == "" {
		s.reject(c, f, "empty prompt")
		return
	}
	// A user command expands here, so every client runs it the same way;
	// the frames carry the line as typed, never the (possibly huge) expansion.
	line, notes, images := f.Prompt, []string(nil), []string(nil)
	for _, p := range f.Images {
		images = append(images, realPath(p))
	}
	if f.Typed {
		line, notes = AttachMentions([]string{s.Root}, line)
		images = append(images, PromptImages(line)...)
	}
	prompt, cmd, err := s.expandSubmit(line)
	if err == nil && prompt != line {
		err = s.promptExpanded(f.Session, f.Prompt, prompt) // UserPromptExpansion hooks
	}
	if err != nil {
		s.reject(c, f, err.Error())
		return
	}
	id, err := s.resolve(f)
	if err != nil {
		s.reject(c, f, err.Error())
		return
	}
	if e, ok := s.engineReady().(*Toolnexus); ok {
		e.mail(id).userSpoke("") // the agents' message limits start over (mailbox.go)
	}
	ss := s.sessionFor(id)
	c.mu.Lock()
	c.sessions[id] = struct{}{}
	c.last = id
	c.mu.Unlock()

	ss.mu.Lock()
	ss.subs[c] = struct{}{}
	if ss.active != nil {
		ss.turnNo++
		if len(ss.queue) >= maxQueue {
			// Its own turn number, so it can never be mistaken for the
			// active turn's end; sent to the submitter only.
			ss.seq++
			busy := wire.Frame{Kind: wire.KindDone, Session: id, Seq: ss.seq, Turn: ss.turnNo, Status: wire.StatusRejected, Error: wire.ReasonBusy, ReplyTo: f.Seq}
			ss.mu.Unlock()
			c.send(s, busy)
			return
		}
		// Runs after the active turn (and anything queued before it). Every
		// watcher sees it; reply_to tells the submitter it is theirs.
		ss.queue = append(ss.queue, queued{no: ss.turnNo, seq: f.Seq, prompt: prompt, mode: f.Mode, line: f.Prompt, notes: notes, images: images, cmd: cmd})
		s.emitLocked(ss, wire.Frame{Kind: wire.KindQueued, Turn: ss.turnNo, ReplyTo: f.Seq, Position: len(ss.queue), Text: f.Prompt})
		ss.mu.Unlock()
		return
	}
	ss.turnNo++
	t := s.startLocked(ss, ss.turnNo)
	if t != nil { // the prompt as an event: replays and other terminals show what was asked
		t.cmd, t.notes, t.images = cmd, notes, images
		s.emitLocked(ss, wire.Frame{Kind: wire.KindQueued, Turn: t.no, ReplyTo: f.Seq, Position: 0, Text: f.Prompt})
	}
	ss.mu.Unlock()
	if t != nil {
		go s.run(ss, t, prompt, f.Mode)
	}
}

// Inject starts a turn in session id from inside the server (a watch that
// fired, a message from another agent): queued behind a running turn like a
// submit. Every watcher sees a queued frame carrying the prompt (position 0 =
// starting now). It returns the turn number, or an error when the queue is
// full or the server is closing.
func (s *Server) Inject(id, prompt, mode string) (int64, error) {
	return s.injectTurn(id, prompt, mode, nil)
}

// injectTurn is Inject; end (may be nil) runs once the turn is over, also
// when it never ran: cancelled in the queue, or refused before the engine.
func (s *Server) injectTurn(id, prompt, mode string, end func()) (int64, error) {
	ss := s.sessionFor(id)
	ss.mu.Lock()
	ss.turnNo++
	no := ss.turnNo
	if ss.active != nil {
		if len(ss.queue) >= maxQueue {
			ss.mu.Unlock()
			return 0, errors.New("session busy: queue full")
		}
		ss.queue = append(ss.queue, queued{no: no, prompt: prompt, mode: mode, line: prompt, end: end})
		s.emitLocked(ss, wire.Frame{Kind: wire.KindQueued, Turn: no, Position: len(ss.queue), Text: prompt})
		ss.mu.Unlock()
		return no, nil
	}
	t := s.startLocked(ss, no)
	if t == nil {
		ss.mu.Unlock()
		return 0, errors.New("server closing")
	}
	t.end = end
	s.emitLocked(ss, wire.Frame{Kind: wire.KindQueued, Turn: no, Position: 0, Text: prompt})
	ss.mu.Unlock()
	go s.run(ss, t, prompt, mode)
	return no, nil
}

// startLocked makes turn no the session's active turn; nil when the server
// is shutting down. Caller holds ss.mu.
func (s *Server) startLocked(ss *session, no int64) *turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.turns.Add(1)
	s.running++
	ctx, cancel := context.WithCancel(s.baseCtx)
	t := &turn{no: no, ctx: ctx, cancel: cancel, asks: map[string]chan tn.Answer{}}
	ss.active = t
	return t
}

// attach subscribes c to an existing session (by id, or the newest with
// continue) without starting a turn. It answers with attached{session, turn
// of the active turn or 0, since = latest seq}, then replays buffered events
// with seq > f.Since, all under the session lock so no live event slips in
// between. Truncated is set when some of those events were already evicted.
func (s *Server) attach(c *conn, f wire.Frame) {
	if f.Session == "" && !f.Continue {
		s.reject(c, f, "attach needs a session or continue")
		return
	}
	id, err := s.resolve(f)
	if err != nil {
		s.reject(c, f, err.Error())
		return
	}
	ss := s.sessionFor(id)
	c.mu.Lock()
	c.sessions[id] = struct{}{}
	if f.ThreadID != "" {
		if c.threadFilter == nil {
			c.threadFilter = map[string]string{}
		}
		c.threadFilter[id] = f.ThreadID
	} else if c.threadFilter != nil {
		delete(c.threadFilter, id)
	}
	c.last = id
	c.mu.Unlock()

	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.subs[c] = struct{}{}
	a := wire.Frame{Kind: wire.KindAttached, Session: id, ThreadID: f.ThreadID, Since: ss.seq, ReplyTo: f.Seq, Truncated: f.Since < ss.evicted, State: ss.stateNow()}
	if ss.active != nil {
		a.Turn = ss.active.no
	}
	if f.History && f.ThreadID == "" {
		a.Past = s.pastLocked(ss)
	}
	c.send(s, a)
	for _, b := range ss.buf {
		if b.Seq > f.Since && c.matchesThread(id, b.ThreadID) {
			c.send(s, b)
		}
	}
}

func (s *Server) cancel(c *conn, f wire.Frame) {
	id := f.Session
	if id == "" {
		c.mu.Lock()
		id = c.last
		c.mu.Unlock()
	}
	ss := s.lookup(id)
	if ss == nil {
		return // nothing to cancel: idempotent
	}
	// Cancel without a turn (Esc) stops the active turn and drops everything
	// queued; with a turn it stops just that one, running or queued. A dropped
	// queued turn ends with its own done{cancelled}.
	ss.mu.Lock()
	t := ss.active
	kept := ss.queue[:0]
	var ends []func()
	for _, q := range ss.queue {
		if f.Turn == 0 || f.Turn == q.no {
			if q.end != nil {
				ends = append(ends, q.end)
			}
			s.emitLocked(ss, wire.Frame{Kind: wire.KindDone, Turn: q.no, Status: wire.StatusCancelled})
			continue
		}
		kept = append(kept, q)
	}
	ss.queue = kept
	ss.mu.Unlock()
	for _, end := range ends {
		end()
	}
	if t != nil && (f.Turn == 0 || f.Turn == t.no) {
		t.cancel()
	}
}

// answer resolves a pending ask. An answer that matches no pending ask
// (session, turn and id) is logged and dropped; nothing is sent and the live
// turn continues.
func (s *Server) answer(c *conn, f wire.Frame) {
	stale := func() {
		log.Printf("karyad: dropping stale answer (session %q turn %d ask %q)", f.Session, f.Turn, f.ID)
	}
	ss := s.lookup(f.Session)
	if ss == nil {
		stale()
		return
	}
	ss.mu.Lock()
	t := ss.active
	ss.mu.Unlock()
	if t == nil || (f.Turn != 0 && f.Turn != t.no) {
		stale()
		return
	}
	t.mu.Lock()
	ch, ok := t.asks[f.ID]
	delete(t.asks, f.ID)
	t.mu.Unlock()
	if !ok {
		stale()
		return
	}
	// For a question, any answer but "no" is one. A permission ask is read
	// more strictly, by waitFor, which knows the request's kind.
	a := strings.TrimSpace(f.Answer)
	ok = a != "" && !strings.EqualFold(a, "no")
	ans := tn.Answer{ID: f.ID, Ok: ok, Data: map[string]any{"value": f.Answer}}
	if !ok {
		ans.Reason = "declined"
	}
	ch <- ans // buffered 1
}

// waitFor bridges a Toolnexus suspension to an ask frame. Cancel resolves it
// as not ok; it never approves.
func (s *Server) waitFor(ss *session, t *turn) func(tn.Request) (tn.Answer, error) {
	return func(r tn.Request) (tn.Answer, error) {
		ch := make(chan tn.Answer, 1)
		t.mu.Lock()
		t.asks[r.ID] = ch
		t.mu.Unlock()
		var opts []string
		if raw, ok := r.Data["options"].([]any); ok {
			for _, o := range raw {
				opts = append(opts, fmt.Sprint(o))
			}
		}
		ss.mu.Lock()
		s.emitLocked(ss, wire.Frame{Kind: wire.KindAsk, Turn: t.no, ID: r.ID, Question: r.Prompt, Options: opts})
		s.setStateLocked(ss, t.no, wire.StateInputNeeded)
		ss.mu.Unlock()
		s.notifyInput(t.ctx, ss.id, r.Prompt)
		defer s.askDone(ss, t)
		var expired <-chan time.Time
		if d, ok := r.Data[askExpires].(time.Duration); ok && d > 0 {
			timer := time.NewTimer(d)
			defer timer.Stop()
			expired = timer.C
		}
		select {
		case <-expired:
			t.mu.Lock()
			_, open := t.asks[r.ID]
			delete(t.asks, r.ID)
			t.mu.Unlock()
			if !open { // answered at the last moment
				a := <-ch
				if r.Kind == "approval" || r.Kind == "permission" {
					a = approvalAnswer(a)
				}
				return a, nil
			}
			ss.mu.Lock()
			s.emitLocked(ss, wire.Frame{Kind: wire.KindNotice, Turn: t.no, ID: r.ID, Text: "the question was not answered in time, so it was refused: " + clip(r.Prompt, 200)})
			ss.mu.Unlock()
			return tn.Answer{ID: r.ID, Ok: false, Reason: "not answered"}, nil
		case a := <-ch:
			if r.Kind == "approval" || r.Kind == "permission" {
				a = approvalAnswer(a) // only an explicit allow approves
			}
			return a, nil
		case <-t.ctx.Done():
			t.mu.Lock()
			delete(t.asks, r.ID)
			t.mu.Unlock()
			return tn.Answer{ID: r.ID, Ok: false, Reason: "cancelled"}, t.ctx.Err()
		}
	}
}

func (s *Server) run(ss *session, t *turn, prompt, mode string) {
	defer s.turns.Done()
	ss.mu.Lock()
	s.setStateLocked(ss, t.no, wire.StateWorking)
	ss.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running--
		s.lastBusy = time.Now()
		s.mu.Unlock()
	}()
	s.keepPast(ss)
	status, msg := s.drive(ss, t, prompt, mode)
	t.cancel()
	if t.end != nil {
		t.end()
	}
	// done and the hand-off to the next queued submit happen under one lock,
	// so no submit can slip in between and jump the queue.
	ss.mu.Lock()
	ss.active = nil
	// idle goes out before done, so a client that stops reading at done
	// (karya -p, stream-json) has seen it. No submit can come in between.
	if len(ss.queue) == 0 {
		s.setStateLocked(ss, t.no, wire.StateIdle)
	}
	s.emitLocked(ss, wire.Frame{Kind: wire.KindDone, Turn: t.no, Status: status, Error: msg})
	var next *turn
	var q queued
	if len(ss.queue) > 0 {
		q = ss.queue[0]
		ss.queue = ss.queue[1:]
		next = s.startLocked(ss, q.no)
		if next != nil {
			next.cmd, next.notes, next.images, next.end = q.cmd, q.notes, q.images, q.end
			// The queued prompt starts now: say so, or a UI that counted it as
			// waiting never drops it from its queue.
			s.emitLocked(ss, wire.Frame{Kind: wire.KindQueued, Turn: next.no, ReplyTo: q.seq, Position: 0, Text: q.line})
		}
	}
	if next == nil {
		s.setStateLocked(ss, t.no, wire.StateIdle) // a queued turn that could not start
	}
	ss.mu.Unlock()
	if next != nil {
		go s.run(ss, next, q.prompt, q.mode)
	} else if q.end != nil {
		q.end()
	}
}

func (s *Server) drive(ss *session, t *turn, prompt, mode string) (string, string) {
	for _, n := range t.notes {
		s.emit(ss, wire.Frame{Kind: wire.KindNotice, Turn: t.no, Text: n})
	}
	select {
	case <-s.ready:
	case <-t.ctx.Done():
		return wire.StatusCancelled, ""
	}
	if s.readyErr != nil {
		return wire.StatusError, "server config: " + s.readyErr.Error()
	}
	prompt = s.withSessionContext(ss.id, prompt) // output style, rename notes (outputstyle.go)
	return s.driveFallback(ss, t, prompt, mode)
}

// driveOnce runs the prompt on the session's current model. runErr is the
// error behind a StatusError, for the fallback to classify.
func (s *Server) driveOnce(ss *session, t *turn, prompt, mode string) (status, msg string, runErr error) {
	ch, err := s.engine.Stream(t.ctx, ss.id, prompt, TurnHooks{
		WaitFor: s.waitFor(ss, t),
		Mode:    mode,
		Host:    &Host{S: s, Session: ss.id, Mode: mode},
		Command: t.cmd,
		Images:  t.images,
		OnNotice: func(text string) {
			s.emit(ss, wire.Frame{Kind: wire.KindNotice, Turn: t.no, Text: text})
		},
		OnChild: func(c ChildEvent) {
			f := wire.Frame{Turn: t.no, ThreadID: c.ThreadID, ID: "sub-" + c.ID, Tool: c.Tool, Parent: c.Parent}
			switch c.Kind {
			case "tool_call":
				f.Kind, f.Args = wire.KindToolCall, argsJSON(c.Args)
			case "text":
				f.Kind, f.Text, f.ID = wire.KindText, c.Text, ""
			case "usage":
				f.Kind, f.ID = wire.KindUsage, ""
				f.Usage = &wire.Usage{InputTokens: int64(c.Usage.PromptTokens), OutputTokens: int64(c.Usage.CompletionTokens), CacheRead: int64(c.Usage.CacheReadTokens), CacheWrite: int64(c.Usage.CacheWriteTokens), ContextTokens: int64(c.Context)}
			default:
				f.Kind, f.Output, f.IsError = wire.KindToolResult, c.Output, c.IsError
			}
			s.emit(ss, f)
		},
		OnCompact: func(c Compaction) {
			s.sessionCompacted(ss.id)
			s.emit(ss, wire.Frame{Kind: wire.KindCompacted, Turn: t.no, Summary: c.Summary, TokensBefore: int64(c.TokensBefore), TokensAfter: int64(c.TokensAfter)})
		},
	})
	if err != nil {
		return wire.StatusError, s.providerErr(ss.id, err), err
	}
	names := map[string]string{} // call id -> tool name, for results
	open := map[string]string{}  // calls with no result yet: interrupted if the turn is cancelled
	for ev := range ch {         // always drain: the engine goroutine must finish
		switch ev.Type {
		case "text":
			s.emit(ss, wire.Frame{Kind: wire.KindText, Turn: t.no, Text: ev.Delta})
		case "tool_call":
			name, argm := unwrapCall(ev.Name, ev.Args)
			names[ev.ID] = name
			open[ev.ID] = name
			args, _ := json.Marshal(argm)
			s.emit(ss, wire.Frame{Kind: wire.KindToolCall, Turn: t.no, ID: ev.ID, Tool: name, Args: args})
			if name == "todowrite" {
				if todos := todosFrom(argm); todos != nil {
					s.emit(ss, wire.Frame{Kind: wire.KindTodo, Turn: t.no, Todos: todos})
				}
			}
		case "tool_call_args": // an ACP agent's arguments arrived after its call: refresh the row
			if _, ok := open[ev.ID]; ok {
				name, argm := unwrapCall(ev.Name, ev.Args)
				if name == "" {
					name = names[ev.ID]
				}
				args, _ := json.Marshal(argm)
				s.emit(ss, wire.Frame{Kind: wire.KindToolCall, Turn: t.no, ID: ev.ID, Tool: name, Args: args})
			}
		case "retry":
			s.emit(ss, wire.Frame{Kind: wire.KindNotice, Turn: t.no, Text: retryNote(ev)})
		case "fallback":
			s.emit(ss, wire.Frame{Kind: wire.KindNotice, Turn: t.no, Text: fmt.Sprintf("%s is overloaded, switching to %s", ev.From, ev.To)})
		case "tool_result":
			delete(open, ev.ID)
			name := ev.Name
			if name == "" {
				name = names[ev.ID]
			}
			s.emit(ss, wire.Frame{Kind: wire.KindToolResult, Turn: t.no, ID: ev.ID, Tool: name, Output: ev.Output, IsError: ev.IsError, Patch: patchOf(ev.Metadata)})
		case "thought":
			if ev.Delta != "" {
				s.emit(ss, wire.Frame{Kind: wire.KindThought, Turn: t.no, Text: ev.Delta})
			}
		case "usage":
			if ev.Usage != nil {
				// The usage event sums the turn's calls, read per call where
				// the tee saw them (callusage.go); the context is the newest
				// call's. Unknown numbers stay 0.
				u := s.turnUsage(ss.id, *ev.Usage)
				s.emit(ss, wire.Frame{Kind: wire.KindUsage, Turn: t.no, Usage: &wire.Usage{InputTokens: int64(u.PromptTokens), OutputTokens: int64(u.CompletionTokens), CacheRead: int64(u.CacheReadTokens), CacheWrite: int64(u.CacheWriteTokens), ContextTokens: int64(s.lastContext(ss.id)), ContextWindow: int64(s.contextWindow(ss.id)), Parts: s.contextParts(ss.id)}})
			}
		case "done":
			if r := ev.Result; r != nil && r.Status == "incomplete" { // a limit stopped it mid-work: say so, keep the work
				s.emit(ss, wire.Frame{Kind: wire.KindText, Turn: t.no, Text: fmt.Sprintf("\n\n_Stopped after %d steps (limit: %s). Say \"continue\" to carry on._\n", r.Turns, r.Limit)})
			}
		case "error":
			runErr = ev.Err
		}
	}
	if t.ctx.Err() != nil { // one closing row per tool still running, so none spins forever
		for id, name := range open {
			s.emit(ss, wire.Frame{Kind: wire.KindToolResult, Turn: t.no, ID: id, Tool: name, Output: "interrupted", IsError: true})
		}
	}
	switch {
	case t.ctx.Err() != nil:
		return wire.StatusCancelled, "", nil
	case runErr != nil:
		return wire.StatusError, s.providerErr(ss.id, runErr), runErr
	}
	return wire.StatusOK, "", nil
}

// providerErr is err as the user should read it: auth, credit and rate-limit
// failures say what to do (provider_errors.go).
func (s *Server) providerErr(session string, err error) string {
	pf, ok := s.engine.(interface {
		ProviderFor(string) (Provider, error)
	})
	if !ok {
		return err.Error()
	}
	p, perr := pf.ProviderFor(session)
	if perr != nil {
		return err.Error()
	}
	return explainProviderErr(err, p)
}

// unwrapCall shows a call_tool{name, arguments} (a tool loaded through
// tool_search) as the tool it really calls.
func unwrapCall(name string, args map[string]any) (string, map[string]any) {
	if name != "call_tool" {
		return name, args
	}
	real, _ := args["name"].(string)
	if real == "" {
		return name, args
	}
	inner, _ := args["arguments"].(map[string]any)
	return real, inner
}

func todosFrom(args map[string]any) []wire.Todo {
	raw, ok := args["todos"].([]any)
	if !ok {
		return nil
	}
	out := []wire.Todo{}
	for _, r := range raw {
		m, _ := r.(map[string]any)
		text, _ := m["content"].(string)
		if text == "" {
			text, _ = m["text"].(string)
		}
		// The tool's own schema says completed:true|false; some models
		// send a status word instead.
		st, _ := m["status"].(string)
		if done, ok := m["completed"].(bool); ok && st == "" {
			st = "pending"
			if done {
				st = "completed"
			}
		}
		if st == "completed" {
			st = "done"
		}
		out = append(out, wire.Todo{Text: text, Status: st})
	}
	return out
}

// retryNote is the transcript line for a retry: "retrying 2/5 in 3s (HTTP 529)".
func retryNote(ev tn.StreamEvent) string {
	d := time.Duration(ev.DelayMs) * time.Millisecond
	note := fmt.Sprintf("retrying %d/%d in %s", ev.Attempt, ev.Max, d.Round(100*time.Millisecond))
	if ev.Reason != "" {
		note += " (" + ev.Reason + ")"
	}
	return note
}
