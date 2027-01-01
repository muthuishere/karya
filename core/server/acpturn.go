package server

// A turn run by an ACP agent: what it did is kept when the turn fails, an
// agent that may still be running the prompt is replaced, and a silent one is
// pointed out.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/sysprompt"
)

var (
	// acpTurnLimit is toolnexus' PermissionTimeout, which in fact bounds the
	// whole prompt and ends it without session/cancel. Only a stuck agent
	// should ever reach it; the permission wait has its own bound.
	acpTurnLimit = 24 * time.Hour
	// acpSettle is how long a cancelled agent has to end its prompt before it
	// is stopped.
	acpSettle = 5 * time.Second
	// acpQuietFirst is how long an agent is silent before the first notice;
	// each later notice waits twice as long.
	acpQuietFirst = 2 * time.Minute
)

// The record of a failed turn is sent again with every later prompt: keep it small.
const (
	acpRecordCalls = 40
	acpRecordArgs  = 200
	acpRecordOut   = 300
)

type acpCall struct {
	id, name, args, output string
	done, failed           bool
}

// acpTurn is what one ACP turn has done so far.
type acpTurn struct {
	notice func(string)
	wg     sync.WaitGroup // prompts in flight

	mu      sync.Mutex
	text    strings.Builder // of the prompt in flight, or the one that failed
	textOK  bool            // that prompt succeeded: toolnexus has its text
	calls   []*acpCall
	byID    map[string]*acpCall
	heard   time.Time // the agent's last update
	asking  int       // permission asks waiting for the user
	stopped bool      // the agent ignored a cancel and was stopped
}

func (t *acpTurn) record(ev tn.StreamEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.heard = time.Now()
	switch ev.Type {
	case "text":
		t.text.WriteString(ev.Delta)
	case "tool_call", "tool_call_args", "tool_result":
		c := t.byID[ev.ID]
		if c == nil {
			c = &acpCall{id: ev.ID}
			t.byID[ev.ID] = c
			t.calls = append(t.calls, c)
		}
		if ev.Name != "" {
			c.name = ev.Name
		}
		if len(ev.Args) > 0 {
			b, _ := json.Marshal(ev.Args)
			c.args = clip(string(b), acpRecordArgs)
		}
		if ev.Type == "tool_result" {
			c.done, c.failed, c.output = true, ev.IsError, clip(ev.Output, acpRecordOut)
		}
	}
}

// summary is the assistant message saved for a turn that did not finish. It is
// plain text, which every provider accepts.
func (t *acpTurn) summary(cause string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	if !t.textOK && t.text.Len() > 0 {
		b.WriteString(strings.TrimSpace(t.text.String()) + "\n\n")
	}
	fmt.Fprintf(&b, "[Karya: this turn failed before it finished: %s]", cause)
	if len(t.calls) == 0 {
		return b.String()
	}
	b.WriteString("\nTool calls the agent made first. They may have changed files or other state: check before running one again.")
	calls := t.calls
	if n := len(calls) - acpRecordCalls; n > 0 {
		fmt.Fprintf(&b, "\n(%d earlier calls left out)", n)
		calls = calls[n:]
	}
	for _, c := range calls {
		state := "no result"
		if c.done {
			state = "ok"
			if c.failed {
				state = "failed"
			}
		}
		fmt.Fprintf(&b, "\n- %s %s -> %s", c.name, c.args, state)
		if c.output != "" {
			b.WriteString(": " + strings.ReplaceAll(c.output, "\n", " "))
		}
	}
	return sysprompt.Defang(b.String()) // tool output cannot pose as Karya
}

// quietNote is the notice due for an agent silent since heard, or "".
func (t *acpTurn) quietNote(label string, next *time.Duration) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.asking > 0 {
		t.heard = time.Now() // it is waiting for the user, not silent
	}
	quiet := time.Since(t.heard)
	if quiet < acpQuietFirst {
		*next = acpQuietFirst
		return ""
	}
	if quiet < *next {
		return ""
	}
	*next *= 2
	running := ""
	for _, c := range t.calls {
		if !c.done {
			running = ", while running " + c.name
		}
	}
	return fmt.Sprintf("%s has sent nothing for %s%s. A long tool call can be quiet; Esc stops the turn.", label, quiet.Round(time.Second), running)
}

func (sc *sessClient) acpTurnNow() *acpTurn {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.turn
}

// acpHeard notes a sign of life from the agent (every session/update).
func (sc *sessClient) acpHeard(json.RawMessage) {
	if t := sc.acpTurnNow(); t != nil {
		t.mu.Lock()
		t.heard = time.Now()
		t.mu.Unlock()
	}
}

