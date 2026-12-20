# Technical Requirements Document: Karya

## 1. Technical Direction

`karya` will be a single Go binary built as a modular monolith. The executable in `cmd/karya` wires dependencies and command routing only. Runtime logic lives under `lib/` in packages with explicit contracts and focused tests.

The reference TypeScript project is large and UI-heavy. The Go port preserves the important runtime contracts:

- command registry
- session engine
- streaming agent loop
- model provider abstraction
- tool abstraction and tool execution
- MCP client and server support
- skill loading and invocation
- memory and session persistence
- permissions and safety gates
- Taskfile-first local workflow

Detailed implementation specs live in `docs/specs/README.md`. Keep PRD/TRD high-level and put executable acceptance criteria in the numbered specs.

## 2. Repository Layout

Target layout:

```text
karya/
├── AGENTS.md
├── Taskfile.yml
├── .env.example
├── .gitignore
├── go.mod
├── cmd/
│   └── karya/
│       └── main.go
├── lib/
│   ├── agentloop/
│   ├── cli/
│   ├── compact/
│   ├── config/
│   ├── events/
│   ├── jsonschema/
│   ├── mcp/
│   ├── memory/
│   ├── model/
│   ├── observability/
│   ├── permissions/
│   ├── persistence/
│   ├── providers/
│   │   └── anthropic/
│   ├── session/
│   ├── skills/
│   ├── tools/
│   ├── toolexec/
│   └── ui/
├── docs/
│   ├── prd.md
│   └── trd.md
└── testdata/
```

Package rules:

- `cmd/karya` must not contain business logic.
- `lib/cli` may depend on most packages because it composes commands.
- Core packages should avoid cycles; use interfaces at boundaries.
- `lib/providers/*` implements `lib/model.Provider`.
- `lib/mcp` adapts external MCP tools into `lib/tools.Tool`.
- `lib/skills` exposes skills as command/tool invocations, not as hard-coded CLI branches.

## 3. Taskfile Requirements

All repeatable commands must go through Taskfile targets.

Required initial targets:

```bash
task fmt
task test
task vet
task build
task check
task run -- --help
task docs:check
```

Target behavior:

- `fmt`: `go fmt ./...`
- `test`: `go test ./...`
- `vet`: `go vet ./...`
- `build`: `go build -o bin/karya ./cmd/karya`
- `check`: `fmt`, `test`, `vet`, `build`
- `run`: `go run ./cmd/karya -- {{.CLI_ARGS}}`
- `docs:check`: verify required docs exist

Default `test`, `vet`, `build`, and `check` targets must not require secrets.

## 4. Env And Config

### 4.1 Env Files

Committed:

- `.env.example`

Ignored:

- `.env`
- `.env.*`
- secrets and credentials

Taskfile may load `.env` for local run targets, but default verification must be secret-free.

### 4.2 Env Parser

Implement env parsing in `lib/config`.

Required helpers:

- `Bool(name string) bool`
- `String(name string, fallback string) string`
- `ConfigDir() string`
- `ExpandEnv(s string) (string, error)`

Truthiness should be centralized. Accepted true values:

- `1`
- `true`
- `yes`
- `on`

Accepted false values:

- `0`
- `false`
- `no`
- `off`

### 4.3 Settings Sources

Implement layered settings:

1. managed settings
2. user settings
3. project settings
4. local project settings
5. CLI flags

Initial file names:

```text
~/.karya/config.json
<repo>/.karya/config.json
<repo>/.karya/config.local.json
<repo>/.mcp.json
```

`config.local.json` is ignored by git.

## 5. CLI Architecture

Use `spf13/cobra` unless a simpler standard-library parser proves enough during Phase 0. Cobra is acceptable because this CLI needs subcommands, nested help, aliases, and structured flag validation.

Core command shape:

```text
karya [prompt]
karya --print [prompt]
karya mcp serve
karya mcp list
karya skills list
karya session list
karya doctor
karya version
```

`lib/cli` responsibilities:

- root command and subcommands
- flag parsing and validation
- command registry
- headless vs interactive dispatch
- output-format selection
- dependency wiring

`lib/cli` must pass a typed `RunConfig` into `lib/session`, not global state.

## 6. Event Model

Define a stable event envelope in `lib/events`.

