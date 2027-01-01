package server

// Code Mode (issue #28): the session offers the model two tools, REPL and
// Poll, and the model drives Karya's tools from a JavaScript program. This
// file holds the on/off decision and the /codemode command; the tool surface
// and the script bridge are in codemode_repl.go.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cm "github.com/muthuishere/clicodemode/codemode"
	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/codemode"
	"github.com/muthuishere/karya/core/hooks"
)

func init() {
	queries["codemode"] = queryCodeMode
	queries["session_end"] = querySessionEnd
}

// querySessionEnd is sent when a terminal leaves a session for a new one
// (/clear): the session's scripts stop and their runtime goes.
func querySessionEnd(s *Server, _ context.Context, session, _ string) (string, error) {
	e, ok := s.engineReady().(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	e.cmEnd(session)
	return "", nil
}

// cmEnd closes session's script runtime (the session ended or was cleared):
// its scripts stop. Its /codemode choice and failure count stay; a later
// REPL call in it starts a fresh runtime (cmEnsure).
func (e *Toolnexus) cmEnd(session string) {
	e.cm.mu.Lock()
	cs := e.cm.sess[session]
	e.cm.mu.Unlock()
	if cs == nil {
		return
	}
	cs.mu.Lock()
	s := cs.s
	cs.s = nil
	cs.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

// codeModeState is the engine's per-session Code Mode bookkeeping.
type codeModeState struct {
	mu   sync.Mutex
	sess map[string]*cmSession
}

// cmSession is one Karya session's Code Mode state.
type cmSession struct {
	e  *Toolnexus
	id string

	mu       sync.Mutex
	override *bool // /codemode on|off for this session
	fellBack bool  // switched to normal tools after too many failures
	fails    int   // model-caused script failures in a row

	// The script runtime, made on the first REPL call (codemode_repl.go).
	reg    *cm.Registry
	eng    *cm.Engine
	s      *cm.Session
	opTool map[string]string // op name -> Karya tool name
	defRev uint64            // registry revision the namespaces were defined from
	tk     *tn.Toolkit       // the two tools this session advertises
	stop   error             // a hook stopped the turn during the current script
	notes  []string          // per-call follow-ups for the next REPL result
	seq    atomic.Int64
}

// reset forgets the session's failures and fallback (/codemode reset).
func (cs *cmSession) reset() {
	cs.mu.Lock()
	cs.fellBack, cs.fails = false, 0
	cs.tk = nil // a fallback filled it with the normal tools
	s := cs.s
	cs.mu.Unlock()
	if s != nil {
		s.Reset() // the scripts' own variables; the namespaces stay defined
	}
}

// cmFor is session's state, created on first use.
func (e *Toolnexus) cmFor(session string) *cmSession {
	e.cm.mu.Lock()
	defer e.cm.mu.Unlock()
	if e.cm.sess == nil {
		e.cm.sess = map[string]*cmSession{}
	}
	cs := e.cm.sess[session]
	if cs == nil {
		cs = &cmSession{e: e, id: session}
		e.cm.sess[session] = cs
	}
	return cs
}

// cmLoadConfig reads code_mode from the user, folder and policy files.
// Replaced in tests.
var cmLoadConfig = func(root string) codemode.Config {
	return codemode.Load(codemode.DefaultPaths(homeDir(), root, hooks.PolicyPath()))
}

// cmRecordPath is the per-model fallback record. Replaced in tests.
var cmRecordPath = func() string { return codemode.RecordPath(homeDir()) }

// ownTools: the provider runs its own tool loop (ACP agent, exec adapter).
func ownTools(p Provider) bool { return len(p.ACP) > 0 || len(p.Exec) > 0 }

// codeModeFor decides whether session runs in Code Mode on p, and why.
func (e *Toolnexus) codeModeFor(session string, p Provider) (bool, string) {
	if e.InCoordinatorMode(session) && !ownTools(p) {
		return false, "coordinator mode uses its standard tool profile"
	}
	cfg := cmLoadConfig(e.root)
	cs := e.cmFor(session)
	cs.mu.Lock()
	in := codemode.Inputs{OwnTools: ownTools(p), Ref: p.label(), Session: cs.override, FellBack: cs.fellBack}
	cs.mu.Unlock()
	in.Fallbacks = codemode.LoadRecord(cmRecordPath())[in.Ref].Fallbacks
	return cfg.Decide(in)
}

// fallbackAfter is the configured failure threshold.
func (e *Toolnexus) fallbackAfter() int {
	if n := cmLoadConfig(e.root).FallbackAfter; n > 0 {
		return n
	}
	return codemode.DefaultFallbackAfter
}

// dropClient makes the session's next turn build a fresh client (a Code Mode
// switch changes the tools it is built with).
func (e *Toolnexus) dropClient(session string) {
	e.cmu.Lock()
	if sc := e.clients[session]; sc != nil {
		sc.close()
		delete(e.clients, session)
	}
	e.cmu.Unlock()
}

// queryCodeMode is /codemode [on|off|status|reset].
func queryCodeMode(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	return e.CodeModeCommand(session, arg)
}

// CodeModeCommand runs /codemode for session.
func (e *Toolnexus) CodeModeCommand(session, arg string) (string, error) {
	verb := strings.ToLower(strings.TrimSpace(arg))
	if verb == "" {
		verb = "status"
	}
	if session == "" || !validID(session) {
		return "", errors.New("no session yet: send a message first (or set code_mode in ~/.karya/karya.json)")
	}
	p, err := e.ProviderFor(session)
	if err != nil {
		return "", err
	}
	cs := e.cmFor(session)
	switch verb {
	case "on", "off":
		if verb == "on" {
			if ownTools(p) {
				return "", fmt.Errorf("%s runs its own tools; Code Mode does not apply to it", p.label())
			}
			if cmLoadConfig(e.root).PolicyOff {
				return "", errors.New("Code Mode is disabled by the machine's managed policy")
			}
		}
		on := verb == "on"
		cs.mu.Lock()
		cs.override = &on
		cs.fellBack = false
		cs.fails = 0
		cs.tk = nil // a fallback filled it with the normal tools
		cs.mu.Unlock()
		e.dropClient(session)
	case "reset":
		if err := codemode.ClearRecord(cmRecordPath(), p.label()); err != nil {
			return "", err
		}
		cs.reset()
		e.dropClient(session)
	case "status":
	default:
		return "", fmt.Errorf("unknown /codemode argument %q (on, off, status, reset)", arg)
	}
	on, why := e.codeModeFor(session, p)
	// The harness decides first: codemode always runs scripts, freehand never.
	switch hm, _ := e.harnessFor(session, p); hm {
	case HarnessCodeMode:
		on, why = true, "the codemode harness, /harness to change"
	case HarnessFreehand:
		on, why = false, "the freehand harness, /harness to change"
	}
	state := "off"
	if on {
		state = "on"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "code mode: %s (%s)\n", state, why)
	cs.mu.Lock()
	fmt.Fprintf(&b, "model: %s; script failures in a row: %d of %d\n", p.label(), cs.fails, e.fallbackAfter())
	cs.mu.Unlock()
	if r, ok := codemode.LoadRecord(cmRecordPath())[p.label()]; ok {
		fmt.Fprintf(&b, "recorded fallbacks for this model: %d (last %s)\n", r.Fallbacks, r.Last)
	}
	for _, w := range cmLoadConfig(e.root).Warnings {
		b.WriteString(w + "\n")
	}
	if verb != "status" {
		b.WriteString("applies from the next message\n")
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// codeModePrompt closes the system prompt of a Code Mode client: the tool
// guide above it names tools the model reaches only from a program there.
// A provider that keeps the system prompt in the session's history carries
// it past a switch to normal tools, so it holds in both modes.
const codeModePrompt = `<code_mode>
While your tools are REPL and Poll (Code Mode), every tool named above is a function inside a JavaScript program you run with REPL, not a tool you call yourself: tools.<name>({...}) takes the same arguments as the tool, mcp.<server>.<tool>({...}) reaches MCP servers, skills.search and skills.load find and read skills, agent.run starts a sub-agent, web.fetch and web.search read the web, and $` + "`cmd`" + ` runs a shell command. tool_search and call_tool are not needed there; describe() lists what a program can call. Put several steps in one program when they do not need you in between, and return only what you need to read. A program still running comes back with a handle; collect it with Poll. If the session moves to normal tools, call them directly.
</code_mode>`

// withCodeMode is the system prompt for a client built with or without
// Code Mode. The session's pinned prompt (snapshot, cache plan) is the same
// either way.
func withCodeMode(system string, code bool) string {
	if !code {
		return system
	}
	return joinNonEmpty(system, codeModePrompt)
}

// today is the date stamped on a fallback record.
var today = func() string { return time.Now().Format("2006-01-02") }
