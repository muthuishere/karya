package server

import (
	"context"
	"fmt"
	"github.com/muthuishere/karya/core/worktree"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/browser"
	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/lsp"
	"github.com/muthuishere/karya/core/proctree"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/sysprompt"
)

// Engine runs one turn. The server owns sessions and the wire; the engine
// owns the loop. waitFor is bound to the turn so an ask can be cancelled
// with it.
type Engine interface {
	Stream(ctx context.Context, session, prompt string, h TurnHooks) (<-chan tn.StreamEvent, error)
}

// TurnHooks are the server's per-turn callbacks into the engine.
type TurnHooks struct {
	WaitFor   func(tn.Request) (tn.Answer, error) // ask bridge, bound to the turn
	OnCompact func(Compaction)                    // context was compacted
	Mode      string                              // permission mode: "" = default, or bypass
	OnChild   func(ChildEvent)                    // a sub-agent's tool activity
	Host      *Host                               // server-side tools (watches, messages); nil = unavailable
	Command   *CommandTurn                        // a user command's allowed-tools and model; nil = none
	Images    []string                            // image files a person named in the prompt, as resolved paths; no others are attached
	OnNotice  func(string)                        // a one-line note for the user's transcript (a hook rewrote the prompt)
}

// Provider is the model endpoint. Keys stay in the environment; Toolnexus
// reads them.
type Provider struct {
	BaseURL string
	Style   tn.ClientStyle
	Model   string
	// ContextWindow (tokens) and CompactFraction set the compaction point,
	// window × fraction. Zero values take the defaults; a negative fraction
	// turns compaction off.
	ContextWindow   int
	CompactFraction float64
	// ListedWindow is the window the provider's cached model list states,
	// when config and KARYA_CONTEXT_WINDOW give none. It is reported to
	// clients, and planning uses it only when it is smaller than the
	// default (planWindow): a model listed at 1M does not suddenly compact
	// near 1M, but one listed at 32k no longer overflows.
	ListedWindow int
	// KeyEnv names the env var holding the API key (the name, never the
	// value). Empty = the engine's default for the three known provider
	// hosts; any other host needs it set.
	KeyEnv string
	// MaxOutput, CompactAt, Params and Thinking come from the provider/model
	// config: max_tokens, the compaction point, extra body keys, and reasoning level.
	MaxOutput int
	CompactAt float64
	Params    map[string]any
	Thinking  string
	// KeyRef is the configured key reference (env:NAME / sec:NAME), never a
	// value; error messages name it.
	KeyRef string
	// KeyValue is a key resolved in-process (sec:NAME). It wins over
	// KeyEnv, is redacted from every tool result, and is never logged.
	KeyValue string
	// NoKey: a local server that takes no key (ollama, lmstudio).
	NoKey bool
	// Headers are extra request headers, already resolved (never logged).
	Headers map[string]string
	// Dynamic: the key or a header came from a ${command}, so it expires and
	// the session's client is rebuilt when keys.CommandTTL has passed.
	Dynamic bool

	// Ref is "provider/model" when it came from the registry.
	Ref string
	// ACP, when set, is the agent command: the turn's model is that ACP
	// agent (toolnexus LoadACP), not an HTTP API.
	ACP    []string
	ACPEnv []string
	// ACPModes are the agent's session modes for Karya's default and bypass.
	ACPModes [2]string
	// ACPModeArgs are flags put after the command for default and bypass.
	ACPModeArgs [2][]string
	// Exec, when set, is the user's adapter program (docs/exec-provider.md).
	Exec []string
	// ExecText: Exec is a plain CLI that prints its answer (format "text").
	ExecText bool
	// ExecModelArgs are appended to Exec ({model} filled in) when Model isn't default.
	ExecModelArgs []string
}

// label is what /model shows.
func (p Provider) label() string {
	if p.Ref != "" {
		return p.Ref
	}
	return p.Model
}

// apiKey is the key value for in-process use (sub-agent runtimes take a
// value, not a name). Never logged.
func (p Provider) apiKey() string {
	if p.NoKey && p.KeyValue == "" {
		return "no-key" // local server; not a secret
	}
	if p.KeyValue != "" {
		return p.KeyValue
	}
	if p.KeyEnv == "" {
		return ""
	}
	return os.Getenv(p.KeyEnv)
}