```go
type Event struct {
    Type      string         `json:"type"`
    SessionID string         `json:"session_id,omitempty"`
    TurnID    string         `json:"turn_id,omitempty"`
    ToolID    string         `json:"tool_id,omitempty"`
    Time      time.Time      `json:"time"`
    Data      map[string]any `json:"data,omitempty"`
}
```

Initial event types:

- `session_start`
- `user_message`
- `assistant_delta`
- `assistant_message`
- `tool_start`
- `tool_progress`
- `tool_result`
- `tool_error`
- `permission_request`
- `permission_result`
- `session_end`
- `error`

Stream JSON mode emits one JSON object per line.

## 7. Session Engine

Package: `lib/session`

Reference: `src/QueryEngine.ts`.

Responsibilities:

- one `Engine` per conversation
- own mutable messages across turns
- hold session ID, turn IDs, read-file cache, usage, permission denials
- call `lib/agentloop` for each turn
- persist events through `lib/persistence`
- support resume/continue
- handle cancellation through `context.Context`

Core API:

```go
type Engine struct {}

type Config struct {
    CWD          string
    Model        string
    Effort       string
    MaxTurns     int
    MaxBudgetUSD float64
    Tools        *tools.Registry
    Provider     model.Provider
    Store        persistence.Store
    Permissions  permissions.Policy
}

func New(cfg Config) (*Engine, error)
func (e *Engine) Submit(ctx context.Context, input UserInput) (<-chan events.Event, error)
```

## 8. Agent Loop

Package: `lib/agentloop`

Reference: `src/query.ts`.

Responsibilities:

- build system prompt and message payload
- call model provider streaming API
- detect tool-use blocks
- dispatch tools through `lib/toolexec`
- append tool results
- continue follow-up turns until stop condition
- enforce max turns and budget
- trigger compaction when context is too large
- surface model/provider errors with retry classification

The loop should be deterministic enough to test with fake providers.

## 9. Model Provider Layer

Packages:

- `lib/model`
- `lib/providers/gateway`
- `lib/providers/anthropic`

Reference:

- `src/utils/model/*`
- `src/services/api/claude.ts`
- `src/services/api/client.ts`

In the reference, the actual LLM calls happen in `src/services/api/claude.ts`:

- API-key verification uses `anthropic.beta.messages.create(...)`.
- Non-streaming fallback uses `anthropic.beta.messages.create(...)`.
- Main streaming requests use `anthropic.beta.messages.create({ ..., stream: true }).withResponse()`.

`src/services/api/client.ts` creates the Anthropic SDK client and layers in auth/provider behavior. Karya must not copy that auth complexity into the core agent loop.

`lib/model` defines provider-neutral contracts:

```go
type Provider interface {
    Stream(ctx context.Context, req Request) (<-chan StreamEvent, error)
    Complete(ctx context.Context, req Request) (Response, error)
}

type ModelSpec struct {
    ID            string
    DisplayName   string
    ContextWindow int
    SupportsTools bool
    SupportsJSON  bool
}
```

Phase 1 provider stack:

- `lib/model`: provider-neutral request/response/tool/event types.
- `lib/providers/anthropic`: converts `model.Request` into Anthropic Messages-shaped JSON and parses Anthropic streaming events.
- `lib/providers/gateway`: owns HTTP transport, base URL, API key, and auth header injection.

Later providers:

- native OpenAI Chat Completions/Responses payload adapter, if needed
- Bedrock
- Vertex

No provider package should import CLI or UI packages.

### 9.1 Provider Adapter Contract

Karya should have two explicit layers:

1. **Semantic model interface**: what the agent loop needs, independent of vendor payloads.
2. **Wire adapter**: how to send that request to a URL with headers.

Phase 1 semantic requests are Anthropic-capable because tool use, content blocks, system prompt, thinking, and streaming events map directly to the reference runtime. The wire adapter is generic enough for Anthropic direct API or an OpenAI-style gateway that accepts Anthropic-shaped requests.

```go
type EndpointConfig struct {
    BaseURL    string
    APIKey     string
    AuthHeader string // default "x-api-key"
    AuthScheme string // "" for raw key, "Bearer" for Authorization
    Timeout    time.Duration
}

type WireClient interface {
    Do(ctx context.Context, req WireRequest) (*http.Response, error)
}
```

Header behavior:

