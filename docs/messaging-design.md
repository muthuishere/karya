# Karya agent messaging + listener — design (2026-11-01)

Sources read: `core/server/{message,watch,server}.go`, `wire/PROTOCOL.md`, `portfile/`, `lib/cli/listen_command.go`, `herdr --help` (agent/pane/notification/integration), `herdr pane report-agent[-session] --help`, `herdr-expose msg`, herdr SKILL.md. herdr.dev/docs page not fetched; the CLI help covers the reporting contract.

## Where we are today
- `message_send` is **fire-and-forget**: it injects a prompt with a "reply via message_send" footer. There is no message id, no reply link, no inbox, and nothing stops ping-pong.
- Addressing is a folder path or unique folder name plus a raw session id. Sessions have no names.
- Watches live in memory (`watches` map). They are lost on restart.
- `karya listen` is a stdin line loop with no addressing. It is superseded by the server and should be retired or kept as a thin `karya inbox --follow`.
- herdr already has the model we want: names (`agent rename`), states (`idle/working/blocked/done/unknown`), `agent wait --until`, `pane wait-output`, `report-agent ... -- <resume cmd>`. herdr-expose adds `msg send/wait/reply/inbox` with request ids and `peer:` prefixes.
- Claude Code `ListAgents`/`SendMessage` gives names and context-preserving delivery, but no ask/reply ids, no persistence and no monitors. Karya should do better on all three.

## 1. Naming and addressing
One grammar, the same shape as herdr-expose: `[machine:]folder/session`.
- **machine**: omitted means local. Otherwise a herdr-expose peer name (`muthu-mbp`, `prod-db`).
- **folder**: a short alias, unique per machine. Default = basename, with `-2`, `-3` added on collision. Stored in the portfile (`alias` field) and overridable in `.karya/config` (`name = "karya-core"`).
- **session**: an auto-generated **handle** `adjective-noun` (e.g. `amber-otter`), drawn deterministically from the session id hash. It is stored in the session jsonl header and can be renamed (`/rename reviewer`). The raw id `20261101-142934-2a77355b` is always accepted. An id prefix of 6 or more characters resolves when unique.
- Shortcuts: `folder` alone means its most recently active session; `/session` alone means the same folder.
- **Shared space with herdr**: Karya reports itself to herdr (§4), so a herdr agent name equals the Karya handle. A target that resolves to no Karya folder falls through to `herdr:` (local panes) and then to herdr-expose peers. The `herdr:` prefix stays as an explicit override. Resolution order is fixed: local Karya → local herdr agent → peer. Ambiguity is an error that lists the candidates and never guesses.
- `agents_list` returns `{address, alias, handle, state, since, queue_depth, kind: karya|herdr|peer}`.

## 2. Messaging semantics
**Envelope** (persisted, and the only thing on the wire between servers):
`{id: ulid, from, to, kind: send|ask|reply, reply_to?, thread, hop, ttl_s, body, created}`.

- **send**: one-way. The caller gets `id` once the message is *accepted into the recipient's inbox file*, not when it has been processed.
- **ask**: same as send, plus the caller can `message_wait id [timeout]`. Blocking the turn is fine up to about 120 s. Beyond that the default is **async**: the reply arrives later as an injected turn in the asker's session, tagged `reply_to`.
- **reply**: `message_reply id text`. It routes to the original `from` with `reply_to=id` and the same `thread`. A received ask also carries a `reply_id` so the model doesn't have to build an address.
- **Delivery guarantee**: at-least-once into a durable inbox, effectively-once into a turn. The recipient dedupes on `id`. The inbox is `.karya/inbox/<session>.jsonl`, append-only, with states `pending → delivered(turn n) → replied|expired`. On restart the server replays pending entries into the queue. The sender keeps an outbox (`.karya/outbox.jsonl`) and retries every 5 s / 30 s / 2 m until accepted or TTL (default 1 h).
- **Recipient not running**: local delivery writes the inbox file directly (O_APPEND plus flock) and does **not** spawn a server, keeping today's `Ensure(...never spawns)` rule. The message sits until that folder's server starts. An opt-in `wake: true` is honoured only if the recipient's config allows `accept_wake`.
- **Queueing**: messages join the existing turn queue. A new `maxInbound` cap (e.g. 8 pending messages per session) applies separately from user submits, so agents cannot starve the human. User submits always jump ahead of queued inbound messages.
- **Loop / ping-pong prevention**:
  1. `hop` is incremented on every reply or forward, and the message is dropped at `hop > 4`.
  2. Per-thread budget: max 6 exchanges per thread per 10 min. Above that the thread is parked and the human is notified.
  3. Per-pair rate limit: token bucket, 10 msgs/min.
  4. Turns started by a message cannot `message_send` to the sender **except** via `message_reply`. Any further hop must be explicit.
  5. Content-hash duplicate within 60 s is dropped.
