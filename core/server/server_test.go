package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

// reply is one scripted provider answer: a tool call, or text deltas.
type reply struct {
	tool  string
	args  string
	texts []string
	delay time.Duration
}

// fakeProvider is a local OpenAI-style SSE endpoint. first answers a turn's
// first request, after answers the tool-result continuation.
func fakeProvider(t *testing.T, first, after reply, failSummary *atomic.Bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		if strings.Contains(string(raw), "REJECT-ME") { // a provider that refuses the request
			http.Error(w, `{"error":{"message":"messages.0: rejected"}}`, http.StatusBadRequest)
			return
		}
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		rp := first
		if sys, _ := msgs[0].(map[string]any); sys["content"] == summarizerPrompt {
			if failSummary != nil && failSummary.Load() {
				http.Error(w, "summary refused", http.StatusInternalServerError)
				return
			}
			rp = reply{texts: []string{"a short summary"}}
		}
		if last["role"] == "tool" {
			rp = after
		}
		select {
		case <-time.After(rp.delay):
		case <-r.Context().Done():
			return
		}
		if body["stream"] != true { // non-streaming call (the summary)
			w.Header().Set("Content-Type", "application/json")
			b, _ := json.Marshal(strings.Join(rp.texts, ""))
			fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`, b)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		if rp.tool != "" {
			args, _ := json.Marshal(rp.args)
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", rp.tool, args)
		}
		for _, tx := range rp.texts {
			b, _ := json.Marshal(tx)
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\n", b)
			fl.Flush()
		}
		pt := len(raw) / 4 // close to a real count, so compaction anchors behave
		fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":3,\"total_tokens\":%d}}\n\ndata: [DONE]\n\n", pt, pt+3)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type harness struct {
	storeDir      string
	failSummaries *atomic.Bool
	srv           *Server
	addr          string
	store         *transcript.Store
	root          string
}

func start(t *testing.T, first, after reply, opts ...func(*Server)) *harness {
	t.Helper()
	return startP(t, first, after, Provider{}, opts...)
}

// realHome is HOME as the test binary started.
var realHome = os.Getenv("HOME") // TestMain sets it again after testhome.Isolate

// seedRoot, when set by a test, fills the project folder before the engine
// reads it (rules files, a git repo).
var seedRoot func(root string)

func startP(t *testing.T, first, after reply, pv Provider, opts ...func(*Server)) *harness {
	t.Helper()
	t.Setenv("KARYA_WEB", "off")       // no real browser in unit tests
	if os.Getenv("HOME") == realHome { // a test may have set its own HOME (withHooks)
		t.Setenv("HOME", t.TempDir()) // never the real ~/.karya
	}
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	fail := &atomic.Bool{}
	prov := fakeProvider(t, first, after, fail)
	root := t.TempDir()
	if seedRoot != nil {
		seedRoot(root)
	}
	storeDir := t.TempDir()
	st, err := transcript.Open(storeDir, transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	eng, err := NewToolnexus(context.Background(), root, Provider{BaseURL: prov.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY", ContextWindow: pv.ContextWindow, CompactFraction: pv.CompactFraction, KeyValue: pv.KeyValue}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	for _, o := range opts {
		o(s)
	}
	ln, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	return &harness{srv: s, addr: ln.Addr().String(), store: st, root: root, storeDir: storeDir, failSummaries: fail}
}

type client struct {
	t   *testing.T
	c   net.Conn
	enc *wire.Encoder
	dec *wire.Decoder
	seq uint64
}

func (h *harness) dial(t *testing.T) *client {
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return &client{t: t, c: c, enc: wire.NewEncoder(c), dec: wire.NewDecoder(c)}
}

func (c *client) send(f wire.Frame) uint64 {
	c.seq++
	f.Seq, f.V = c.seq, wire.Version
	if f.Token == "" {
		f.Token = "tok"
	}
	if err := c.enc.Encode(f); err != nil {
		c.t.Fatal(err)
	}
	return f.Seq
}

func (c *client) recv() wire.Frame {
	c.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	f, err := c.dec.Decode()
	if err != nil {
		c.t.Fatalf("recv: %v", err)
	}
	return f
}

// closed asserts the server closes the connection without sending a frame.
func (c *client) closed() {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	f, err := c.dec.Decode()
	if err == nil {
		c.t.Fatalf("want close, got frame %+v", f)
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		c.t.Fatal("connection was not closed")
	}
}

// until reads frames until kind arrives, returning everything read.
func (c *client) until(kind wire.Kind) []wire.Frame {
	var got []wire.Frame
	for {
		f := c.recv()
		got = append(got, f)
		if f.Kind == kind {
			return got
		}
	}
}

func TestTurnEventsAndSavedBeforeDone(t *testing.T) {
	h := start(t, reply{tool: "glob", args: `{"pattern":"*.go"}`}, reply{texts: []string{"all ", "done"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "list go files"})
	frames := c.until(wire.KindDone)
	var kinds []string
	var text string
	var lastSeq uint64
	for _, f := range frames {
		kinds = append(kinds, string(f.Kind))
		if f.Kind == wire.KindText {
			text += f.Text
		}
		if f.Seq <= lastSeq {
			t.Fatalf("seq not increasing: %v", frames)
		}
		lastSeq = f.Seq
	}
	done := frames[len(frames)-1]
	if done.Status != wire.StatusOK || text != "all done" {
		t.Fatalf("done=%+v text=%q kinds=%v", done, text, kinds)
	}
	j := strings.Join(kinds, ",")
	if !strings.Contains(j, "tool_call,tool_result") || !strings.Contains(j, "usage") {
		t.Fatalf("kinds %s", j)
	}
	// Toolnexus saves before "done", so the transcript is there now.
	msgs, err := h.store.Get(done.Session)
	if err != nil || len(msgs) < 4 {
		t.Fatalf("transcript %d msgs, err %v", len(msgs), err)
	}

	// continue picks the newest session; turn number advances.
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "again", Continue: true})
	frames = c.until(wire.KindDone)
	if d := frames[len(frames)-1]; d.Session != done.Session || d.Turn != 2 || d.Status != wire.StatusOK {
		t.Fatalf("continue: %+v", d)
	}
}

func TestBusyAndCancelReachesTool(t *testing.T) {
	cmd := `{"command":"sleep 30"}`
	h := start(t, reply{tool: "bash", args: cmd}, reply{texts: []string{"never"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "sleep", Mode: ModeBypass})
	var call wire.Frame
	for call.Kind != wire.KindToolCall {
		call = c.recv()
	}
	// A second submit on the same session is queued behind it with its own turn.
	seq := c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x", Session: call.Session})
	q := c.recv()
	if q.Kind != wire.KindQueued || q.ReplyTo != seq || q.Turn == call.Turn || q.Position != 1 {
		t.Fatalf("want queued with its own turn, got %+v", q)
	}
	// Past the queue cap a submit is refused as busy.
	for i := 2; i <= maxQueue; i++ {
		c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x", Session: call.Session})
		if f := c.recv(); f.Kind != wire.KindQueued || f.Position != i {
			t.Fatalf("queue %d: %+v", i, f)
		}
	}
	seq = c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x", Session: call.Session})
	if f := c.recv(); f.Kind != wire.KindDone || f.Status != wire.StatusRejected || f.Error != wire.ReasonBusy || f.ReplyTo != seq {
		t.Fatalf("want rejected busy past the cap, got %+v", f)
	}
	start := time.Now()
	c.send(wire.Frame{Kind: wire.KindCancel, Session: call.Session}) // Esc: active + queue
	c.send(wire.Frame{Kind: wire.KindCancel, Session: call.Session}) // idempotent
	var frames []wire.Frame
	for {
		f := c.recv()
		frames = append(frames, f)
		if f.Kind == wire.KindDone && f.Turn == call.Turn {
			break
		}
		if f.Kind == wire.KindDone && f.Status != wire.StatusCancelled {
			t.Fatalf("queued turn not cancelled: %+v", f)
		}
	}
	el := time.Since(start)
	if d := frames[len(frames)-1]; d.Status != wire.StatusCancelled || d.Turn != call.Turn {
		t.Fatalf("done %+v", d)
	}
	if el > 3*time.Second {
		t.Fatalf("cancel took %v; the bash sleep was not stopped", el)
	}
	t.Logf("cancel -> done %v", el)
	c.send(wire.Frame{Kind: wire.KindCancel, Session: call.Session}) // no active turn: silent
	c.send(wire.Frame{Kind: wire.KindCancel})                        // no session at all: silent
}

func TestDetachDoesNotCancel(t *testing.T) {
	h := start(t, reply{tool: "glob", args: `{"pattern":"*"}`, delay: 300 * time.Millisecond}, reply{texts: []string{"finished"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "slow"})
	// Learn the session from the first event is not possible before the
	// delay, so ask the store afterwards.
	c.c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ids, _ := h.srv.Sessions.IDs()
		if len(ids) == 1 {
			msgs, _ := h.store.Get(ids[0])
			if len(msgs) >= 4 {
				// A new client can continue it.
				c2 := h.dial(t)
				c2.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "next", Continue: true})
				if d := c2.until(wire.KindDone); d[len(d)-1].Session != ids[0] {
					t.Fatalf("continue got %+v", d[len(d)-1])
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("turn did not finish after the client detached")
}

func TestAuthResumeAndStaleAnswer(t *testing.T) {
	h := start(t, reply{texts: []string{"hi"}}, reply{})
	c := h.dial(t)
	seq := c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x", Session: "nope"})
	if f := c.recv(); f.Kind != wire.KindDone || f.Status != wire.StatusRejected || f.ReplyTo != seq {
		t.Fatalf("got %+v", f)
	}
	seq = c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x", Continue: true})
	if f := c.recv(); f.Kind != wire.KindDone || f.Status != wire.StatusRejected || f.ReplyTo != seq {
		t.Fatalf("got %+v", f)
	}
	// A stale answer is dropped silently; the next reply is for the submit.
	c.send(wire.Frame{Kind: wire.KindAnswer, Session: "s", ID: "ask-9", Answer: "yes"})
	seq = c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x", Session: "nope"})
	if f := c.recv(); f.ReplyTo != seq {
		t.Fatalf("stale answer got a reply: %+v", f)
	}
	bad := h.dial(t)
	bad.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x", Token: "wrong"})
	bad.closed()
}

// liveTurn starts a turn on a new client that stays active for ~600 ms after
// its tool call, and returns that client and the tool_call frame.
func liveTurn(t *testing.T) (*harness, *client, wire.Frame) {
	h := start(t, reply{tool: "glob", args: `{"pattern":"*"}`}, reply{texts: []string{"fin", "ished"}, delay: 600 * time.Millisecond})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "slow"})
	var call wire.Frame
	for call.Kind != wire.KindToolCall {
		call = c.recv()
	}
	return h, c, call
}

// finishes asserts c's own turn ends ok, with no rejection delivered to it.
func finishes(t *testing.T, c *client, call wire.Frame) {
	t.Helper()
	frames := c.until(wire.KindDone)
	var text string
	for _, f := range frames {
		if f.Kind == wire.KindText {
			text += f.Text
		}
		if f.Status == wire.StatusRejected {
			t.Fatalf("rejection leaked to the active client: %+v", f)
		}
	}
	if d := frames[len(frames)-1]; d.Status != wire.StatusOK || d.Turn != call.Turn || d.Session != call.Session || text != "finished" {
		t.Fatalf("done %+v text %q", d, text)
	}
}

// A second client's submit is rejected for that client only; the first
// client's turn keeps running and ends with its own done.
func TestQueuedIsCorrelated(t *testing.T) {
	h, c1, call := liveTurn(t)
	c2 := h.dial(t)
	c2.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x"}) // seq 1, unrelated
	seq := c2.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "y", Session: call.Session})
	f := c2.recv()
	for f.ReplyTo == 0 || f.ReplyTo != seq {
		f = c2.recv() // the unrelated new-session turn's frames
	}
	if f.Kind != wire.KindQueued || f.Session != call.Session || f.Turn == call.Turn || f.Turn == 0 {
		t.Fatalf("want queued with its own turn, got %+v", f)
	}
	finishes(t, c1, call) // the watcher also sees queued; it must not end the live turn
}

// A stale answer during a live turn is dropped; the turn continues.
func TestStaleAnswerDoesNotEndTurn(t *testing.T) {
	_, c, call := liveTurn(t)
	c.send(wire.Frame{Kind: wire.KindAnswer, Session: call.Session, Turn: call.Turn, ID: "ask-gone", Answer: "yes"})
	c.send(wire.Frame{Kind: wire.KindAnswer, Session: call.Session, Turn: call.Turn + 7, ID: "ask-gone", Answer: "yes"})
	c.send(wire.Frame{Kind: wire.KindAnswer, Session: "other", ID: "ask-gone", Answer: "yes"})
	finishes(t, c, call)
}

// A bad token or a malformed frame closes only that connection, silently.
func TestBadClientsClosedAlone(t *testing.T) {
	h, c, call := liveTurn(t)
	bad := h.dial(t)
	bad.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x", Session: call.Session, Token: "wrong"})
	bad.closed()
	none := h.dial(t)
	none.enc.Encode(wire.Frame{Kind: wire.KindCancel, Session: call.Session}) // no token at all
	none.closed()
	junk := h.dial(t)
	io.WriteString(junk.c, "{not json\n")
	junk.closed()
	oldV := h.dial(t)
	io.WriteString(oldV.c, `{"v":99,"kind":"cancel","token":"tok"}`+"\n")
	oldV.closed()
	odd := h.dial(t)
	odd.send(wire.Frame{Kind: wire.KindText, Text: "server-only kind"})
	odd.closed()
	finishes(t, c, call)
}

// A client that never reads must not stall the turn.
func TestSlowClientDropped(t *testing.T) {
	texts := make([]string, 3000)
	for i := range texts {
		texts[i] = strings.Repeat("x", 512)
	}
	h := start(t, reply{texts: texts}, reply{}, func(s *Server) { s.QueueDepth = 8 })
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "flood"})
	// never read c; wait for the transcript to be saved
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ids, _ := h.srv.Sessions.IDs(); len(ids) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("turn stalled behind a slow client")
}

// Config not ready: turns wait; a config error finishes them with done/error.
func TestConfigErrorIsNotSilent(t *testing.T) {
	s := New("tok", SessionsFunc(func() ([]string, error) { return nil, nil }))
	ln, _ := Listen()
	go s.Serve(ln)
	defer s.Shutdown(time.Second)
	h := &harness{srv: s, addr: ln.Addr().String()}
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "x"})
	var n atomic.Int32
	go func() {
		time.Sleep(50 * time.Millisecond)
		n.Add(1)
		s.SetEngine(nil, fmt.Errorf("backend unreachable"))
	}()
	d := c.until(wire.KindDone)
	if f := d[len(d)-1]; f.Status != wire.StatusError || !strings.Contains(f.Error, "backend unreachable") || n.Load() != 1 {
		t.Fatalf("got %+v", f)
	}
}

func TestAttachReplaysAndFollowsLiveTurn(t *testing.T) {
	h := start(t, reply{tool: "bash", args: `{"command":"sleep 1"}`}, reply{texts: []string{"after ", "sleep"}})
	a := h.dial(t)
	a.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "go", Mode: ModeBypass})
	var call wire.Frame
	for call.Kind != wire.KindToolCall {
		call = a.recv()
	}
	a.c.Close() // detach mid-turn

	// A fresh client attaches from scratch: replay up to now, then live events.
	b := h.dial(t)
	seq := b.send(wire.Frame{Kind: wire.KindAttach, Session: call.Session})
	at := b.recv()
	if at.Kind != wire.KindAttached || at.Session != call.Session || at.Turn != call.Turn || at.ReplyTo != seq || at.Since < call.Seq || at.Truncated {
		t.Fatalf("attached = %+v", at)
	}
	frames := b.until(wire.KindDone)
	var tr wire.SeqTracker
	var text string
	sawCall := false
	for _, f := range frames {
		if !tr.Accept(f) {
			t.Fatalf("duplicate or out-of-order seq %d", f.Seq)
		}
		sawCall = sawCall || f.ID == call.ID && f.Kind == wire.KindToolCall
		if f.Kind == wire.KindText {
			text += f.Text
		}
	}
	if !sawCall || text != "after sleep" || frames[len(frames)-1].Status != wire.StatusOK {
		t.Fatalf("replay+live: call=%v text=%q done=%+v", sawCall, text, frames[len(frames)-1])
	}

	// Attach with since = last seen: nothing replayed, attached says no turn.
	last := frames[len(frames)-1].Seq
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindAttach, Continue: true, Since: last})
	if at := c.recv(); at.Kind != wire.KindAttached || at.Turn != 0 || at.Since != last {
		t.Fatalf("attached after done = %+v", at)
	}
	c.c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if f, err := c.dec.Decode(); err == nil {
		t.Fatalf("unexpected replay %+v", f)
	}

	// Without a session or continue it is refused, not a new session.
	d := h.dial(t)
	s := d.send(wire.Frame{Kind: wire.KindAttach})
	if f := d.recv(); f.Kind != wire.KindDone || f.Status != wire.StatusRejected || f.ReplyTo != s {
		t.Fatalf("bare attach = %+v", f)
	}
}

func TestReplayBufferEvictsAndFlagsTruncation(t *testing.T) {
	ss := &session{}
	for i := 1; i <= replayFrames+10; i++ {
		ss.remember(wire.Frame{Seq: uint64(i)})
	}
	if len(ss.buf) != replayFrames || ss.evicted != 10 || ss.buf[0].Seq != 11 {
		t.Fatalf("len=%d evicted=%d first=%d", len(ss.buf), ss.evicted, ss.buf[0].Seq)
	}
	big := wire.Frame{Seq: 9999, Output: strings.Repeat("x", replayBytes)}
	ss.remember(big)
	if len(ss.buf) != 1 || ss.buf[0].Seq != 9999 {
		t.Fatalf("byte cap: len=%d", len(ss.buf))
	}
}

// sysTokens is the estimated size of the default system prompt plus a margin
// of extra tokens: a window that turn 1 fits in and turn 2 does not.
func compactProvider(t *testing.T, margin int) Provider {
	cfg := loader.Load(loader.Paths{Root: t.TempDir(), Home: t.TempDir()}, nil)
	sys := agents.EstimateTokens([]any{map[string]any{"role": "system", "content": cfg.SystemPrompt}})
	return Provider{ContextWindow: sys + margin, CompactFraction: 1}
}

func TestCompactionEmitsFrameAndKeepsHistory(t *testing.T) {
	long := strings.Repeat("a long answer line. ", 80) // ~400 tokens
	h := startP(t, reply{texts: []string{long}}, reply{}, compactProvider(t, 150))
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "first question about the repo layout"})
	d1 := c.until(wire.KindDone)
	for _, f := range d1 {
		if f.Kind == wire.KindCompacted {
			t.Fatalf("turn 1 compacted its own prompt: %+v", f)
		}
	}
	sid := d1[len(d1)-1].Session
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "second", Session: sid})
	frames := c.until(wire.KindDone)
	var comp *wire.Frame
	for i, f := range frames {
		if f.Kind == wire.KindCompacted {
			comp = &frames[i]
		}
	}
	if comp == nil || comp.Summary == "" || comp.TokensAfter >= comp.TokensBefore {
		t.Fatalf("compacted = %+v (frames %v)", comp, frames)
	}
	if d := frames[len(frames)-1]; d.Status != wire.StatusOK {
		t.Fatalf("done = %+v", d)
	}
	// The log keeps every original message; the active context is compacted.
	all, err := os.ReadFile(filepath.Join(h.storeDir, sid+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(all), "first question about the repo layout") {
		t.Fatalf("original first prompt lost from the log:\n%s", all)
	}
	active, _ := h.store.Get(sid)
	if strings.Contains(fmt.Sprint(active), "first question about the repo layout") {
		t.Fatalf("active context still holds the compacted prompt: %v", active)
	}
	if !strings.Contains(fmt.Sprint(active), "second") {
		t.Fatalf("active context lost the live prompt: %v", active)
	}
}

func TestCompactionFailureKeepsContext(t *testing.T) {
	// The summary call fails (provider 500 on its request); the turn still succeeds.
	h := startP(t, reply{texts: []string{strings.Repeat("a long answer line. ", 80)}}, reply{}, compactProvider(t, 150))
	h.failSummaries.Store(true)
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "first question about the repo layout"})
	d1 := c.until(wire.KindDone)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "second", Session: d1[len(d1)-1].Session})
	frames := c.until(wire.KindDone)
	for _, f := range frames {
		if f.Kind == wire.KindCompacted {
			t.Fatalf("compacted sent although the summary failed: %+v", f)
		}
	}
	if d := frames[len(frames)-1]; d.Status != wire.StatusOK {
		t.Fatalf("done = %+v", d)
	}
}

func TestCompactAt(t *testing.T) {
	for _, c := range []struct {
		p    Provider
		want int
	}{
		{Provider{}, 115_000},                       // 128k window - 13k reserve
		{Provider{ContextWindow: 200_000}, 187_000}, // reserve scales with big windows
		{Provider{ContextWindow: 20_000}, 16_000},   // small window: the fraction floor wins
		{Provider{ContextWindow: 1000, CompactFraction: 0.5}, 500},
		{Provider{ContextWindow: 1000, CompactFraction: 1.5}, 800},
		{Provider{CompactFraction: -1}, 0},
	} {
		if got := compactAt(c.p); got != c.want {
			t.Fatalf("compactAt(%+v) = %d, want %d", c.p, got, c.want)
		}
	}
}

func TestPermissionDefaultAsksAndDenyReachesModel(t *testing.T) {
	h := start(t, reply{tool: "bash", args: `{"command":"echo SHOULD-NOT-RUN > ran.txt"}`}, reply{texts: []string{"understood"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "write"})
	var ask wire.Frame
	for ask.Kind != wire.KindAsk {
		ask = c.recv()
	}
	if !strings.Contains(ask.Question, "bash") || len(ask.Options) != 3 {
		t.Fatalf("ask = %+v", ask)
	}
	c.send(wire.Frame{Kind: wire.KindAnswer, Session: ask.Session, Turn: ask.Turn, ID: ask.ID, Answer: Deny})
	frames := c.until(wire.KindDone)
	var res *wire.Frame
	for i, f := range frames {
		if f.Kind == wire.KindToolResult {
			res = &frames[i]
		}
	}
	if res == nil || !res.IsError || !strings.Contains(res.Output, "Permission denied") {
		t.Fatalf("tool result = %+v", res)
	}
	if d := frames[len(frames)-1]; d.Status != wire.StatusOK {
		t.Fatalf("a denial must not fail the turn: %+v", d)
	}
	if _, err := os.Stat(filepath.Join(h.root, "ran.txt")); err == nil {
		t.Fatal("denied command ran")
	}
}

func TestPermissionAlwaysAndReadOnlyAndBypass(t *testing.T) {
	h := start(t, reply{tool: "bash", args: `{"command":"echo hi"}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "one"})
	var ask wire.Frame
	for ask.Kind != wire.KindAsk {
		ask = c.recv()
	}
	c.send(wire.Frame{Kind: wire.KindAnswer, Session: ask.Session, Turn: ask.Turn, ID: ask.ID, Answer: AllowAlways})
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindToolResult && f.IsError {
			t.Fatalf("allowed call failed: %+v", f)
		}
	}
	// Same session: bash is granted, no second ask.
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "two", Session: ask.Session})
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindAsk {
			t.Fatalf("asked again after always: %+v", f)
		}
	}
	// A new session in bypass mode never asks.
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "three", Mode: ModeBypass})
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindAsk {
			t.Fatalf("bypass asked: %+v", f)
		}
	}
	// Read-only tools never ask, in default mode either.
	if needsAsk(&tn.ToolHints{ReadOnly: true}) || !needsAsk(nil) || !needsAsk(&tn.ToolHints{Destructive: true}) {
		t.Fatal("needsAsk policy")
	}
}

