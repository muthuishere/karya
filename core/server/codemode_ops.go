package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	cm "github.com/muthuishere/clicodemode/codemode"
	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/codemode"
)

// karyaHostTools are the tools a Karya server adds beside the engine's
// builtins (skills, memory, sub-agents, watches, messages, web, lsp, the
// MCP resource readers, user commands). Some exist only when their feature
// is on. A test keeps this list in step with a real engine's toolkit.
var karyaHostTools = []string{
	"skill", "skill_search", "list_mcp_resources", "read_mcp_resource",
	"memory_read", "memory_write", "task", "task_stop", "huddle",
	"thread_spawn", "thread_send", "thread_list", "thread_read", "thread_interrupt", "thread_archive",
	"watch_add", "watch_list", "watch_remove", "agents_list", "message_send",
	"web_fetch", "web_search", "lsp", "slash_command", "write_plan", "exit_plan_mode",
}

// CodeModeOps is the op catalogue a Code Mode script can call, built without
// a running server, for `karya code check` and `karya code ops`. Builtin
// tools carry their schemas; the server's own tools are listed without one
// (their arguments are checked when the script really runs); MCP servers'
// ops exist only inside a running session. Handlers refuse: nothing here
// runs a tool.
func CodeModeOps(root string) *cm.Registry {
	reg := cm.NewRegistry("karya")
	refuse := func(context.Context, map[string]any) (any, error) {
		return nil, errors.New("ops run only inside a Karya session")
	}
	add := func(op, desc string, schema json.RawMessage, h *tn.ToolHints) {
		if err := reg.Register(cm.Operation{Name: op, Description: desc, InputSchema: schema, SideEffects: sideEffect(h), Handler: refuse}); err != nil {
			log.Printf("karya code: %v", err)
		}
	}
	tools := map[string]tn.Tool{}
	for _, b := range tn.SelectBuiltins(tn.BuiltinsConfig{BaseDir: root, NotebookEdit: true, Background: tn.NewBackgroundShells()}) {
		if b.Name == "bash" {
			b = longBash(b)
		}
		tools[b.Name] = b
		schema, _ := json.Marshal(b.InputSchema)
		add("tools."+codemode.Segment(b.Name), b.Description, schema, b.Hints)
	}
	for _, n := range karyaHostTools {
		if _, dup := tools[n]; dup {
			continue
		}
		tools[n] = tn.Tool{Name: n}
		add("tools."+codemode.Segment(n), "a Karya server tool (its arguments are checked when the script runs)", nil, nil)
	}
	for op, name := range cmAliases {
		t := tools[name]
		var schema json.RawMessage
		if len(t.InputSchema) > 0 {
			schema, _ = json.Marshal(t.InputSchema)
		}
		add(op, "same as tools."+codemode.Segment(name), schema, t.Hints)
	}
	cmRegisterHelpers(reg, func(context.Context, string) (any, error) { return refuse(nil, nil) })
	return reg
}
