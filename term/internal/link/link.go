// Package link connects the terminal to the per-folder server: it translates
// core/wire frames into the UI's message types and back. It never imports the
// engine; core/client and core/wire are engine-free.
package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/client"
	cw "github.com/muthuishere/karya/core/wire"
	"github.com/muthuishere/karya/term/internal/wire"
)

type Options struct {
	Dir      string
	Continue bool   // attach the newest transcript at start
	Resume   string // attach this id at start; an unknown id fails Dial
	Bypass   bool   // every submit runs in bypass permission mode (nothing asks)
	Spawn    client.SpawnFunc
}

// Link is one terminal connection. Closing it detaches; the turn keeps running.
type Link struct {
	conn *client.Conn
	opts Options

	mu      sync.Mutex
	session string
	turn    int64
	started bool
	submit  uint64          // client seq of the latest submit; a rejected done must reply to it
	own     map[uint64]bool // seqs of every submit this link made: their queued turns start as ours
	lastSeq uint64          // newest server seq delivered; attach resumes after it
	closed  bool
	inTurn  bool            // a submit went out and no done has come back
	recover bool            // the connection was just re-made: the next attached says whether the turn survived
	resume  uint64          // seq of the /resume attach; its rejection is reported, not dropped
	left    map[string]bool // sessions this terminal switched away from; their events are ignored
	replay  uint64          // server seqs up to this are the /resume attach's replay of older events
	first   wire.In         // what the attach at start gave, delivered by Run
	resumed string          // the session attached at start ("" = none)
}

// Resumed is the session attached at start, "" when there is none.
func (l *Link) Resumed() string { return l.resumed }

func Dial(ctx context.Context, o Options) (*Link, error) {
	if o.Spawn == nil {
		o.Spawn = client.ExecSpawn
	}
	conn, err := client.Ensure(ctx, o.Dir, o.Spawn, client.StartWait)
	if err != nil {
		return nil, err
	}
	l := &Link{conn: conn, opts: o}
	if o.Resume != "" || o.Continue {
		if err := l.attachAtStart(); err != nil {
			conn.Close()
			return nil, err
		}
	}
	return l, nil
}

// attachWait bounds the server's answer to the attach at start.
const attachWait = 15 * time.Second

// attachAtStart resumes before the UI opens, so the session and what is saved
// of it show at once, and an unknown id is an error instead of an empty screen.
func (l *Link) attachAtStart() error {
	o := l.opts
	if _, err := l.conn.Send(cw.Frame{Kind: cw.KindAttach, Session: o.Resume, Continue: o.Resume == "", History: true}); err != nil {
		return err
	}
	type reply struct {
		f   cw.Frame
		err error
	}
	got := make(chan reply, 1)
	go func() {
		f, err := l.conn.Recv() // the first frame: nothing else is subscribed yet
		got <- reply{f, err}
	}()
	var r reply
	select {
	case r = <-got:
	case <-time.After(attachWait):
		return errors.New("resume: the server did not answer")
	}
	if r.err != nil {
		return fmt.Errorf("resume: %w", r.err)
	}
	f := r.f
	switch {
	case f.Kind == cw.KindAttached:
		l.session, l.resumed, l.started = f.Session, f.Session, true
		l.turn, l.replay = f.Turn, f.Since
		l.first = history(f, "resumed session "+f.Session)
	case o.Resume == "" && f.Error == "no session to continue":
		l.opts.Continue = false
		l.first = wire.Notice{Text: "no earlier session in this folder: starting a new one"}
	default:
		return fmt.Errorf("resume: %s", f.Error)
	}
	return nil
}

func history(f cw.Frame, note string) wire.History {
	h := wire.History{Header: header(f), Note: note}
	for _, p := range f.Past {
		h.Lines = append(h.Lines, wire.PastLine{Role: p.Role, Text: p.Text})
	}
	return h
}

func (l *Link) Close() error {
	l.mu.Lock()
	l.closed = true
	c := l.conn
	l.mu.Unlock()
	return c.Close()
}

