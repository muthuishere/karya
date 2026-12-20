package server

// Karya harness styles: standard (default), freehand, and codemode.
//
//   - standard: Karya's default tiered tool loop.
//   - freehand: ToolNexus's native harness/freehand (minimal prompt + bash +
//     model-managed history pruning, keeping Karya permissions, hooks, MCP,
//     skills, and compaction).
//   - codemode: Karya's own embedded clicodemode engine (in-process, no Node
//     or Bun subprocess required, instant startup, static check, full Karya
//     permissions and hooks).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/harness/freehand"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/sysprompt"
)

const (
	HarnessStandard = "standard"
	HarnessFreehand = "freehand"
	HarnessCodeMode = "codemode"
)

func init() {
	queries["harness"] = queryHarness
}

type harnessState struct {
	mu          sync.Mutex
	defaultMode string            // from --harness or SetDefaultHarness (empty = env/settings/standard)
	override    map[string]string // session -> HarnessStandard | HarnessFreehand | HarnessCodeMode
}

// ParseHarness normalizes a harness name. Empty string maps to HarnessStandard.
func ParseHarness(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "standard", "default", "karya":
		return HarnessStandard, nil
	case "freehand":
		return HarnessFreehand, nil
	case "codemode", "code-mode", "code_mode", "cli":
		return HarnessCodeMode, nil
	default:
		return "", fmt.Errorf("unknown harness %q (want: karya/standard, freehand, cli/codemode)", s)
	}
}

// SetDefaultHarness sets the server-wide default harness (e.g. from --harness).
// An empty mode (no --harness, no KARYA_HARNESS) leaves it unset, so
// settings.json still applies; an explicit "standard" beats env and settings.
func (e *Toolnexus) SetDefaultHarness(mode string) error {
	if strings.TrimSpace(mode) == "" {
		e.hr.mu.Lock()
		e.hr.defaultMode = ""
		e.hr.mu.Unlock()
		return nil
	}
	m, err := ParseHarness(mode)
	if err != nil {
		return err
	}
	e.hr.mu.Lock()
	e.hr.defaultMode = m
	e.hr.mu.Unlock()
	return nil
}

type harnessSettings struct {
	Harness string `json:"harness"`
}

// loadHarnessSettings reads the optional "harness" key from
// ~/.karya/settings.json and <root>/.karya/settings.json (folder wins).
func loadHarnessSettings(home, root string) harnessSettings {
	var out harnessSettings
	paths := []string{}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".karya", "settings.json"))
	}
	if root != "" {
		paths = append(paths, filepath.Join(root, ".karya", "settings.json"))
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var s harnessSettings
		if json.Unmarshal(raw, &s) != nil {
			continue
		}
		if strings.TrimSpace(s.Harness) != "" {
			out.Harness = strings.TrimSpace(s.Harness)
		}
	}
	return out
}

// harnessFor resolves the active harness mode for session on p and why.
// Precedence:
//  1. Providers with own tool loops (ACP / exec) -> standard
//  2. Per-session /harness override
//  3. Server --harness flag (SetDefaultHarness)
//  4. KARYA_HARNESS env var
//  5. settings.json ("harness")
//  6. Default: standard
func (e *Toolnexus) harnessFor(session string, p Provider) (string, string) {
	if ownTools(p) {
		return HarnessStandard, "provider brings its own tools"
	}
	e.hr.mu.Lock()
	ov := e.hr.override[session]
	def := e.hr.defaultMode
	e.hr.mu.Unlock()
	if ov != "" {
		return ov, "session override"
	}
	if def != "" {
		return def, "server --harness flag"
	}
	if env := strings.TrimSpace(os.Getenv("KARYA_HARNESS")); env != "" {
		if m, err := ParseHarness(env); err == nil {
			return m, "KARYA_HARNESS"
		}
	}
	if s := loadHarnessSettings(homeDir(), e.root); s.Harness != "" {
		if m, err := ParseHarness(s.Harness); err == nil {
			return m, "settings.json"
		}
	}
	return HarnessStandard, "default"
}

