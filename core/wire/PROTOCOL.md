# Karya wire protocol, v1

Canonical code: `core/wire` (stdlib only). Server, `karya-p` and the terminal all use it.

## Transport

- TCP on `127.0.0.1`, one free port per working directory. Loopback limits who can reach the port over the network. It does not authenticate local users. The token in the port file does that (see Discovery).
- NDJSON: one UTF-8 JSON object per line, ended by `\n`. A trailing `\r` is accepted. Blank lines are skipped.
- `encoding/json` escapes `\n` inside strings, so the only raw newline in a frame is the one that ends it. HTML escaping is off.
- **Max frame: 8 MiB** (`wire.MaxFrame`), not counting the newline. A 1 MiB payload made entirely of control bytes escapes to about 6 MiB, so this covers the worst case plus the envelope.
- One TCP read can hold part of a frame or several frames, and one write can be short. The decoder buffers across reads, and the encoder keeps writing until the whole frame is sent (tested with 1-byte reads and 3-byte writes).

## Envelope

Every frame:

| field | type | meaning |
|---|---|---|
| `v` | int | protocol version, `1`. Any other value is a recoverable `version` decode error; the server closes that connection. |
| `kind` | string | see below. Required. |
| `session` | string | session id, assigned by the server. |
| `turn` | int | turn number within the session, assigned by the server. |
| `seq` | uint | **Server events:** strictly increasing per session, across reconnects and server restarts (a new server process starts from the clock in microseconds, not from 1), so a client can drop replays (`wire.SeqTracker`). **Client frames:** increasing per connection, from a random start below 2^51: `reply_to` goes to every watcher, and clients that all counted from 1 could not tell their submits apart. `0` means unset. |
| `token` | string | client frames only: the attach token from the port file. Secret, never logged. |

Each kind uses some of the remaining fields. Empty fields are left out.

### Server to client

