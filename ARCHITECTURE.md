# omnimo — architecture (internal, no secrets)

## Shape

```
cmd/omnimo/main.go        — serve | ask | models | health subcommands
internal/
  config/                  — nimo.yml + omnimo.yml + .env loader, typed accessors
  ai/                      — Tier/Mode types + Provider interface (no deps on providers)
  ai/providers/ollama/      — local models: chat/stream, list/pull/delete, RAM-aware ensure
  ai/providers/deepseek/    — OpenAI-compatible online provider
  brain/                    — orchestrates mode/tier/fallback; the only package importing
                               both ai and its concrete providers
  platform/                 — Adapter interface, Keyboard/Button/Update/Callback types
  platform/adapters/telegram/ — full implementation
  platform/adapters/discord/  — stub (compiles, returns ErrNotImplemented)
  platform/adapters/line/     — stub
  events/                    — events YAML CRUD (shared file, cross-process flock,
                               canonical schema — see "Shared events file" below),
                               pending confirmations
  filelock/                   — tiny reusable flock(2) wrapper; internal/events uses it, and
                               it's meant to be copied as-is into Kronos/Natlas v2
  outbox/                      — Kronos/omnimo-cli → Omnimo message folder (see "Outbox
                               contract" below); the only thing that calls Telegram with
                               unprompted messages
  download/                  — job queue, concurrency, pause/resume/cancel/retry/history,
                               native resumable HTTP downloader, persistence
  persona/                   — persona load, mood/streak, nickname, long-term facts
  stats/                      — host health report
  bot/                         — ties config+brain+events+persona+download+outbox to one
                               platform.Adapter; one file per command (see "bot package
                               layout" below)
```

Dependency direction: `bot` depends on everything; `brain` depends on `ai`
+ the provider packages; `outbox` depends on `brain`, `persona`, `ai`,
`config`, `platform` (for the briefing-commentary call and to send); nothing
in `ai`, `events`, `persona`, `download`, `filelock`, or `platform` depends
on `bot` or on each other except where noted (`download` imports `platform`
for the `Keyboard` type and a `Notifier` interface it defines itself;
`events` imports `filelock`). No import cycles.

## `bot` package layout

Each command's full handler chain lives in its own file; `bot.go` holds
only the `Bot` type, wiring, auth helpers, the top-level callback
dispatcher, and panic recovery (shared across every handler, applied once
in `Bot.Start`, not per-handler):

```
bot.go        — Bot struct, New(), Start(), isAllowed(), deny(), handleCallback, panic recovery wrappers
start.go      — /start, /help
nimo.go       — /nimo, /nimo --offline, /nimo -e dispatch, per-user cooldown, fact extraction
note.go       — /note, /n (append mode and --new/-n timestamped-file mode)
event.go      — /event, /e, parseEditIntent (shared with /nimo -e), pending confirm/cancel
done.go       — /done
download.go   — /download, /d, its callback handler, batch/--audio/--history parsing
stats.go      — /stats
plaintext.go  — plain-text routing, unknown-command fallback
helpers.go    — stateless text/JSON helpers shared by several commands
router.go     — /nimo context-file routing (keyword matching → file contents)
```

`parseEditIntent` lives in `event.go` rather than `nimo.go` even though
`/nimo -e` is its most visible caller: it's genuinely about the events
schema (the JSON shape it parses into, the existing-IDs it matches against)
and is called identically by `/event --add`/`--edit` — a judgment call
where the task split's file list was ambiguous.

## Core interfaces

**`ai.Provider`** (`internal/ai/provider.go`):
```go
type Provider interface {
    Name() string
    Ask(ctx context.Context, prompt, system string, tier Tier) (string, error)
}
```
`ollama.Client` and `deepseek.Client` both implement it. Ollama additionally
implements `ai.StreamingProvider` (`AskStream`) for `/nimo --offline`.

**`platform.Adapter`** (`internal/platform/adapter.go`):
```go
type Adapter interface {
    Name() string
    Start(ctx context.Context, handlers CommandHandlers) error
    SendMessage(chatID, text string, kb *Keyboard) (Message, error)
    EditMessage(chatID, messageID, text string, kb *Keyboard) error
    SetReaction(chatID, messageID, emoji string) error
    AnswerCallback(callbackID, text string) error
}
```
`telegram.Adapter` is the only live implementation. `CommandHandlers` is a
struct of plain funcs that `bot.Bot.Start` registers once, each wrapped
with panic recovery; the adapter's job is pure translation (platform event
→ `Update`/`Callback` → call the matching handler).

