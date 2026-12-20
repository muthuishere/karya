package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/memory"
)

// queryMemory is /memory: with no argument, where memory lives and its
// state; pause | resume (this session), off | on (the machine setting),
// lint.
func queryMemory(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	switch arg {
	case "":
		return e.memoryStatus(session), nil
	case "pause":
		if session == "" {
			return "", errors.New("no session yet")
		}
		e.mem.paused.Store(session, struct{}{})
		e.noteMemory(session, "Memory is paused for this session by the user."+memoryOffNote)
		return "memory paused for this session (/memory resume)", nil
	case "resume":
		if session == "" {
			return "", errors.New("no session yet")
		}
		if _, was := e.mem.paused.LoadAndDelete(session); !was {
			return "memory was not paused", nil
		}
		if set := e.memorySettings(); set.On() {
			e.noteMemory(session, e.memoryOnNote("Memory is resumed for this session."))
		}
		return "memory resumed for this session", nil
	case "off", "on":
		on := arg == "on"
		p, err := memory.Edit{Target: "machine", AutoMemory: &on}.Apply(memoryHome())
		if err != nil {
			return "", err
		}
		if on {
			if !e.memorySettings().On() {
				return "", fmt.Errorf("turned on in %s, but this folder's .karya/memory.json turns it off", p)
			}
			e.noteMemoryAll(e.memoryOnNote("Auto-memory was turned back on."))
		} else {
			e.noteMemoryAll("Auto-memory was turned off by the user." + memoryOffNote)
		}
		return fmt.Sprintf("auto-memory %s (%s)", arg, p), nil
	case "lint":
		var b strings.Builder
		for _, st := range e.memoryStores(e.memorySettings()) {
			for _, p := range st.Lint() {
				fmt.Fprintf(&b, "%s: %s\n", st.Name, p)
			}
		}
		if b.Len() == 0 {
			return "no problems", nil
		}
		return strings.TrimRight(b.String(), "\n"), nil
	}
	return "", fmt.Errorf("usage: /memory [pause|resume|off|on|lint]; /dream [store] consolidates")
}

// memoryStatus is the /memory summary: each store's folder (to open it),
// size and state.
func (e *Toolnexus) memoryStatus(session string) string {
	set := e.memorySettings()
	var b strings.Builder
	state := "on"
	if !set.On() {
		state = "off"
	} else if _, ok := e.mem.paused.Load(session); ok && session != "" {
		state = "paused for this session"
	}
	fmt.Fprintf(&b, "auto-memory: %s · dream: %s", state, set.DreamMode())
	if set.DreamMode() == memory.DreamIdle {
		fmt.Fprintf(&b, " (after %d idle minutes, once %d writes)", set.IdleMinutes(), set.MinWrites())
	}
	if set.DreamModel != "" {
		fmt.Fprintf(&b, " on %s", set.DreamModel)
	}
	fmt.Fprintf(&b, "\nsettings: %s, %s\n", memory.MachineFile(memoryHome()), memory.FolderFile(e.root))
	for _, st := range e.memoryStores(set) {
		ens, _ := st.Entries()
		ro := ""
		if st.ReadOnly {
			ro = " read-only"
		}
		ds := st.State()
		fmt.Fprintf(&b, "\n%-8s %d memories%s  %s", st.Name, len(ens), ro, st.Dir)
		if !ds.LastRun.IsZero() {
			fmt.Fprintf(&b, "  (dreamed %s)", ds.LastRun.Local().Format(time.DateTime))
		}
		if n := len(st.Lint()); n > 0 {
			fmt.Fprintf(&b, "  %d problem(s): /memory lint", n)
		}
	}
	return b.String()
}

// queryDream is /dream [store]: run the consolidation pass now.
func queryDream(s *Server, ctx context.Context, _, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	return e.Dream(ctx, arg)
}
