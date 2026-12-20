# Spec: Permission Rules and Modes

Status: draft · Owner: core/server · Reference design: leading CLI agent runtime (RE-derived)
Extends: `core/server/permit.go` (today: default/bypass only)

## Goal
Rule-file-driven permissions with wildcard tool rules, multiple modes, layered sources, and
"don't ask again" persistence.

## Modes
`default` (ask before non-read-only tools) · `accept_edits` (auto-accept file edits) ·
`plan` (no execution) · `bypass` (skip checks; can be disabled by policy:
`permissions.disable_bypass_permissions_mode: "disable"`) · `dont_ask` (deny anything not
pre-approved, never prompt) · `auto` (model classifier approves/denies, with circuit breaker).

Mode decided from: settings `defaultMode`, `--permission-mode` flag, interactive cycling,
and a control request. Refusals carry error codes (`invalid_mode`, `bypass_restricted`,
`bypass_disabled`).

## Rule format
`Tool` or `Tool(content)`; content unescapes `\(` `\)`; `""` or `"*"` = whole-tool rule.
Wildcards: trailing `*` only (prefix match). A wildcard before the rest of a shell command is
flagged with guidance ("Replace that * with the exact value you mean, or only use * after the
subcommand, e.g. Bash(git status *)").
Special: `WebFetch(domain:example.com)` allow/deny rules (merge into network allowlist);
path rules for Read/Edit/Write/Grep.
Behaviors: `allow | deny | ask`.

## Sources (low → high precedence)
`user_settings (~/.karya/settings.json)` · `project_settings (.karya/settings.json)` ·
`local_settings (.karya/settings.local.json)` · `flag_settings (--settings)` · `policy_settings`
(managed). Validation drops malformed rules with warnings: "Rules take the form Tool or
Tool(content)".

## Evaluation order (decision engine)
1. path-scoped **deny** from any source (short-circuit)
2. path **ask** rules → decision reason "rule"
3. bare **ask** rules
4. mode-based ask
5. **allow**
Deny always wins over ask/allow regardless of source priority. Session-scoped
`alwaysAllow/alwaysDeny/alwaysAsk` rule sets kept per destination. Sandboxed shell auto-allow still
stops for deny rules, command-specific asks, and safety checks.

## Prompt flow
- Interactive dialog with optional persistent "don't ask again" (writes a rule to the chosen
  destination; suppressed when it would write a broader-than-ask whole-tool allow rule).
- SDK: `can_use_tool` control request over the control protocol; pending requests re-broadcast to
  joining clients.
- `--permission-prompt-tool <mcp_tool>`: route prompts to an MCP tool; it cannot approve its own
  server's tools.
- `--permission-prompts host|none`: `none` answers prompts with a local deny; `host` delegates
  wording/answer to the host app.
- Ordering: allow rules, mode, auto classifier, and PermissionRequest hooks decide **before**
  the interactive prompt; policy can only ever deny.

## Acceptance
- Table-driven tests: wildcard prefix matching, paren unescaping, deny-wins ordering,
  source precedence, mode enforcement (all 6 modes), "don't ask again" rule persistence,
  policy disabling bypass.
