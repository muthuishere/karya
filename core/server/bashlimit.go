package server

import (
	"fmt"
	"maps"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

// bashTimeout is how long a bash command runs when the call sets no timeout.
// Toolnexus's 60 seconds stopped ordinary builds and test runs; this is what
// freehand's bash already allows.
const bashTimeout = 120 * time.Second

// longBash tells the model, in the builtin bash's definition and in its
// timeout error, what the limit is and how to run longer work.
func longBash(t tn.Tool) tn.Tool {
	ms := bashTimeout.Milliseconds()
	how := "set timeout (in milliseconds, e.g. 600000 for 10 minutes), or set run_in_background: true and read it with bash_output"
	// Short: these bytes are in every request.
	t.Description = fmt.Sprintf("Run a shell command. Stopped after %ds: for builds or tests set timeout, or run_in_background (read: bash_output).", ms/1000)
	t.InputSchema = maps.Clone(t.InputSchema)
	if props, ok := t.InputSchema["properties"].(map[string]any); ok {
		props = maps.Clone(props)
		props["timeout"] = map[string]any{"type": "number", "description": fmt.Sprintf("ms (default %d)", ms)}
		t.InputSchema["properties"] = props
	}
	run := t.Execute
	t.Execute = func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		if _, ok := args["timeout"]; !ok {
			args = maps.Clone(args)
			if args == nil {
				args = map[string]any{}
			}
			args["timeout"] = float64(ms)
		}
		res, err := run(args, tc)
		if timedOut, _ := res.Metadata["timedOut"].(bool); timedOut {
			res.Output += "\nThe command and its process group were stopped. To rerun it, " + how + "."
		}
		return res, err
	}
	return t
}