// Toolnexus is the production Engine: one toolkit (builtins scoped to the
// folder, skills, MCP as it connects) swapped atomically, and a client per
// turn sharing one ConversationStore.
type Toolnexus struct {
	badMu    sync.Mutex     // guards bad
	bad      map[string]int // model ref -> its own failures (fallback ranking)
	root     string
	bg       *tn.BackgroundShells // run_in_background bash jobs, shared by all sessions
	provider Provider
	system   string
	// For a freehand session's prompt (harness.go): the rules section alone,
	// and the skill folders.
	rules     string
	ruleFiles []loader.RuleSection // the files in rules, for /context
	skillDirs []string
	fhsys     sync.Map // session -> *sessPrompt
	store     tn.ConversationStore
	fhist     *fileHistory // what the file tools changed, for rewind (filehistory.go)
	maxTurns  int
	anchors   sessionAnchors
	grants    sessionGrants
	web       *browser.Browser // headless browser, a fallback for the web tools; nil = none
	webt      *webTools        // web_search and web_fetch (webtools.go); nil = off
	lsp       *lsp.Manager     // language servers for the lsp tool and edit diagnostics; nil = off (lsp.go)

	tk     atomic.Pointer[tn.Toolkit]
	todos  todoNudger
	taskMu sync.Mutex
	tasks  map[string]map[string]string // session -> todo text -> status, for TaskCreated/TaskCompleted
	skills *skillCatalog                // skills: loaded here, not by toolnexus, so the prompt lists only the most used
	mu     sync.Mutex                   // mcp bookkeeping
	mcp    map[string]*tn.McpSource
	st     map[string]tn.McpStatus
	mt     mcpTrust // held project servers (mcptrust.go)

	usage *toolUsage // per-folder tool use counts, for tier ordering

	cmu     sync.Mutex
	clients map[string]*sessClient // one client per session, kept across turns

	// Registry mode (UseRegistry): each session runs the model it chose,
	// else defRef. Without a registry every session uses provider.
	reg       *providers.Registry
	defRef    string
	smu       sync.Mutex
	smodel    map[string]string // session -> "provider/model"
	smaxTurns map[string]int    // session -> per-session max-turns override

	xmem           atomic.Pointer[string] // crossmem bundle for new sessions (crossmem.go)
	xmemLoadedAt   atomic.Int64           // unix seconds of last successful crossmem load
	xmemLastErr    atomic.Pointer[string] // last crossmem load error for UI status surfacing
	xmemRefreshing atomic.Bool            // single-flight guard for background crossmem refresh
	xmemCtx        context.Context        // cancelled by Close: no crossmem child outlives the engine
	xmemStop       context.CancelFunc     // cancels xmemCtx
	xmemWG         sync.WaitGroup         // background crossmem runs; Close waits for them
	diet           contextDiet            // native re-read dedupe + image aging (#41)
	mem            memState               // auto-memory pause and pending notes (memory.go)
	sys            sync.Map               // session -> *sessPrompt, fixed for the session (sysprompt.go)
	pr             promptState            // prompt options, extra sections, pending reminders (sysprompt.go, reminders.go)
	coordMu        sync.Mutex             // guards coord (coordinator.go)
	coord          map[string]bool        // session -> coordinator mode (overrides KARYA_COORDINATOR_MODE)

	images    imageCache // prompt images, encoded for requests (inlineimages.go)
	inlineOff sync.Map   // session -> struct{}: the provider refused inlined images
	guardSeen sync.Map   // session+note -> struct{}: a history repair already logged (historyguard.go)
	inlineNow sync.Map   // session -> int: images inlined into the request in flight
	acpImages sync.Map   // provider ref -> bool: its ACP agent takes image blocks
	marks     markStore  // which prompts may carry which images (imagemarks.go)

	hk      *hooks.Dispatcher // the user's lifecycle hooks (hookfire.go); nil = none
	hst     hookState
	lastCtx sync.Map // session -> int: the newest request's context, as reported (callusage.go)
	refused sync.Map // session -> refusal: the request its provider last refused, until the turn's repair (refusal.go)
	turnUse sync.Map // session -> *turnUsage: this turn's per-call usage, summed (callusage.go)
	// session -> int: automatic compaction waits until the context is this
	// large, after an attempt that came to nothing (compact.go)
	compactFrom sync.Map
	ctel        cacheTelemetry // per-session cache plans and effectiveness (cacheplan.go, cachetel.go)

	cm      codeModeState  // per-session Code Mode state (codemode.go)
	hr      harnessState   // per-session ToolNexus harness selection (harness.go)
	th      thinkingState  // per-session thinking/reasoning override (thinking.go)
	plan    planState      // per-session Plan Mode state (plan.go)
	threads *threadManager // persistent child threads per session (threads.go)

	mailMu    sync.Mutex
	mailrooms map[string]*mailroom // session -> its agents' mailboxes (mailbox.go)

	routing routingState // subagent routing, delegation, and per-agent usage (routing.go)
}

// coreTools are always sent with their full schema; everything else is
// listed or deferred and loaded through tool_search (owner spec: lean
// default context, cache-stable prefix).
var coreTools = []string{"bash", "read", "edit", "write", "grep", "glob", "skill", "skill_search"}

// deferredTools are never listed in the request, only found through
// tool_search: specialist tools whose schema would weigh on every call.
//
// Also deferred: tools that only follow another one (a background shell, a
// thread, a watch, a sub-agent, Plan Mode) and ones for a rare kind of file
// or server. Their names say what they do, and the request still names them.
var deferredTools = []string{
	"lsp", "notebook_edit",
	"bash_output", "kill_shell", "task_stop",
	"thread_send", "thread_read", "thread_list", "thread_interrupt", "thread_archive",
	"watch_list", "watch_remove",
	"list_mcp_resources", "read_mcp_resource",
	"write_plan", "exit_plan_mode",
	"memory_read", "memory_write", // the Memory prompt section says how to use them
}

// sessClient keeps one Toolnexus client per session so its tool-tier plan
// and prompt-cache prefix stay the same turn after turn. The per-turn parts
// (ask bridge, compaction, permission gate) are swapped in for each turn;
// the server runs at most one turn per session at a time.
type sessClient struct {
	c           *tn.Client
	p           Provider
	acp         *tn.ACPClient // warm ACP session, when p.ACP is set
	mu          sync.Mutex
	cur         *tn.Hooks
	round       func(context.Context, tn.AfterRoundEvent) // this turn's round-end hook events, or nil
	ask         func(tn.Request) (tn.Answer, error)
	session     string
	born        time.Time        // when the client was built (see Provider.Dynamic)
	loadMode    string           // the permission mode the ACP agent was started in
	mode        string           // the running turn's permission mode (answers ACP permission requests)
	nudged      bool             // this turn already got the end-of-turn todo reminder
	stuck       stuckTracker     // rounds that repeat each other (fallback "stuck")
	code        bool             // Code Mode: built without tool tiers, given the REPL/Poll toolkit
	harnessName string           // active ToolNexus harness ("standard", "freehand", "codemode")
	fh          *freehandHarness // the freehand harness, for what /context reports as sent
	turn        *acpTurn         // the running turn of an ACP agent (acpturn.go)
}