// reconnect re-dials (spawning the server if it went away) and re-attaches
// to the current session after the last delivered seq. It gives up after
// the deadline or when Close was called.
func (l *Link) reconnect() error {
	deadline := time.Now().Add(reconnectFor)
	for {
		l.mu.Lock()
		closed, id, since := l.closed, l.session, l.lastSeq
		l.mu.Unlock()
		if closed {
			return errNoReconnect
		}
		conn, err := client.Ensure(context.Background(), l.opts.Dir, l.opts.Spawn, client.StartWait)
		if err == nil {
			// No session yet (a fresh window): a live connection is enough; the
			// first submit names the session.
			if id != "" {
				_, err = conn.Send(cw.Frame{Kind: cw.KindAttach, Session: id, Since: since})
			}
			if err == nil {
				l.mu.Lock()
				l.conn, l.submit, l.recover = conn, 0, id != ""
				l.mu.Unlock()
				return nil
			}
			conn.Close()
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

const reconnectFor = 10 * time.Second

// lostTurnWait is how long after a re-attach, with nothing replayed, before a
// submitted turn is reported lost.
var lostTurnWait = 1500 * time.Millisecond

var errNoReconnect = errors.New("link: closed")

// Send translates one UI message into a frame. The lock is held across the
// write so a submit's seq is recorded before its reply can be read.
func (l *Link) Send(o wire.Out) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := cw.Frame{Session: l.session, Turn: l.turn}
	switch o := o.(type) {
	case wire.Submit:
		f.Kind, f.Prompt, f.Typed = cw.KindSubmit, o.Text, true
		f.Turn = 0
		switch {
		case o.Mode != "":
			f.Mode = o.Mode
		case l.opts.Bypass || o.Bypass:
			f.Mode = "bypass"
		}
		if !l.started && l.session == "" {
			f.Continue, f.Session = l.opts.Continue, l.opts.Resume
		}
		l.started = true
		l.inTurn = true
	case wire.Answer:
		f.Kind, f.ID, f.Answer = cw.KindAnswer, o.AskID, o.Text
	case wire.Cancel:
		f.Kind = cw.KindCancel
	case wire.Query:
		f.Kind, f.Query, f.Text, f.Turn = cw.KindQuery, o.Name, o.Arg, 0
	case wire.NewSession:
		l.leaveLocked()
		l.opts.Continue, l.opts.Resume = false, ""
		return nil
	case wire.Resume:
		if o.ID == l.session {
			return nil
		}
		l.leaveLocked()
		delete(l.left, o.ID)
		l.session, l.started = o.ID, true
		seq, err := l.conn.Send(cw.Frame{Kind: cw.KindAttach, Session: o.ID, History: true})
		l.resume = seq
		return err
	default:
		return fmt.Errorf("link: unknown out message %T", o)
	}
	if l.started && f.Kind == cw.KindSubmit && l.session != "" {
		f.Continue = false
	}
	seq, err := l.conn.Send(f)
	if f.Kind == cw.KindSubmit {
		l.submit = seq
		if l.own == nil {
			l.own = map[uint64]bool{}
		}
		l.own[seq] = true
	}
	return err
}

// leaveLocked forgets the current session so its later events (a watch
// firing, a message arriving) no longer reach this terminal.
func (l *Link) leaveLocked() {
	if l.session != "" {
		if l.left == nil {
			l.left = map[string]bool{}
		}
		l.left[l.session] = true
	}
	l.session, l.turn, l.started, l.submit, l.lastSeq, l.replay = "", 0, false, 0, 0, 0
	l.own = nil
}

// Run reads frames, delivering each as a UI message. When the connection
// drops it reconnects and re-attaches, so events missed meanwhile are
// replayed; it returns only when that fails or the link is closed.
func (l *Link) Run(deliver func(wire.In)) error {
	l.mu.Lock()
	first := l.first
	l.first = nil
	l.mu.Unlock()
	if first != nil {
		deliver(first)
	}
	for {
		l.mu.Lock()
		conn := l.conn
		l.mu.Unlock()
		f, err := conn.Recv()
		if err != nil {
			if cw.Recoverable(err) {
				continue
			}
			if rerr := l.reconnect(); rerr != nil {
				if errors.Is(rerr, errNoReconnect) {
					return err
				}
				return rerr
			}
			// With no session yet, nothing on the new server can answer a submit
			// that went to the old one.
			l.mu.Lock()
			lost := l.inTurn && l.session == ""
			if lost {
				l.inTurn = false
			}
			l.mu.Unlock()
			deliver(wire.Notice{Text: "the server went away and came back: reconnected. A turn that was running may have stopped; send it again if it did."})
			if lost {
				deliver(wire.Done{Reason: "error: the server restarted before it answered; send your message again"})
			}
			continue
		}
		l.mu.Lock()
		if f.Session != "" && l.left[f.Session] {
			l.mu.Unlock()
			continue
		}
		if f.Kind == cw.KindResult { // a query's answer: not a turn event
			l.mu.Unlock()
			deliver(wire.Result{Header: header(f), Query: f.Query, Output: f.Output, Error: f.IsError})
			continue
		}
		if f.Seq != 0 && f.Seq <= l.lastSeq && f.Session == l.session {
			l.mu.Unlock() // already delivered before a reconnect
			continue
		}
		if f.Kind == cw.KindAttached {
			l.session, l.started = f.Session, true
			if !l.recover { // a reconnect's replay is events missed while away: new to this terminal
				l.replay = f.Since
			}
			if f.Turn != 0 {
				l.turn = f.Turn
			}
			// After a reconnect with a turn in flight: a server that reports no
			// running turn and replays nothing has lost it (it restarted before
			// answering). Say so, or the UI waits for an answer forever.
			if l.recover && l.inTurn && f.Turn == 0 {
				seq := l.lastSeq
				time.AfterFunc(lostTurnWait, func() {
					l.mu.Lock()
					lost := l.inTurn && !l.closed && l.lastSeq == seq
					if lost {
						l.inTurn = false
					}
					l.mu.Unlock()
					if lost {
						deliver(wire.Done{Reason: "error: the connection dropped and the server restarted before it answered; send your message again"})
					}
				})
			}
			l.recover = false
			asked := l.resume != 0 && f.ReplyTo == l.resume // /resume
			if asked {
				l.resume = 0
			}
			l.mu.Unlock()
			if asked {
				deliver(history(f, ""))
			}
			continue
		}
		if f.Seq != 0 {
			l.lastSeq = f.Seq
		}
		// A rejected done belongs to the submit it answers (reply_to). One
		// for another client's submit is not ours and must not end our turn;
		// our own carries a turn number that never ran, so it is not adopted.
		rejection := f.Kind == cw.KindDone && f.ReplyTo != 0
		if f.Kind == cw.KindDone && (!rejection || f.ReplyTo == l.submit) {
			l.inTurn = false
		}
		if rejection && l.resume != 0 && f.ReplyTo == l.resume { // /resume of an unknown session
			l.resume = 0
			l.leaveLocked()
			l.mu.Unlock()
			deliver(wire.Result{Header: header(f), Query: "resume", Output: "resume: " + f.Error, Error: true})
			continue
		}
		if rejection && f.ReplyTo != l.submit {
			l.mu.Unlock()
			continue
		}
		if f.Session != "" {
			l.session = f.Session
		}
		// A queued turn has not started; the live turn (and its asks) is
		// still the earlier one. Its own events adopt it when it runs.
		if f.Turn != 0 && !rejection && (f.Kind != cw.KindQueued || f.Position == 0) { // position 0 = starting now
			l.turn = f.Turn
		}
		// A queued turn that starts later carries the reply_to of the submit that
		// queued it, which is not necessarily the latest one.
		mine := f.ReplyTo != 0 && (f.ReplyTo == l.submit || (f.Kind == cw.KindQueued && l.own[f.ReplyTo]))
		replay := f.Seq != 0 && f.Seq <= l.replay
		l.mu.Unlock()
		if in := translate(f, mine, replay); in != nil {
			deliver(in)
		}
	}
}

func header(f cw.Frame) wire.Header {
	h := wire.Header{V: f.V, Session: f.Session, Seq: f.Seq}
	if f.Turn != 0 {
		h.Turn = fmt.Sprint(f.Turn)
	}
	return h
}

func translate(f cw.Frame, mine, replay bool) wire.In {
	h := header(f)
	h.Replay = replay
	switch f.Kind {
	case cw.KindText:
		if f.Parent != "" {
			return wire.ChildText{Header: h, Parent: f.Parent, Text: f.Text}
		}
		return wire.Text{Header: h, Delta: f.Text}
	case cw.KindThought:
		return wire.Thought{Header: h, Delta: f.Text}
	case cw.KindThreadCreated, cw.KindThreadStatus, cw.KindThreadArchived:
		return wire.ThreadEvent{Header: h, Kind: wire.Kind(f.Kind), ThreadID: f.ThreadID, Status: f.Status, Text: f.Text}
	case cw.KindToolCall:
		var args map[string]any
		json.Unmarshal(f.Args, &args)
		name, sum := splitTitle(f.Tool, summarize(f.Args))
		return wire.ToolCall{Header: h, ID: f.ID, Name: name, Summary: sum, Patch: f.Patch, Parent: f.Parent, Args: args}
	case cw.KindToolResult:
		return wire.ToolResult{Header: h, ID: f.ID, OK: !f.IsError, Output: f.Output, Patch: f.Patch, Parent: f.Parent, Name: f.Tool}
	case cw.KindAsk:
		return wire.Ask{Header: h, ID: f.ID, Prompt: f.Question, Options: f.Options}
	case cw.KindTodo:
		items := make([]wire.TodoItem, len(f.Todos))
		for i, t := range f.Todos {
			st := t.Status
			if st == "in_progress" {
				st = "active"
			}
			items[i] = wire.TodoItem{Text: t.Text, Status: st}
		}
		return wire.Todo{Header: h, Items: items}
	case cw.KindUsage:
		if f.Usage == nil {
			return nil
		}
		// The context is the server's context_tokens: the newest call's prompt,
		// normalized for the provider's style. input_tokens may sum a turn's
		// calls and means different things per style, so it is never used
		// for it; no context_tokens = unknown.
		u := f.Usage
		if f.Parent != "" {
			return wire.ChildUsage{Header: h, Parent: f.Parent, Input: int(u.ContextTokens), Output: int(u.OutputTokens)}
		}
		return wire.Usage{
			Header:     h,
			Model:      u.Model,
			Input:      int(u.InputTokens),
			Output:     int(u.OutputTokens),
			CacheRead:  int(u.CacheRead),
			CacheWrite: int(u.CacheWrite),
			Context:    int(u.ContextTokens),
			Window:     int(u.ContextWindow),
			Parts:      usageParts(u.Parts),
		}
	case cw.KindDone:
		reason := f.Status
		if f.Error != "" {
			reason += ": " + f.Error
		}
		return wire.Done{Header: h, Reason: reason}
	case cw.KindCompacted:
		return wire.Compacted{Header: h, Summary: f.Summary}
	case cw.KindNotice:
		return wire.Notice{Header: h, Text: f.Text, AskID: f.ID}
	case cw.KindQueued:
		return wire.Queued{Header: h, Position: f.Position, Prompt: f.Text, Mine: mine}
	}
	return nil
}

// summarize renders tool arguments as one line: the most telling field first.
func summarize(args json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(args, &m) != nil {
		return strings.TrimSpace(string(args))
	}
	for _, k := range []string{"command", "path", "file_path", "filePath", "pattern", "url"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, m[k]))
	}
	return strings.Join(parts, " ")
}

// splitTitle turns an ACP title ("Write /path/x.py", "Terminal: ls -la")
// into a tool name and a summary, when the arguments give none.
func splitTitle(title, sum string) (string, string) {
	name, rest, ok := strings.Cut(title, " ")
	if !ok || strings.TrimSpace(rest) == "" {
		return title, sum
	}
	if sum == "" || sum == "{}" || sum == "null" {
		sum = strings.TrimSpace(rest)
	}
	return strings.TrimSuffix(name, ":"), sum
}

// usageParts copies the server's context split into the UI's type.
func usageParts(ps []cw.UsagePart) []wire.UsagePart {
	var out []wire.UsagePart
	for _, p := range ps {
		out = append(out, wire.UsagePart{Name: p.Name, Tokens: p.Tokens})
	}
	return out
}