- **Permission mode of received turns**: always `default`. This is today's rule and stays non-negotiable. With no human attached, any approval request **parks** the turn as `blocked`, reports it to herdr, and notifies. It never auto-approves. A folder can whitelist trusted senders for read-only tools only (`trust = ["prod-db:desk/*"]`), and never for bypass.

## 3. Listener / monitor model
One concept, **subscription**, persisted in `.karya/subs.json` and owned by a session:
`{id, owner_session, source, filter, action, every, debounce, max_fires, expires, last_fire, last_snapshot_hash}`.

Source kinds, ordered by value:
1. `file` / `glob`: what exists today, now persisted. fsnotify where available, polling as the fallback.
2. `http`: GET, with an optional JSON path or regex filter. Fires on change of the filtered value, not raw bytes, because timestamps cause noise.
3. `agent`: another address's state transition (`idle|done|blocked|working|error`). For Karya targets this is a server-side state stream (new wire kind). For herdr targets it is `herdr agent wait --until` run in a goroutine.
4. `inbox`: implicit and always on. Every session listens to its own inbox.
5. `pane-output`: `herdr pane wait-output --regex` for non-agent processes such as test runners and dev servers.
6. `cron`: time trigger (`every 1h`) for scheduled self-prompts.

**Action**: `inject` (default, a templated prompt containing the diff/event), `notify` (`notify send --purpose owner-alert`, with no turn spent), or `message` (forward to an address).

**Rate limits**: minimum interval 10 s for file and 30 s for http. Debounce defaults to 2 s. A server-wide cap of 32 active subs. A sub that fires more than 20 times per hour auto-pauses and tells its owner. `max_fires` and `expires` let one-shot waits self-delete.

Restart: subs reload, take a fresh baseline snapshot, and **do not** fire on that first look. A missed change is reported once as "changed while server was down" when the stored hash differs.

## 4. herdr integration
- On session attach inside a herdr pane (`HERDR_ENV=1`, pane id from env), the server calls `herdr pane report-agent-session --source karya --agent <handle> <pane> -- karya --resume <session-id>`. That gives herdr restarts a working resume command.
- On every turn state change it calls `report-agent --state working|idle|blocked --seq n --message "<last tool/summary>"`, using a monotonically increasing `--seq`.
- On detach or session close it calls `release-agent`, so herdr falls back to process detection.
- `herdr agent rename` is applied to the handle so names match.
- Cross-machine: Karya never opens its own network port. Peers go through herdr-expose `msg send/wait/reply`, and the Karya envelope travels JSON-encoded in the body (a prefix line `karya-envelope:`). An inbound herdr-expose request is mapped into the inbox by a small poller (`herdr-expose msg inbox`), and replies go back via `msg reply`. This yields one auth model (peer tokens) and one audit log.

## 5. Wire / tool changes (minimal, value order)
1. **Envelope + inbox persistence + ids** (`message_send` returns id; `inbox` dir; replay on boot). Wire: new frame `KindMessage {envelope}` server→client, so TUIs render inbound messages distinctly from user prompts.
2. **`message_reply(id, text)`** and **`message_wait(id, timeout)`** tools, plus the loop guards (hop/budget/rate).
3. **Handles and aliases**: portfile `alias`, session header `handle`, `/rename`, resolver, and `agents_list` v2.
4. **Persisted subs**: rename `watch_*` to `sub_add/sub_list/sub_remove`, keeping `watch_*` as aliases. Add the `agent` source.
5. **State stream**: client frame `KindSubscribeState {session}`, server frame `KindState {session, state, since}`. herdr reporting uses the same internal event.
6. herdr report/resume/release hooks.
7. herdr-expose bridge for peers (inbound poller).
8. `karya inbox [--follow]` CLI; retire `karya listen`.

Protocol stays v1. The new kinds are additive, and the existing decoder already ignores unknown kinds (confirm in `wire.Decoder` tests).

## 6. Risks
- **Runaway agent loops burning tokens.** Mitigated by the guards in §2. Test with two mirror agents told to "always reply".
- **Prompt injection across agents.** A message body is untrusted data. Wrap it in a fenced `[message from X]` block, keep default mode, and never forward tool permissions.
- **Unattended blocked turns** pile up in queues. Parking, herdr `blocked` state and a notify cover this.
- **Concurrent inbox writes** from multiple senders while the server is down. Use flock plus append-only, and dedupe on ULID.
- **Name collisions and stale handles** after a rename. Raw ids always work, and aliases are reported in errors.
- **herdr coupling**: if herdr or herdr-expose is absent, every herdr path degrades to local-only. Never hard-fail.
- **Cross-machine trust**: a peer token grants message delivery only, never `wake` or trust, unless configured per sender.
- **Clock and ordering**: ULIDs order within one machine only. Threads should not assume global order.