| kind | fields | notes |
|---|---|---|
| `text` | `text` | Streamed delta. Append it, do not replace. |
| `tool_call` | `id`, `tool`, `args` (raw JSON), `parent?` | `id` is stable for the whole call. `parent` is set on a sub-agent's calls: the id of the `task` call it runs under (results carry it too). |
| `tool_result` | `id`, `tool`, `output`, `is_error`, `patch?` | `patch` is a unified diff, sent only for `edit` and `apply_patch`. |
| `ask` | `id`, `question`, `options?` | `id` is stable. While it is pending, the turn waits. |
| `todo` | `todos[] {text,status}` | The full list every time. `status` is `pending`, `in_progress` or `done`. |
| `usage` | `usage {input_tokens,output_tokens,cache_read,cache_write,context_tokens,context_window,model,parts}` | Only what the provider reported. Missing numbers are omitted, never estimated. `input_tokens`/`output_tokens`/`cache_*` sum every model call of the turn (OpenAI-style input includes cached tokens; Anthropic-style excludes them). `context_tokens` is the newest call's prompt size alone, already style-normalized: use it, not `input_tokens`, for "how full is the context". `context_window` is the model's window only when Karya knows it (provider config `context`, else `KARYA_CONTEXT_WINDOW`, else the cached model list, which is shown only and does not move compaction); omitted when unknown, never a default. `parts` (`[{name,tokens}]`) is the one estimate here, labelled as such: Karya's split of `context_tokens` by cause (system prompt, each rules file, tools as sent, the `tool_search` index, each MCP server, skills list, then `messages + estimate gap` for the rest), characters / 4, so a context larger than expected says where it comes from. |
| `compacted` | `summary?`, `tokens_before`, `tokens_after` | |
| `queued` | `turn`, `reply_to`, `position`, `text` (the prompt) | A submit accepted while a turn runs. It gets its turn number now and runs after the active turn and anything queued before it, as its own turn with its own events and `done`. Sent to every watcher; `reply_to` marks the submitter's. It is not the live turn: clients keep answering asks for the running one. `position: 0` and no `reply_to` = a turn the server started itself (a watch fired, or a message arrived from another agent); it runs now. |
| `state` | `state` (`working`, `input_needed`, `idle`), `turn` | What the session is doing, sent on every change. `working`: a turn is running. `input_needed`: the turn is waiting for an `answer` (it follows the `ask`); `working` again once every open ask is answered. `idle`: no turn is running and none is queued; it is the last frame before that turn's `done`, so a client that stops at `done` has seen it. |
| `thread_created`, `thread_status`, `thread_archived` | `thread_id`, `status` (`running`, `waiting_approval`, `input_needed`, `idle`, `archived`, …), `text?` (the thread's name) | A child thread was started, changed status or was archived. `input_needed`: it asked the main agent a question and waits; the question is in the `thread_op` `list` answer (`question`). `thread_status` is sent when a turn starts and ends, whoever started it, and can repeat a status; the newest one is the current state. |
| `attached` | `session`, `turn` (active turn, or 0), `state` (as in `state`), `since` (latest event seq), `reply_to`, `truncated?`, `past?` | Answers `attach`, to that client only. Followed at once by the buffered events with `seq` greater than the attach's `since`, then live events. `truncated` means some of those events were already evicted from the buffer (it keeps the newest 2048 frames / 16 MiB per session, in memory only). `past` (`[{role,text}]`, `role` one of `user`, `assistant`, `tool`, `note`) answers `history: true`: the end of the saved conversation from before the buffered events, for display only (a saved tool call is one line of text). It is capped (about the last 10 prompts). |
| `result` | `query`, `reply_to`, `output`, `is_error?` | Answers a `query`, to that client only. No `seq`: it is not a session event and is never buffered or replayed. `output` is plain text, already rendered. |
| `done` | `status` (`ok`, `error`, `cancelled`, `rejected`), `error?`, `reply_to?` | Ends the turn. Sent after the finished turn has been saved. `status:rejected` answers a refused submit: it carries `reply_to` (that submit's client `seq`), its own fresh `turn` when a session is known, and goes to the submitter only. It never ends any other turn. |

Rejection reasons in `done{status:rejected}.error`: `busy`, `empty prompt`, or the session-resolution failure (e.g. `unknown session "x"`, `no session to continue`).

### Client to server

| kind | fields | notes |
|---|---|---|
| `submit` | `prompt`, `mode?` (`default` or `bypass`; empty = default), and either `continue: true` (newest transcript) or `session: <id>` (resume) or neither (new session) | The server replies with events that carry the session id and turn. One active turn per session. A submit while a turn runs is queued (`queued`, up to 8 per session); past that it gets `done{status:rejected, error:"busy", reply_to, turn:<fresh>}`. The active turn keeps running. `cancel` without a turn stops the active turn and drops the queue (each dropped turn gets `done{cancelled}`); `cancel` with a turn stops only that one. A client ends only the turn it started: it matches `done` on `reply_to` (its own submit seq) or on its turn, and ignores a rejected `done` whose `reply_to` is not its submit. |
| `answer` | `session`, `turn`, `id` (the ask id), `answer` | Must match the session, the turn and an ask that is still pending. Otherwise the server logs it and drops it, sending nothing, and the live turn continues; this happens for example after a reconnect or when the ask was already answered or cancelled. For a permission ask (its `options` are `yes`, `always`, `no`), only `yes`/`y` and `always`/`a` allow the call. Any other answer refuses it, and text that is not a plain `no` is passed to the model as what the user said. For any other ask, `answer` is the answer. |
| `attach` | `session` or `continue: true`, `since?`, `history?` | Watch a session without starting a turn. Used on resume and after a reconnect, with `since` = the last seq the client saw. `history: true` (a resume, not a reconnect) also asks for the saved conversation in `attached.past`. Without a session or `continue` it is refused with `done{rejected}`. |
| `query` | `query`, `session?`, `text?` (argument) | Reads server state; never starts, queues or touches a turn. Queries are answered as each finishes, so not always in order, except `plan`: plan queries take effect in the order sent, and before a `submit` sent after them. Names: `state` (the session's state as one word), `tools` (tiers + MCP status), `watches`, `agents`, `sessions` (newest 20), `context` (last usage vs window, compaction point, tier counts), `model`, `output-style` (list; with an argument, switch the session's style; first output line is `output style: <name>`), `compact` (summarizes the session's older messages now, with the automatic compaction's summary call; `text` is extra instructions on what to keep; answers one line, `compacted: N messages → M, about X tokens → Y`; refused while a turn runs or when there is nothing to compact), `rename` (records a session name: the model is told on the next turn), `export` (writes the session as Markdown to the path in `text`, relative to the folder, default `karya-session-<short id>.md`; answers `exported N messages to <path>`), `commands` (user commands, see below), `doctor` (JSON `{version?, pid, exe?, disk: {status, app?, detail?}}`: the server's own build and its macOS Full Disk Access, `granted`, `denied`, `unknown` or `not_applicable`, with the app macOS decides by; answered before the engine is ready; for `karya doctor`). `thread_op` is the one name that acts: `text` is JSON `{op, args, mode?, from?, typed?, any_session?}` with `op` one of `spawn`, `send`, `list`, `read`, `interrupt`, `archive`, and `output` is JSON `{ok, output?, error?, thread?, threads?, entries?, delivery?}`. `send` (`args: {thread, prompt, background?}`) reaches a thread or a running task sub-agent whatever it is doing, and `delivery` says how: `delivered` (idle: it started a turn), `queued` (working: read before its next model call, or by its next turn) or `answered` (it was the answer to the agent's question). `from` is `user` (typed by the user in a UI) or `cli`; anything else is labelled as a program outside the session. It is a label and approves nothing. `typed: true` says a person wrote the prompt, so images it names are attached when it starts a turn; `output` says when they are not. `any_session: true` looks an id that the frame's session does not have up in the folder's other sessions; `thread.session` in the answer says which one has it. `list` includes running background tasks (`bg-N`). An unknown name gets `result{is_error}`. Used by the terminal's slash commands. |
| `cancel` | `session?`, `turn?` | Idempotent. It **never approves** a pending ask: the ask is resolved as cancelled. With no session (sent before any event arrived), it targets this connection's pending submit. |

Closing a connection **detaches**. It never cancels the turn or the session.

## User commands (slash commands)

Prompt files in `~/.karya/commands/**.md` and `<folder>/.karya/commands/**.md` (docs/specs/slash-commands.md). The **server** owns them, so every client (terminal, `karya-p`, `karya acp`) runs them the same way and no client reads command files:

- **List:** `query{query:"commands"}` answers `result.output` = JSON `{"commands":[{name, type:"prompt", scope:"user"|"project", description, argument_hint?, argument_names?, when_to_use?, allowed_tools?, model?, model_invocable, user_invocable, path}], "problems":[{path, reason}]}`. Bodies are never sent. Files are re-read on every query, so there is nothing to reload. On a name in both scopes the user's command wins and the project one is listed under `problems`.
- **Run:** `submit{prompt:"/name args"}`. When the first word names a command, the server expands it (`$ARGUMENTS`, `$ARGUMENTS[n]`, `$1`…, `$<argument-name>`, `\$` = `$`; arguments are appended on a new line when the body uses none) and runs that as the turn's prompt. The `queued` frame carries the line as typed, not the expansion. A `/word` that names no command (or is not a name, like `/etc/hosts`) is sent unchanged. **`//name …` is the escape** (when `name` is a valid command name): the model gets `/name …`, never expanded. Any other line starting with `//` (a code comment, `//host/path`) is sent unchanged. Clients send `//` lines as typed.
- **Refusals** (`done{status:rejected, error}`): the expansion is over 4 000 000 characters, or the command is `user-invocable: false`.
- **Per turn:** `allowed-tools` narrows that turn only, in both modes: any other tool gets an error result before the permission ask (it never grants: an allowed tool still asks in default mode). It holds for queued turns and sub-agents. `model: <provider/model>` runs that turn on a registry model and the next turn goes back to the session's; an unknown model, no provider config, or narrowing on an ACP/exec agent ends the turn with `done{status:error}`. `Inject`ed turns (watches, messages from other agents) are never expanded.

## Permissions

Two modes only, chosen per submit. **default**: before any tool the engine does not mark read-only (bash, write, edit, apply_patch, and any tool without hints, e.g. most MCP tools), the server sends an `ask` with `options: ["yes","always","no"]` and the `ask` id `perm-<call id>`. `yes` allows this call, `always` allows that tool for the rest of the session (in this server's memory), `no` (or cancel) denies it: the model gets an error tool result, the turn goes on. **bypass**: nothing asks. `karya-p` declines every ask, so in default mode it can only use read-only tools; pass `--bypass` to let it run others.

## Decoder behaviour (`wire.Decoder`)

| condition | result | stream after |
|---|---|---|
| clean EOF between frames | `io.EOF` | ended |
| EOF in the middle of a frame | `io.ErrUnexpectedEOF` | ended |
| line > max | `*FrameError{Code: too_large}` (wraps `ErrFrameTooLarge`) | **aligned.** The rest of the line is discarded without buffering it. |
| invalid JSON / missing kind | `*FrameError{Code: malformed}` | aligned |
| `v != 1` | `*FrameError{Code: version}` (the frame is still returned) | aligned |
| transport error | that error | stop |

`wire.Recoverable(err)` is true for the three `FrameError` cases. The server logs one (never the token) and closes that connection without sending a frame; other connections and running turns are unaffected. A bad or missing token, or a server-only kind sent by a client, is handled the same way. The decoder is fuzzed: it always ends, it never panics, and anything it accepts survives a re-encode.

## Writer rules

- One writer per connection. `wire.Writer` owns a goroutine and a bounded queue. `Send` never blocks: if the peer stops reading, `Send` returns `ErrQueueFull`, so the engine (and cancel especially) never waits on a slow client. What to do with that client (drop it or detach it) is the server's choice. Frames go out in the order they were sent.
- `wire.Encoder` writes synchronously, under a mutex so frames never interleave. Clients use it.

## Discovery (`core/portfile`, `core/client`)

- Path: `<RuntimeDir>/servers/<key>.json`.
  - `RuntimeDir` is `$KARYA_RUNTIME_DIR`, or else `os.UserCacheDir()/karya`. That is `~/Library/Caches/karya` on macOS, `~/.cache/karya` on Linux and `%LocalAppData%\karya` on Windows.
  - `key` is the first 16 hex characters of `sha256(canonical dir)`. The canonical dir is the absolute path with symlinks resolved, cleaned, with forward slashes, and lower-cased on macOS and Windows.
- Content: `{"v":1,"pid":N,"addr":"127.0.0.1:PORT","dir":"<canonical>","token":"<32 hex>","started":"RFC3339"}`.
- Permissions: the directory is `0700` and the file is `0600`, written to a temp file and then renamed. On Unix, readers refuse a file that has any group or other bit set, or whose owner is not the current uid, and also refuse an `addr` that is not on 127.0.0.1. On Windows the per-user profile ACL is relied on.
- Stale file: if connecting is refused, the client deletes the file, but only if it still names the same pid. Then it reports no server, or spawns one. An insecure file is never deleted automatically.
- Spawn: `client.ExecSpawn` runs `karyad --dir <dir>` detached (setsid on Unix, DETACHED_PROCESS on Windows). The binary is `$KARYAD` if set, else `karyad` next to the client executable, else `karyad` on PATH. The client then polls the port file for up to 5 s.
- Server side: `portfile.Write(Info{...})` at startup, after listening. On shutdown, `portfile.Remove(dir, os.Getpid())`.

## karya-p

`karya-p [--continue|-c | --resume|-r <id>] [--dir <path>] [--no-spawn] [--bypass] [--output-format text|json|stream-json] "prompt"`

- `--output-format stream-json`: stdout gets every frame of this turn, one JSON object per line, in the shapes above (never the token), ending with `done`. `json`: one object when the turn ends: `{session, turn, status, error?, text, tool_calls[{id,tool,args,is_error,output}], usage?}` (tool output cut at 4000 bytes). stderr is the same in every format.

- stdout gets the text deltas only. stderr gets `-> tool args`, `<- tool ok|error: …`, notices, and `session <id>` at the end.
- Exit codes: 0 when done is `ok`, 1 for error, rejection, lost connection or no server, 2 for bad usage, 130 for cancelled.
- Ctrl-C sends `cancel` and waits up to 3 s for `done`. A second Ctrl-C exits at once (detach).
- Asks are answered `no`, because `-p` never approves anything.

## Deviation from the plan of record: rejections (owner ruling pending)

The plan lists the wire kinds "and nothing else". The protocol keeps to that list for turns; the one addition is `query`/`result` (2026-11-01) for the terminal's slash commands, which read state and never affect a turn.

**Current behaviour (the plan-compatible fallback):**

- `busy` (a submit while a turn is active): `done{status:rejected, error:"busy", reply_to:<submit seq>}` with its own fresh turn number, sent to the submitter only. The active turn keeps running and ends with its own `done`. Clients (karya-p, the terminal link) end only their own turn: a rejected `done` whose `reply_to` is not their submit is ignored, and their own rejected turn number is never adopted.
- other refused submits (empty prompt, unknown or missing session): the same `done{status:rejected, error, reply_to}`, with no turn.
- `unauthorized` (bad or missing token), `malformed` / `too_large` / `version` frames, and a server-only kind from a client: the server logs a diagnostic (never the token) and closes that connection. No frame is sent. Other connections and the live turn are unaffected.
- `stale_ask` (an answer whose session, turn or ask id matches no pending ask): logged server-side and dropped. Nothing is sent; the live turn continues.

`reply_to` is a field on the existing `done` kind, not a new kind.

**Rejected alternative, pending the owner's ruling:** a non-terminal server→client `error {code, error, reply_to}` kind. It reported every rejection explicitly instead of closing or dropping, at the cost of adding a kind the plan does not list. It was removed; it comes back only if the owner rules for it.