- If `AuthHeader=x-api-key` and `AuthScheme=""`, send `x-api-key: <key>`.
- If `AuthHeader=Authorization` and `AuthScheme=Bearer`, send `Authorization: Bearer <key>`.
- Do not accept arbitrary custom header maps in v1.
- Do not read provider credentials from keychain or helper commands in v1.

Default endpoint values:

- `BaseURL`: `https://api.anthropic.com`
- `AuthHeader`: `x-api-key`
- `AuthScheme`: empty
- API path: `/v1/messages`

The Anthropic adapter should add required Anthropic headers internally:

- `anthropic-version: 2023-06-01`
- optional beta headers only when a feature explicitly needs them

### 9.2 Required LLM Env Vars

Required for real provider calls:

- `KARYA_LLM_BASE_URL`
- `KARYA_LLM_API_KEY`

Optional:

- `KARYA_LLM_AUTH_HEADER`
- `KARYA_LLM_AUTH_SCHEME`
- `KARYA_MODEL`
- `KARYA_EFFORT`
- `KARYA_LLM_TIMEOUT_MS`

Accepted defaults:

```text
KARYA_LLM_BASE_URL=https://api.anthropic.com
KARYA_LLM_AUTH_HEADER=x-api-key
KARYA_LLM_AUTH_SCHEME=
KARYA_MODEL=<built-in default>
```

Tests must use fake providers and must not require these env vars.

### 9.3 Reference Calls Not Required In Karya V1

Do not port these reference call paths in v1:

- OAuth refresh and Claude.ai subscriber auth.
- macOS keychain lookup.
- `apiKeyHelper` execution.
- `ANTHROPIC_AUTH_TOKEN`.
- Bedrock SDK construction.
- Vertex SDK construction.
- Foundry SDK construction.
- Anthropic Files API.
- remote session ingress APIs.
- custom multiline header env parsing.
- provider-specific region env vars.
- prompt/VCR dump hooks.

These can be added later behind separate adapters if product need justifies them.

## 10. Tool System

Packages:

- `lib/tools`
- `lib/toolexec`

Reference:

- `src/Tool.ts`
- `src/tools.ts`
- `src/services/tools/toolOrchestration.ts`
- `src/services/tools/toolExecution.ts`
- `src/services/tools/StreamingToolExecutor.ts`

Tool interface:

```go
type Tool interface {
    Name() string
    Description(ctx PromptContext) (string, error)
    InputSchema() json.RawMessage
    Metadata() Metadata
    Validate(input json.RawMessage) error
    Call(ctx context.Context, input json.RawMessage, tc Context) (Result, error)
}
```

Metadata:

- read-only
- mutating
- destructive
- supports progress
- requires permission
- allowed in bare mode

Execution rules:

- read-only tools may run concurrently when the model emits a batch
- mutating/destructive tools run serially
- permission checks happen before execution
- sibling tool calls are cancelled on fatal mutating errors
- output truncation/persistence is centralized

Initial built-in tools:

- `file_read`
- `file_write`
- `file_edit`
- `glob`
- `grep`
- `bash`
- `todo_write`
- `ask_user`
- `skill`
- `agent`
- `mcp_call`
- `mcp_list_resources`
- `mcp_read_resource`

## 11. Permissions

Package: `lib/permissions`

Reference: `ToolPermissionContext` in `src/Tool.ts`.

Permission policy includes:

- mode
- additional working directories
- always allow rules
- always deny rules
- always ask rules
- bypass availability
- prompt avoidance for background agents

Shell command safety:

- detect obvious destructive operations
- detect writes outside allowed roots
- require approval for shell by default
- support read-only shell validation later

File safety:

- normalize paths
- reject writes outside allowed roots
- never special-case access to `vault/` or `.env`; repo-level AGENTS rules still apply

## 12. MCP

Package: `lib/mcp`

References:

- `src/entrypoints/mcp.ts`
- `src/services/mcp/types.ts`
- `src/services/mcp/config.ts`
- `src/services/mcp/client.ts`

### 12.1 Config

Support config schema:

```json
{
  "mcpServers": {
    "name": {
      "type": "stdio",
      "command": "server-command",
      "args": [],
      "env": {}
    }
  }
}
```

Phase 1 transport support:

- stdio

Phase 2 transport support:

