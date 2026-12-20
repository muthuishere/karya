# Spec: Plan Mode

Status: draft · Owner: core/server, term/internal/ui · Created: 2026-11-29

## Goal
Let the user run a session in a **read-only planning mode** backed by a **stronger planning model** (e.g. Opus / Gemini Pro / reasoning model) to explore the codebase and produce a plan or spec, then switch back to the regular faster execution model to implement it.

## Mode & Entry / Exit
- Three session modes: `default` (asks before mutations), `plan` (read-only + plan file), `bypass` (auto-approve).
- `shift+tab` (`chat:cycleMode`) cycles `default` → `plan` → `bypass` → `default`.
- Slash command:
  - `/plan` — enters Plan Mode using the configured `planModel` (or current model if unset).
  - `/plan <provider/model>` — enters Plan Mode with an explicit provider-scoped model ref for this session (validated via `reg.Resolve`; invalid ref errors and leaves mode unchanged).
  - `/plan off` (or `/plan exit`) — exits Plan Mode back to `default` and restores the session's previous execution model.
- TUI status bar and `karya ctl status` report `mode: "plan"` and the active planning model.

## Bigger Model Routing
- Config (`~/.config/karya/providers.yaml` or `karya.json`):
  - `planModel: <provider/model>` (sibling to `model` and `smallModel`).
  - `planThinking: low|medium|high|adaptive` (optional; defaults to the provider's `thinking` setting).
  - Env fallback: `KARYA_PLAN_MODEL`.
- Resolution order when entering Plan Mode:
  1. Explicit `/plan <provider/model>` for this session.
  2. `planModel` from config.
  3. `KARYA_PLAN_MODEL` env var.
  4. The session's current model (fallback).
- When Plan Mode ends, the session automatically switches back to the execution model that was active before entering Plan Mode.

## Server-Side Tool Enforcement
Plan Mode is enforced in the server permission gate (`core/server/permit.go`), not only by prompt instruction:
- **Allowed**: read-only tools (`read`, `glob`, `grep`, `ls`, `web_search`, `web_fetch`, `tool_search`, `skill_search`, `agents_list`, read-only subagents, and read-only-annotated MCP tools).
- **Plan tools** (registered only while in Plan Mode, inspired by Devin's `write_plan` / `exit_plan_mode`):
  - `write_plan(title, summary, markdown)` — creates or replaces the session's plan/spec file (`<repo>/.karya/plans/<session>.md` or an explicit `docs/specs/*.md` target).
  - `exit_plan_mode()` — signals that the plan is ready for user approval; the TUI shows the plan summary and prompts to approve & switch back to the execution model (or stay in Plan Mode to revise).
- **Blocked**: `bash`, `edit`/`write` outside the plan/spec target, and mutating MCP tools return a clear `"blocked in plan mode; exit plan mode to make changes"` error.

## Prompt & Handoff to Execution
- While in Plan Mode, the server appends a short system reminder telling the model it is in Plan Mode: investigate with read-only tools, resolve ambiguities, write a concrete plan/spec with `write_plan`, and call `exit_plan_mode` when ready.
- On approval / exit from Plan Mode, the session switches back to the faster execution model and injects a concise pointer to the plan file path so the execution model implements directly from it without re-exploring (Lead plans/reviews → Execution model implements/tests, matching Devin's Lead/Sidekick split without needing a separate daemon).

## Acceptance
- `shift+tab` and `/plan` enter Plan Mode, swap to `planModel` (when configured), and show `plan` in the status line.
- `/plan <provider/model>` validates and uses the specified model; an unknown ref fails cleanly without changing mode.
- In Plan Mode, read-only tools work, writing the plan/spec file works, and `bash` / code edits are refused by the server gate.
- Exiting Plan Mode restores the previous execution model and unlocks normal tool permissions.
- `karya ctl status` reports `mode: "plan"`.
