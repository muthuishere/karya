package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/wire"
)

// A session says what it is doing: working while a turn runs, input_needed
// while it waits for the user, idle when it is the user's move.
func TestSessionStateIsEmitted(t *testing.T) {
	h := start(t, reply{tool: "bash", args: `{"command":"echo hi"}`}, reply{texts: []string{"done"}})
	c, q := h.dial(t), h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "run it"})
	var states, order []string
	var session string
	for f := (wire.Frame{}); f.Kind != wire.KindDone; {
		f = c.recv()
		session = f.Session
		order = append(order, string(f.Kind))
		switch f.Kind {
		case wire.KindState:
			states = append(states, f.State)
		case wire.KindAsk:
			if got := q.query("state", session, "").Output; !strings.Contains(got, wire.StateInputNeeded) {
				t.Errorf("state query while asking = %q", got)
			}
			c.send(wire.Frame{Kind: wire.KindAnswer, Session: f.Session, Turn: f.Turn, ID: f.ID, Answer: "yes"})
		}
	}
	if got, want := strings.Join(states, " "), "working input_needed working idle"; got != want {
		t.Fatalf("states = %q, want %q (frames %v)", got, want, order)
	}
	// input_needed follows its ask; idle is the last frame before done.
	joined := strings.Join(order, " ")
	if !strings.Contains(joined, "ask state") || !strings.HasSuffix(joined, "state done") {
		t.Fatalf("frame order = %v", order)
	}
	if got := q.query("state", session, "").Output; !strings.Contains(got, wire.StateIdle) {
		t.Errorf("state query after the turn = %q", got)
	}
	// A client that attaches later is told the state at once.
	late := h.dial(t)
	late.send(wire.Frame{Kind: wire.KindAttach, Session: session})
	if a := late.recv(); a.Kind != wire.KindAttached || a.State != wire.StateIdle {
		t.Fatalf("attached = %+v", a)
	}
}

// The Notification hook is how a script learns that Karya is waiting for
// the user (to ring a bell, post a message, light a tab).
func TestNotificationHookFiresWhenInputIsNeeded(t *testing.T) {
	out := filepath.Join(t.TempDir(), "note.json")
	withHooks(t, `{"hooks":{"Notification":[{"hooks":[`+hookCmd("cat > "+out, "")+`]}]}}`)
	h := start(t, reply{tool: "bash", args: `{"command":"echo hi"}`}, reply{texts: []string{"done"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "run it"})
	var ask wire.Frame
	for ask.Kind != wire.KindAsk {
		ask = c.recv()
	}
	var raw []byte
	for i := 0; i < 100 && len(raw) == 0; i++ { // the hook runs beside the ask, not before it
		time.Sleep(20 * time.Millisecond)
		raw, _ = os.ReadFile(out)
	}
	c.send(wire.Frame{Kind: wire.KindAnswer, Session: ask.Session, Turn: ask.Turn, ID: ask.ID, Answer: "no"})
	c.until(wire.KindDone)
	for _, want := range []string{`"hook_event_name":"Notification"`, `"notification_type":"input_needed"`, ask.Session, "bash"} {
		if !strings.Contains(strings.ReplaceAll(string(raw), `": "`, `":"`), want) {
			t.Fatalf("hook input lacks %s: %s", want, raw)
		}
	}
}
