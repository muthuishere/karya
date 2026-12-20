# Specs provenance

Specs in this directory describe target behavior for Karya features, derived from a
**reverse-engineering study of a leading proprietary CLI agent runtime** (a Bun-compiled binary
whose embedded JavaScript was extracted in a separate research workspace).
They are written as implementation-neutral design specs: no upstream product names, no upstream
code, only behavioral requirements plus Karya-specific constraints where Muthu set them
(Playwright-based web_fetch, free Go-native web_search, Go-first LSP).

Each spec is accompanied by a GitHub issue tracking its implementation.
