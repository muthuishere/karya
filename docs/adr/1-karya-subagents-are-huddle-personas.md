---
id: adr-1
kind: adr
status: draft
author: Muthukumaran Navaneethakrishnan
links: {}
---
# ADR 1: Karya subagents are huddle personas; rooms run on huddle/room

## Status

Proposed (2026-11-01). The front matter `status:` field is the status of record.

## Context

Karya needs subagents and multi-perspective design discussion. huddle (github.com/muthuishere/huddle-next v0.1.0) now exposes three public packages:
- `personas`: layered roster (builtin via go:embed, then global, then repo), `MakeBrief`/`Style` prompt cards ≤1600 bytes.
- `room`: a pure state machine (New, RecordTurn, RecordVote, Resolve, BuildVerdict). It makes no model calls and needs no disk.
- `artifacts`: Render/Create/Lint for ADR and spike files the huddle CLI also reads.

Building Karya's own persona format and room logic would duplicate huddle and split the vocabulary. Pinned at v0.1.0 in core/go.mod (also in go.work for local dev). The import path is provisional: the repo is private and a rename is pending. Implemented as core/huddleroom (Run + Speaker interface, fake-speaker tests).

## Decision

A Karya subagent is a huddle persona: its system prompt is the persona's `MakeBrief`/`Style` card, and it runs as a normal Karya session through Toolnexus. A discussion ("room") is driven by `room.Session`: Karya runs one subagent turn per `SpeakingOrder` slot, feeds the result to `RecordTurn`/`RecordVote`, and stops at `BuildVerdict`. Karya streams turns to term as new wire events, and can write ADR and spike drafts through `artifacts.Render`+`Create` with `status: proposed` only.

## Consequences

- Easier: any huddle persona (builtin, global or repo) is usable as a Karya subagent with no extra format; rooms work interactively (`/huddle`) and headless (`-p`) for herdr agents.
- Harder: Karya depends on huddle's API, so a huddle change can break Karya.
- Owed: new wire kinds (room turn, vote, verdict); fake-provider tests driving a 2-persona room to a verdict; a spike to measure the token cost per room (personas × 3–5 rounds).

## binds

- Persona files are the only subagent definition format.
- Room rules (min 3 rounds, 3 whys, 2 personas, owner speaks last, owner-weighted Resolve) come from `room`; Karya does not reimplement them.
- Karya keeps room state in its own session/transcript; it does not use `room` store funcs.
- Karya uses `personas.BuiltinSource()` plus `Sources(repoRoot)`, not a hand-rolled loader.

## prevents

- Karya writing `status: approved` on any artifact (huddle `artifacts` does not consult gates); approval stays a human `huddle gate` action.
- Treating `artifacts.Lint` passing as "has content" (it is structural only).
- Depending on huddle internal packages or the CLI's audit/hook wiring.
- Publishing a Karya release that imports `huddle-next` before the owner confirms the module path.