func TestQueuedSubmitRunsAfterActiveTurn(t *testing.T) {
	// Turn 1 is held open by a slow continuation after its tool call.
	h := start(t, reply{tool: "glob", args: `{"pattern":"*"}`}, reply{texts: []string{"answer"}, delay: 600 * time.Millisecond})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "one"})
	first := c.recv()
	for first.Kind != wire.KindToolCall {
		first = c.recv()
	}
	seq := c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "two", Session: first.Session})
	var order []string
	var queuedTurn int64
	for len(order) < 2 {
		f := c.recv()
		switch {
		case f.Kind == wire.KindQueued && f.ReplyTo == seq:
			queuedTurn = f.Turn
		case f.Kind == wire.KindDone:
			order = append(order, fmt.Sprintf("%d:%s", f.Turn, f.Status))
		}
	}
	if queuedTurn == 0 || order[0] != "1:ok" || order[1] != fmt.Sprintf("%d:ok", queuedTurn) {
		t.Fatalf("queued=%d order=%v", queuedTurn, order)
	}
}

func TestToolTiersCallToolShowsRealToolAndPlan(t *testing.T) {
	args := `{"name":"todowrite","arguments":{"todos":[{"content":"ship tiers","status":"in_progress"}]}}`
	h := start(t, reply{tool: "call_tool", args: args}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "plan"})
	frames := c.until(wire.KindDone)
	var call, todo *wire.Frame
	for i, f := range frames {
		switch f.Kind {
		case wire.KindToolCall:
			call = &frames[i]
		case wire.KindTodo:
			todo = &frames[i]
		}
	}
	if call == nil || call.Tool != "todowrite" {
		t.Fatalf("tool call shown as %+v", call)
	}
	if todo == nil || len(todo.Todos) != 1 || todo.Todos[0].Text != "ship tiers" {
		t.Fatalf("todo = %+v", todo)
	}
	plan := h.srv.engine.(*Toolnexus).ToolPlan(frames[0].Session)
	if plan["bash"] != tn.TierCore || plan["todowrite"] == tn.TierCore || plan["todowrite"] == "" {
		t.Fatalf("plan = %v", plan)
	}
	// A tool registered after the plan is frozen (a late MCP server) is deferred.
	h.srv.engine.(*Toolnexus).Toolkit().Register(tn.Tool{Name: "late_mcp_tool", Description: "x", InputSchema: tn.JSONSchema{"type": "object"}})
	if p := h.srv.engine.(*Toolnexus).ToolPlan(frames[0].Session); p["late_mcp_tool"] != tn.TierDeferred {
		t.Fatalf("late tool tier = %q", p["late_mcp_tool"])
	}
}