// switchMode moves a live ACP session to mode with session/set_mode, when
// the agent's modes are mode ids and not launch arguments. False means the
// agent must be restarted instead.
func (sc *sessClient) switchMode(ctx context.Context, mode string) bool {
	if len(sc.p.ACPModeArgs[0])+len(sc.p.ACPModeArgs[1]) > 0 || sc.p.ACPModes[0] == "" || sc.p.ACPModes[1] == "" {
		return false
	}
	id := sc.p.ACPModes[0]
	if mode == ModeBypass {
		id = sc.p.ACPModes[1]
	}
	if err := sc.acp.SetMode(ctx, id); err != nil {
		log.Printf("karyad: session %s: acp %s: set mode %q: %v; restarting the agent", sc.session, sc.p.label(), id, err)
		return false
	}
	sc.loadMode = mode
	return true
}

func (sc *sessClient) hooks() *tn.Hooks {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.cur == nil {
		return &tn.Hooks{}
	}
	return sc.cur
}

// NewToolnexus builds the toolkit without MCP. Call StartMCP afterwards; it
// never blocks a turn.
func NewToolnexus(ctx context.Context, root string, p Provider, cfg loader.Config, store tn.ConversationStore) (*Toolnexus, error) {
	popts, err := promptOptionsFromEnv()
	if err != nil {
		return nil, err
	}
	maxTurns := 50
	if v := strings.TrimSpace(os.Getenv("KARYA_MAX_TURNS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			maxTurns = n
		}
	}
	e := &Toolnexus{root: root, provider: p, system: cfg.SystemPrompt, store: store, fhist: newFileHistory(root),
		rules: loader.RulesSection(cfg.Rules, cfg.Backend).Render(), ruleFiles: cfg.Rules, skillDirs: cfg.SkillDirs,
		maxTurns: maxTurns, smaxTurns: map[string]int{}, mcp: map[string]*tn.McpSource{}, st: map[string]tn.McpStatus{},
		usage: openUsage(root), clients: map[string]*sessClient{}, pr: promptState{opts: popts}}
	home, _ := os.UserHomeDir()
	e.skills = loadSkillCatalog(cfg.SkillDirs, e.usage, readPinnedSkills(home, root))
	// The browser starts on the first web call that needs it, not here.
	// KARYA_WEB=off leaves the web tools out; without an installed
	// Chromium-family browser they run on plain HTTP (and Playwright).
	if _, ok := browser.Discover(); ok && os.Getenv("KARYA_WEB") != "off" {
		e.web = &browser.Browser{}
	}
	e.webt = newWebTools(e.web)
	e.lsp = newLSP(root)
	if err := e.rebuild(ctx); err != nil {
		return nil, err
	}
	e.loadHooks()
	worktree.Hooks = worktreeHooks{e}
	go e.startupHooks(cfg.Rules) // Setup, InstructionsLoaded (hookevents.go)
	e.addMemorySection()         // memory.go
	e.system = staticPrompt(popts, e.system, toolGuide(e.tk.Load(), true), e.skills.prompt())
	e.xmemCtx, e.xmemStop = context.WithCancel(context.Background())
	e.goCrossmem(e.refreshCrossmem) // ready well before the first prompt is typed
	return e, nil
}

// rebuild makes the toolkit from builtins + skills + web tools. It is built
// once; MCP tools that connect later are registered into it, and Toolnexus
// defers them so the plan (and the cached prompt prefix) stays put.
func (e *Toolnexus) rebuild(ctx context.Context) error {
	var extra []tn.Tool
	extra = append(extra, e.webt.tools(e.webSummarizer)...)
	if e.bg == nil {
		e.bg = tn.NewBackgroundShells()
	}
	bcfg := tn.BuiltinsConfig{BaseDir: e.root, KillGraceMs: killGraceMs,
		Background: e.bg, NotebookEdit: true}
	// A host tool of the same name shadows the builtin: read, but with images
	// scaled down before they are base64'd into the request.
	for _, b := range tn.SelectBuiltins(bcfg) {
		switch b.Name {
		case "read":
			extra = append(extra, shrinkingRead(b))
		case "grep", "glob": // no .karya results (searchtools.go)
			extra = append(extra, searchTool(b, e.root))
		case "edit", "apply_patch", "bash": // line ends, quotes (fixtools.go)
			extra = append(extra, fixTool(b, e.root))
		}
	}
	tk, err := tn.CreateToolkit(ctx, tn.Options{
		Builtins:   bcfg,
		ExtraTools: extra,
	})
	if err != nil {
		return fmt.Errorf("toolkit: %w", err)
	}
	tk.Register(e.skills.tools()...)
	tk.Register(e.mcpResourceTools()...)
	tk.Register(e.memoryReadTool()) // before task: sub-agents may read memory, not write it
	if e.lsp != nil {               // before task: read-only, so sub-agents get it too
		tk.Register(lspTool(e.lsp))
	}
	if os.Getenv("KARYA_SUBAGENTS") != "off" {
		childTools := tk.Tools()
		tk.Register(e.taskTool(childTools))
		tk.Register(taskStopTool())
		tk.Register(e.threadTools(childTools)...)
	}
	if os.Getenv("KARYA_HUDDLE") != "off" {
		tk.Register(e.huddleTool())
	}
	// After task, so a sub-agent never gets watches or messaging.
	tk.Register(hostTools()...)
	tk.Register(e.memoryWriteTool())
	tk.Register(e.planTools()...)
	if e.hasModelCommands() { // user commands the model may run (commands.go)
		tk.Register(e.commandTool())
	}
	e.tk.Store(tk)
	return nil
}

