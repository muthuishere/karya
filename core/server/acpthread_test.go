package server

import (
	"strings"
	"testing"
)

// A failed turn of a thread an ACP agent runs is saved like the main
// session's: the text so far, the tool calls and the reason. The next turn
// gets it.
func TestACPThreadFailedTurnKeepsWork(t *testing.T) {
	isolate(t)
	r := newMailRig(t, nil)
	r.e.provider = acpProvider()
	id := r.spawn(map[string]any{})
	eventually(t, "the thread to rest", func() bool { return r.meta(id).Status == ThreadStatusIdle })

	r.send(id, "WORKFAIL please")
	eventually(t, "the failed turn to be saved", func() bool {
		got := r.saved(id)
		for _, w := range []string{"this turn failed", "Failed query", "partial answer", "edit notes.txt", "wrote 3 lines", "run tests"} {
			if !strings.Contains(got, w) {
				return false
			}
		}
		return true
	})
	eventually(t, "the thread to rest", func() bool { return r.meta(id).Status != ThreadStatusRunning })
	r.send(id, "HISTORY")
	eventually(t, "the next turn to carry it", func() bool { return strings.Contains(r.saved(id), "carried=true") })
}

func TestACPThreadCancelledTurnKeepsWork(t *testing.T) {
	isolate(t)
	r := newMailRig(t, nil)
	r.e.provider = acpProvider()
	id := r.spawn(map[string]any{})
	eventually(t, "the thread to rest", func() bool { return r.meta(id).Status == ThreadStatusIdle })

	te, err := r.e.findThread(mailSess, id)
	if err != nil {
		t.Fatal(err)
	}
	sent := make(chan struct{})
	go func() { defer close(sent); r.send(id, "CANCELOK") }()
	eventually(t, "the agent to start working", func() bool {
		te.mu.Lock()
		rec := te.acpRec
		te.mu.Unlock()
		if rec == nil {
			return false
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.calls) == 2
	})
	te.mu.Lock()
	cancel := te.cancel
	te.mu.Unlock()
	cancel()
	<-sent
	eventually(t, "the cancelled turn to be saved", func() bool {
		got := r.saved(id)
		return strings.Contains(got, "interrupted") && strings.Contains(got, "wrote 3 lines")
	})
}
