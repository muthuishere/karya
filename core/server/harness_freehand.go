package server

// The freehand harness on ToolNexus's tn-tool bridge: the model gets bash
// (and the Plan Mode tools while Plan Mode is on); MCP and host tools stay
// connected in the library and are reached from bash with tn-tool list,
// help and call, so no MCP schema is sent. Windows has no bridge (it needs
// a POSIX shell and named pipes), so freehand refuses to start there.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/harness/freehand"

	"github.com/muthuishere/karya/core/pricing"
	"github.com/muthuishere/karya/core/sysprompt"
)

// buildHarness constructs the tn.Harness for mode, with bash run in dir.
// Standard and codemode return (nil, nil): standard uses Karya's default loop,
// and codemode uses Karya's fast in-process clicodemode engine (no Node/Bun).
func buildHarness(mode, dir string, opts harnessOpts) (tn.Harness, error) {
	switch mode {
	case "", HarnessStandard, HarnessCodeMode:
		return nil, nil
	case HarnessFreehand:
		if runtime.GOOS == "windows" {
			// ToolNexus has no tn-tool bridge there (it needs a POSIX shell
			// and named pipes): refuse rather than run a freehand that cannot
			// reach MCP or host tools.
			return nil, errFreehandWindows
		}
		stateDir := opts.stateDir
		if stateDir == "" && dir != "" {
			stateDir = filepath.Join(dir, ".karya", "freehand")
		}
		prompt := opts.prompt
		if prompt == "" {
			prompt = freehandPrompt
		}
		promptMode := freehand.PromptAppend
		if opts.replacePrompt {
			promptMode = freehand.PromptReplace
		}
		a, err := freehand.New(freehand.Options{
			Dir:                dir,
			StateDir:           stateDir,
			Prompt:             prompt,
			PromptMode:         promptMode,
			Hooks:              opts.hooks,
			Cost:               freehandCostFunc(opts.provider, opts.model),
			ContextWindow:      opts.contextWindow,
			ExcludeEnv:         []string{"*KEY*", "*TOKEN*", "*SECRET*", "*PASSWORD*"},
			KeepHostCompaction: true, // a backstop for a model that never prunes transcript.json
			AcknowledgeTrusted: true,
		})
		if err != nil {
			return nil, err
		}
		return &freehandHarness{Adapter: a, planMode: opts.planMode, noImages: opts.noImages}, nil
	default:
		return nil, fmt.Errorf("unknown harness %q", mode)
	}
}

// freehandCostFunc wires Karya's pricing table into freehand's meter. It
// returns ok=false when the model is unknown or NA so the meter omits cost
// rather than showing $0.00.
func freehandCostFunc(provider, fallbackModel string) func(freehand.MeterUsage) (float64, bool) {
	return func(u freehand.MeterUsage) (float64, bool) {
		tbl, _ := currentPrices()
		if tbl == nil {
			return 0, false
		}
		model := u.Model
		if model == "" {
			model = fallbackModel
		}
		usd, status := tbl.Cost(provider, model, u.PromptTokens, u.CompletionTokens, u.CacheReadTokens, u.CacheWriteTokens)
		return usd, status == pricing.StatusEstimated
	}
}

// freehandPrompt is the behaviour prompt of a freehand session. It teaches
// bash, tn-tool (for bridged host/MCP tools), and {transcript_path} (the
// model's editable context file).
const freehandPrompt = `You are Karya, a coding agent working in one project folder through bash: run commands, write scripts, read and edit files with it. Set timeout_s for slow commands; for a long job, start it detached and log to a file (nohup CMD > LOG 2>&1 &), then read the log later.

Additional host and MCP tools (when connected) are reachable from bash via tn-tool: run tn-tool list [PREFIX] to discover them, tn-tool help NAME for a tool's input schema, and tn-tool call NAME '<json>' to invoke one.

Your context is the file {transcript_path}, written after every turn. You can edit it with bash to remove, shorten or reorganize anything; if the file changed, your version is what is sent next. Keep it small and relevant. To view an image, add {"type":"image","url":"file:///path/to/image.png"} as a part of an item in that file.

After every turn a [harness] note reports turn number, context size, tokens, cost and elapsed time. Work until the task is done, then reply briefly without calling a tool.`

// freehandPlanTools are added to a freehand turn in Plan Mode, where bash is
// blocked: the read-only file tools to investigate with, and the plan tools.
var freehandPlanTools = map[string]bool{"read": true, "grep": true, "glob": true, "write_plan": true, "exit_plan_mode": true}

// freehandHarness wraps ToolNexus's freehand.Adapter so Karya can filter
// non-applicable tools from the tn-tool bridge, mark non-zero bash exits as
// errors for hooks, and expose read-only/plan tools directly in Plan Mode.
type freehandHarness struct {
	*freehand.Adapter
	planMode func() bool
	noImages func() bool

	mu   sync.Mutex
	last *tn.Toolkit // the toolkit the last run was given, for /context
}

// sent is the toolkit the last run was given (nil before the first run).
func (h *freehandHarness) sent() *tn.Toolkit {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last
}

var (
	_ tn.Harness  = (*freehandHarness)(nil)
	_ tn.RunTools = (*freehandHarness)(nil)
	_ tn.RunEnder = (*freehandHarness)(nil)
)

