package ui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/muthuishere/karya/term/internal/wire"
)

// Every key name the UI switches on parses to a key whose String() is that
// name, so `karya ctl key NAME` reaches the same case a real key does.
func TestParseKeyRoundTrip(t *testing.T) {
	for _, name := range []string{"enter", "esc", "tab", "shift+tab", "up", "down", "left", "right",
		"pgup", "pgdown", "home", "end", "backspace", "ctrl+c", "ctrl+p", "ctrl+a", "ctrl+v", "ctrl+end",
		"ctrl+n", "ctrl+j", "ctrl+k", "shift+enter", "alt+enter", "q", "g", "G", "y", "space"} {
		k, err := ParseKey(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if k.String() != name {
			t.Errorf("ParseKey(%q).String() = %q", name, k.String())
		}
	}
	if _, err := ParseKey("hyper+x"); err == nil {
		t.Error("unknown modifier accepted")
	}
	if _, err := ParseKey("bogus"); err == nil {
		t.Error("unknown key accepted")
	}
}

func feed(m *Model, keys []string) {
	for _, n := range keys {
		k, _ := ParseKey(n)
		m.Update(k)
	}
}

func TestCtlTypeMenuSelectAnswer(t *testing.T) {
	var sent []wire.Out
	m := New(Config{Send: func(o wire.Out) { sent = append(sent, o) }})
	for _, k := range TypeKeys("/the") {
		m.Update(k)
	}
	if st := m.CtlState(); st.Input != "/the" || st.Menu != "slash" {
		t.Fatalf("state %+v", st)
	}
	keys, err := m.CtlSelectKeys("/theme")
	if err != nil {
		t.Fatal(err)
	}
	feed(m, keys)
	mn := m.CtlMenu()
	if mn.Kind != "picker" || mn.Title != "Theme" || len(mn.Items) == 0 {
		t.Fatalf("menu %+v", mn)
	}
	feed(m, []string{"esc"})
	if m.CtlMenu().Kind != "none" {
		t.Fatal("esc left the picker open")
	}

	m.Update(InMsg{In: wire.Ask{ID: "a1", Prompt: "run bash?", Options: []string{"Allow", "Always", "Deny"}}})
	if st := m.CtlState(); st.State != "asking" || st.Prompt == nil || len(st.Prompt.Options) != 3 {
		t.Fatalf("state %+v", st)
	}
	keys, err = m.CtlAnswerKeys(true, true)
	if err != nil || len(keys) != 2 || keys[0] != "down" { // to "Always", not its first-letter twin "Allow"
		t.Fatalf("keys %v %v", keys, err)
	}
	feed(m, keys)
	if a, ok := sent[len(sent)-1].(wire.Answer); !ok || a.Text != "Always" {
		t.Fatalf("sent %+v", sent[len(sent)-1])
	}
	if _, err := m.CtlAnswerKeys(true, false); err == nil {
		t.Fatal("answered with no prompt pending")
	}
}

func TestCtlSessionMessages(t *testing.T) {
	m := New(Config{})
	m.tr.addUser("hi")
	m.Update(InMsg{In: wire.Text{Delta: "para one\n\npara two"}})
	m.Update(InMsg{In: wire.Done{Reason: "end"}})
	m.tr.addNote("a note")
	m.tr.addUser("again")
	m.Update(InMsg{In: wire.Text{Delta: "second"}})
	got := m.CtlSession()
	if len(got) != 4 || got[1].Role != "assistant" || got[1].Text != "para one\n\npara two" || got[3].Text != "second" {
		t.Fatalf("%+v", got)
	}
	if st := m.CtlState(); st.LastAssistant != "second" {
		t.Fatalf("last %q", st.LastAssistant)
	}
	var _ tea.Msg = CtlMsg{}
}

func TestCtlQueuedTurnIsNeverIdle(t *testing.T) {
	st := func(m *Model) string { return m.CtlState().State }
	feedIn := func(m *Model, ins ...wire.In) {
		for _, in := range ins {
			m.Update(InMsg{In: in})
		}
	}
	t.Run("done then queued start is working", func(t *testing.T) {
		m := New(Config{Send: func(wire.Out) {}})
		feedIn(m, wire.Queued{Position: 1, Prompt: "b", Mine: true}, wire.Done{Reason: "end"})
		if s := m.CtlState(); s.State != "working" || s.Activity != "queued" {
			t.Fatalf("waiting prompt: %+v", s.State)
		}
		feedIn(m, wire.Queued{Position: 0, Prompt: "b", Mine: true})
		if s := m.CtlState(); s.State != "working" || len(s.Queue) != 0 || !s.Busy {
			t.Fatalf("started: state %q queue %v busy %v", s.State, s.Queue, s.Busy)
		}
		feedIn(m, wire.Done{Reason: "end"})
		if st(m) != "idle" {
			t.Fatalf("after the last done: %q", st(m))
		}
	})
	t.Run("cancel drains the queue", func(t *testing.T) {
		m := New(Config{Send: func(wire.Out) {}})
		m.busy = true
		feedIn(m, wire.Queued{Position: 1, Prompt: "a"}, wire.Queued{Position: 2, Prompt: "b"})
		feedIn(m, wire.Done{Reason: "cancelled"}, wire.Done{Reason: "cancelled"}, wire.Done{Reason: "cancelled"})
		if s := m.CtlState(); len(s.Queue) != 0 || s.State != "idle" {
			t.Fatalf("queue %v state %q", s.Queue, s.State)
		}
	})
	t.Run("disconnect clears the queue", func(t *testing.T) {
		m := New(Config{Send: func(wire.Out) {}})
		feedIn(m, wire.Queued{Position: 1, Prompt: "a"}, wire.Done{Reason: "disconnected: x"})
		if len(m.CtlState().Queue) != 0 {
			t.Fatal("queue kept")
		}
	})
}
