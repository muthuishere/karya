# core — the per-folder server (plan of record: ~/Desktop/architecture-and-spikes.md)

Separate module from the legacy root (lib/, cmd/karya), which is preserved but not extended.

| Package | Owner | What |
|---|---|---|
| wire/ | client agent | NDJSON envelope types, framing, max frame, version |
| transcript/ | main session | append-only NDJSON store implementing toolnexus ConversationStore |
| loader/ | server agent | rules, skills, MCP discovery and normalization |
| server/ | server agent | 127.0.0.1 TCP, port file, sessions, Toolnexus turn loop |
| cmd/karyad | server agent | the background server |
| cmd/karya-p | client agent | the -p print client |

The terminal lives in ../term (its own module, Bubble Tea v2 only, never imports Toolnexus).