// StartMCP connects each server on its own goroutine and clock. A server
// that fails is logged by name and skipped. done (may be nil) is called once
// every server has finished connecting or failing.
func (e *Toolnexus) StartMCP(ctx context.Context, servers []loader.MCPServer, done func()) {
	servers = e.holdUntrusted(ctx, servers) // untrusted project servers never start (mcptrust.go)
	var wg sync.WaitGroup
	for _, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			src, err := tn.LoadMcpWithContext(ctx, s.ToolnexusConfig())
			status := tn.StatusFailed
			if err == nil {
				status = src.Status[s.Name]
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			e.st[s.Name] = status
			if status != tn.StatusConnected {
				if src != nil {
					src.Close()
				}
				go e.cmDropMCP(s.Name) // scripts stop seeing it
				log.Printf("karyad: mcp %q (%s) %s after %v", s.Name, s.Scope, status, time.Since(start).Round(time.Millisecond))
				return
			}
			e.mcp[s.Name] = src
			e.tk.Load().Register(src.Tools...)
			go e.cmAddMCP(s.Name, src.Tools) // Code Mode scripts reach it as mcp.<server>.<tool>
			log.Printf("karyad: mcp %q (%s) connected, %d tools, %v", s.Name, s.Scope, len(src.Tools), time.Since(start).Round(time.Millisecond))
		}()
	}
	go func() {
		wg.Wait()
		if done != nil {
			done()
		}
	}()
}

// MCPStatus is a copy of per-server state.
func (e *Toolnexus) MCPStatus() map[string]tn.McpStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]tn.McpStatus, len(e.st))
	for k, v := range e.st {
		out[k] = v
	}
	return out
}

// Toolkit is the current toolkit.
func (e *Toolnexus) Toolkit() *tn.Toolkit { return e.tk.Load() }

// Close disconnects MCP servers.
func (e *Toolnexus) Close() {
	e.stopCrossmem()          // a crossmem child still running would write into HOME after shutdown
	e.endSessions("shutdown") // before MCP goes away: mcp_tool hooks need it
	e.closeThreads()          // cancel running child threads and release their clients/harnesses
	e.cmClose()               // scripts stop before the tools they call go away
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, src := range e.mcp {
		src.Close()
	}
	e.mcp = map[string]*tn.McpSource{}
	if e.bg != nil {
		for _, j := range e.bg.List() {
			_ = e.bg.Kill(j.ID)
		}
	}
	e.webt.close()
	if e.web != nil {
		e.web.Close()
	}
	if e.lsp != nil {
		e.lsp.Close()
	}
	e.usage.save()
	e.cmu.Lock()
	for id, sc := range e.clients {
		sc.close()
		delete(e.clients, id)
	}
	e.cmu.Unlock()
}

// Stream runs one turn through Toolnexus. The transcript is saved by
// Toolnexus before it emits "done".
func (e *Toolnexus) Stream(ctx context.Context, session, prompt string, h TurnHooks) (_ <-chan tn.StreamEvent, err error) {
	if e.InPlanMode(session) {
		h.Mode = ModePlan
	}
	prompt, err = e.beginTurn(ctx, session, sysprompt.Defang(prompt), h) // hooks: UserPromptSubmit
	if err != nil {
		return nil, err
	}
	typed := prompt                       // before reminders: only what the user sent counts for noteImages
	if e.fhist != nil && e.store != nil { // rewind restores files by turn (filehistory.go)
		if hist, herr := e.store.Get(session); herr == nil {
			e.fhist.beginTurn(session, len(hist))
		}
	}
	queued := e.takeReminders(session)
	defer func() {
		if err != nil { // the prompt never reached a model: its reminders wait for the next turn
			e.requeueReminders(session, queued)
		}
	}()
	texts := queued
	if h.Mode == ModePlan {
		texts = append([]string{e.planReminder(session)}, queued...)
	}
	prompt = withReminderTexts(texts, prompt)          // reminders.go (hook context arrives here too)
	prompt = notMail(e.beginMainMail(session, prompt)) // messages from its sub-agents (mailbox.go)
	defer func() {
		if err != nil {
			e.endMainMail(ctx, session, h, false)
		}
	}()
	e.markImages(session, prompt, h.Images) // the text as it is sent; a file only a message names is not in h.Images
	e.ctel.beginTurn(session)
	e.lastCtx.Delete(session) // known again only when this turn's provider reports it
	e.turnUse.Delete(session)
	over, err := e.commandProvider(session, h) // a command's model, for this turn only
	if err != nil {
		return nil, err
	}
	if p, err := e.ProviderFor(session); over != nil && len(over.Exec) > 0 {
		e.noteImages(session, *over, typed, h.Images, h.OnNotice)
		return e.watchMainMail(ctx, session, h, e.runExec(ctx, session, prompt, *over, h)), nil
	} else if over == nil && err == nil && len(p.Exec) > 0 {
		e.noteImages(session, p, typed, h.Images, h.OnNotice)
		return e.watchMainMail(ctx, session, h, e.runExec(ctx, session, prompt, p, h)), nil
	}
	var sc *sessClient
	if over != nil {
		sc, err = e.newClientWith(ctx, session, h.Mode, *over, false) // not kept: the next turn is back on the session's model
	} else {
		sc, err = e.client(ctx, session, h.Mode)
	}
	if err == nil && sc.p.Dynamic && time.Since(sc.born) > keys.CommandTTL {
		// The key came from a command and has aged out: drop the client so the
		// next one resolves a fresh value. History is in the store; only the
		// prompt cache starts cold.
		log.Printf("karyad: session %s: %s: key from a command is older than %v; rebuilding the client", session, sc.p.label(), keys.CommandTTL)
		e.cmu.Lock()
		if e.clients[session] == sc {
			sc.close()
			delete(e.clients, session)
		}
		e.cmu.Unlock()
		sc, err = e.client(ctx, session, h.Mode)
	}
	if err == nil && sc.acp != nil && sc.loadMode != h.Mode && sc.switchMode(ctx, h.Mode) {
		// The agent switched mode on its live session: nothing to restart.
	} else if err == nil && sc.acp != nil && sc.loadMode != h.Mode && (sc.p.ACPModes != [2]string{} || len(sc.p.ACPModeArgs[0])+len(sc.p.ACPModeArgs[1]) > 0) {
		// The mode is set by launch arguments, or the agent refused the
		// switch: restart it in the new one.
		e.cmu.Lock()
		if e.clients[session] == sc {
			sc.close()
			delete(e.clients, session)
		}
		e.cmu.Unlock()
		sc, err = e.client(ctx, session, h.Mode)
	}
	if err == nil && over == nil && sc.acp == nil {
		if want, _ := e.harnessFor(session, sc.p); want != sc.harnessName {
			// The harness this session resolves to changed under a live client
			// (the default moved: /harness or --harness with no session id, as
			// `karya -p -c --harness X` sends): rebuild on the new one.
			e.dropClient(session)
			sc, err = e.client(ctx, session, h.Mode)
		}
	}
	if err == nil && over == nil && sc.acp == nil {
		switch want, _ := e.codeModeFor(session, sc.p); {
		case sc.code && h.Command != nil:
			// A user command's turn (its allowed-tools name real tools) runs
			// on normal tools; the session's Code Mode client stays for later.
			sc, err = e.newClientWith(ctx, session, h.Mode, sc.p, false)
		case want != sc.code:
			// /codemode or a fallback changed the session's tools: rebuild.
			e.dropClient(session)
			sc, err = e.client(ctx, session, h.Mode)
		}
	}
	if err != nil {
		return nil, err
	}
	e.noteImages(session, sc.p, typed, h.Images, h.OnNotice)
	tk := e.tk.Load()
	if sc.code {
		tk = e.cmToolkit(e.cmFor(session))
	}
	ti := &turnInfo{h: h, p: sc.p, session: session, gate: e.toolGate(session, sc.p, h)}
	ctx = context.WithValue(ctx, turnKey{}, ti) // reaches tool calls (task)
	hk := e.hooks(ctx, session, sc.p, h)
	ti.watchMessages(hk)                        // the advisor sees this turn so far, not only finished turns
	round := e.roundHooks(hk, session, sc.p, h) // PostToolBatch, MessageDisplay, todo events (hookevents.go)
	sc.mu.Lock()
	sc.cur, sc.round, sc.ask, sc.mode, sc.nudged = hk, round, h.WaitFor, h.Mode, false
	sc.stuck.reset()
	sc.mu.Unlock()
	if sc.acp != nil { // an ACP agent keeps its own history
		ch, err := e.acpStream(ctx, session, prompt, h, sc, tk)
		if err != nil {
			return nil, err
		}
		return e.watchMainMail(ctx, session, h, ch), nil
	}
	before, _ := e.store.Get(session)
	ch, err := sc.c.StreamWithID(ctx, prompt, tk, session)
	if err != nil {
		return nil, err
	}
	// A rejected request leaves its bad data in the saved history; clean it
	// out (toolnexus has saved the failed turn by the time the error arrives).
	out := make(chan tn.StreamEvent)
	go func() {
		defer close(out)
		ok := false
		defer func() { e.endMainMail(ctx, session, h, ok) }()
		defer ti.over.Store(true)
		defer e.refused.Delete(session)
		for ev := range ch {
			ok = ok || ev.Type == "done"
			if ev.Type == "error" && ev.Err != nil {
				ev.Err = e.repairAfterReject(session, sc.p, before, ev.Err)
			}
			out <- ev
		}
	}()
	return out, nil
}

