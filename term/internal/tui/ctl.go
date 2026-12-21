package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/muthuishere/karya/term/internal/ctl"
	"github.com/muthuishere/karya/term/internal/ui"
)

// startCtl opens this UI's control socket (karya ctl) and lists the UI once
// it answers. ids carries each new session id and name. The returned
// function ends it; call it when p has finished. A failure only warns: the
// UI runs without the socket.
func startCtl(dir string, p *tea.Program, ids <-chan [2]string) (stop func()) {
	if !ctl.Enabled() {
		return func() {}
	}
	h := &ctlHandler{p: p, quit: make(chan struct{})}
	s, err := ctl.Listen(dir, h.handle)
	if err != nil {
		fmt.Fprintln(os.Stderr, "karya: control socket off:", err)
		return func() {}
	}
	go h.publish(s, ids)
	return func() {
		close(h.quit)
		s.Close()
	}
}

// publish keeps the registry entry current, from the moment the UI answers.
func (h *ctlHandler) publish(s *ctl.Server, ids <-chan [2]string) {
	var id [2]string
	for {
		v, err := h.onUI(func(m *ui.Model) any { id, name := m.CtlIdentity(); return [2]string{id, name} })
		if err == nil {
			id = v.([2]string)
			break
		}
		if errors.Is(err, errQuit) {
			return
		}
	}
	for {
		var again <-chan time.Time
		if s.Publish(id[0], id[1]) != nil {
			again = time.After(time.Second)
		}
		select {
		case <-h.quit:
			return
		case id = <-ids:
		case <-again:
		}
	}
}

// latest is an OnIdentity that never blocks the UI: ch, which must hold one
// value, keeps the newest.
func latest(ch chan [2]string) func(session, name string) {
	return func(session, name string) {
		select {
		case <-ch:
		default:
		}
		ch <- [2]string{session, name}
	}
}

// canonDir is dir with symlinks resolved, so ctl's folder match is exact.
func canonDir(dir string) string {
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	return dir
}

type ctlHandler struct {
	p    *tea.Program
	quit chan struct{} // closed when p has finished
}

var errQuit = errors.New("the UI has quit")

// onUI runs fn on the UI goroutine and returns its result. Before the
// program runs, it waits for it.
func (h *ctlHandler) onUI(fn func(m *ui.Model) any) (any, error) {
	ch := make(chan any, 1)
	go h.p.Send(ui.CtlMsg{Fn: func(m *ui.Model) tea.Cmd { ch <- fn(m); return nil }})
	select {
	case v := <-ch:
		return v, nil
	case <-h.quit:
		return nil, errQuit
	case <-time.After(10 * time.Second):
		return nil, errors.New("the UI did not answer in 10s")
	}
}

// wait answers when cond holds, or after d.
func (h *ctlHandler) wait(cond string, d time.Duration) ctl.Response {
	type watch struct {
		w    *ui.CtlWatch
		done <-chan error
	}
	v, err := h.onUI(func(m *ui.Model) any { w, done := m.CtlWatch(cond); return watch{w, done} })
	if err != nil {
		return ctl.Fail(err)
	}
	wt := v.(watch)
	answer := func(err error) ctl.Response {
		if err != nil {
			return ctl.Fail(err)
		}
		return ctl.Reply(ctl.Waited{Met: true})
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case err := <-wt.done:
		return answer(err)
	case <-h.quit:
		return ctl.Fail(errQuit)
	case <-timer.C:
	}
	h.onUI(func(m *ui.Model) any { m.CtlUnwatch(wt.w); return nil })
	select {
	case err := <-wt.done: // met while the time ran out
		return answer(err)
	default:
		return ctl.Reply(ctl.Waited{})
	}
}

// keys sends key messages through the program, then waits until the UI
// has handled them.
func (h *ctlHandler) keys(ks []tea.KeyPressMsg) error {
	for _, k := range ks {
		h.p.Send(k)
	}
	// The barrier: queued behind the keys. An @file menu they opened is
	// waited for too, so the next key or read acts on the open menu.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		v, err := h.onUI(func(m *ui.Model) any { return m.MentionLoading() })
		if errors.Is(err, errQuit) {
			return nil // the keys quit the UI, as asked
		}
		if err != nil || v == false || time.Now().After(deadline) {
			return err
		}
	}
}

func (h *ctlHandler) named(names []string) error {
	ks := make([]tea.KeyPressMsg, 0, len(names))
	for _, n := range names {
		k, err := ui.ParseKey(n)
		if err != nil {
			return err
		}
		ks = append(ks, k)
	}
	return h.keys(ks)
}

func (h *ctlHandler) handle(req ctl.Request) ctl.Response {
	view := func(fn func(m *ui.Model) any) ctl.Response {
		v, err := h.onUI(fn)
		if err != nil {
			return ctl.Fail(err)
		}
		return ctl.Reply(v)
	}
	plan := func(fn func(m *ui.Model) ([]string, error)) ctl.Response {
		var keys []string
		v, err := h.onUI(func(m *ui.Model) any {
			k, err := fn(m)
			keys = k
			return err
		})
		if err == nil && v != nil {
			err = v.(error)
		}
		if err == nil {
			err = h.named(keys)
		}
		if err != nil {
			return ctl.Fail(err)
		}
		return ctl.Reply(nil)
	}
	var err error
	switch req.Cmd {
	case "read", "status":
		return view(func(m *ui.Model) any { return m.CtlState() })
	case "menu":
		return view(func(m *ui.Model) any { return m.CtlMenu() })
	case "session":
		return view(func(m *ui.Model) any {
			if s := m.CtlSession(); s != nil {
				return s
			}
			return []ui.CtlMessage{}
		})
	case "commands":
		return view(func(m *ui.Model) any { return m.CtlCommands() })
	case "wait":
		return h.wait(req.Arg, time.Duration(req.WaitMS)*time.Millisecond)
	case "queue":
		if req.Arg == "clear" {
			return ctl.Fail(errors.New("the server has no way to drop queued prompts yet; esc cancels the running turn"))
		}
		return view(func(m *ui.Model) any { return m.CtlState().Queue })
	case "type":
		err = h.keys(ui.TypeKeys(req.Arg))
	case "send":
		if req.Queue {
			v, e := h.onUI(func(m *ui.Model) any { return m.CtlState().Busy })
			if e != nil {
				return ctl.Fail(e)
			}
			if !v.(bool) {
				return ctl.Fail(errors.New("--queue: the UI is idle, nothing to queue behind"))
			}
		}
		err = h.keys(append(ui.TypeKeys(req.Arg), tea.KeyPressMsg{Code: tea.KeyEnter}))
	case "key":
		err = h.named([]string{req.Arg})
	case "select":
		return plan(func(m *ui.Model) ([]string, error) { return m.CtlSelectKeys(req.Arg) })
	case "answer":
		return plan(func(m *ui.Model) ([]string, error) { return m.CtlAnswerKeys(req.Allow, req.Always) })
	default:
		err = fmt.Errorf("unknown command %q", req.Cmd)
	}
	if err != nil {
		return ctl.Fail(err)
	}
	return ctl.Reply(nil)
}
