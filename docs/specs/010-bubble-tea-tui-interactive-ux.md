# 010 — Bubble Tea TUI And Interactive UX

## Scope

Replace the current scanner-based interactive loop with a Bubble Tea TUI that consumes the streamed runtime from spec 009 while keeping headless paths unchanged.

This spike is about local terminal UX, not remote/cloud attach flows.

## Current Go State

- `lib/cli/repl.go` is a minimal line-oriented scanner loop.
- `lib/cli/interactive.go` has useful slash-command parsing and command reuse already.
- `lib/cli/run_helpers.go` prints one final assistant message per prompt with no incremental rendering, status line, or task surface.

## Reference Path

- `../references/cli-agent/src/replLauncher.tsx`
- `../references/cli-agent/src/components/Message.tsx`
- `../references/cli-agent/src/components/StatusLine.tsx`
- `../references/cli-agent/src/components/SessionBackgroundHint.tsx`
- `../references/cli-agent/src/components/TaskListV2.tsx`

## Packages And Files

Existing files to change:

- `lib/cli/repl.go`
- `lib/cli/interactive.go`
- `lib/cli/run_helpers.go`
- `lib/cli/root.go`

New files likely needed:

- `lib/ui/tui/model.go`
- `lib/ui/tui/view.go`
- `lib/ui/tui/keymap.go`
- `lib/ui/tui/session.go`

## Acceptance Criteria

- Interactive TTY sessions launch a Bubble Tea UI; headless `--print` and non-TTY execution keep the current plain output path.
- The TUI renders transcript history, streaming assistant output, input state, and a compact status/footer area.
- Existing slash commands stay backed by the current command registry rather than a second command implementation.
- Session resume/continue can seed the TUI from persisted transcript events.
- Streamed tool progress and background task notifications can update the UI without blocking prompt entry.
- Errors and permission denials render as explicit system rows instead of disappearing into stderr-only flow.
- `lib/ui` stays thin: no provider, tool execution, or persistence logic moves into rendering code.

## Tests

- Bubble Tea model/update tests for prompt entry, slash command routing, clear, exit, and resize
- presenter tests that map runtime events into visible rows and status text
- integration test with fake streamed provider showing incremental assistant output
- fallback coverage for non-TTY interactive execution

## Sequencing Notes

- Depends on spec 009.
- Keep `lib/cli/interactive.go` as the parsing and command-dispatch seam.
- Task panels and completion notices should consume the broadcast API from spec 012 instead of inspecting task internals directly.
