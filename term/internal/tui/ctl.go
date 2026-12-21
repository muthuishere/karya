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

// startCtl opens this UI's control socket (karya ctl). A failure only
// warns: the UI runs without it.
func startCtl(dir string, prog func() *tea.Program) *ctl.Server {
	if !ctl.Enabled() {
		return nil
	}
	h := &ctlHandler{prog: prog}
	s, err := ctl.Listen(dir, h.handle)
	if err != nil {
		fmt.Fprintln(os.Stderr, "karya: control socket off:", err)
		return nil
	}
	go func() { // keep the registry's session id and name current
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-s.Done():
				return
			case <-t.C:
			}
			if prog() == nil {
				continue
			}
			v, err := h.onUI(func(m *ui.Model) any { id, name := m.CtlIdentity(); return [2]string{id, name} })
			if err != nil {
				continue
			}
			sn := v.([2]string)
			s.SetSession(sn[0], sn[1])
		}
	}()
	return s
}

// canonDir is dir with symlinks resolved, so ctl's folder match is exact.
func canonDir(dir string) string {
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	return dir
}

type ctlHandler struct{ prog func() *tea.Program }

var errNotRunning = errors.New("the UI is not running")

// onUI runs fn on the UI goroutine and returns its result.
func (h *ctlHandler) onUI(fn func(m *ui.Model) any) (any, error) {
	p := h.prog()
	if p == nil {
		return nil, errNotRunning
	}
	ch := make(chan any, 1)
	go p.Send(ui.CtlMsg{Fn: func(m *ui.Model) tea.Cmd { ch <- fn(m); return nil }})
	select {
	case v := <-ch:
		return v, nil
	case <-time.After(10 * time.Second):
		return nil, errors.New("the UI did not answer in 10s")
	}
}

// keys sends key messages through the program, then waits until the UI
// has handled them.
func (h *ctlHandler) keys(ks []tea.KeyPressMsg) error {
	p := h.prog()
	if p == nil {
		return errNotRunning
	}
	for _, k := range ks {
		p.Send(k)
	}
	// The barrier: queued behind the keys. An @file menu they opened is
	// waited for too, so the next key or read acts on the open menu.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		v, err := h.onUI(func(m *ui.Model) any { return m.MentionLoading() })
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