## Interactive vs background mode (`internal/brain/brain.go`)

Every AI call carries an `ai.Mode`:

- **`ModeInteractive`** — someone's waiting (`/nimo`, `/nimo -e`, `omnimo
  ask`). Ollama gets `ai.ollama.interactive_timeout_seconds` (default 15s);
  on timeout/failure, falls back online if `ai.online.auto_fallback`.
- **`ModeBackground`** — nobody's watching (`/nimo --offline`, `omnimo ask
  --offline`). Ollama only, up to `ai.ollama.background_timeout_seconds`
  (default 900s), never falls back online.

`ai.online.enabled: true` short-circuits both — always online, regardless
of mode. This mapping (which call path uses which mode) is fixed in
`internal/bot`'s handlers, not configurable per-call beyond the explicit
`--offline` flag.

## Per-user cooldown on /nimo (`internal/bot/nimo.go`)

`/nimo` and `/nimo --offline` each enforce a per-user minimum gap
(`nimo.cooldown_seconds`, default 5s; `nimo.offline_cooldown_seconds`,
default 60s — offline calls are far more expensive, up to
`background_timeout_seconds` of Ollama time, hence the longer window). A
call inside the window gets a short "slow down" reply instead of being
processed. Tracked in memory only (`Bot.lastNimo`/`lastNimoOffline`), reset
on restart — acceptable for a soft rate limit, not a security control.

## Model management & the RAM guard (`internal/ai/providers/ollama/ensure.go`)

`EnsureModels` diffs `ai.ollama.models.{fast,deep}` against what's already
pulled (`/api/tags`). For anything missing, it estimates the model's size
from its tag name — a regex for a parameter count (`7b`, `1.5b`, ...)
combined with a quantization guess from the tag (`q4`, `q8`, `fp16`, ...).
This is a **heuristic, not an exact lookup** — Ollama doesn't expose
pre-download size over a simple REST call. A model whose size can't be
parsed from its name is pulled anyway with a log note rather than blocked.
Covered by `internal/ai/providers/ollama/ensure_test.go` (pure function,
no network).

The budget is `ai.ollama.mem_limit_gb` minus a fixed 2GB headroom for
container/runtime overhead. Since `OLLAMA_MAX_LOADED_MODELS=1`, the real
constraint is per-model size, not the sum of fast+deep. A model that
doesn't fit is skipped with `skipped-too-large`, logged, and reported as a
Telegram message to the first reachable allowed user — never silently
blocked from being pulled manually via `omnimo models pull`.

Pulling itself runs in the background at startup (`cmd/omnimo/main.go`'s
`ensureModelsInBackground`) — the bot keeps serving on whatever's already
loaded throughout; the next request after a pull finishes just picks up
the new model, no restart needed.

## Download manager (`internal/download/`)

Split across three files: `download.go` (Manager, Job, queue/workers,
pause/resume/cancel/retry/delete, history, persistence), `native.go` (the
resumable HTTP downloader, rate-limit throttle, pre-flight disk check), and
`classify.go` (pure URL classification — covered by `classify_test.go`).

- **Queue + concurrency**: `download.concurrency` worker goroutines
  (default 2) pull job IDs off a buffered channel. More jobs than that
  just show "⏳ Queued".
- **Classification** (`classify.go`): magnet/`.torrent` → `KindTorrent`
  (transmission-cli). A URL whose path clearly ends in a known
  downloadable-file extension → `KindDirect` (native downloader,
  below) — skips yt-dlp entirely. Everything else → `KindYtdlp`: yt-dlp is
  tried first (hundreds of supported sites), and if yt-dlp's own output
  says the URL is unsupported, the job is reclassified to `KindDirect` and
  retried through the native downloader.
- **Native downloader** (`native.go`, `KindDirect` jobs): plain
  `net/http`, no subprocess. Writes to `<name>.part`, resuming from that
  file's existing size via a `Range: bytes=N-` request if present; renames
  to the final name on success. Rate-limited via a sleep-based token
  bucket (`download.rate_limit_kbps`, 0 = unlimited) on the copy loop.
  Pre-flight: a HEAD request for `Content-Length`, compared against free
  disk space on the destination filesystem (`syscall.Statfs`) — refuses
  before starting if it won't fit, with no subprocess/job spawned.
- **Audio-only** (`--audio`/`-a` on `/download`): passes `-x
  --audio-format mp3` to yt-dlp. Ignored for `KindDirect`/`KindTorrent`
  jobs (nothing to extract from).
- **Batch**: `/download <url1> <url2> ...` (space- or newline-separated)
  enqueues one job per URL and replies with a short "Queued N
  download(s)." summary instead of one message per job.
- **Progress**: subprocess stdout+stderr merged, scanned on `\n` *or* `\r`
  (tools differ on which they use for progress), `%` extracted via regex,
  filename extracted via a per-tool pattern, status message edited at most
  once per `download.progress_interval_seconds`. The native downloader
  tracks bytes directly instead of scanning text. Both paths maintain a
  rolling `SpeedBps` estimate and show a "`X KB/s, ETA Ym Zs`" suffix in the
  status line once a total size is known.
- **Pause/resume/cancel**:
  - Subprocess jobs (yt-dlp, transmission-cli): `SIGSTOP`/`SIGCONT`/
    `SIGKILL` sent to the whole process group (`Setpgid: true` + negative
    pid to `syscall.Kill`) — unchanged from before, works identically
    across tools and also suspends/kills children (e.g. ffmpeg under
    yt-dlp).
  - Native downloader jobs: no OS process to signal, so each running
    native job gets its own cancellable `context.Context`
    (`Manager.natives`); Pause/Cancel cancel it, and the copy loop checks
    the context **between** chunks (never mid-chunk), so the `.part` file
    is always left at a clean, resumable byte boundary — this is also how
    graceful shutdown works (see below). Resume re-queues the job, which
    restarts the native downloader fresh against the existing `.part`
    file's size.
- **Graceful shutdown on SIGTERM**: `main.go`'s `signal.NotifyContext`
  cancellation propagates into any in-flight native download's context,
  which (as above) finishes its current chunk and marks itself `paused`
  rather than being torn down mid-write. Subprocess-based jobs (yt-dlp,
  transmission-cli, still using OS signals) keep the pre-existing
  behavior — they're left running at cancellation and come back as
  `interrupted` on the next `RecoverOnStartup`, same as before this task;
  improving that would mean either a SIGSTOP-on-shutdown convention or a
  longer shutdown grace window, both deferred as out of scope here since
  the task's own instruction was to focus this particular improvement on
  the native downloader path.
- **History** (`/download --history`): completed/failed/cancelled/
  interrupted jobs are kept (not deleted on completion) so they're
  available to `--history`; `download.history_retention_hours` (default
  72) controls how long they stick around before a periodic sweep
  (`historySweepLoop`, hourly, plus once at `RecoverOnStartup`) prunes
  them. Manual delete via the 🗑️ button is unaffected and still immediate.
- **Rate limiting** (`download.rate_limit_kbps`, 0 = unlimited): applied to
  yt-dlp (`--limit-rate`) and the native downloader (token-bucket throttle
  on its copy loop). **Not applied to transmission-cli** — it has no
  bandwidth-limit flag that's reliable across the versions this image
  might run, so torrent jobs are unthrottled regardless of this setting.
  This is an intentional, documented limitation, not an oversight.
- **Persistence**: the full job map is written to `download.jobs_file` on
  every state change, **atomically** — a temp file in the same directory,
  fsynced, then renamed over the real path (mirrors
  `internal/events.Store.write`'s pattern) — so a crash or a concurrent
  save mid-write can't corrupt it. `RecoverOnStartup` marks any job still
  `running` or `paused` from before a restart as `interrupted` (its
  subprocess/native download is gone; only `🔁 retry` can continue it —
  torrents resume from existing pieces, the native downloader resumes from
  its `.part` file's byte offset, yt-dlp restarts the file but keeps
  `.part` data where it can).
- **Safety net**: `download.timeout_seconds` (default 6h) kills a
  subprocess job outright regardless of pauses.

## Outbox contract (`internal/outbox/`)

Kronos (the Go rewrite of Taskmaster) no longer talks to Telegram itself —
**Omnimo is the only thing that sends Telegram messages**. Kronos (and any
other producer, e.g. `omnimo notify`) hands Omnimo a message by writing a
file into a shared folder; Omnimo polls it and delivers. No ports, no auth,
and messages survive Omnimo being down — they just wait in the folder.
**Kronos is coded against this section** (plus `internal/outbox.Message`),
so keep both exact.

**Folder**: `outbox.dir` (default `/notes/data/outbox`, host
`${NOTE_PATH}/data/outbox` — see `.env.example`). `outbox.dir/failed/` holds anything
that couldn't be delivered. Both are created on startup if missing.

**File naming** (the producer side, `outbox.Write` is the reference
implementation): write `<name>.json.tmp`, then rename to `<name>.json`,
where `<name>` is `<unix-nanoseconds>-<kind>.json` (e.g.
`1791230400000000000-briefing.json`). Omnimo only ever reads `*.json` —
dotfiles and `*.tmp` are ignored — and processes files **oldest first, by
file name** (the nanosecond prefix makes lexical and chronological order
the same thing).

**Message format** (version 1, JSON):

```json
{
  "version": 1,
  "kind": "notice",
  "source": "kronos",
  "title": "event_update",
  "text": "The message body",
  "created": "2026-10-06T00:05:12+05:30"
}
```

| Field | Required | Meaning |
|---|---|---|
| `version` | yes | Must be `1`. Anything else → `failed/`. |
| `kind` | yes | `notice`, `alert` or `briefing`. Unknown → `failed/`. |
| `source` | yes | Who sent it (`kronos`, `omnimo-cli`, …) — used in the alert prefix and logs. |
| `title` | no | Short label (job name for alerts). |
| `text` | yes | Plain text, non-empty. |
| `created` | yes | RFC 3339 — used for the max-age check. |

**Delivery by kind**:

- `notice` — `text` sent as-is.
- `alert` — `⚠️ <source>: <title>\n<text>` (omit `: <title>` if empty).
- `briefing` — `text` is the day's agenda:
  1. Send the agenda as-is.
  2. Delete the outbox file immediately (agenda delivered — a restart must
     never resend it, even if step 3 below fails or is slow).
  3. Generate commentary: `brain.Ask(ctx, prompt, system, ai.TierDeep,
     brain.ModeBackground)` where `system = persona.BuildSystemPrompt("")`
     and `prompt = nimo.yml's briefing.prompt + "\n\nSchedule:\n\n" + agenda`.
  4. Strip `<think>…</think>`; if the result is non-empty, send it as a
     follow-up. A failed/empty AI call is logged and otherwise ignored —
     the agenda already went out.