// buildHarness constructs the tn.Harness for mode, with bash run in dir.
// Standard and codemode return (nil, nil): standard uses Karya's default loop,
// and codemode uses Karya's fast in-process clicodemode engine (no Node/Bun).
// planMode (may be nil) reports whether the running turn is in Plan Mode;
// ownPrompt says the caller's system prompt is already the freehand one.
func buildHarness(mode, dir string, planMode func() bool, ownPrompt bool) (tn.Harness, error) {
	switch mode {
	case "", HarnessStandard, HarnessCodeMode:
		return nil, nil
	case HarnessFreehand:
		a, err := freehand.New(freehand.Options{
			Dir:                dir,
			Prompt:             freehandPrompt,
			KeepHostCompaction: true, // a backstop for a model that never prunes
			AcknowledgeTrusted: true,
			Meter:              &freehand.MeterOptions{}, // no price table yet: the line says "cost n/a"
		})
		if err != nil {
			return nil, err
		}
		return &freehandHarness{Adapter: a, planMode: planMode, ownPrompt: ownPrompt}, nil
	default:
		return nil, fmt.Errorf("unknown harness %q", mode)
	}
}

// freehandPrompt is the whole behaviour prompt of a freehand session. It
// names only what the model is given: bash, history, and whatever MCP
// servers the user connected.
const freehandPrompt = `You are Karya, a coding agent working in one project folder through bash: run commands, write scripts, read and edit files with it. Set timeout_seconds for slow commands. Any other tool you are given comes from an MCP server the user connected. Your context is yours to manage: when old tool output is no longer needed, call history with drop=[call ids] to replace those results with stubs. Work until the task is done, then answer briefly.`

// toolBudget is KARYA_TOOL_BUDGET, else 5% of the planning window.
func toolBudget(budget, window int) int {
	if budget <= 0 {
		budget = window / 20
	}
	return budget
}

// toolSize is ToolNexus's estimate of a tool definition: JSON bytes / 4.
func toolSize(t tn.Tool) int {
	b, _ := json.Marshal(map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema})
	return (len(b) + 3) / 4
}

// listedSize is a tool's line in the tool_search index (cut at 120 bytes).
func listedSize(t tn.Tool) int {
	desc, _, _ := strings.Cut(strings.TrimSpace(t.Description), "\n")
	return min((len(t.Name)+len(desc)+8)/4, 40)
}

// splitMCP shares what is left of a tool budget, after used tokens, among
// the MCP tools in present: with full, the most used (then smallest) are
// sent in full while they fit; the next get a line in the tool_search
// index, the rest only their name. tool_search loads any of them and
// call_tool runs it. The split is made here and not by ToolNexus's budget,
// which, once the index alone outgrows the budget, moves every core tool
// (bash, read, edit) out of the request too.
func splitMCP(budget, used int, present []tn.Tool, usage func(string) int, full bool) (inFull, deferred []string) {
	var mcp []tn.Tool
	for _, t := range present {
		if t.Source == tn.SourceMCP {
			mcp = append(mcp, t)
			used += (len(t.Name) + 2 + 3) / 4 // every name is in the request either way
		}
	}
	uses := func(n string) int {
		if usage == nil {
			return 0
		}
		return usage(n)
	}
	sort.SliceStable(mcp, func(i, j int) bool {
		if ui, uj := uses(mcp[i].Name), uses(mcp[j].Name); ui != uj {
			return ui > uj
		}
		if si, sj := toolSize(mcp[i]), toolSize(mcp[j]); si != sj {
			return si < sj
		}
		return mcp[i].Name < mcp[j].Name
	})
	room := true
	for _, t := range mcp {
		if n := toolSize(t); full && room && used+n <= budget {
			inFull, used = append(inFull, t.Name), used+n
			continue
		}
		if n := listedSize(t); room && used+n <= budget {
			used += n
			continue
		}
		room = false
		deferred = append(deferred, t.Name)
	}
	return inFull, deferred
}

// standardMCPDeferred is the standard loop's share of splitMCP: its core
// tools and the listed lines of the other tools come first, the MCP tools
// are listed while the rest of the budget holds, then named only.
func standardMCPDeferred(budget, window int, present []tn.Tool, usage func(string) int) []string {
	core, deferred := map[string]bool{}, map[string]bool{}
	for _, n := range coreTools {
		core[n] = true
	}
	for _, n := range deferredTools {
		deferred[n] = true
	}
	used := 1500 // the tool_search and call_tool definitions and the index's text
	for _, t := range present {
		switch {
		case t.Source == tn.SourceMCP:
		case core[t.Name]:
			used += toolSize(t)
		case deferred[t.Name]:
			used += (len(t.Name) + 5) / 4
		default:
			used += listedSize(t)
		}
	}
	b := toolBudget(budget, window)
	_, names := splitMCP(b-b/8, used, present, usage, false) // an eighth spare: estimates differ
	return names
}