- streamable HTTP
- SSE if needed
- WebSocket if needed

### 12.2 Client

Responsibilities:

- connect to configured servers
- list tools/resources/prompts
- normalize names as `mcp__server__tool`
- adapt MCP tool metadata into `lib/tools.Metadata`
- call tools with timeout and cancellation
- handle failed/needs-auth/pending/disabled states

### 12.3 Server

`karya mcp serve` exposes local tools through MCP stdio.

Required methods:

- `tools/list`
- `tools/call`

Later:

- `resources/list`
- `resources/read`
- prompts/skills exposure

## 13. Skills

Package: `lib/skills`

References:

- `src/skills/loadSkillsDir.ts`
- `src/skills/bundledSkills.ts`
- `src/tools/SkillTool/SkillTool.ts`

Skill source roots:

- global cross-agent: `~/.agents/skills`
- global Claude-compatible: `~/.claude/skills`
- project cross-agent: `<repo>/.agents/skills`
- project Claude-compatible: `<repo>/.claude/skills`
- bundled: embedded Go filesystem
- MCP: MCP-provided prompts/skills

Frontmatter fields:

- `name`
- `description`
- `when_to_use`
- `allowed-tools`
- `argument-hint`
- `arguments`
- `model`
- `effort`
- `disable-model-invocation`
- `user-invocable`
- `context`
- `agent`

Rules:

- frontmatter parse errors surface as warnings, not startup failure
- duplicate skills dedupe by canonical path/name
- project-local skills override global skills with the same name
- `.agents/skills` and `.claude/skills` are both first-class, not migration paths
- MCP-provided skills cannot execute local shell frontmatter
- skill invocation may run inline or in forked agent context depending on frontmatter

## 14. Instruction Discovery

Package: `lib/instructions`

Karya must read both `CLAUDE.md` and `AGENTS.md` instruction files. The reference project is Claude-oriented, but Karya should be cross-agent by default.

Instruction roots:

- global Claude instructions: `~/.claude/CLAUDE.md`
- global agent instructions: `~/.agents/AGENTS.md` when present
- project and nested Claude instructions: `CLAUDE.md`
- project and nested agent instructions: `AGENTS.md`
- MCP-provided instructions, prompts, and skills

Discovery algorithm:

1. Determine project root. Prefer `git rev-parse --show-toplevel`; fall back to current working directory.
2. Load global files if present.
3. Walk from project root to current working directory.
4. At each directory, read `AGENTS.md` and `CLAUDE.md` if present.
5. Attach MCP-provided instructions after local files.
6. Apply explicit CLI system prompt flags last.

Rules:

- Read both files when both exist in one directory.
- Do not treat `CLAUDE.md` as a replacement for `AGENTS.md`.
- Do not treat `AGENTS.md` as a replacement for `CLAUDE.md`.
- Dedupe by canonical path.
- More local files win when operational rules conflict.
- Keep debug output that lists loaded instruction files without dumping their full contents.

## 15. Memory

Package: `lib/memory`

References:

- `src/memdir/memdir.ts`
- `src/memdir/findRelevantMemories.ts`
- `src/services/SessionMemory/*`

Initial memory planes:

- durable project memory under config project directory
- explicit memory files selected into prompt context
- session summaries later

MVP:

- locate memory directory
- read `MEMORY.md`
- include memory in system prompt when enabled
- command to show memory path

Later:

- relevance search
- memory extraction
- memory compaction

## 16. Persistence

Package: `lib/persistence`

Reference: `src/utils/sessionStorage.ts`.

Store:

- append-only JSONL transcripts
- session metadata
- sidechain transcripts for subagents
- artifact files for large outputs

Core types:

```go
type Store interface {
    Append(ctx context.Context, sessionID string, event events.Event) error
    Read(ctx context.Context, sessionID string) ([]events.Event, error)
    List(ctx context.Context, project string) ([]SessionInfo, error)
}
```

Safety:

- create parent dirs with `0700`
- session files with `0600`
- flush on append where practical
- never write secrets into logs intentionally

## 17. Compact And Context Management

Package: `lib/compact`

MVP:

- detect estimated context overflow
- produce clear error asking user to compact

Phase 2:

- model-driven summary compaction
- compact boundary events in transcript
- resume from compacted transcript

## 18. UI

Package: `lib/ui`