**Processing**: one goroutine, started from `Bot.Start` next to the
download workers, stopped by `ctx`. Messages are handled one at a time
(Ollama only runs one request at a time anyway). Polls every
`outbox.poll_seconds` (default 5s) — no fsnotify needed. Every message is
wrapped in panic recovery so one bad file can never stop the loop.

- **Success** → delete the file, log `outbox: sent <file> (<kind>,
  <source>)`.
- **Malformed** (bad JSON, missing required field, unknown kind/version) →
  move to `failed/` immediately, log the reason.
- **Send failure** (Telegram error) → leave the file in place and retry on
  the next poll, with at least a 30s backoff per file (no tight retry
  loop).
- **Too old**: `created` older than `outbox.max_age_hours` (default 24h) →
  move to `failed/`, log it.

**Recipient**: `NOTIFY_CHAT_ID` (`.env`, numeric Telegram chat id — Omnimo
needs a chat id to send unprompted; `ALLOWED_USERS` may hold usernames
instead). If unset at startup, the processor logs a warning and never
starts the polling loop — files just wait until it's set and the bot
restarts.

**`omnimo notify [--kind notice|alert] [--title T] "<text>"`**: writes one
message into the outbox with `source: "omnimo-cli"` and exits — it never
talks to Telegram itself. Reads text from stdin when no argument is given.
Replaces the old `tel.sh` push script:
`alias tel='docker exec -i omnimo /app/omnimo notify'`.

