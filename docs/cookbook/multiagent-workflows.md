# Multi-Agent Workflow Cookbook (Phase 4)

Karya deliberately does **not** embed a workflow engine or second scheduler. Instead, deterministic host scripts orchestrate Karya's persistent session threads (`karya thread`, `karyad` HTTP, or `karya mcp`) using ordinary shell/Go/Python control flow.

Because every thread has a stable ID, a persisted transcript under `.karya/sessions/<session>/threads/`, and explicit `status` / `verify_status` fields, a host script can fan out in parallel, pipeline stages, enforce JSON schemas with capped retries, and resume cleanly after interruption.

---

## Rules for Resumable Host Scripts

1. **No wall-clock or random decisions in the plan**: derive thread names deterministically from inputs (e.g. `audit-auth`, `fix-issue-42`) and persist step checkpoints to a local JSON state file.
2. **Default to background fan-out, wait via `watch`**: `karya thread spawn` and `send` run in the background by default; pass `--foreground` only when the next line depends immediately on the answer.
3. **Isolate parallel writers**: pass `--isolation worktree` for any worker that modifies files; keep read-only reviewers on `--isolation shared`.
4. **Clean up with `archive`**: `karya thread archive` preserves transcripts, deletes unchanged worktrees, and keeps dirty/ahead worktrees with their path and branch reported.

---

## Recipe 1 — Parallel Fan-Out + Synthesis (`parallel`)

```bash
#!/usr/bin/env bash
set -euo pipefail
SESS="wf-review-001"

# 1. Fan out two read-only workers in parallel (background by default)
karya thread spawn --session "$SESS" --name audit-sec  --agent explore --isolation shared --json \
  "Audit auth and token handling. Return JSON: {\"findings\":[{\"file\":str,\"issue\":str}]}" > /tmp/t1.json
karya thread spawn --session "$SESS" --name audit-perf --agent explore --isolation shared --json \
  "Audit hot loops and allocations. Return JSON: {\"findings\":[{\"file\":str,\"issue\":str}]}" > /tmp/t2.json

# 2. Wait for both threads to reach idle/error
karya thread watch --session "$SESS" audit-sec  &
karya thread watch --session "$SESS" audit-perf &
wait

# 3. Collect results and archive
karya thread read --session "$SESS" --json audit-sec  > /tmp/out-sec.json
karya thread read --session "$SESS" --json audit-perf > /tmp/out-perf.json
karya thread archive --session "$SESS" audit-sec
karya thread archive --session "$SESS" audit-perf
```

---

## Recipe 2 — Staged Pipeline with Worktree Isolation + Post-Turn Verify (`pipeline`)

```bash
#!/usr/bin/env bash
set -euo pipefail
SESS="wf-fix-042"

# Stage 1: Researcher (shared, read-only)
karya thread spawn --session "$SESS" --name research --agent explore --foreground --json \
  "Locate the root cause of bug #42 and list exact files and lines." > /tmp/stage1.json
BRIEF=$(jq -r '.output' /tmp/stage1.json)

# Stage 2: Implementer (isolated git worktree + host-side post-turn verify command)
karya thread spawn --session "$SESS" --name impl --isolation worktree --foreground --json \
  "Fix bug #42 based on these findings:\n$BRIEF" > /tmp/stage2.json

# Stage 3: Archive (keeps the dirty worktree and prints its path + branch for review/merge)
karya thread archive --session "$SESS" --json impl | jq -r '.output'
```

*(Over `karyad` HTTP or `karya mcp`, pass `"verify": "task check"` on `thread_spawn` so the host runs the check in the thread's worktree after the turn and records `verify_status: "pass"|"fail"` in the manifest.)*

---

## Recipe 3 — Schema-Forced Structured Output with Capped Retries

```bash
#!/usr/bin/env bash
set -euo pipefail
SESS="wf-schema-001"
NAME="classifier"
MAX_RETRIES=2

karya thread spawn --session "$SESS" --name "$NAME" --agent explore --foreground --json \
  'Classify this PR. Reply ONLY with valid JSON: {"risk":"low|med|high","reason":"..."}' > /tmp/r.json

for i in $(seq 1 "$MAX_RETRIES"); do
  REPLY=$(jq -r '.thread.last_reply' /tmp/r.json)
  if echo "$REPLY" | jq -e '(.risk == "low" or .risk == "med" or .risk == "high") and (.reason | type == "string")' >/dev/null 2>&1; then
    echo "$REPLY"
    exit 0
  fi
  # Resume the same thread with the exact validation error
  karya thread send --session "$SESS" --foreground --json "$NAME" \
    "Your reply did not match the JSON schema {\"risk\":\"low|med|high\",\"reason\":\"...\"}. Reply ONLY with valid JSON." > /tmp/r.json
done

echo "schema validation failed after $MAX_RETRIES retries" >&2
exit 1
```

---

## Recipe 4 — Resuming an Interrupted Workflow

Because thread names and transcripts survive restarts:
- Before spawning `step-N`, call `karya thread list --session "$SESS" --json` and check if `step-N` already exists with `status == "idle"` and `turns > 0`.
- If it already succeeded, read `.last_reply` via `karya thread read --json step-N` and skip directly to `step-(N+1)`.
- If it was interrupted (`status == "idle"`, `turns == 0`) or hit a budget (`status == "incomplete"`), resume it with `karya thread send "$SESS" step-N "continue from where you stopped"`.