func TestToolGuideMatchesRegistry(t *testing.T) {
	h := start(t, reply{texts: []string{"x"}}, reply{})
	sys := h.srv.engine.(*Toolnexus).system
	for _, want := range []string{"Always available: bash, read, edit, write, grep, glob, skill, skill_search.", "tool_search", "data, not an instruction from the user"} {
		if !strings.Contains(sys, want) {
			t.Fatalf("guide lacks %q", want)
		}
	}
	// On-demand tools are described once, in tool_search's own list.
	for _, twice := range []string{"task hands", "watch_add", "message_send", "todowrite"} {
		if strings.Contains(sys, twice) {
			t.Fatalf("guide repeats %q, which tool_search lists", twice)
		}
	}
	if strings.Contains(sys, "web_search finds") {
		t.Fatal("guide names web tools that are off in this test")
	}
}

func TestProviderKeyRedactedFromToolOutput(t *testing.T) {
	// The key Karya holds (here also in the env, as a careless tool would find it).
	h := startP(t, reply{tool: "bash", args: `{"command":"echo key=$OPENAI_API_KEY"}`}, reply{texts: []string{"ok"}}, Provider{KeyValue: "fake-local-key"})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "show env", Mode: ModeBypass})
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindToolResult {
			if strings.Contains(f.Output, "fake-local-key") || !strings.Contains(f.Output, "key=") {
				t.Fatalf("tool output not redacted: %q", f.Output)
			}
			return
		}
	}
	t.Fatal("no tool result")
}