**Long messages**: `telegram.Adapter.SendMessage` splits `text` into
≤4000-character chunks (Telegram's hard limit is 4096), preferring to cut
at a newline near the boundary, and sends them in order — this applies to
every command's replies, not just the outbox.

## Shared events file (`internal/events/`)

Since the Kronos/Natlas-v2 cutover, `paths.events` (canonically
`/notes/data/event.md`, host `${NOTE_PATH}/data/event.md` — see `.env.example`) is
**shared** between Omnimo, Kronos and Natlas v2 — all three read and write
the same file under the same locking convention, so none of them can
silently clobber another's concurrent write.

**Canonical schema** (one flat YAML list, `status` drives active/closed):

| Field | Allowed values | Write default |
|---|---|---|
| `status` | `open`, `pending`, `closed` | `open` |
| `frequency` | `none`, `daily`, `weekly`, `monthly`, `quarterly`, `yearly` | `none` |
| `priority` | `high`, `medium`, `low` | `medium` |

`Store.write` normalizes on write (case-insensitive, trimmed): the legacy
`once` → `frequency: none`, `normal` → `priority: medium`. `id` is the only
field still sanitized on write (lowercased, slugged to `[a-z0-9-]`) —
`title`/`tags`/`note` are left as-is, since `yaml.Marshal` already makes
arbitrary text safe and the old `[^A-Za-z0-9 \-]` filter used to silently
rewrite *every* event on *every* save (including ones Natlas/Kronos wrote —
`Subscription due: Music` losing its colon, `Mum's birthday` becoming
`Mums birthday`). `date` is always written as the string `YYYY-MM-DD`.
`tags`/`last_done`/`note` are `omitempty` — writing `last_done: ""` used to
make Kronos warn "unparseable date".

**Unknown fields round-trip unchanged.** `Event.Extra` is a
`yaml:",inline"` map that captures any field this version of Omnimo doesn't
know about (Kronos or Natlas may add one) and re-emits it on the next
write, instead of silently dropping it.

**`Store.Load()` returns `(Data, error)`.** A missing file is fine (empty
Data, nil error — first run). An unreadable or invalid-YAML file is an
error, **not** empty data — this is deliberate: a YAML typo made in
Obsidian, or Natlas mid-edit, must never cause the next Omnimo write to
replace the whole file with just the one changed event (that was a
real data-loss bug in the old behavior, where a failed `Load()` silently
became `Data{}` and every mutating method happily wrote that empty-minus-
one-event state back out). Every mutating method (`Append`, `Close`,
`Edit`; `Delete` is `Close`'s alias) propagates that error and does **not**
write; the bot replies with it, e.g. `⚠️ event.md has a problem: yaml: line
12: ... — fix it and try again.` Read-only callers (`ListActiveText`,
persona's mood/streak) use `Store.LoadOrEmpty()`, which logs the error and
treats it as "no events", same as before this change. `write()` also
refuses, as defence in depth, to write zero events over a file that
currently has events (the same rule Taskmaster has).

**Shared lock**: every mutating method takes an exclusive `flock` on
`<events file>.lock` (`internal/filelock`, `syscall.Flock(fd, LOCK_EX)`)
around the whole read-modify-write cycle, non-blocking-retried up to 10s;
on timeout it returns `events.BusyError` (`"event.md is busy — try again
in a moment"`), distinguished from a corrupt-file error via `errors.As` so
the bot can phrase the two differently. Read-only loads don't take the
lock — every writer (Omnimo, and by convention Kronos/Natlas v2) renames
atomically, so a concurrent reader only ever sees a complete file.
`internal/filelock` is deliberately tiny and dependency-free so the same
file can be copied as-is into Kronos and Natlas v2.

## Config: two files (`internal/config/config.go`)

Config is split into `nimo.yml` (the "brain": `ai.*`, `nimo.*`,
`persona.*`, `memory.*`, `context.*`) and `omnimo.yml` (the "chassis":
`platform.*`, `paths.*`, `events.*`, `download.*`, `reactions.*`,
`message_routing`, `help_text`). `config.Load(nimoPath, omnimoPath)` reads
both YAML files and merges their top-level keys into one flat map, so
every existing dot-notation `Config.Get`/typed accessor keeps working
unchanged regardless of which file a key actually lives in (the two files
own disjoint top-level sections in practice, so overlap is a non-issue).

Path resolution (`config.ResolveConfigPaths`, called from `cmd/omnimo/main.go`):

1. `OMNIMO_CONFIG` set, `NIMO_CONFIG` unset — **back-compat**: that one
   file is loaded for both halves (the pre-split `config.yml` behavior).
2. Either/both of `NIMO_CONFIG`/`OMNIMO_CONFIG` set — used verbatim as the
   two separate paths; an unset one defaults as below.
3. Neither set — `/app/nimo.yml` and `/app/omnimo.yml`.

`docker-compose.yml` mounts both files and sets both env vars explicitly
(case 2, even though those happen to be the same as the defaults — kept
explicit for clarity). `config.yml.example` itself is now just a
deprecation pointer to `nimo.yml.example` / `omnimo.yml.example`.

## Telegram-specific gotchas

- **Reactions**: `setMessageReaction` is Bot API 7.0+; the
  `go-telegram-bot-api` library has no typed wrapper for it, so
  `telegram.Adapter.SetReaction` makes a raw HTTP POST instead. Telegram
  restricts reactions to a **fixed emoji allow-list** (not arbitrary
  Unicode) — a disallowed emoji 400s. Known-good ones currently in use:
  ❤ 👍 👎 🙈 🐳 👀 🎯 🚫 📊.
- **Reactions attach to the triggering message**, not a bot reply —
  that's why `platform.Update.MessageID` exists; `/note` and the `/nimo`
  ack both react on the user's own message via that field, never by
  sending a throwaway message first.

## Panic recovery (`internal/bot/bot.go`)

Every `platform.CommandHandlers` entry is wrapped once, in `Bot.Start`, by
`recoverUpdate`/`recoverCallback` — a single pair of wrapper functions, not
per-handler boilerplate. A panic anywhere inside a handler is caught,
logged with its stack trace (`runtime/debug.Stack()`), and answered with a
generic "something went wrong" message on the triggering chat instead of
taking the whole `omnimo` process down.

## Known build note

`gopkg.in/yaml.v3` and its test-only dependency `gopkg.in/check.v1` are
pulled via `replace` directives in `go.mod` pointing at their GitHub
mirrors (`go-yaml/yaml/v3`, `go-check/check`) — this was needed because the
environment this was built in couldn't reach `gopkg.in` directly. Harmless
anywhere else; remove the `replace` lines if you'd rather pull the
canonical module path on a network that can reach `gopkg.in`.

## Data files (paths from `omnimo.yml` → `paths.*` / `download.dir`, mounted via docker-compose)

| File | Written by |
|---|---|
| `paths.events` | `internal/events` — **shared with Kronos and Natlas v2**, see "Shared events file" |
| `paths.pending` | `internal/events` (confirm/cancel staging) |
| `paths.note_file` | `/note` handler (append mode) |
| `paths.notes_dir` | `/note --new` / `-n` (one file per note) |
| `memory.ltm_file` | `internal/persona` (long-term facts, JSONL) |
| `download.jobs_file` | `internal/download` |
| `outbox.dir` | Kronos / `omnimo notify` write here; `internal/outbox` reads+deletes/moves, see "Outbox contract" |

## Commands → handler map

| Command | Alias | Handler (file) |
|---|---|---|
| `/start`, `/help` | — | `bot.handleStart` / `handleHelp` (`start.go`) |
| `/nimo [-e\|--offline] <text>` | — | `bot.handleNimo` (`nimo.go`) → `handleNimoEdit` / `handleNimoOffline` |
| `/note <text>` / `/note --new\|-n <text>` | `/n` | `bot.handleNote` (`note.go`) |
| `/event --list/--add/--edit/--close/--done/--delete/--confirm/--cancel` | `/e` | `bot.handleEvent` (`event.go`) |
| `/done [id or title]` | — | `bot.handleDone` (`done.go`) (+ `done:<id>` callback) |
| `/download [<link(s)>] [--audio\|-a] [--history]` | `/d` | `bot.handleDownload` (`download.go`) (+ `dl:<action>:<id>` callback) |
| `/stats` | — | `bot.handleStats` (`stats.go`) |
| plain text | — | `bot.handlePlainText` (`plaintext.go`, regex routing → nimo/note) |

`omnimo notify` is a host CLI subcommand, not a Telegram command — it
writes into the outbox for the running bot to deliver (see "Outbox
contract" above), same as `omnimo ask`/`omnimo models`/`omnimo health`.

## BotFather command list

```
nimo - Ask Nimo anything
note - Quick note (also /n)
event - Manage events (also /e)
done - Close an event
download - Queue a download (also /d)
stats - Host health report
help - Show help
```
