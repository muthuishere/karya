# S7 skills on the startup path

`cd core && go test ./loader -run S7 -v` (test: `loader/s7_test.go`)

Fixture: 50 `SKILL.md` files in `<root>/.claude/skills/sNN/`. There are five shapes, 10 files each: plain; a folded `>` description; a literal `|` description with `allowed-tools` array and nested `metadata`; an unquoted `: ` and `#` in the description (invalid YAML, which the lenient pass rescues); CRLF line endings with quoted values. Every body is about 2.2 KB. They load through Toolnexus `LoadSkillsWith`, the same call `CreateToolkit` makes. Toolnexus: local replace, branch `add-host-engine-needs` (uncommitted).

## macOS (Apple M5 Pro, Go 1.26.3, 2026-10-24/25): PASS

| loaded | skipped | first load | min of 5 | catalog | est. tokens |
|---|---|---|---|---|---|
| 50 | 0 | 2.4–4.2 ms | 2.2–3.1 ms | 2696 bytes | ~674 (bytes/4, no tokenizer) |

Bar: load < 50 ms, zero skipped Claude skills. Both met. #93 is fixed in this checkout. Only names and descriptions enter the first prompt (Toolnexus `SkillSource.Prompt()`), about 13 tokens per skill. Record this against #84. Linux/Windows: not run (macOS only for now).

## Scope note
The table above uses 50 SYNTHETIC fixtures (conformance and timing for the #93 shapes). It is not the user's real skill corpus.

## Real installed skills, read-only (2026-10-25, macOS M5 Pro)
`S7_REAL=1 go test ./loader -run S7Real -v` on `~/.claude/skills`. It prints counts, timings and catalog size only, never bodies.

| Metric | Value |
|---|---|
| SKILL.md files (recursive, through symlinks) | 82 (51 top level), 736 KB total |
| loaded / skipped | 64 / 18 (all 18 are `duplicate-name`: the same 9 bundled skills appear twice under nested plugin dirs) |
| first load in process, 4 runs | 45.8, 33.2, 48.1, 33.4 ms |
| min of 5 warm loads | 29.8–32.0 ms |
| catalog (names + descriptions) | 26,648 bytes |
| tokens | ~6,662 by bytes/4: an ESTIMATE, not a tokenizer measurement; real token cost is pending S8 provider usage |

Verdict: PASS under the 50 ms bar, with a thin margin (worst first load 48.1 ms).
The catalog is about 10x the synthetic case. If a cap or a tighter catalog is needed, that is the plan's S7 fail path (#84). Duplicates are skipped deterministically, as designed.