// client returns the session's client, creating it (and a fresh tier plan)
// on first use.
func (e *Toolnexus) client(ctx context.Context, session, mode string) (*sessClient, error) {
	e.cmu.Lock()
	defer e.cmu.Unlock()
	if sc := e.clients[session]; sc != nil {
		return sc, nil
	}
	p, err := e.ProviderFor(session)
	if err != nil {
		return nil, err
	}
	sc, err := e.newClient(ctx, session, mode, p)
	if err != nil {
		return nil, err
	}
	e.clients[session] = sc
	return sc, nil
}

// newClient builds a client for session on p without keeping it (a user
// command's one-turn model uses it directly).
func (e *Toolnexus) newClient(ctx context.Context, session, mode string, p Provider) (*sessClient, error) {
	code, _ := e.codeModeFor(session, p)
	return e.newClientWith(ctx, session, mode, p, code)
}

// newClientWith is newClient with Code Mode decided by the caller.
func (e *Toolnexus) newClientWith(ctx context.Context, session, mode string, p Provider, code bool) (*sessClient, error) {
	sc := &sessClient{p: p, loadMode: mode, session: session, born: time.Now()}
	if len(p.ACP) > 0 {
		agentMode, modeArgs := p.ACPModes[0], p.ACPModeArgs[0]
		if mode == ModeBypass {
			agentMode, modeArgs = p.ACPModes[1], p.ACPModeArgs[1]
		}
		argv := proctree.Guard(append(append([]string{p.ACP[0]}, modeArgs...), p.ACP[1:]...))
		acp, err := tn.LoadACP(ctx, tn.ACPOptions{Command: argv[0], Args: argv[1:], Env: p.ACPEnv, Cwd: e.root, Mode: agentMode,
			Model: acpModel(p.Model), Stderr: logWriter{prefix: "karyad: acp " + p.label() + ": "},
			OnPermission: e.acpPermission(sc, session), PermissionTimeout: acpTurnLimit, OnUpdate: sc.acpHeard})
		if err != nil {
			return nil, fmt.Errorf("%s: start ACP agent: %w", p.label(), err)
		}
		sc.acp = acp
		e.learnACPImages(p, acp)
		generate, stream := e.meterACP(session, roleMain, p, sc.acpGenerate) // usage ledger (usage_acp.go)
		sc.c = tn.CreateInProcessClient(tn.InProcessOptions{
			Model:          p.Model,
			Generate:       generate,
			GenerateStream: stream, // text, thoughts and the agent's own tool calls as they happen
			Store:          e.store,
			SystemPrompt:   e.systemForProvider(p),
			MaxTurns:       e.maxTurnsFor(session),
			Hooks:          sc.sharedHooks(e),
		})
		return sc, nil
	}
	key := p.KeyValue
	if p.NoKey && key == "" {
		key = "no-key" // not a secret: a local server that ignores it; toolnexus needs some value
	}
	budget, _ := strconv.Atoi(os.Getenv("KARYA_TOOL_BUDGET")) // 0 = 5% of the window
	tiers := &tn.ToolTierOptions{
		Core:          coreTools,
		Deferred:      append(append([]string{}, deferredTools...), standardMCPDeferred(budget, p.planWindow(), e.tk.Load().Tools(), e.usage.get)...),
		BudgetTokens:  budget,
		ContextWindow: p.planWindow(),
		UsageCount:    e.usage.get,
	}
	// Harness selection (standard | freehand | codemode):
	//   - freehand: ToolNexus native harness/freehand (no tool tiers, no clicodemode).
	//   - codemode: Karya's own fast in-process clicodemode engine (code = true).
	//   - standard: Karya's default tiered tool loop (respects legacy /codemode).
	hMode, _ := e.harnessFor(session, p)
	hooks := sc.sharedHooks(e)
	sp := e.sessionPrompt(session, p)
	coord := !ownTools(p) && e.InCoordinatorMode(session)
	if coord {
		// Coordinator mode is a host-owned prompt/tool profile: it uses the
		// standard loop even when the session selected freehand or codemode.
		hMode = HarnessStandard
		sc.harnessName = hMode
		tiers = nil
		code = false
	} else {
		sc.harnessName = hMode
		if hMode == HarnessFreehand {
			sp = e.freehandSystem(session)
		}
	}
	var harness tn.Harness
	switch hMode {
	case HarnessFreehand:
		var err error
		planMode := func() bool {
			sc.mu.Lock()
			defer sc.mu.Unlock()
			return sc.mode == ModePlan || e.InPlanMode(session)
		}
		prov, _, _ := strings.Cut(p.Ref, "/")
		harness, err = buildHarness(hMode, e.root, harnessOpts{
			planMode:      planMode,
			noImages:      func() bool { return e.noInline(session) },
			prompt:        sp.System,
			replacePrompt: true,
			hooks:         hooks,
			provider:      prov,
			model:         p.Model,
			contextWindow: p.shownWindow(),
		})
		if err != nil {
			return nil, fmt.Errorf("harness %s: %w", hMode, err)
		}
		sc.fh, _ = harness.(*freehandHarness)
		tiers = nil
		code = false
	case HarnessCodeMode:
		code = true
		tiers = nil
	}
	if coord {
		harness = &coordinatorHarness{inner: harness, allowed: e.coordinatorAllowedTools()}
	}
	// Code Mode sends exactly REPL and Poll: no tiers, so no tool_search or
	// call_tool beside them.
	if sc.code = code; code {
		tiers = nil
	}
	// The session's CachePlan is fixed with its client; its adapter marks
	// every request (BodyTransform) and the HTTP client meters cache use.
	_, cacheTransform, cacheHTTP := e.sessionCache(session, p, sp)
	if rt, ok := cacheHTTP.Transport.(*cacheRT); ok && rt.base == nil {
		rt.base = e.tee(session).Transport // per-call usage for the status bar (callusage.go)
	}
	sc.c = tn.CreateClient(tn.ClientOptions{
		BaseURL:      p.BaseURL,
		Style:        p.Style,
		Model:        p.Model,
		APIKeyEnv:    p.KeyEnv,
		APIKey:       key,
		Headers:      p.Headers,
		SystemPrompt: withCodeMode(sp.System, code),
		MaxTurns:     e.maxTurnsFor(session),
		Store:        e.store,
		Harness:      harness,
		// The ask bridge is bound to the running turn and stops when it is
		// cancelled; ctx is that turn's context too.
		WaitForCtx: func(ctx context.Context, r tn.Request) (tn.Answer, error) {
			sc.mu.Lock()
			ask := sc.ask
			sc.mu.Unlock()
			if ask == nil {
				return tn.Answer{ID: r.ID, Ok: false, Reason: "no client to ask"}, nil
			}
			if err := ctx.Err(); err != nil {
				return tn.Answer{ID: r.ID, Ok: false, Reason: "cancelled"}, err
			}
			return ask(r)
		},
		Hooks: hooks,
		// Same-provider models to try when this one stays overloaded (503/529)
		// after its retries: KARYA_FALLBACK_MODELS=model-a,model-b.
		FallbackModels: splitList(os.Getenv("KARYA_FALLBACK_MODELS")),
		StopRecovery:   true, // empty answers, cut-off replies and malformed tool calls recover in the turn
		CompactOnOverflow: func(ctx context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
			return e.compactOverflow(ctx, session, sc, ev)
		},
		// No PromptCache: the session's cache adapter owns every mark and the
		// prompt_cache_key (cacheadapter.go), keyed to the session, 1-hour
		// lifetime because sessions sit idle between prompts.
		BodyTransform: modelParams(p, cacheTransform),
		HTTPClient:    cacheHTTP,
		ToolTiers:     tiers,
	})
	if tiers != nil {
		sc.c.ResetToolTiers(e.tk.Load())
	}
	return sc, nil
}

