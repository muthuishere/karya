package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/wire"
)

// A manual compact folds the older turns into a summary: the next model
// request carries the summary and not the old messages, and the log on disk
// still has them.
func TestCompactNowSendsSummaryInsteadOfOldMessages(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		return map[string]any{"input_tokens": 50, "output_tokens": 1}
	})
	e, _, st := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: 200000})
	for i := 1; i <= 3; i++ {
		runTurn(t, e, "s1", fmt.Sprintf("question %d about the layout", i))
	}
	before, _ := st.Get("s1")

	n := len(rec.get())
	res, err := e.Compact(context.Background(), "s1", "keep the file names")
	if err != nil {
		t.Fatal(err)
	}
	after, _ := st.Get("s1")
	if res.MessagesBefore != len(before) || res.MessagesAfter != len(after) || len(after) >= len(before) || res.TokensAfter >= res.TokensBefore {
		t.Fatalf("result = %+v, history %d → %d messages", res, len(before), len(after))
	}
	calls := rec.get()[n:]
	if len(calls) != 1 || calls[0]["stream"] == true || !strings.Contains(js(calls[0]), "keep the file names") || !strings.Contains(js(calls[0]), "question 1 about the layout") {
		t.Fatalf("want one summary call with the old turns and the user's instructions, got %s", js(calls))
	}

	n = len(rec.get())
	runTurn(t, e, "s1", "question 4")
	sent := 0
	for _, b := range rec.get()[n:] {
		if b["stream"] != true {
			continue
		}
		sent++
		msgs := js(b["messages"])
		if strings.Contains(msgs, "question 1 about the layout") || strings.Contains(msgs, "question 2 about the layout") {
			t.Fatalf("old messages were sent after compact: %s", msgs)
		}
		for _, want := range []string{"summary of the work so far", "question 3 about the layout", "question 4"} {
			if !strings.Contains(msgs, want) {
				t.Fatalf("request after compact lacks %q: %s", want, msgs)
			}
		}
	}
	if sent == 0 {
		t.Fatal("no model request after compact; the test proves nothing")
	}

	// Compacting again and again ends: once only summaries are left to fold,
	// it is refused and the history is unchanged.
	var last error
	for i := 0; i < 5 && last == nil; i++ {
		left, _ := st.Get("s1")
		if _, last = e.Compact(context.Background(), "s1", ""); last != nil {
			if now, _ := st.Get("s1"); js(now) != js(left) {
				t.Fatalf("a refused compact changed the history: %s", js(now))
			}
		}
	}
	if !errors.Is(last, errNothingToCompact) {
		t.Fatalf("repeated compact = %v, want nothing to compact", last)
	}
	if _, err := e.Compact(context.Background(), "never-ran", ""); err == nil || !strings.Contains(err.Error(), "no messages yet") {
		t.Fatalf("empty session = %v", err)
	}
}

// The compact query answers in one line, and refuses with no session, no
// messages, and while a turn is running.
func TestQueryCompact(t *testing.T) {
	h := start(t, reply{texts: []string{strings.Repeat("a long answer line. ", 40)}, delay: 0}, reply{})
	c := h.dial(t)
	if f := c.query("compact", "", ""); !f.IsError || !strings.Contains(f.Output, "no session yet") {
		t.Fatalf("no session = %+v", f)
	}
	var sid string
	for _, p := range []string{"first question about the repo layout", "second question"} {
		c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: p, Session: sid})
		d := c.until(wire.KindDone)
		sid = d[len(d)-1].Session
	}
	f := c.query("compact", sid, "")
	if f.IsError || !strings.HasPrefix(f.Output, "compacted: ") || strings.Contains(f.Output, "\n") {
		t.Fatalf("compact = %+v", f)
	}
	active, _ := h.store.Get(sid)
	if strings.Contains(fmt.Sprint(active), "first question about the repo layout") || !strings.Contains(fmt.Sprint(active), "second question") {
		t.Fatalf("active context after compact: %v", active)
	}
}

func TestQueryCompactRefusesWhileATurnRuns(t *testing.T) {
	h := start(t, reply{texts: []string{"slow"}, delay: 3_000_000_000}, reply{})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hello"})
	var sid string
	for sid == "" {
		sid = c.recv().Session
	}
	c2 := h.dial(t)
	if f := c2.query("compact", sid, ""); !f.IsError || !strings.Contains(f.Output, "a turn is running") {
		t.Fatalf("compact during a turn = %+v", f)
	}
	c.send(wire.Frame{Kind: wire.KindCancel, Session: sid})
}
