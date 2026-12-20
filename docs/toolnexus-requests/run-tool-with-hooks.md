# Toolnexus request: run one tool through the client's hooks, from the host

From Karya, against `github.com/muthuishere/toolnexus/golang` v0.28.0. Karya works around this in `core/server/codemode_repl.go` (`cmInvoke`). Once toolnexus exports the call below, that workaround can shrink to one line.

## Why

In Code Mode (Karya issue #28) the model writes a program, and the program calls the session's tools. Each of those calls must behave exactly like a tool call the model made directly: `Hooks.BeforeTool` (permission gate, PreToolUse hooks, rewritten arguments, a short-circuit result), then the tool, then `Hooks.AfterTool` (redaction, output cap, PostToolUse hooks), with the tool's `Hints` on the event and a call id on the `ToolContext`.

The client already does all of this in `runToolDirect` (`client.go` 853), but it is unexported. `Toolkit.Execute` (`toolkit.go` 382) skips the hooks, so a host cannot use it for this. Karya therefore copies the sequence by hand: `Toolkit.Get` for the hints, `BeforeTool`, `Tool.Execute` with `&ToolContext{Ctx, CallID}`, then `AfterTool`. A copy drifts. For example, it has no `PendingOf` handling for a §10 suspension and emits no `tool` metric.

## Request

Export the client's single-tool path:

```go
// RunTool runs one tool through Hooks.BeforeTool / AfterTool as the agent loop
// does (short-circuit, args rewrite, §10 suspension, metrics). id is the call
// id handed to the hooks and the ToolContext.
func (c *Client) RunTool(ctx context.Context, tk *Toolkit, name string, args map[string]any, id string) (usedArgs map[string]any, r ToolResult, err error)
```

Also allow the hooks to be passed in per call, or document that the client's own `Hooks` are used, so a host can leave out per-turn extras (Karya attaches reminders in `AfterTool` and needs them on the outer REPL result, not on each inner call).

## Go test to add

A toolkit with one tool and a client whose `BeforeTool` denies when `args.x == "deny"` and whose `AfterTool` appends `"!"`. `RunTool(..., {"x":"ok"})` returns the tool output plus `"!"`. `RunTool(..., {"x":"deny"})` returns the hook's result and never calls the tool. A spy counter checks the second case.
