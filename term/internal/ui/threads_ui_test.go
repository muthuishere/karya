package ui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

func TestPhase3bThreadSwitcherNavigateOpenSendBackAndStatus(t *testing.T) {
	m, r := newM(t, Config{}, 120, 30)

	// 1. Thread lifecycle events populate and transition status cleanly.
	m.Update(InMsg{wire.ThreadEvent{Kind: wire.KindThreadCreated, ThreadID: "thr-1", Status: "running", Text: "reviewer"}})
	if len(m.threads) != 1 || m.threads[0].Status != "running" {
		t.Fatalf("after thread_created: %+v", m.threads)
	}
	// Simulate list response with full metadata (style, model, harness, observer count).
	listPayload, _ := json.Marshal(uiThreadOpResp{
		OK: true,
		Threads: []uiThread{{
			ID:            "thr-1",
			Name:          "reviewer",
			Style:         "fork",
			Model:         "anthropic/claude-sonnet-5-5",
			Harness:       "freehand",
			Status:        "idle",
			Turns:         2,
			ObserverCount: 1,
			LastReply:     "looks clean",
			CreatedAt:     time.Now().Add(-5 * time.Second),
			UpdatedAt:     time.Now(),
		}},
	})
	m.Update(InMsg{wire.Result{Query: "thread_op", Output: string(listPayload)}})
	if m.threads[0].Status != "idle" || m.threads[0].ObserverCount != 1 {
		t.Fatalf("after list result: %+v", m.threads[0])
	}

	// 2. ctrl+a opens picker listing thread with id/name, status, style, model, harness, observer count.
	m.Update(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	if m.pick == nil {
		t.Fatal("ctrl+a did not open picker")
	}
	pv := m.ViewString()
	for _, want := range []string{"thread reviewer (thr-1)", "idle", "fork", "freehand", "1 obs"} {
		if !strings.Contains(pv, want) {
			t.Fatalf("picker missing %q:\n%s", want, pv)
		}
	}

	// 3. Enter opens the thread transcript view.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.focusThread == nil || m.focusThread.ID != "thr-1" {
		t.Fatalf("enter did not focus thread: %+v", m.focusThread)
	}
	if tv := ansi.Strip(m.ViewString()); !strings.Contains(tv, "thread reviewer (thr-1)") || !strings.Contains(tv, "looks clean") {
		t.Fatalf("focused thread view missing header or reply:\n%s", tv)
	}

	// 4. Typing + Enter sends to focused thread via thread_op send (not coordinator Submit).
	submitsBefore := len(r.submits())
	typeInEnter(m, "check edge cases")
	if len(r.submits()) != submitsBefore {
		t.Fatal("composer sent to coordinator instead of focused thread")
	}
	qs := r.queries("thread_op")
	if len(qs) == 0 || !strings.Contains(qs[len(qs)-1].Arg, `"op":"send"`) || !strings.Contains(qs[len(qs)-1].Arg, "check edge cases") {
		t.Fatalf("expected thread_op send query, got: %+v", qs)
	}

	// 5. Status transition via ThreadEvent updates focused header immediately.
	m.Update(InMsg{wire.ThreadEvent{Kind: wire.KindThreadArchived, ThreadID: "thr-1", Status: "archived"}})
	if m.focusThread.Status != "archived" {
		t.Fatalf("expected archived status, got %q", m.focusThread.Status)
	}

	// 6. Esc returns cleanly to coordinator view.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.focusThread != nil {
		t.Fatal("esc did not return to coordinator view")
	}
}
