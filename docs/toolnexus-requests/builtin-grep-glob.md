# Toolnexus request: grep and glob builtins that are safe on a real repo (Go first)

From Karya, against `github.com/muthuishere/toolnexus/golang` v0.28.0 (`builtin.go`: `grepTool` 893,
`globTool` 1047, `globToRegExp` 475, `walkBuiltinFiles`). Karya works around all four items in
`core/server/searchtools.go` (it shadows `grep` and `glob`) and `core/server/toolcap.go` (it caps every
tool result in `AfterTool` and clips oversized results in history). Once toolnexus does the work below,
the search wrappers can go; the result cap stays as a backstop for every other tool.

What happened, in one live turn of a Rust repo:
1. `grep {"pattern":"rocket|strike|pipe:","include":"*.{md,rs,yml,html}"}` returned nothing, though
   matches exist.
2. `grep {"pattern":"STAGES","path":"<repo root>"}` matched the host's own state file, a saved
   system-prompt snapshot on one line, and returned 3.28 MB.
3. The next model call overflowed the window, and no compaction could shrink one huge, recent tool
   result, so the session was stuck.

## 1. Honour .gitignore and skip hidden state folders

`walkBuiltinFiles` skips only `node_modules` and `.git`. Everything else is walked: build output
(`target/`, `dist/`), virtualenvs, and the host's own state folder (`.karya/` holds session logs, which
repeat every earlier tool output, and prompt snapshots). A search over the repo root finds its own
history and grows each time it runs.

Request:
- Honour `.gitignore` (and `.ignore`) at the root and in subfolders, as ripgrep does. An explicit `path`
  inside an ignored folder still searches it.
- A `BuiltinsConfig.SkipDirs []string` (folder names never walked) for a host's state folder, default
  `node_modules`, `.git`.
- Apply the skip before `limit`, so skipped files never take room in the result. (Karya has to fetch
  again with a higher limit when its state lines filled it.)

## 2. Brace globs

`globToRegExp` escapes `{` and `}` (`globEscape`), so `*.{md,rs}` matches only a file literally named
that. Models write brace globs all the time, and the result is a silent empty answer, which the model
reads as "no matches".

Request: support `{a,b}` alternation, nested groups too, in `include` (grep) and `pattern` (glob), as a
regex alternation `(?:a|b)`. An unbalanced brace stays literal. If it is not supported, return an error
that says so, never an empty success.

## 3. A per-line and a total output cap

Neither tool bounds its output: `limit` counts matches, not bytes, and one match line can be a whole
minified file. A tool result is the one thing a host cannot compact after the fact.

Request:
- Clip a match line over a set length (2,000 chars is Karya's) with a marker, e.g.
  `…[line clipped, N chars]`.
- Cap the whole result (Karya uses 50 KB), keep the head, and say in the text how much was dropped
  and how to narrow the call (`limit`, `include`, `path`).
- Report both in metadata (`clipped_lines`, `truncated_bytes`) beside the existing `truncated`/`total`.
- Make both configurable in `BuiltinsConfig`.

## 4. Skip binaries and huge single-line files

grep reads every file whole (`os.ReadFile`) and splits it on newlines. Binaries, lockfiles, minified
bundles, JSON snapshots and source maps produce one giant "line" per file.

Request:
- Skip a file whose first 8 KB holds a NUL byte (binary), as ripgrep does.
- Skip, or match without printing the line of, a file over a size limit (e.g. 1 MB), and say in
  metadata how many files were skipped.
- Stream files line by line instead of reading them whole.

## Go test to add

A temp folder with `.karya/prompts/s.json` (one 3 MB line containing `NEEDLE`), `.gitignore` listing
`target/`, `target/out.txt` containing `NEEDLE`, `bin.dat` (NUL bytes then `NEEDLE`) and `src/a.rs`,
`docs/b.md` each containing `NEEDLE`:
- `grep {"pattern":"NEEDLE"}` with `SkipDirs: [".karya"]` returns only `docs/b.md` and `src/a.rs`.
- `grep {"pattern":"NEEDLE","include":"*.{rs,md}"}` returns the same two lines.
- `glob {"pattern":"**/*.{rs,md}"}` returns `docs/b.md` and `src/a.rs`.
- Without `SkipDirs`, the 3 MB line comes back clipped, and the result is within the total cap.