// freehandPlanTools are added to a freehand turn in Plan Mode, where bash is
// blocked: the read-only file tools to investigate with, and the plan tools.
var freehandPlanTools = map[string]bool{"read": true, "grep": true, "glob": true, "write_plan": true, "exit_plan_mode": true}

// freehandHarness is ToolNexus's freehand adapter held to what the name
// promises. The adapter hides only ToolNexus's own built-ins; Karya's tools
// (sub-agents, threads, huddle, watches, messaging, memory, skills) are
// custom tools and would all stay, sent in full because freehand has no
// tool tiers. Here the model gets bash and history, plus the MCP tools the
// user connected, which bash cannot reach.
type freehandHarness struct {
	*freehand.Adapter
	planMode  func() bool
	ownPrompt bool

	// The toolkit last built for a run, reused while the base toolkit and
	// Plan Mode stay the same. ToolNexus freezes a tier plan per *Toolkit,
	// so a fresh one each run would rebuild the plan every turn (and keep
	// every old one); /context reads it to report what is sent.
	mu       sync.Mutex
	memoBase *tn.Toolkit
	memoKey  string
	memo     *tn.Toolkit
}

// sent is the toolkit the last run was given (nil before the first run).
func (h *freehandHarness) sent() *tn.Toolkit {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.memo
}