// acpGenerate is the agent's GenerateStream, watched.
func (sc *sessClient) acpGenerate(ctx context.Context, req tn.InProcessRequest, emit func(tn.StreamEvent)) (tn.InProcessResponse, error) {
	acp, t := sc.acp, sc.acpTurnNow()
	if t == nil {
		return acp.GenerateStream(ctx, req, emit)
	}
	t.wg.Add(1)
	defer t.wg.Done()
	t.mu.Lock()
	if t.textOK {
		t.text.Reset()
		t.textOK = false
	}
	t.heard = time.Now()
	t.mu.Unlock()

	returned, quietEnd := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(quietEnd)
		tick := time.NewTicker(acpQuietFirst / 4)
		defer tick.Stop()
		next := acpQuietFirst
		for {
			select {
			case <-returned:
				return
			case <-tick.C:
				if note := t.quietNote(sc.p.label(), &next); note != "" && t.notice != nil && ctx.Err() == nil {
					t.notice(note)
				}
			}
		}
	}()
	type reply struct {
		res tn.InProcessResponse
		err error
	}
	got := make(chan reply, 1)
	go func() {
		res, err := acp.GenerateStream(ctx, req, func(ev tn.StreamEvent) {
			t.record(ev)
			if emit != nil {
				emit(ev)
			}
		})
		got <- reply{res, err}
	}()
	var r reply
	select {
	case r = <-got:
	case <-ctx.Done():
		select {
		case r = <-got:
		case <-time.After(acpSettle):
			// Closing the agent does not release a cancelled toolnexus call
			// (it waits for the reply alone), so leave the call behind.
			log.Printf("karyad: session %s: acp %s did not end the cancelled prompt in %s; stopping it", sc.session, sc.p.label(), acpSettle)
			t.mu.Lock()
			t.stopped = true
			t.mu.Unlock()
			go acp.Close() // it waits for whoever still holds the agent's output
			r.err = ctx.Err()
		}
	}
	close(returned)
	<-quietEnd
	t.mu.Lock()
	t.textOK = r.err == nil
	t.mu.Unlock()
	return r.res, r.err
}

// acpThreadGenerate is GenerateStream for a thread's agent. An agent whose
// prompt failed or was cancelled may still hold it, so the thread's next turn
// starts a new one, with the saved history.
func (te *threadEntry) acpThreadGenerate(p Provider, storeKey string, acp *tn.ACPClient) generateStream {
	return func(ctx context.Context, req tn.InProcessRequest, emit func(tn.StreamEvent)) (tn.InProcessResponse, error) {
		te.mu.Lock()
		t := te.acpRec // the running turn's record (runThreadTurn)
		te.mu.Unlock()
		if t == nil {
			t = &acpTurn{byID: map[string]*acpCall{}}
		}
		sc := &sessClient{p: p, session: storeKey, acp: acp, turn: t}
		res, err := sc.acpGenerate(ctx, req, emit)
		if err != nil {
			te.mu.Lock()
			if te.acp == acp {
				te.acp, te.client = nil, nil
			}
			te.mu.Unlock()
			go acp.Close()
		}
		return res, err
	}
}

// acpThreadPermission answers a thread's agent by the rules of the thread's
// running turn: bypass allows, a foreground turn asks the user, a background
// one has nobody to ask and refuses. Grants are the thread's own.
func (e *Toolnexus) acpThreadPermission(te *threadEntry, p Provider, storeKey string) func(context.Context, json.RawMessage) (string, error) {
	return func(ctx context.Context, raw json.RawMessage) (string, error) {
		te.mu.Lock()
		sc := &sessClient{p: p, session: storeKey, mode: te.mode, ask: te.ask}
		te.mu.Unlock()
		return e.acpPermission(sc, storeKey)(ctx, raw)
	}
}

// saveFailedACP appends what an unfinished turn did to the history under key (a
// session's, or a thread's). toolnexus has saved the prompt by then, and
// nothing the agent did.
func (e *Toolnexus) saveFailedACP(key string, t *acpTurn, cause string) {
	if hist, err := e.store.Get(key); err == nil && len(hist) > 0 {
		if err := e.store.Save(key, append(hist, map[string]any{"role": "assistant", "content": t.summary(cause)})); err != nil {
			log.Printf("karyad: session %s: save the failed turn: %v", key, err)
		}
	}
}

// acpStream runs one turn on the session's ACP agent. A turn that does not
// finish is saved with what the agent did, and the agent is replaced unless it
// confirmed the cancel: the next prompt carries the saved history to a new one.
func (e *Toolnexus) acpStream(ctx context.Context, session, prompt string, h TurnHooks, sc *sessClient, tk *tn.Toolkit) (<-chan tn.StreamEvent, error) {
	t := &acpTurn{notice: h.OnNotice, byID: map[string]*acpCall{}}
	sc.mu.Lock()
	sc.turn = t
	sc.mu.Unlock()
	ch, err := sc.c.StreamWithID(ctx, prompt, tk, session)
	if err != nil {
		return nil, err
	}
	out := make(chan tn.StreamEvent)
	go func() {
		defer close(out) // the next turn starts only after the save and the drop
		done, cause := false, "interrupted"
		for ev := range ch {
			done = done || ev.Type == "done"
			if ev.Type == "error" && ev.Err != nil && ctx.Err() == nil {
				cause = clip(ev.Err.Error(), acpRecordOut)
			}
			out <- ev
		}
		if done {
			return
		}
		t.wg.Wait()
		e.saveFailedACP(session, t, cause)
		t.mu.Lock()
		stopped := t.stopped
		t.mu.Unlock()
		if ctx.Err() != nil && !stopped {
			return // the agent ended the cancelled prompt: it is free
		}
		e.cmu.Lock()
		if e.clients[session] == sc {
			delete(e.clients, session)
		}
		e.cmu.Unlock()
		go sc.close() // it waits for whoever still holds the agent's output
	}()
	return out, nil
}
