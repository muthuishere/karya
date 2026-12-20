package acp

import (
	"context"
	"encoding/json"
	"time"
)

// User prompt commands (~/.karya/commands, .karya/commands) are advertised
// to the editor with ACP's available_commands_update once a session opens.
// Running one needs nothing here: the editor sends "/name args" as the
// prompt and the karya server expands it (core/server/commands.go).

// advertiseCommands runs after the session/new or session/load reply, so
// the editor already knows the session the update names.
func (a *Agent) advertiseCommands(ctx context.Context, method string, params json.RawMessage, res any) {
	if method != "session/new" && method != "session/load" {
		return
	}
	var id string
	if r, ok := res.(map[string]any); ok {
		id, _ = r["sessionId"].(string)
	}
	if id == "" {
		var p struct {
			SessionID string `json:"sessionId"`
		}
		json.Unmarshal(params, &p)
		id = p.SessionID
	}
	s := a.get(id)
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := s.query(ctx, "commands", "")
	if err != nil {
		return // an older server: no commands to offer
	}
	if cmds := availableCommands(out); len(cmds) > 0 {
		a.notify("session/update", map[string]any{"sessionId": id, "update": map[string]any{
			"sessionUpdate": "available_commands_update", "availableCommands": cmds}})
	}
}

// availableCommands converts the server's "commands" JSON to ACP
// AvailableCommand objects ({name, description, input?: {hint}}).
func availableCommands(raw string) []map[string]any {
	var set struct {
		Commands []struct {
			Name          string `json:"name"`
			Description   string `json:"description"`
			ArgumentHint  string `json:"argument_hint"`
			UserInvocable bool   `json:"user_invocable"`
		} `json:"commands"`
	}
	if json.Unmarshal([]byte(raw), &set) != nil {
		return nil
	}
	out := []map[string]any{}
	for _, c := range set.Commands {
		if !c.UserInvocable {
			continue
		}
		ac := map[string]any{"name": c.Name, "description": c.Description}
		if c.ArgumentHint != "" {
			ac["input"] = map[string]any{"hint": c.ArgumentHint}
		}
		out = append(out, ac)
	}
	return out
}
