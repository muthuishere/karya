package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	cm "github.com/muthuishere/clicodemode/codemode"
	tn "github.com/muthuishere/toolnexus/golang"
)

// Permission modes.
const (
	ModeDefault = "default" // ask before any tool that is not known read-only
	ModePlan    = "plan"    // read-only + plan/spec file writes only
	ModeBypass  = "bypass"  // never ask
)

// Answers to a permission ask. Only an explicit allow runs the call;
// anything else is a refusal, and what the person typed goes back to the
// model with it (approvalAnswer).
const (
	AllowOnce   = "yes"
	AllowAlways = "always" // this tool, for the rest of the session
	Deny        = "no"
)

// approvalAnswer reads a's value as the answer to a permission ask. It fails
// closed: "yes"/"y" and "always"/"a" allow (the value is normalised to
// AllowOnce or AllowAlways); every other answer refuses, and words that are
// not a plain "no" are kept in Data["said"] for the model.
func approvalAnswer(a tn.Answer) tn.Answer {
	text, _ := a.Data["value"].(string)
	text = strings.TrimSpace(text)
	data := map[string]any{}
	for k, v := range a.Data {
		data[k] = v
	}
	a.Data = data
	switch strings.ToLower(text) {
	case AllowOnce, "y":
		a.Ok, a.Reason, a.Data["value"] = true, "", AllowOnce
	case AllowAlways, "a":
		a.Ok, a.Reason, a.Data["value"] = true, "", AllowAlways
	case "", Deny, "n":
		a.Ok, a.Reason, a.Data["value"] = false, "declined", Deny
	default:
		a.Ok, a.Reason, a.Data["value"], a.Data["said"] = false, "declined", Deny, text
	}
	return a
}

// userSaid is what the person typed in place of allowing, as a sentence for
// the model ("" when they only refused). It is the user's own instruction.
func userSaid(a tn.Answer) string {
	said, _ := a.Data["said"].(string)
	if said == "" {
		return ""
	}
	return " The user said: " + strconv.Quote(clip(said, 1000))
}

// sessionGrants remembers "always" answers per session and tool.
type sessionGrants struct {
	mu sync.Mutex
	m  map[string]map[string]bool
}

func (g *sessionGrants) allowed(session, tool string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m[session][tool]
}

func (g *sessionGrants) grant(session, tool string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]map[string]bool{}
	}
	if g.m[session] == nil {
		g.m[session] = map[string]bool{}
	}
	g.m[session][tool] = true
}

// needsAsk: in default mode, everything except tools the engine marks
// read-only. A tool with no hints (unknown, most MCP tools) asks.
func needsAsk(h *tn.ToolHints) bool { return h == nil || !h.ReadOnly }

// allowedSilently: the default-mode gate lets this call run without asking
// (a read-only tool, a docs page, or an "always" grant).
func (e *Toolnexus) allowedSilently(session string, ev tn.BeforeToolEvent) bool {
	return !needsAsk(ev.Hints) || webAutoAllowed(ev) || e.grants.allowed(session, grantKey(ev))
}

// permitHook gates each tool call. A denial goes back to the model as an
// error result for that call, never as a run error; cancel ends the turn.
func (e *Toolnexus) permitHook(session, mode string, waitFor func(tn.Request) (tn.Answer, error)) func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	if mode == ModePlan {
		return e.planGate(session)
	}
	if mode == ModeBypass || waitFor == nil {
		return nil
	}
	return func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		if e.allowedSilently(session, ev) {
			return nil, nil
		}
		if ov, done, err := e.permissionHooks(ctx, session, mode, ev); done { // PermissionRequest hooks (hookfire.go)
			return ov, err
		}
		resume := cm.PauseClock(ctx) // a script's time limit does not count the wait for a person
		a, err := waitFor(tn.Request{
			ID:     "perm-" + ev.ID,
			Kind:   "approval",
			Prompt: fmt.Sprintf("Allow %s %s?", ev.Name, clip(argsText(ev.Args), 300)),
			Data:   map[string]any{"options": []any{AllowOnce, AllowAlways, Deny}, "tool": ev.Name, "rule": grantKey(ev)},
		})
		resume()
		if err != nil {
			return nil, err // turn cancelled while waiting
		}
		if !a.Ok {
			e.permissionDenied(ctx, session, mode, ev, "the user did not allow it."+userSaid(a))
			return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true,
				Output: fmt.Sprintf("Permission denied: the user did not allow this %s call. Do not retry it; ask the user or choose another way.%s", ev.Name, userSaid(a))}}, nil
		}
		if v, _ := a.Data["value"].(string); v == AllowAlways {
			e.grants.grant(session, grantKey(ev))
		}
		return nil, nil
	}
}

// argsText is a call's arguments as JSON for a person to read: & < > stay as
// they are (json.Marshal writes them as \u0026 \u003c \u003e).
func argsText(m map[string]any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(m)
	return strings.TrimSuffix(b.String(), "\n")
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) { // never split a character
		n--
	}
	return s[:n] + "…"
}