MVP:

- headless text output
- stream JSON output
- minimal interactive readline loop

Later:

- Bubble Tea TUI for richer interactive sessions
- approval dialogs
- progress panes
- diff views

The first implementation should keep UI thin so core runtime remains testable without terminal rendering.

## 19. Observability

Package: `lib/observability`

MVP:

- structured logger
- session ID and turn ID in logs
- debug mode
- tool start/end/error log helpers

Later:

- OpenTelemetry tracing
- metrics for tool latency, provider latency, token usage, cost

## 20. Testing Strategy

Use Go tests through Taskfile.

Required early tests:

- config env truthiness
- config precedence
- command flag validation
- transcript append/read/list
- tool registry lookup/dedupe
- permission allow/deny/ask evaluation
- MCP name normalization
- skill frontmatter parsing
- instruction discovery for both `AGENTS.md` and `CLAUDE.md`
- JSON stream event encoding

Testing rules:

- use `t.TempDir`
- use `t.Setenv`
- avoid real network by default
- use fake model providers
- use fake MCP servers for protocol tests
- golden files are acceptable for stream JSON fixtures
- fixture recording must be opt-in with `VCR_RECORD=1`

## 21. Dependencies

Likely dependencies:

- `github.com/spf13/cobra` for CLI
- `github.com/modelcontextprotocol/go-sdk` or a small local MCP implementation if SDK maturity is insufficient
- `gopkg.in/yaml.v3` for frontmatter/settings where needed
- `github.com/google/uuid` or `crypto/rand` backed local UUID helper
- `github.com/bmatcuk/doublestar/v4` or `github.com/gobwas/glob` for globbing if stdlib is insufficient

Dependency rules:

- prefer stdlib first
- avoid framework lock-in in core packages
- wrap third-party SDKs behind local interfaces
- do not let provider SDK types leak through `lib/model`

## 22. Migration From Reference

Do not port in file order. Port in runtime order:

1. CLI skeleton and Taskfile
2. config
3. event model
4. persistence
5. tool registry
6. read-only tools
7. provider interface and fake provider
8. headless session engine
9. Anthropic provider
10. permissions and mutating tools
11. resume
12. MCP client/server
13. skills
14. instruction discovery
15. memory
16. subagents
17. interactive UI

Reference UI files under `src/components`, `src/ink`, and `src/screens` should inform behavior only after the runtime is stable.

## 23. Acceptance Gates By Phase

### Phase 0

- `task check` passes.
- `karya version` works.
- `karya --help` works.
- Docs exist and match repo layout.

### Phase 1

- `karya --print "hello"` can run against a fake provider in tests.
- transcript JSONL is written and read.
- stream JSON output emits stable event types.

### Phase 2

- file read/glob/grep/bash/edit tools work with permission tests.
- large output handling is tested.
- resume/continue works.

### Phase 3

- stdio MCP test server can be connected.
- MCP tools are exposed as internal tools.
- `karya mcp serve` exposes local tools.

### Phase 4

- project skill loads from `.agents/skills/<name>/SKILL.md` and `.claude/skills/<name>/SKILL.md`.
- both `AGENTS.md` and `CLAUDE.md` instruction files are loaded when present.
- model can invoke a skill.
- MCP skills do not execute local shell instructions.

### Phase 5

- interactive REPL supports messages, slash commands, approvals, and exit.

## 24. Risks

- Full reference parity is too broad for one pass. Mitigation: phase by runtime contract.
- MCP Go SDK maturity may lag TypeScript SDK. Mitigation: isolate in `lib/mcp`.
- Interactive TUI can consume the project. Mitigation: headless first, thin UI boundary.
- Permission bugs are high impact. Mitigation: tests for path normalization and destructive shell detection.
- Transcript compatibility can drift. Mitigation: version event schema from day one.

## 25. Immediate Next Implementation Tasks

1. Add `go.mod`.
2. Add `cmd/karya/main.go`.
3. Add `lib/cli` with root command, `version`, and `doctor`.
4. Add `lib/config` env parser and tests.
5. Add `lib/events` envelope and stream JSON encoder tests.
6. Add `lib/persistence` JSONL store and tests.
7. Add `lib/instructions` loader for `AGENTS.md` and `CLAUDE.md`.
8. Add `task check` as the required verification gate.