// sharedHooks route the client's fixed hooks to the running turn's.
func (sc *sessClient) sharedHooks(e *Toolnexus) *tn.Hooks {
	return &tn.Hooks{
		BeforeLLM: func(ctx context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
			var ov *tn.LLMOverride
			if f := sc.hooks().BeforeLLM; f != nil {
				var err error
				if ov, err = f(ctx, ev); err != nil {
					return ov, err
				}
			}
			if sc.code { // a Code Mode fallback in this turn: the next call carries the normal tools
				if tools := e.cmFallbackTools(sc); tools != nil {
					if ov == nil {
						ov = &tn.LLMOverride{}
					}
					ov.Tools = tools
				}
			}
			return ov, nil
		},
		AfterLLM: func(ctx context.Context, ev tn.AfterLLMEvent) error {
			if f := sc.hooks().AfterLLM; f != nil {
				return f(ctx, ev)
			}
			return nil
		},
		AfterRound: func(ctx context.Context, ev tn.AfterRoundEvent) (*tn.RoundInjection, error) {
			sc.mu.Lock()
			round := sc.round
			sc.mu.Unlock()
			if round != nil { // before anything below can end or extend the round
				round(ctx, ev)
			}
			if fb := e.fallbackConfig(); fb.Active() && fb.Has("stuck") && sc.acp == nil {
				if sc.stuck.round(roundSig(ev.Messages, ev.Text)) >= fb.Rounds() {
					e.noteBadModel(sc.p.Ref)
					return nil, errStuck
				}
			}
			if inj := roundMail(ctx, e.mail(sc.session), mailMain, ev, e.maxTurnsFor(sc.session)); inj != nil {
				return inj, nil // a final round goes on with it, so the checks below run at the real end
			}
			if ev.Final && e.todos.open(sc.session) {
				sc.mu.Lock()
				first := !sc.nudged
				sc.nudged = true
				sc.mu.Unlock()
				if first { // once per turn: the model may finish with items left on purpose
					return &tn.RoundInjection{Inject: []string{todoFinalNudge}}, nil
				}
			}
			if f := sc.hooks().AfterRound; f != nil { // Stop hooks
				return f(ctx, ev)
			}
			return nil, nil
		},
		AfterTool: func(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
			ov, err := sc.afterToolCore(ctx, ev)
			if err != nil {
				return ov, err
			}
			if e.inputCompressOn() {
				cur := ev.Result
				if ov != nil && ov.Result != nil {
					cur = *ov.Result
				}
				if deduped := e.diet.dedupeReadResult(sc.session, ev, cur); deduped != nil {
					ov = &tn.ToolOverride{Result: deduped}
				}
			}
			// After the hooks, so the reminders they queued ride on this result.
			nudge := e.todos.after(sc.session, ev) + skillHint(e.skills, ev) + e.reminderText(sc.session) + e.lspAfterTool(ctx, sc.session, ev)
			if nudge != "" {
				r := ev.Result
				if ov != nil && ov.Result != nil {
					r = *ov.Result
				}
				r.Output += nudge
				ov = &tn.ToolOverride{Result: &r}
			}
			return ov, nil
		},
		BeforeTool: func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
			if f := sc.hooks().BeforeTool; f != nil {
				ov, err := f(ctx, ev)
				if err != nil || (ov != nil && ov.Result != nil) {
					if ov != nil && ov.Result != nil { // a hook's block reason cannot pose as Karya
						r := *ov.Result
						r.Output = sysprompt.Defang(r.Output)
						ov = &tn.ToolOverride{Args: ov.Args, Result: &r}
					}
					return ov, err // denied or cancelled: not a use
				}
				args := ev.Args
				if ov != nil && ov.Args != nil {
					args = ov.Args
				}
				e.snapshotBeforeTool(sc.session, ev.Name, args)
				e.usage.inc(ev.Name)
				return ov, nil
			}
			e.snapshotBeforeTool(sc.session, ev.Name, ev.Args)
			e.usage.inc(ev.Name)
			return nil, nil
		},
	}
}