// Hooks implements tn.Harness. The adapter sends its own transcript file,
// which keeps an image after the host's history lost it: once the model has
// refused images they are taken out of what is sent, or every later turn
// would be refused too. The file keeps them, for a model that takes them.
func (h *freehandHarness) Hooks() *tn.Hooks {
	hk := h.Adapter.Hooks()
	if hk == nil || hk.BeforeLLM == nil || h.noImages == nil {
		return hk
	}
	out := *hk
	out.BeforeLLM = func(ctx context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
		ov, err := hk.BeforeLLM(ctx, ev)
		if err == nil && ov != nil && ov.Send != nil && h.noImages() {
			ov.Send = withoutImages(ov.Send)
		}
		return ov, err
	}
	return &out
}

// withoutImages is msgs with every image part of the transcript's messages
// replaced by a text note.
func withoutImages(msgs []any) []any {
	out := make([]any, len(msgs))
	for i, raw := range msgs {
		out[i] = raw
		m, _ := raw.(map[string]any)
		var cp map[string]any
		for _, k := range []string{"content", "parts"} {
			parts, ok := m[k].([]tn.ContentPart)
			if !ok {
				continue
			}
			clean := make([]tn.ContentPart, len(parts))
			for j, p := range parts {
				if clean[j] = p; p.Type == tn.PartImage {
					clean[j] = tn.Text(removedNote)
				}
			}
			if cp == nil {
				cp = maps.Clone(m)
			}
			cp[k] = clean
			out[i] = cp
		}
	}
	return out
}

// Tools implements tn.Harness for callers without a run context; the loop uses
// ToolsForRun.
func (h *freehandHarness) Tools(base *tn.Toolkit) *tn.Toolkit {
	return h.ToolsForRun(context.Background(), base)
}

// ToolsForRun implements tn.RunTools. It is called once per run, so Plan Mode
// is read per turn.
func (h *freehandHarness) ToolsForRun(ctx context.Context, base *tn.Toolkit) *tn.Toolkit {
	plan := h.planMode != nil && h.planMode()
	// The two resource tools are Karya's own and always registered: keep them
	// in the bridge only when a real MCP server is connected.
	resource := func(t tn.Tool) bool { return t.Name == "list_mcp_resources" || t.Name == "read_mcp_resource" }
	servers := false
	var planTools []tn.Tool
	if base != nil {
		for _, t := range base.Tools() {
			if t.Source == tn.SourceMCP && !resource(t) {
				servers = true
			}
			if plan && freehandPlanTools[t.Name] {
				planTools = append(planTools, t)
			}
		}
	}
	filtered := base.MapTools(func(t tn.Tool) (tn.Tool, bool) {
		switch {
		case resource(t):
			return t, servers
		case t.Name == "write_plan" || t.Name == "exit_plan_mode":
			return t, false
		}
		return t, true
	})
	out := h.Adapter.ToolsForRun(ctx, filtered)
	out = out.MapTools(func(t tn.Tool) (tn.Tool, bool) {
		if t.Name == "bash" {
			return failOnExit(t), true
		}
		return t, true
	})
	if len(planTools) > 0 {
		out.Register(planTools...)
	}
	h.mu.Lock()
	h.last = out
	h.mu.Unlock()
	return out
}

// failOnExit marks a freehand bash result as an error when the command
// exited non-zero or timed out, as the standard bash tool does. The adapter
// reports the exit only in the tail line ("[exit N, S.Ss]" or "[killed after
// Ts timeout]"), so without this a failed command shows as a success and
// PostToolUseFailure hooks never fire.
func failOnExit(t tn.Tool) tn.Tool {
	run := t.Execute
	t.Execute = func(a map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		if c, _ := a["command"].(string); c == "" { // the adapter would run "<nil>"
			return tn.ToolResult{IsError: true, Output: "bash: command is required"}, nil
		}
		res, err := run(a, tc)
		if err == nil && !res.IsError && isFreehandBashError(res.Output) {
			res.IsError = true
		}
		if err == nil && freehandKilled.MatchString(res.Output) {
			res.Output += "\nThe command and its process group were stopped. To rerun it, pass a longer timeout_s (seconds), or start it detached: nohup CMD > LOG 2>&1 & and read LOG later."
		}
		return res, err
	}
	return t
}

var (
	freehandExit   = regexp.MustCompile(`(?:^|\n)\[exit (-?\d+), [\d.]+s\]$`)
	freehandKilled = regexp.MustCompile(`(?:^|\n)\[killed after [^\]]+\]$`)
)

func isFreehandBashError(output string) bool {
	if m := freehandExit.FindStringSubmatch(output); m != nil {
		return m[1] != "0"
	}
	return freehandKilled.MatchString(output)
}

// freehandSystem is a freehand session's system prompt: the freehand text
// and the user's rules (the part every session shares), then where skills and
// memories are kept on disk, for the model to read with bash. Environment
// facts (cwd, OS, shell, date, git root) are omitted because freehand's
// first-message context block already injects them. It is pinned per session,
// so the cached prefix holds across turns.
func (e *Toolnexus) freehandSystem(session string) *sessPrompt {
	if v, ok := e.fhsys.Load(session); ok {
		return v.(*sessPrompt)
	}
	// Saved beside the session's standard prompt, so a resume after a server
	// restart sends the same bytes.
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
		sp.System = freehandPrompt
	} else {
		static := freehandPrompt
		if e.pr.opts.Custom != "" { // replaces the rules, as it does in the standard prompt
			static = joinNonEmpty(static, e.pr.opts.Custom)
		} else {
			static = joinNonEmpty(static, e.rules)
		}
		tail := e.freehandPointers()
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

// errFreehandWindows is what a freehand session or thread gets on Windows.
var errFreehandWindows = errors.New("freehand needs the tn-tool bridge (a POSIX shell and named pipes), which Windows does not have; use /harness standard or codemode")