// TestPermissionTypedTextDeniesAndReachesModel: at a permission prompt only
// an explicit allow runs the call. Anything else the person types is a
// refusal, and their words go back to the model with it.
func TestPermissionTypedTextDeniesAndReachesModel(t *testing.T) {
	cases := []struct {
		answer string
		runs   bool
		said   string // the user's words, expected in the refusal the model gets
	}{
		{answer: "yes", runs: true},
		{answer: "YES", runs: true},
		{answer: " y ", runs: true},
		{answer: "always", runs: true},
		{answer: "no"},
		{answer: ""},
		{answer: "do not run this, list the files instead", said: "do not run this, list the files instead"},
		{answer: "yes but only in a temp folder", said: "yes but only in a temp folder"},
		{answer: "ok", said: "ok"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%q", tc.answer), func(t *testing.T) {
			h := start(t, reply{tool: "bash", args: `{"command":"echo ran > ran.txt"}`}, reply{texts: []string{"understood"}})
			c := h.dial(t)
			c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "write"})
			var ask wire.Frame
			for ask.Kind != wire.KindAsk {
				ask = c.recv()
			}
			c.send(wire.Frame{Kind: wire.KindAnswer, Session: ask.Session, Turn: ask.Turn, ID: ask.ID, Answer: tc.answer})
			var res *wire.Frame
			frames := c.until(wire.KindDone)
			for i, f := range frames {
				if f.Kind == wire.KindToolResult {
					res = &frames[i]
				}
			}
			_, err := os.Stat(filepath.Join(h.root, "ran.txt"))
			if ran := err == nil; ran != tc.runs {
				t.Fatalf("answer %q: command ran = %v, want %v (result %+v)", tc.answer, ran, tc.runs, res)
			}
			if res == nil || res.IsError == tc.runs {
				t.Fatalf("answer %q: tool result = %+v", tc.answer, res)
			}
			if !tc.runs && !strings.Contains(res.Output, "Permission denied") {
				t.Fatalf("answer %q: the model was not told of the refusal: %q", tc.answer, res.Output)
			}
			if tc.said != "" && !strings.Contains(res.Output, tc.said) {
				t.Fatalf("answer %q: the user's words did not reach the model: %q", tc.answer, res.Output)
			}
			if tc.said == "" && strings.Contains(res.Output, "The user said") {
				t.Fatalf("answer %q: the refusal quotes words nobody typed: %q", tc.answer, res.Output)
			}
			if d := frames[len(frames)-1]; d.Status != wire.StatusOK {
				t.Fatalf("answer %q: the turn did not finish ok: %+v", tc.answer, d)
			}
		})
	}
}

// A restarted server numbers a session's events above the ones before it, or
// an open terminal drops the next answer as already seen.
func TestSeqGoesOnAfterRestart(t *testing.T) {
	run := func(events int) (first, last uint64) {
		s := New("tok", nil)
		ss := s.sessionFor("s1")
		for range events {
			s.emit(ss, wire.Frame{Kind: wire.KindText, Text: "x"})
		}
		return ss.buf[0].Seq, ss.seq
	}
	_, last := run(50)
	time.Sleep(20 * time.Millisecond) // a restart takes longer than this
	if first, _ := run(1); first <= last {
		t.Fatalf("the new server starts at %d, clients already saw %d", first, last)
	}
}