// afterToolCore is the part of AfterTool every tool result gets, a call
// made from a Code Mode script included: the key redacted, then capped, then
// the PostToolUse hooks. The reminders and nudges are left to the caller.
func (sc *sessClient) afterToolCore(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
	// Capped after the redaction, so a clip never leaves part of a key.
	ov := capResult(defangResult(ev.Result, redact(sc.p, ev.Result)), ev.Result)
	if f := sc.hooks().AfterTool; f != nil { // PostToolUse hooks see the redacted result
		if ov != nil && ov.Result != nil {
			ev.Result = *ov.Result
		}
		hov, err := f(ctx, ev)
		if err != nil {
			return hov, err
		}
		if hov != nil && hov.Result != nil { // hook text cannot pose as Karya either
			r := *hov.Result
			r.Output = sysprompt.Defang(r.Output)
			ov = capResult(&tn.ToolOverride{Result: &r}, r)
		}
	}
	return ov, nil
}

// close stops the session's ACP agent and any ToolNexus harness child processes.
func (sc *sessClient) close() {
	if sc.acp != nil {
		sc.acp.Close()
	}
	if sc.c != nil {
		_ = sc.c.Close()
	}
}

// maxTurnsFor returns the tool-loop turn cap for session.
func (e *Toolnexus) maxTurnsFor(session string) int {
	e.smu.Lock()
	defer e.smu.Unlock()
	if session != "" && e.smaxTurns != nil {
		if n := e.smaxTurns[session]; n > 0 {
			return n
		}
	}
	if e.maxTurns > 0 {
		return e.maxTurns
	}
	return 50
}

// SetMaxTurns pins the per-turn tool-loop limit for session (or the server
// default when session == ""). n <= 0 clears a session's override.
func (e *Toolnexus) SetMaxTurns(session string, n int) (string, error) {
	e.smu.Lock()
	if e.smaxTurns == nil {
		e.smaxTurns = map[string]int{}
	}
	if n <= 0 {
		if session == "" {
			e.smu.Unlock()
			return "", fmt.Errorf("max-turns must be a positive integer")
		}
		delete(e.smaxTurns, session)
		def := e.maxTurns
		if def <= 0 {
			def = 50
		}
		e.smu.Unlock()
		e.cmu.Lock()
		if sc := e.clients[session]; sc != nil {
			sc.close()
			delete(e.clients, session)
		}
		e.cmu.Unlock()
		return fmt.Sprintf("%d (default)", def), nil
	}
	if session == "" {
		e.maxTurns = n
	} else {
		e.smaxTurns[session] = n
	}
	e.smu.Unlock()
	e.cmu.Lock()
	if session != "" {
		if sc := e.clients[session]; sc != nil {
			sc.close()
			delete(e.clients, session)
		}
	} else {
		for id, sc := range e.clients {
			sc.close()
			delete(e.clients, id)
		}
	}
	e.cmu.Unlock()
	return fmt.Sprintf("%d", n), nil
}