// Tools implements tn.Harness. It is called once per run, so Plan Mode is
// read per turn.
func (h *freehandHarness) Tools(base *tn.Toolkit) *tn.Toolkit {
	plan := h.planMode != nil && h.planMode()
	var key strings.Builder
	fmt.Fprintf(&key, "plan=%v", plan)
	for _, t := range base.Tools() {
		key.WriteString("\x00" + t.Name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.memo != nil && h.memoBase == base && h.memoKey == key.String() {
		return h.memo
	}
	h.memoBase, h.memoKey, h.memo = base, key.String(), h.mapTools(base, plan)
	return h.memo
}

func (h *freehandHarness) mapTools(base *tn.Toolkit, plan bool) *tn.Toolkit {
	all := h.Adapter.Tools(base) // base with freehand's bash in place of the builtin, plus history
	// The two resource tools are Karya's own and always registered: they are
	// kept only when a server is connected.
	resource := func(t tn.Tool) bool { return t.Name == "list_mcp_resources" || t.Name == "read_mcp_resource" }
	servers := false
	for _, t := range all.Tools() {
		servers = servers || (t.Source == tn.SourceMCP && !resource(t))
	}
	return all.MapTools(func(t tn.Tool) (tn.Tool, bool) {
		switch {
		case resource(t):
			return t, servers
		case t.Name == "bash":
			return failOnExit(t), true
		case t.Name == "history", t.Source == tn.SourceMCP:
			return t, true
		case plan && freehandPlanTools[t.Name]:
			return t, true
		}
		return t, false
	})
}

// failOnExit marks a freehand bash result as an error when the command
// exited non-zero, as the standard bash tool does. The adapter reports the
// exit only in the text ("[exit: exit status 3]"), so without this a failed
// command shows as a success and PostToolUseFailure hooks never fire.
func failOnExit(t tn.Tool) tn.Tool {
	run := t.Execute
	t.Execute = func(a map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		res, err := run(a, tc)
		if err == nil && !res.IsError && freehandExit.MatchString(res.Output) {
			res.IsError = true
		}
		return res, err
	}
	return t
}

var freehandExit = regexp.MustCompile(`\n\[exit: [^\]\n]*\]$`)

// Prompt implements tn.Harness. A session's prompt is composed by
// freehandSystem and already complete; anything else (a thread's persona)
// gets the freehand text appended by the adapter.
func (h *freehandHarness) Prompt(base string) string {
	if h.ownPrompt {
		return base
	}
	return h.Adapter.Prompt(base)
}

// freehandSystem is a freehand session's system prompt: the freehand text
// and the user's rules (the part every session shares), then where the
// session runs and where skills and memories are kept on disk, for the model
// to read with bash. None of Karya's tool guide, skills list or memory
// indexes: they describe tools a freehand session does not have. It is
// pinned per session, so the cached prefix holds across turns.
func (e *Toolnexus) freehandSystem(session string) *sessPrompt {
	if v, ok := e.fhsys.Load(session); ok {
		return v.(*sessPrompt)
	}
	// Saved beside the session's standard prompt, so a resume after a server
	// restart sends the same bytes (the environment section changes as the
	// work does).
	snap := promptSnapshotPath(e.root, session+".freehand")
	if raw, err := os.ReadFile(snap); err == nil && snap != "" && !e.pr.opts.NoSnapshot {
		var sp sessPrompt
		if json.Unmarshal(raw, &sp) == nil && sp.V == 1 && sp.Hash == sp.hash() && sp.Static >= 0 && sp.Static <= len(sp.System) {
			sp.Source = "snapshot"
			v, _ := e.fhsys.LoadOrStore(session, &sp)
			return v.(*sessPrompt)
		}
	}
	now := time.Now()
	sp := &sessPrompt{V: 1, Created: now.UTC(), Source: "live"}
	if e.pr.opts.Bare {
		sp.System = joinNonEmpty(freehandPrompt, sysprompt.Bare(e.root, now))
	} else {
		static := freehandPrompt
		if e.pr.opts.Custom != "" { // replaces the rules, as it does in the standard prompt
			static = joinNonEmpty(static, e.pr.opts.Custom)
		} else {
			static = joinNonEmpty(static, e.rules)
		}
		tail := sysprompt.Section{ID: "environment", Scope: sysprompt.Session, Body: loader.Environment(e.root, now)}.Render()
		tail = joinNonEmpty(tail, e.freehandPointers())
		tail = joinNonEmpty(sysprompt.Defang(tail), sysprompt.Section{ID: "append", Scope: sysprompt.Session, Body: e.pr.opts.Append}.Render())
		sp.System, sp.Static = joinNonEmpty(static, tail), len(static)
	}
	sp.Hash = sp.hash()
	if session != "" {
		e.saveSnapshot(session+".freehand", sp)
	}
	v, _ := e.fhsys.LoadOrStore(session, sp)
	return v.(*sessPrompt)
}

// freehandPointers says where skills and memories live on disk, when there
// are any.
func (e *Toolnexus) freehandPointers() string {
	var lines []string
	var dirs []string
	for _, d := range e.skillDirs {
		if dirExists(d) {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) > 0 {
		lines = append(lines, "Skills (instructions for particular kinds of task) are folders under "+strings.Join(dirs, ", ")+". Each has a SKILL.md: list them, and read the one that fits a task before starting it.")
	}
	if s := e.memorySettings(); s.On() {
		dirs = dirs[:0]
		for _, st := range e.memoryStores(s) {
			if dirExists(st.Dir) {
				dirs = append(dirs, st.Dir)
			}
		}
		if len(dirs) > 0 {
			lines = append(lines, "Notes kept from earlier sessions are markdown files under "+strings.Join(dirs, ", ")+". They may be out of date: check before relying on one.")
		}
	}
	return strings.Join(lines, "\n")
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// queryHarness implements `/harness [standard|freehand|codemode|reset]`.
func queryHarness(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	arg = strings.TrimSpace(arg)
	if arg != "" {
		if strings.EqualFold(arg, "reset") {
			e.hr.mu.Lock()
			if session == "" {
				e.hr.defaultMode = ""
			} else {
				delete(e.hr.override, session)
			}
			e.hr.mu.Unlock()
			e.dropClient(session)
		} else {
			m, err := ParseHarness(arg)
			if err != nil {
				return "", err
			}
			// Fail fast if a requested harness's runtime (e.g. node/bun or bash) is unavailable.
			if m != HarnessStandard {
				h, err := buildHarness(m, e.root, nil, false)
				if err != nil {
					return "", err
				}
				if closer, ok := h.(interface{ Close() error }); ok {
					_ = closer.Close()
				}
			}
			e.hr.mu.Lock()
			if session == "" {
				// No session yet (a fresh terminal, or after /clear): the choice
				// becomes the default, so the session the next message starts gets it.
				e.hr.defaultMode = m
			} else {
				if e.hr.override == nil {
					e.hr.override = map[string]string{}
				}
				e.hr.override[session] = m
			}
			e.hr.mu.Unlock()
			e.dropClient(session)
		}
	}
	p, _ := e.ProviderFor(session)
	mode, why := e.harnessFor(session, p)
	var b strings.Builder
	fmt.Fprintf(&b, "harness: %s (%s)\n", mode, why)
	if mode == HarnessCodeMode {
		fmt.Fprintf(&b, "engine: karya clicodemode (in-process, no Node/Bun required)\n")
	}
	fmt.Fprintf(&b, "available: standard, freehand, codemode")
	if arg != "" {
		fmt.Fprintf(&b, "\napplies from the next message")
	}
	return b.String(), nil
}
