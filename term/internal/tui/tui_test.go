package tui

import (
	"errors"
	"testing"

	"github.com/muthuishere/karya/term/internal/wire"
)

// A dead link must not turn the UI's background queries into a loop of
// finished turns (each Done asks for the inventory again).
func TestSenderDoesNotLoopOnDeadLink(t *testing.T) {
	var sent, notified int
	dead := false
	var send func(wire.Out)
	send = newSender(func(wire.Out) error { sent++; return errors.New("broken pipe") },
		func(in wire.In) {
			notified++
			if _, ok := in.(wire.Done); ok && notified < 100 {
				send(wire.Query{Name: "inventory"}) // what the UI does on every Done
			}
		}, func() bool { return dead })

	send(wire.Submit{Text: "hi"})
	if notified != 1 || sent != 2 {
		t.Fatalf("one failed submit = %d reports, %d sends (the query's failure must be silent)", notified, sent)
	}
	dead = true
	notified, sent = 0, 0
	send(wire.Query{Name: "inventory"})
	if notified != 0 || sent != 0 {
		t.Fatalf("dead link: query reported %d times, sent %d", notified, sent)
	}
	send(wire.Submit{Text: "hi"})
	if notified != 1 || sent != 0 {
		t.Fatalf("dead link: submit = %d reports, %d sends", notified, sent)
	}
}
