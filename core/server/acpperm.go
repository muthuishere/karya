package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

var acpAskSeq atomic.Int64

// acpOption is one choice an ACP agent offers in session/request_permission.
type acpOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // allow_once | allow_always | reject_once | reject_always
}

// pickOption returns the first option whose kind (or, failing that, id)
// starts with prefix.
func pickOption(opts []acpOption, prefixes ...string) string {
	for _, p := range prefixes {
		for _, o := range opts {
			if strings.HasPrefix(o.Kind, p) {
				return o.OptionID
			}
		}
	}
	for _, p := range prefixes {
		for _, o := range opts {
			if strings.HasPrefix(strings.ToLower(o.OptionID), p) {
				return o.OptionID
			}
		}
	}
	return ""
}

// acpPermission answers an ACP agent's own permission request the way Karya
// answers its own tools: bypass allows; default asks the user through the
// running turn's ask bridge (yes / always / no). "always" is remembered per
// session and tool kind, like Karya's own grants. No turn to ask = reject.
//
// The user is offered only what the agent offers, and a grant is never
// broader than the answer: "yes" picks the agent's one-time allow (never its
// allow_always), and "always" is offered and remembered only when the agent
// has an allow_always option.
func (e *Toolnexus) acpPermission(sc *sessClient, session string) func(context.Context, json.RawMessage) (string, error) {
	return func(ctx context.Context, raw json.RawMessage) (string, error) {
		var req struct {
			ToolCall struct {
				Title    string          `json:"title"`
				Kind     string          `json:"kind"`
				RawInput json.RawMessage `json:"rawInput"`
			} `json:"toolCall"`
			Options []acpOption `json:"options"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return "", err
		}
		sc.mu.Lock()
		mode, ask := sc.mode, sc.ask
		sc.mu.Unlock()
		once, always := pickOption(req.Options, "allow_once"), pickOption(req.Options, "allow_always")
		if once == "" && always == "" {
			once = pickOption(req.Options, "allow") // an allow of unknown kind: treat it as one-time
		}
		allow := func() string { // standing consent (bypass, a grant): either allow will do
			if once != "" {
				return once
			}
			return always
		}
		if mode == ModeBypass {
			return allow(), nil
		}
		tool := "acp:" + req.ToolCall.Kind
		if req.ToolCall.Kind != "" && e.grants.allowed(session, tool) {
			return allow(), nil
		}
		if ask == nil || allow() == "" {
			return "", nil // rejected: nobody to ask, or nothing to allow
		}
		var offer []any
		if once != "" {
			offer = append(offer, AllowOnce)
		}
		if always != "" {
			offer = append(offer, AllowAlways)
		}
		offer = append(offer, Deny)
		what := req.ToolCall.Title
		if what == "" {
			what = clip(string(req.ToolCall.RawInput), 300)
		} else if d := permissionDetail(req.ToolCall.RawInput); d != "" && !strings.Contains(what, d) {
			what += ": " + d // some agents title the call just "Bash"; show what it would run
		}
		a, err := sc.askAgent(ask, tn.Request{
			ID:     fmt.Sprintf("acp-perm-%d", acpAskSeq.Add(1)),
			Kind:   "approval",
			Prompt: fmt.Sprintf("%s wants to: %s. Allow?", sc.p.label(), what),
			Data:   map[string]any{"options": offer, "tool": tool, askExpires: acpPermissionTimeout},
		})
		if err != nil {
			return "", err
		}
		if !a.Ok {
			return "", nil
		}
		if v, _ := a.Data["value"].(string); v == AllowAlways && always != "" {
			if req.ToolCall.Kind != "" {
				e.grants.grant(session, tool)
			}
			return always, nil
		}
		return once, nil // "" (reject) when the agent has no one-time allow
	}
}

// askAgent asks the user for the agent, giving up after acpPermissionTimeout
// (the request is then refused). The agent is not silent while it waits.
func (sc *sessClient) askAgent(ask func(tn.Request) (tn.Answer, error), r tn.Request) (tn.Answer, error) {
	if t := sc.acpTurnNow(); t != nil {
		t.mu.Lock()
		t.asking++
		t.mu.Unlock()
		defer func() {
			t.mu.Lock()
			t.asking--
			t.heard = time.Now()
			t.mu.Unlock()
		}()
	}
	type reply struct {
		a   tn.Answer
		err error
	}
	got := make(chan reply, 1)
	go func() {
		a, err := ask(r)
		got <- reply{a, err}
	}()
	select {
	case v := <-got:
		return v.a, v.err
	case <-time.After(acpPermissionTimeout + 5*time.Second): // the ask itself expires first
		return tn.Answer{ID: r.ID, Ok: false, Reason: "not answered"}, nil
	}
}

// askExpires is the key in a request's Data for how long its question may
// stay open (a time.Duration); the server then closes it in the UI.
const askExpires = "expires"

// acpPermissionTimeout bounds how long an ACP agent's permission request may
// wait for the user; toolnexus' 30s default is too short for a human.
var acpPermissionTimeout = 30 * time.Minute

// permissionDetail is the command, path or URL in an agent's tool input, so
// the ask shows what would run and not only the tool's name.
func permissionDetail(raw json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "cmd", "file_path", "path", "url", "pattern"} {
		if v, ok := in[k].(string); ok && strings.TrimSpace(v) != "" {
			return clip(strings.Join(strings.Fields(v), " "), 200)
		}
	}
	return ""
}
