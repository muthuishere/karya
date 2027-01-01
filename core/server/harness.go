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
	"sort"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"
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

// harnessOpts configures buildHarness for freehand sessions and threads.
type harnessOpts struct {
	planMode      func() bool
	noImages      func() bool // the model refused images: send none (nil = never)
	prompt        string      // overrides freehandPrompt when non-empty
	replacePrompt bool        // use PromptReplace instead of PromptAppend
	hooks         *tn.Hooks   // host hooks for tn-tool calls
	provider      string      // provider prefix for pricing lookup
	model         string      // fallback model name for pricing lookup
	contextWindow int         // model context window in tokens (0 = unknown)
	stateDir      string      // overrides default <dir>/.karya/freehand when non-empty
}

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
				h, err := buildHarness(m, e.root, harnessOpts{hooks: &tn.Hooks{}})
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
	switch {
	case ownTools(p):
		fmt.Fprintf(&b, "\n%s runs its own tools and loop, so no harness applies to it; one you pick is used when you switch to a model that Karya drives", p.label())
	case arg != "":
		fmt.Fprintf(&b, "\napplies from the next message")
	}
	return b.String(), nil
}
