package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/wire"
	tn "github.com/muthuishere/toolnexus/golang"
)

// expiringEngine asks one question that may stay open for a moment only.
type expiringEngine struct {
	Engine
	got chan tn.Answer
}

func (e *expiringEngine) Stream(_ context.Context, _, _ string, h TurnHooks) (<-chan tn.StreamEvent, error) {
	ch := make(chan tn.StreamEvent)
	go func() {
		defer close(ch)
		a, _ := h.WaitFor(tn.Request{ID: "perm-1", Kind: "approval", Prompt: "Allow bash? ls",
			Data: map[string]any{"options": []any{AllowOnce, Deny}, askExpires: 50 * time.Millisecond}})
		e.got <- a
	}()
	return ch, nil
}

// A question nobody answers is refused and its popup is closed by ID, so it
// does not stay on screen for an agent that has gone on (#15).
func TestUnansweredQuestionExpires(t *testing.T) {
	eng := &expiringEngine{got: make(chan tn.Answer, 1)}
	h := start(t, reply{}, reply{}, func(s *Server) { eng.Engine = s.engine; s.engine = eng })
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "go"})
	asked, closed := false, false
	for _, f := range c.until(wire.KindNotice) {
		asked = asked || f.Kind == wire.KindAsk && f.ID == "perm-1"
		closed = closed || f.Kind == wire.KindNotice && f.ID == "perm-1" && strings.Contains(f.Text, "not answered in time")
	}
	if !asked || !closed {
		t.Fatalf("asked %v, closed %v", asked, closed)
	}
	if a := <-eng.got; a.Ok {
		t.Fatalf("an unanswered question was allowed: %+v", a)
	}
}