// Model is the default model ("provider/model" in registry mode).
func (e *Toolnexus) Model() string {
	if reg, def := e.regState(); reg != nil {
		return def
	}
	return e.provider.Model
}

// ModelFor is the model session runs (or would run on its next turn).
func (e *Toolnexus) ModelFor(session string) string {
	p, err := e.ProviderFor(session)
	if err != nil {
		return e.Model()
	}
	return p.label()
}

// ToolPlan is the session's tool tiers (name -> core/listed/deferred), for
// /context and /tools. nil before the session's first turn.
func (e *Toolnexus) ToolPlan(session string) map[string]tn.ToolTier {
	e.cmu.Lock()
	sc := e.clients[session]
	e.cmu.Unlock()
	if sc == nil {
		return nil
	}
	tk := e.tk.Load()
	if sc.fh != nil { // freehand plans over the toolkit its harness built
		if tk = sc.fh.sent(); tk == nil {
			return nil
		}
	}
	plan := sc.c.ToolTierPlan(tk)
	if plan == nil {
		return nil
	}
	// Tools registered after the plan froze (late MCP) are deferred; the
	// engine's plan leaves them out, so name them here.
	for _, t := range tk.Tools() {
		if _, ok := plan[t.Name]; !ok {
			plan[t.Name] = tn.TierDeferred
		}
	}
	return plan
}

// killGraceMs is the SIGTERM→SIGKILL window Toolnexus gives a cancelled bash
// job. The plan's cancel bar is the process group dead within 200 ms.
const killGraceMs = 100

// patchOf extracts the unified diff Toolnexus attaches to edit/write/apply_patch results.
func patchOf(meta map[string]any) string {
	d, _ := meta["diff"].(string)
	return d
}

// compactAt is the token count that triggers compaction (0 = off).
func compactAt(p Provider) int {
	w, f := p.planWindow(), p.CompactFraction
	if p.CompactAt > 0 { // this model's own point: a fraction, or tokens above 1
		if p.CompactAt > 1 {
			return int(p.CompactAt)
		}
		return int(float64(w) * p.CompactAt)
	}
	if f < 0 {
		return 0
	}
	if f == 0 || f > 1 {
		// Default: keep a fixed headroom for the reply and the summary call,
		// so big windows are used further than a fraction would allow.
		at := w - CompactReserve
		if lo := int(float64(w) * DefaultCompactFraction); at < lo {
			at = lo
		}
		return at
	}
	return int(float64(w) * f)
}

// hooks combines compaction and the permission gate for one turn.
func (e *Toolnexus) hooks(ctx context.Context, session string, p Provider, h TurnHooks) *tn.Hooks {
	hk := e.compactHooks(ctx, session, p, h.compacted)
	if hk == nil {
		// No compaction here (ACP/exec providers, compaction off), but the
		// empty-text scrub and prompt images still apply to what is sent.
		hk = &tn.Hooks{BeforeLLM: func(_ context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
			var ov *tn.LLMOverride
			if msgs, ok := clipHistory(ev.Messages, historyBudget(p)); ok { // toolcap.go
				ov = &tn.LLMOverride{Messages: msgs}
			}
			return e.inlineFor(session, p, ev, scrubEmptyText(ev, ov)), nil
		}}
	}
	if gate := e.toolGate(session, p, h); gate != nil {
		hk.BeforeTool = gate
	}
	e.lifecycleHooks(hk, session, p, h)
	return hk
}

// ContextWindow is the default provider's window in tokens, 0 when unknown.
// It is what clients are told; never the compaction default.
func (e *Toolnexus) ContextWindow() int { return e.provider.shownWindow() }

// ContextWindowFor is session's window, 0 when unknown.
func (e *Toolnexus) ContextWindowFor(session string) int {
	if p, err := e.ProviderFor(session); err == nil {
		return p.shownWindow()
	}
	return 0
}

// shownWindow is the window clients are told: configured, else listed;
// 0 = unknown.
func (p Provider) shownWindow() int {
	if p.ContextWindow > 0 {
		return p.ContextWindow
	}
	return p.ListedWindow
}

// planWindow is the size compaction and tool tiers plan for: the configured
// window, else the listed one when it is below DefaultContextWindow, else
// DefaultContextWindow. Never reported to clients as the model's.
func (p Provider) planWindow() int {
	if p.ContextWindow > 0 {
		return p.ContextWindow
	}
	if p.ListedWindow > 0 && p.ListedWindow < DefaultContextWindow {
		return p.ListedWindow
	}
	return DefaultContextWindow
}

// redact scrubs the provider key (if Karya holds its value) from a tool
// result before the model sees it, e.g. a bash `env` or a page echoing it.
func redact(p Provider, r tn.ToolResult) *tn.ToolOverride {
	if p.KeyValue == "" || r.Output == "" { // any length: an encoded key (base64, hex) is short too
		return nil
	}
	out := string(keys.Redact([]byte(r.Output), map[string]string{"PROVIDER_KEY": p.KeyValue}))
	if out == r.Output {
		return nil
	}
	r.Output = out
	return &tn.ToolOverride{Result: &r}
}

// acpModel is the model to ask an ACP agent for; "default" (and empty) leaves
// the agent on its own choice.
func acpModel(m string) string {
	if m == "default" {
		return ""
	}
	return m
}

// splitList is a comma-separated list without blanks; nil when empty.
func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
