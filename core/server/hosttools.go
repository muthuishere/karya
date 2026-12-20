package server

import (
	"context"
	"fmt"
	"strings"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

// hostTools are the tools that act on the server rather than the folder:
// watches and talking to other agents. They find the turn through the call
// context, so they only work in a parent turn (never inside a sub-agent).
func hostTools() []tn.Tool {
	ro := &tn.ToolHints{ReadOnly: true}
	acts := &tn.ToolHints{OpenWorld: true} // schedules or sends work: asks in default mode
	obj := func(props map[string]any, req ...string) tn.JSONSchema {
		r := make([]any, len(req))
		for i, s := range req {
			r[i] = s
		}
		return tn.JSONSchema{"type": "object", "properties": props, "required": r}
	}
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	return []tn.Tool{
		{
			Name:        "watch_add",
			Description: "Set up a listener that keeps running in the background (also with no terminal attached and across restarts). kind=file|http: poll a file or URL; fires when its content or HTTP status changes. kind=command: run a long-lived shell command (a log tail, a test watcher) and fire with its output lines (only lines matching filter, if given); stops when the command exits. kind=every: fire on a schedule (a loop). On fire, a new turn starts in this session with what was seen and your prompt; or, with send_to, it is sent to another agent instead (its reply comes back as a message).",
			InputSchema: obj(map[string]any{
				"kind":          map[string]any{"type": "string", "enum": []any{"file", "http", "command", "every"}},
				"target":        str("file path (relative to the folder), http(s) URL, or shell command; omit for every"),
				"every_seconds": map[string]any{"type": "integer", "description": "poll interval (min 2 for files, 10 for http; default 30); for every, the period (min 60)"},
				"prompt":        str("what to do when it fires"),
				"filter":        str("command only: a regexp; only matching output lines fire"),
				"send_to":       str("optional address (as for message_send) to send the event to instead of starting a turn here"),
			}, "kind", "prompt"),
			Source: tn.SourceCustom, Hints: acts,
			Execute: hostExec(func(ctx context.Context, h *Host, a map[string]any) (string, error) {
				every := 30 * time.Second
				if v, ok := a["every_seconds"].(float64); ok && v > 0 {
					every = time.Duration(v) * time.Second
				}
				id, err := h.S.AddWatch(h.Session, h.Mode, WatchSpec{Kind: str2(a, "kind"), Target: str2(a, "target"), Every: every, Prompt: str2(a, "prompt"), Filter: str2(a, "filter"), SendTo: str2(a, "send_to")})
				if err != nil {
					return "", err
				}
				return "watching as " + id + " (watch_remove to stop)", nil
			}),
		},
		{
			Name:        "watch_list",
			Description: "List this session's watches.",
			InputSchema: obj(map[string]any{}),
			Source:      tn.SourceCustom, Hints: ro,
			Execute: hostExec(func(ctx context.Context, h *Host, a map[string]any) (string, error) {
				ws := h.S.Watches(h.Session)
				if len(ws) == 0 {
					return "no watches", nil
				}
				var sb strings.Builder
				for _, w := range ws {
					dest := ""
					if w.SendTo != "" {
						dest = " (sends to " + w.SendTo + ")"
					}
					fmt.Fprintf(&sb, "%s  %s %s every %v, fired %d%s  -> %s\n", w.ID, w.Kind, w.Target, w.Every, w.Fired, dest, w.Prompt)
				}
				return sb.String(), nil
			}),
		},
		{
			Name:        "watch_remove",
			Description: "Stop a watch by id.",
			InputSchema: obj(map[string]any{"id": str("watch id, e.g. w1")}, "id"),
			Source:      tn.SourceCustom, Hints: acts, // stops background work the user set up: asks
			Execute: hostExec(func(ctx context.Context, h *Host, a map[string]any) (string, error) {
				if err := h.S.RemoveWatch(h.Session, str2(a, "id")); err != nil {
					return "", err
				}
				return "stopped " + str2(a, "id"), nil
			}),
		},
		{
			Name:        "agents_list",
			Description: "List the Karya agents running on this machine (one per folder) with their recent sessions, so you can message them.",
			InputSchema: obj(map[string]any{}),
			Source:      tn.SourceCustom, Hints: ro,
			Execute: hostExec(func(ctx context.Context, h *Host, a map[string]any) (string, error) {
				as, err := h.Agents(ctx)
				if err != nil {
					return "", err
				}
				var sb strings.Builder
				for _, x := range as {
					state := "running"
					if !x.Alive {
						state = "not responding"
					}
					me := ""
					if x.Self {
						me = " (this agent, session " + h.Session + ")"
					}
					fmt.Fprintf(&sb, "%s  %s%s  sessions: %s\n", x.Folder, state, me, strings.Join(x.Sessions, ", "))
				}
				if sb.Len() == 0 {
					return "no agents registered", nil
				}
				return sb.String(), nil
			}),
		},
		{
			Name:        "message_send",
			Description: "Send a message to another agent; it arrives there as a new prompt (queued if that agent is busy). to = a folder path or unique folder name from agents_list (with session = a session id there, optional), this folder with another session id, or herdr:<session/agent> for agents reached through herdr.",
			InputSchema: obj(map[string]any{
				"to":      str("folder path or name, or herdr:<target>"),
				"session": str("session id at the target (optional)"),
				"text":    str("the message"),
			}, "to", "text"),
			Source: tn.SourceCustom, Hints: acts,
			Execute: hostExec(func(ctx context.Context, h *Host, a map[string]any) (string, error) {
				return h.Send(ctx, str2(a, "to"), str2(a, "session"), str2(a, "text"))
			}),
		},
	}
}

func str2(a map[string]any, k string) string { v, _ := a[k].(string); return v }

func hostExec(f func(context.Context, *Host, map[string]any) (string, error)) func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
	return func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		var ti *turnInfo
		ctx := context.Background()
		if tc != nil && tc.Ctx != nil {
			ctx = tc.Ctx
			ti, _ = ctx.Value(turnKey{}).(*turnInfo)
		}
		if ti == nil || ti.h.Host == nil {
			return tn.ToolResult{Output: "not available here (only in a main session turn)", IsError: true}, nil
		}
		out, err := f(ctx, ti.h.Host, args)
		if err != nil {
			return tn.ToolResult{Output: err.Error(), IsError: true}, nil
		}
		return tn.ToolResult{Output: out}, nil
	}
}
