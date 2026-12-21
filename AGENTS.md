# AGENTS.md — Karya

For AI coding agents working in this repository. Read this file before making changes.

## Current State

Karya is a Go agent runtime: a server (`karyad`, linked into the `karya` binary) that runs turns, and a terminal UI that talks to it over a local NDJSON wire protocol.

- `core/` (module `github.com/muthuishere/karya/core`): the server, wire protocol (`core/wire/PROTOCOL.md`), providers, hooks, tools, the three harnesses (`standard`, `freehand`, `codemode`).
- `term/` (module `github.com/muthuishere/karya/term`): the `karya` binary (`term/cmd/karya`), the Bubble Tea UI, `karya ctl`, and the real-binary tests in `term/e2e` that run against a scripted fake model.
- `Taskfile.yml`: `check` (vet for darwin, linux and windows, then tests for core and term), `install`, `release:snapshot`, `release`.
- Releases are cut locally with `task release -- <version>` (`.goreleaser.yaml`, `scripts/release-local.sh`). The only GitHub Actions workflow, `.github/workflows/npm-publish.yml`, publishes the npm wrapper when the GitHub release is out. Do not add others: run `task check` locally before a push.
- User-facing behaviour is documented in `docs/usage.md`; update it with any behaviour change.
- This file must be kept in sync with the actual code — do not treat it as a seed document

## How Muthu Likes Work Done

- State assumptions before non-trivial work.
- If there are multiple interpretations, name them, pick the practical one, and explain why.
- Ask one specific question only when the answer cannot be discovered and guessing would be risky.
- Prefer acting over hand-waving once the path is clear.
- Keep responses concise and structured. Summarize evidence; do not dump raw logs or transcripts unless explicitly asked.
- Push back on complexity that does not buy reliability, clarity, or speed.

## Operating Rules

- Touch only what the task needs.
- Match local style once code exists.
- Remove dead code or files created by your change; leave unrelated pre-existing dead code alone unless asked.
- Never read `vault/` directories or `*.env` / credential files unless Muthu explicitly points at a specific file for the current task.
- Never paste secrets, private transcript content, or credential values into chat, docs, commits, or PR bodies.
- Never add `Co-authored-by:` to commits.
- Do not assume the base branch is `main`; check once this becomes a Git repo.

## Taskfile First

Muthu strongly prefers repeatable operations behind Taskfile targets.

When a `Taskfile.yml` or `Taskfile.*.yml` exists:

- use `task` targets for build, test, lint, dev servers, releases, and operational flows
- do not bypass Taskfile with direct binaries unless the task does not exist or you are debugging the task itself
- if a recurring command is missing, add a Taskfile target rather than teaching agents a one-off shell ritual
- keep env-specific commands namespaced, for example `local:*`, `dev:*`, `production:*`

Until a Taskfile exists, use standard Go commands directly and consider adding Taskfile targets as soon as the command shape stabilizes.

## Go Code Defaults

Layout: one module per shipped part (`core/`, `term/`), packages under each named for behaviour; `internal/` for what only that module uses.

Code style:

- keep packages small and named for behavior, not layers for their own sake
- prefer simple structs, explicit dependencies, and narrow interfaces
- pass `context.Context` through operations that can block, call external systems, or be cancelled
- wrap errors with useful operation context; do not log and return the same error unless there is a clear boundary reason
- keep CLI output stable enough for humans and scripts
- use `gofmt` / `go fmt ./...`; do not hand-format Go
- avoid clever abstractions until duplication or complexity is real

When `task` is not installed, run what `task check` runs, in `core` and in `term`:

```bash
GOWORK=off go vet ./...
GOWORK=off go test -race ./...
gofmt -l .
```

## Tests And TDD

Muthu values tests that protect behavior, not ceremony.

- For meaningful behavior changes, add or update focused tests.
- For bug fixes, prefer a failing test or tight reproduction first when practical.
- For trivial edits, do not perform TDD theatre.
- Run the narrowest useful verification first, then broaden if the change crosses boundaries.
- Report exactly what passed and what could not be run.

For Go code:

- table-driven tests are preferred when they clarify cases
- keep fixtures small and local
- use real dependencies for integration behavior when mocks would hide important system behavior
- use `testing.TB` helpers and `t.Cleanup` for setup/teardown

## Bugs: Reproduce First

When an issue or bug is reported, do not write the fix first.

1. Write a test that reproduces it, using the repo's existing harness (for provider or compaction bugs, a fake provider server that rejects what the real API rejects).
2. Run it and watch it fail, for the reason the report describes. A test that cannot fail, or fails for a different reason, proves nothing.
3. Then write the fix.
4. Run the test again and watch it pass. Keep it in the repo as the regression test.

A fix with no reproducing test is not done. If a bug cannot be reproduced in a test, say so and say what was tried.

Example: `TestAnthropicNeverSendsSystemInMessagesAfterCompaction` (`core/server/systemtouser_test.go`) failed on the compaction summary sent as `messages[0]` before the fix.

## Observability

For CLI and service code, make failures diagnosable.

- Return actionable errors with the operation, target, and next useful detail.
- Log at boundaries, not everywhere.
- If the repo later grows OpenTelemetry or structured logging, use the existing package and conventions instead of inventing a parallel path.
- For long-running commands, include progress or final summaries that make support work possible.
- For handlers or services, pair start/end/error observations consistently so latency and failure trails can be reconstructed.

## Huddles And Subagents

Use huddles or subagents when they materially improve the work:

- broad repo investigation
- architecture or product tradeoffs
- CI/debugging work with multiple possible failure points
- PR review where findings and risk ranking matter
- parallel research across code, docs, transcripts, or external systems

Do not use a huddle as theatre. A useful huddle returns decisions, tradeoffs, risks, and next actions. Once the direction is clear, converge and implement.

## Specs, Docs, And Durable Memory

For non-trivial behavior, protocol, architecture, or workflow changes:

1. Read the relevant code and docs first.
2. Create or update the owning spec/doc before or alongside the implementation.
3. Implement the narrow change.
4. Update durable docs if shipped behavior changed.
5. Verify with the relevant commands.

Keep root `AGENTS.md` focused on cross-cutting rules. Once this repo has real subprojects, add local `AGENTS.md` files near those subprojects for stack-specific instructions.
