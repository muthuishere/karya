# 001 — Scaffold, Taskfile, Config, And CLI

## Scope

Create the initial buildable Karya repository: Go module, Taskfile, env example, CLI shell, config loader, docs checks, and version/doctor commands.

## Packages

- `cmd/karya`: process entrypoint only.
- `lib/cli`: Cobra root command, flags, subcommands, output mode validation.
- `lib/config`: env parsing, config paths, layered config skeleton.
- `lib/version`: linker-injected version metadata.

## Extractable Contracts

`lib/config` should keep env parsing and config path resolution independent from CLI/runtime packages. It may later become a small reusable config library for other agent CLIs.

Do not let `lib/config` import `lib/cli`, `lib/session`, `lib/model`, or provider packages.

## Required Files

- `go.mod`
- `Taskfile.yml`
- `.env.example`
- `.gitignore`
- `cmd/karya/main.go`
- `lib/cli`
- `lib/config`
- `lib/version`
- `README.md`

## Taskfile Targets

- `task fmt`
- `task test`
- `task vet`
- `task build`
- `task check`
- `task ci`
- `task run -- --help`
- `task docs:check`

Default checks must not load `.env` or require secrets.

## Config

Canonical user config:

```text
~/.karya/config.json
```

Project config:

```text
<repo>/.karya/config.json
<repo>/.karya/config.local.json
<repo>/.mcp.json
```

Env:

- `KARYA_CONFIG_DIR`
- `KARYA_LLM_BASE_URL`
- `KARYA_LLM_API_KEY`
- `KARYA_LLM_AUTH_HEADER`
- `KARYA_LLM_AUTH_SCHEME`
- `KARYA_MODEL`
- `KARYA_EFFORT`
- `KARYA_LOG_LEVEL`
- `KARYA_DEBUG`

## Acceptance Criteria

- `task check` passes without secrets.
- `karya --help` works.
- `karya version` prints version, commit, build date, Go version, OS, and arch.
- `karya doctor` reports config paths and missing optional config without failing.
- `.env` and `.env.*` are ignored except `.env.example`.

## Tests

- env truthiness and falsiness
- `KARYA_CONFIG_DIR` override
- config file precedence
- auth header rendering config
- CLI flag validation
- version metadata fallback to `dev`
