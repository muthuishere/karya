# Toolnexus request: lifecycle hook gaps (Go first)

From Karya, against `github.com/muthuishere/toolnexus/golang` v0.28.0. Karya's user-facing hooks (`core/hooks`, wired in `core/server/hookfire.go`) map onto `tn.Hooks`: `BeforeTool` → PreToolUse, `AfterTool` → PostToolUse, `AfterRound{Final}` → Stop, the `agents.Compactor` `Summarize` callback → PreCompact. Four gaps leave events unfired or incomplete. Karya works without them; each item says what it would fix.

## 1. AfterRound on the last allowed round

`Client.roundEnd` skips `AfterRound` when `final && turn+1 >= maxTurns`. A Stop hook therefore never sees a turn that ends at the step limit, and the user's "turn finished" hook (notify, log, check) silently does not run.

Request: fire `AfterRound` on that round too, with a new `AfterRoundEvent.Last bool` (no turn remains; an `Inject` is ignored). Karya would fire Stop there as observe-only.

## 2. A tool's source on BeforeToolEvent / AfterToolEvent

Hook stdin carries `mcp_server` for MCP tools. The events have only the sanitized `Name` (`server_tool`), which cannot be split back reliably (server names may contain `_`).

Request: `BeforeToolEvent.Source ToolSource` and `BeforeToolEvent.Server string` (the MCP server name, "" for other tools), and the same on `AfterToolEvent`.

## 3. ACP agents' own tool calls

An ACP agent runs its own tools; Karya sees them only as stream events after the fact, so PreToolUse/PostToolUse cannot gate or observe them. The ACP permission callback (`ACPOptions.OnPermission`) fires only for calls the agent asks about.

Request: `ACPOptions.OnToolCall func(ctx, ACPToolCall) (allow bool, reason string)` called for every `tool_call` update before the agent is told to proceed, where the protocol allows it; otherwise an `OnToolCallDone` observer with the tool's input and output, so PostToolUse can at least observe.

## 4. AfterTool for sub-agent tools in the agents runtime

`agents.Options.Hooks` is honoured for `BeforeTool` (Karya's gate runs there), but Karya could not confirm `AfterTool` overrides from a child reach the child's model. Request: document (and test) that `Hooks.AfterTool` returning `ToolOverride{Result}` in a child replaces the child's tool result, so PostToolUse context reaches sub-agents too.
