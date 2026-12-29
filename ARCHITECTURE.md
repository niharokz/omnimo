# omnimo — architecture (v1.4.6)

> Read this file first. It is the complete map of the repo: every file, every
> setting, every data file. If you change behaviour, update it here.
> No secrets, no host paths and no personal names appear in this repo or in
> this document — those live in the git-ignored `.env`.

## What Omnimo is

One Go binary (`omnimo`) with subcommands, run as a container next to Ollama:

| Subcommand | Purpose |
|---|---|
| `omnimo serve` | the Telegram bot service (default container command) |
| `omnimo ask [--offline] "<q>"` | one-shot question from the host shell |
| `omnimo notify [--kind notice\|alert] [--title T] "<text>"` | drop a message into the outbox |
| `omnimo models list\|pull\|rm\|update` | see and manage Ollama models |
| `omnimo persona show\|path\|reset` | see and manage the personality files |
| `omnimo health` | PASS/FAIL check of Ollama, Trove, outbox, events |
| `omnimo version` | prints `1.4.2` (`internal/version`) |

Responsibilities: talk to the user on Telegram (`/nimo`, `/note`, `/event`,
`/done`, `/download`, `/stats`), answer with DeepSeek (optional) or a local
Ollama model, with private things on Ollama only, own the shared `event.md`, and be the **only
process that sends Telegram messages** (Kronos, Trove and the CLI hand it
messages through the outbox folder). `/download` is a thin front-end for
the separate **Trove** downloader.

## Where things live — the three buckets

| Bucket | Where | Holds | In git? |
|---|---|---|---|
| **Secrets & machine/person settings** | `.env` (template: `.env.example`) | tokens, user name, allowed users, model overrides, host path `NOTE_PATH` | `.env` never; `.env.example` yes |
| **Behaviour** | `config/nimo.yml`, `config/omnimo.yml` | timeouts, reactions, routing, defaults, briefing prompt | yes (no secrets/paths/names inside) |
| **Personality + runtime data** | host `${NOTE_PATH}/data/` = container `/data` | `persona/nimo.md`, `persona/omnimo.md`, `event.md`, `notes.md`, `notes/`, `memory.jsonl`, `pending.json`, `outbox/` | never (outside the repo) |

### Environment variables (template with comments: `.env.example`; read only in `internal/config`)

| Variable | Required | Read by | Meaning |
|---|---|---|---|
| `NOTE_PATH` | yes | compose only | host folder containing `data/`; mounted at `/data` |
| `TZ` | no | compose | timezone (default UTC) |
| `TELEGRAM_BOT_TOKEN` | yes | `config.TelegramBotToken` | bot token |
| `TROVE_TOKEN_OMNIMO` | for /download | `config.TroveToken` | Trove Bearer token (never logged) |
| `NIMO_ONLINE_API_KEY` | if online AI used | `config.OnlineAPIKey` | DeepSeek key; empty = every answer comes from Ollama |
| `ALLOWED_USERS` | yes | `config.AllowedUsers` | numeric Telegram user ids only, comma-separated (merged with the YAML list); usernames are ignored |
| `NOTIFY_CHAT_ID` | for outbox | `config.NotifyChatID` | chat id that receives outbox messages |
| `RELAY_APPROVE_DIR` | no | compose only | host folder shared with relay for deploy approvals; its `offers` is mounted read-only, its `answers` writable, at `/approve`. Default: `relay-approve` in `DATA_PATH` |
| `OMNIMO_USER_NAME` | no (`friend`) | `config.UserName` | fills `{{user}}` in persona files |
| `OMNIMO_USER_NICKNAMES` | no | `config.PersonaNicknames` | comma list Nimo may use |
| `OLLAMA_MODEL_FAST`, `OLLAMA_MODEL_DEEP` | no | `config.ModelFast/ModelDeep` | override `ai.ollama.models.*` |
| `OLLAMA_MAX_GB` | no (6) | compose + `config.OllamaMemLimitGB` | RAM cap for the ollama container; a bigger model is neither pulled nor used. Before 1.4.1 `OLLAMA_MEM_LIMIT_GB`: not read any more, so that an old 12 does not lift the limit |
| `OLLAMA_CPUS` | no (3.0) | compose (ollama service) | CPU limit; the threads of one answer are `ai.ollama.threads` |
| `OMNIMO_DATA_DIR` | fixed `/data` | `config.DataDir` | set by compose; container-internal, not a user setting |
| `OMNIMO_APPROVE_DIR` | fixed `/approve` | `config.ApproveDir` | container-internal; not set by compose |
| `NIMO_CONFIG`, `OMNIMO_CONFIG` | fixed | `config.ResolveConfigPaths` | set by compose to `/app/config/*.yml` |

`docker-compose.yml` passes **only** these into the omnimo container through
`environment:` (no `env_file`), so the shared global `.env` on the server does
not leak other stacks' secrets into it.

### Data directory layout (`config.DataDir()`; file names are fixed)

| Path in `/data` | Written by | Notes |
|---|---|---|
| `event.md` (+ `event.md.lock`) | `internal/events` — **shared with Kronos and Natlas v2** | see "Shared events file" |
| `pending.json` | `internal/events` | a change that waits for Save or `/event --confirm`, one per user |
| `ai-usage.json` (+ `.lock`) | `internal/brain/budget.go` | what the online AI cost this month |
| `notes.md` | `bot/note.go` | `/note` appends one line each |
| `notes/` | `bot/note.go` | `/note --new` writes one file per note |
| `memory.jsonl` | `internal/persona` | long-term facts, one JSON object per line |
| `outbox/`, `outbox/failed/` | Kronos, Trove, `omnimo notify` write; `internal/outbox` reads | see "Outbox contract" |
| `persona/nimo.md` | user edits; seeded from the embedded default | AI persona (system prompt) |
| `persona/omnimo.md` | user edits; seeded from the embedded default | the bot's fixed messages |

## Personality (`internal/persona`)

Two plain markdown files in `<data>/persona/`, created from the defaults
embedded in the binary (`internal/persona/defaults/*.md`, `go:embed`) the first
time `omnimo serve` runs. Existing files are never overwritten. Both are
re-read on **every message** — edit, save, done; no restart.

- **`nimo.md` — the AI persona.** The system prompt. HTML comments and the
  first `# title` line are stripped; `{{user}}` becomes `OMNIMO_USER_NAME`.
  `Persona.BuildSystemPrompt` (for Ollama) appends fixed rules (the AI knows only what
  stands under CONTEXT and never says that it saved something), date/time, a nickname
  (`OMNIMO_USER_NICKNAMES`), mood (`strict`/`hyped`/`warm`, from overdue events
  and the closing streak), the 3 newest long-term facts and the context.
  `BuildOnlinePrompt` is the same without facts and nickname. Missing or empty file → embedded default.
- **`omnimo.md` — the bot voice.** One `## key` section per message: `start`,
  `help`, `denied`, `error`, `slowdown` (`{{seconds}}`). `persona.Voice.Text(key,
  vars)`; a missing or empty section falls back to the default for that key.

CLI: `omnimo persona path` (where the files are), `show [nimo|omnimo]` (what is
used now), `reset <name>` (restore the default; the old file is kept as
`*.bak`). In Docker: `docker exec -it omnimo /app/omnimo persona show`. On the
host, edit `${NOTE_PATH}/data/persona/*.md` directly.

## Models (`cmd/omnimo/models.go`, `internal/ai/providers/ollama`)

`omnimo models list` shows every installed model with size, date and whether it
serves the **fast** or **deep** tier, a `(!)` when it exceeds the RAM cap, and
any configured-but-missing model with the exact pull command. Change a tier by
setting `OLLAMA_MODEL_FAST` / `OLLAMA_MODEL_DEEP` in `.env` and restarting; with
`ai.ollama.auto_pull` the new model is pulled in the background on startup
(RAM-guarded, see below). `models update` with no name re-pulls every configured
model; `pull <name>` and `rm <name>` do what they say.

## Package map

```
cmd/omnimo/               main.go (dispatch, serve, ask, notify) · health.go · models.go · persona.go
internal/
  version/                 Version constant
  config/                  .env + two YAML files -> typed accessors; data layout; ResolveConfigPaths
  ai/                      Request, Message, Usage, Tier + the Provider interface
  ai/providers/ollama/     chat/stream, list/pull/delete, RAM-aware EnsureModels
  ai/providers/deepseek/   OpenAI-compatible online provider + account balance
  brain/                   brain.go: online or Ollama, what is private · guard.go: memory, relay, one at a time ·
                           budget.go: the month's money
  when/                    day, time and repetition in a short text, without AI
  persona/                 persona.go (prompt, mood, LTM) · files.go (embed, seed, reset) · voice.go · defaults/
  platform/                Adapter interface, Keyboard/Button/Update/Callback types, registry
  platform/adapters/       telegram (live) · discord, line (stubs)
  events/                  event.md CRUD, shared schema, flock, pending confirmations
  filelock/                tiny flock(2) wrapper (copyable into Kronos/Natlas)
  outbox/                  outbox folder -> Telegram delivery; Write() for producers
  approve/                 approve.go: relay's deploy offers -> Telegram, the owner's tap -> answer file;
                           report.go: progress messages and /status; command.go: /apps /link … for relay; no AI
  trove/                   client for the Trove downloader API
  stats/                   host health report for /stats
  bot/                     one file per command; the only package that knows every piece
scripts/gen-index.sh       regenerates the function index at the end of this file
config/                    nimo.yml, omnimo.yml (behaviour, committed)
```

Dependency direction: `bot` depends on everything; `brain` on `ai` + providers;
`outbox` on `brain`, `persona`, `ai`, `config`, `platform`; `approve` on `config` and
`platform` only (a test forbids more); `persona` on `config`
+ `events`; `events` on `filelock`; `trove` and `ai` on nothing in the repo. No
import cycles.

## `bot` package layout

`bot.go` holds only the `Bot` type, wiring, auth, the callback dispatcher and
panic recovery; every command has its own file:

```
bot.go        Bot struct, New, Start, isAllowed, deny, handleCallback, panic recovery
start.go      /start, /help (text from persona/omnimo.md)
nimo.go       /nimo, --offline, -e dispatch, answer(), per-user cooldown, fact extraction
chat.go       the last questions and answers (memory only), public and private turns
know.go       the events and notes that belong to a question
note.go       /note, /n (append and --new/-n file modes)
event.go      /event, /e, plain-text events, preview with Save/Cancel (ev:save|cancel:<code>), confirm/cancel
done.go       /done
download.go   /download, /d: Trove front-end, status lines, buttons, dl:<action>:<id> callbacks
stats.go      /stats (+ the month's spending and the DeepSeek balance)
status.go     /status (approve.Courier.Status; refuses everyone but the owner)
relay.go      /apps /link /back /offer /restart /logs /clean (approve.Courier.Command; the same)
plaintext.go  plain-text routing: note, new event or Nimo; unknown-command fallback
router.go     /nimo context routing (keywords -> files, config context.*)
helpers.go    stateless text/JSON helpers
```

`changeEvent` lives in `event.go` (not `nimo.go`) because it is about the
events schema and is used identically by `/event <text>`, `--add`, `--edit` and `/nimo -e`.

## Core interfaces

**`ai.Provider`** (`internal/ai/provider.go`):
```go
type Provider interface {
    Name() string
    Ask(ctx context.Context, r Request) (string, Usage, error)
}
```
`ollama.Client` and `deepseek.Client` both implement it. Ollama additionally
has `AskStream`, for the live text.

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

## How a question is answered (`internal/bot/nimo.go`, `internal/brain/`)

```
message ─▶ note?  new event?  else a question
             know.go: events and notes that match (plain code)
             private? ──yes──────────────────────────┐
               │ no                                  ▼
             DeepSeek ──fails, or budget used up──▶ Ollama ◀── guard.go
```

`Brain.Answer` is for a person who waits, `Background` for the briefing and the
search for facts (Ollama only), `AskStream` for `--offline` (Ollama only).

**What may go online**: the question, the public turns of the conversation, the
persona text, and title, date, repetition and priority of events that match.
**What never does**: notes, remembered facts, the nickname, `context.files`, the
`note` of an event, the briefing, and a question that has one of
`ai.private_words` or something that looks like a key (`Brain.IsPrivate`, checked
in the brain itself whatever the caller says). A question that matches notes,
facts or files is private; so is a short follow-up within 10 minutes after a
private answer. A private turn is left out of the conversation that goes online.
When DeepSeek fails, Ollama gets the *public* prompt: its answer may go online
later as part of the conversation.

**Events** (`know.go`): `when.Span` turns "this week" or "on Friday" into days, and
each line has its weekday and distance worked out, because models are bad at
dates. An event is also found by a word of its title. **Notes**: `notes.md` and
`notes/*.md`, the 5 best lines; they are shown under the answer, at once while
Ollama still works, and alone when it cannot.

**When Ollama may start** (`guard.go`, for every call without exception):

| Rule | How |
|---|---|
| relay does nothing | no `now=` line in `offers/.status` that is younger than 60 s. It is looked at every 3 s while an answer is written: relay starts → the answer stops and the model is unloaded, also in the two minutes after an answer |
| the machine stays under `memory_percent` (75) | `/proc/meminfo` in use + size of the model + 0.5 GB; not counted when it is loaded already. Unknown = no |
| the model fits `OLLAMA_MAX_GB` | its size on the disk + 0.5 GB |
| one answer at a time | a channel; `omnimo ask` is a process of its own, there `OLLAMA_NUM_PARALLEL=1` does it |
| 3 cores, out of memory after 2 minutes | `num_thread` and `keep_alive` in each request |

A person is told at once why not. The briefing waits, up to
`background_timeout_seconds`; the search for facts is left out.
The 75 % rule decides about the start only: it does not stop what runs.

**Money** (`budget.go`): before a call the most it can cost is booked in
`ai-usage.json` (under a lock), afterwards the real cost takes its place, with
the prices of `ai.online.usd_per_million`. No room in
`budget_usd_per_month`, or a count that cannot be read or written: nothing is
sent. A call whose answer never came stays booked in full.

**New events without a command** (`event.go`, `internal/when`): "Dentist Friday
5pm" is read by code, not by an AI, and saved only after a tap. In doubt a
message is a question. What the code cannot read after `/event`, "remind me" or
`/nimo -e` goes to the AI; an id it makes up or a date that is none is refused.
Events have no field for the time, so it stands at the end of the title.

## Per-user cooldown on /nimo (`internal/bot/nimo.go`)

`/nimo` and `/nimo --offline` each enforce a per-user minimum gap
(`nimo.cooldown_seconds`, default 5s; `nimo.offline_cooldown_seconds`,
default 60s — offline calls are far more expensive, up to
`background_timeout_seconds` of Ollama time, hence the longer window). A
call inside the window gets a short "slow down" reply instead of being
processed. Tracked in memory only (`Bot.lastNimo`/`lastNimoOffline`), reset
on restart — acceptable for a soft rate limit, not a security control.

## Model management & the RAM guard (`internal/ai/providers/ollama/ensure.go`)

`EnsureModels` diffs `ModelFast()`/`ModelDeep()` (`.env` override, else `ai.ollama.models.*`) against what's already
pulled (`/api/tags`). For anything missing, it estimates the model's size
from its tag name — a regex for a parameter count (`7b`, `1.5b`, ...)
combined with a quantization guess from the tag (`q4`, `q8`, `fp16`, ...).
This is a **heuristic, not an exact lookup** — Ollama doesn't expose
pre-download size over a simple REST call. A model whose size can't be
parsed from its name is pulled anyway with a log note rather than blocked.
Covered by `internal/ai/providers/ollama/ensure_test.go` (pure function,
no network).

The budget is `OllamaMemLimitGB()` minus a fixed 2GB headroom for
container/runtime overhead. Since `OLLAMA_MAX_LOADED_MODELS=1`, the real
constraint is per-model size, not the sum of fast+deep. A model that
doesn't fit is skipped with `skipped-too-large`, logged, and reported as a
Telegram message to the first reachable allowed user — never silently
blocked from being pulled manually via `omnimo models pull`.

Pulling itself runs in the background at startup (`cmd/omnimo/main.go`'s
`ensureModelsInBackground`) — the bot keeps serving on whatever's already
loaded throughout; the next request after a pull finishes just picks up
the new model, no restart needed.

## Downloads via Trove (`internal/trove/`, `internal/bot/download.go`)

**Omnimo downloads nothing itself.** `/download` is a thin Telegram
front-end for **Trove**, the homelab downloader container (separate compose
project, same `homelab` Docker network, `http://trove:8080` — internal, no
Cloudflare hop). Trove picks the tool (aria2 / yt-dlp / gallery-dl /
monolith), queues, retries, files the result and keeps the history; the
contract is Trove's `API.md` (v1). The old in-process download manager
(queue, native resumable downloader, yt-dlp/transmission-cli subprocesses,
`downloads.json`) is gone, and with it ffmpeg, transmission-cli, python3
and yt-dlp from the image and the `/downloads` mount from compose.

**Auth**: `Authorization: Bearer $TROVE_TOKEN_OMNIMO` (`.env` only; never in
YAML, never logged, never in an error string, not printed by `%v` of the
client). The token needs `scope: write`.

**Config** (`config/omnimo.yml`): `trove.url` (default `http://trove:8080`) and
`trove.timeout_seconds` (default 20, per request). Accessors:
`Config.TroveURL/TroveTimeoutSeconds/TroveToken`. `Config.Validate` warns at
startup if the token is empty.

### `internal/trove` — the client

One method per endpoint Omnimo uses, typed structs, no state:

| Method | Endpoint |
|---|---|
| `Add(ctx, AddRequest{Text, Preset})` → `[]AddResult` | `POST /api/v1/jobs` |
| `List(ctx, state, limit)` → `[]Job` | `GET /api/v1/jobs?state=open\|pending\|closed&limit=N` |
| `Action(ctx, id, pause\|resume\|cancel\|retry\|restart)` → `*Job` | `POST /api/v1/jobs/{id}/{action}` |
| `Delete(ctx, id, withFiles)` | `DELETE /api/v1/jobs/{id}[?files=true]` |
| `Health(ctx)` | `GET /api/v1/health` (no token) |

Errors are written to be shown to the user as-is: `ErrUnreachable`
("Trove is unreachable: …", also covers timeouts), `ErrNoToken`, and
`*APIError` for non-2xx (401 → "token rejected by Trove — check
TROVE_TOKEN_OMNIMO…", 403 → read-only token, 429 → locked out, otherwise
Trove's own `error` text; a non-JSON proxy error falls back to "Trove
answered HTTP 502"). `IsUnauthorized/IsConflict/IsNotFound` classify them.
Job ids are validated (`^[A-Za-z0-9._-]{1,64}$`) before being put in a URL
path. Redirects are never followed, so the token can only go to the
configured host. Unknown JSON fields are ignored (Trove can add fields
without breaking Omnimo).

### `/download` behaviour (`bot/download.go`)

| Input | Trove call | Reply |
|---|---|---|
| `/download <links…>` (`/d`) | `POST /jobs {"text": <whole message>}` | 👀 reaction; **no text on success**. Only a refused link ("❌ <url>: <reason>") or a duplicate gets a reply, all in one message |
| `/download --audio <link>` (`-a`) | same + `"preset": "audio"` | same |
| `/download` (also when only `-a` is given) | `GET /jobs?state=open`, then `state=pending` | numbered status lines + one button row per job |
| `/download --history` | `GET /jobs?state=closed&limit=15` | numbered status lines, no buttons |
| button `dl:<action>:<id>` | `POST /jobs/{id}/{action}` or `DELETE /jobs/{id}` | list message is redrawn in place |

Trove extracts the links itself, so the whole message goes through
(`Update.Text`; the joined args if a platform doesn't fill it). Duplicates
("same link + same preset = same job id"): a finished job is reported as
`already downloaded: <title>`, one still in flight as
`already in Trove (<status>): <title>`.

**Status line**: `▶ 62.4% · 412 MB/660 MB · 8.2 MB/s · 30s — <title>`
(binary units labelled MB/GB, same as Trove's own progress strings). Other
statuses: `⏳ queued`, `⏸ paused at 40.0%`, `🔄 retrying (attempt 2) — …: <error>`,
`🔍 resolving`, `🌱 seeding`, `✅ <title>`, `⚠️ partial (9/10)`, `❌ failed — …: <error>`,
`⏹ cancelled`. A playlist parent adds `3/12 items`. Title falls back to the
link, then the id.

**Buttons** follow Trove's status table. Every label carries the job's
number in the list (`⏸ 2` acts on line 2):

| status | buttons |
|---|---|
| `queued` | pause · cancel · delete |
| `paused`, `retrying` | resume (retrying: "= now") · cancel · delete |
| `resolving`, `downloading` | pause · cancel |
| `seeding` | cancel (stops seeding, keeps files) |
| `partial`, `failed`, `cancelled` | retry · delete |
| `completed` | delete |

Delete is never offered on an active job, and `restart` (which wipes partial
data) is deliberately not exposed. Callback data stays `dl:<action>:<id>`
(well under Telegram's 64 bytes). After a tap the handler re-lists and edits
the same message; a 409/404 answers "That action no longer applies — the job
has moved on." and still redraws. The list shows at most 25 jobs ("…and N
more").

**Notifications are not Omnimo's job here.** Trove writes completion
(`notice`) and failure (`alert`) messages into the outbox folder itself
(`source: "trove"`); the outbox consumer below delivers them unchanged.

**Health**: `omnimo health` checks `GET /api/v1/health`, plus one cheap
authenticated call (`List`) so a wrong or missing token fails there instead
of on the first `/download`.

**Known limits**: one Trove token means every allowed Telegram user sees
the same jobs (it's a single-user bot); the list isn't live — it refreshes
on a tap or when `/download` is sent again; there is no `--force` (a link
Trove already finished can't be re-downloaded from Telegram); a pause/cancel
that Trove applies asynchronously may still show the previous state in the
redraw until the next tap. `downloads.json` from the old manager is left on
disk and nothing reads it.

## Outbox contract (`internal/outbox/`)

Kronos (the Go rewrite of Taskmaster) no longer talks to Telegram itself —
**Omnimo is the only thing that sends Telegram messages**. Kronos (and any
other producer, e.g. `omnimo notify`) hands Omnimo a message by writing a
file into a shared folder; Omnimo polls it and delivers. No ports, no auth,
and messages survive Omnimo being down — they just wait in the folder.
**Kronos is coded against this section** (plus `internal/outbox.Message`),
so keep both exact.

**Folder**: `<data>/outbox` (container `/data/outbox`, host
`${NOTE_PATH}/data/outbox`). `outbox/failed/` holds anything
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
  3. Generate commentary: `brain.Background(ctx, ai.Request{…}, true)` where `system = persona.BuildSystemPrompt("")`
     and `prompt = config/nimo.yml's briefing.prompt + "\n\nSchedule:\n\n" + agenda`.
  4. Strip `<think>…</think>`; if the result is non-empty, send it as a
     follow-up. A failed/empty AI call is logged and otherwise ignored —
     the agenda already went out.

**Processing**: one goroutine, started from `Bot.Start`, stopped by `ctx`. Messages are sent one at a time,
in order; only a briefing's AI commentary runs on its own goroutine so it
never delays the messages queued behind it. A sent file that cannot be
removed is parked in `failed/<name>.sent` (or remembered) and never re-sent. Polls every
`outbox.poll_seconds` (config/omnimo.yml, default 5s) — no fsnotify needed. Every message is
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
needs a chat id to send unprompted; for a private chat it is the same
number as your id in `ALLOWED_USERS`). If unset at startup, the processor logs a warning and never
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

## Deploy approvals (`internal/approve/`)

relay (a separate program on the host) offers tested versions of apps; Omnimo
shows them and passes the tap on. **relay decides, checks and deploys.** Omnimo
has no Docker access, no relay files and no deploy command, and knows nothing
about commits. **relay is coded against this section** (its ARCHITECTURE.md §14):
keep both exact.

**Folder** (`RELAY_APPROVE_DIR` on the host, `/approve` in the container; outside
`/data`, because that is synced):

| Path | Written by | Content |
|---|---|---|
| `offers/<id>/offer` | relay | lines `v=1`, `kind=notice\|offer\|confirm`, `code=` (32 hex digits; a notice has one only for Details), `expires=` (unix time), optional `silent=1` (no sound), `card=` (the card it belongs to), `re=` (the command it answers), `slot=` (what a notice is the last word about, see Cards), `old=1` (only for an Omnimo before 1.4.0: a card says it, so it is noted as sent and not shown), `yes=` and `no=` (words for the two buttons: a letter, then letters, spaces, commas, 31 at most; anything else: the usual words), `file=` (the name of a document, only in a notice). Unknown lines are skipped |
| `offers/<id>/text` | relay | the message (plain text, no Markdown) |
| `offers/<id>/say` | relay | optional, since 1.4.0: shorter words for the same, shown instead of `text`; over 4000 characters `text` is taken |
| `offers/<id>.card` | relay | one job, see Cards |
| `offers/<id>.did` | relay | the command `<id>` is over: `v=1`, `ok=1\|0` |
| `offers/<id>/changes.txt` | relay | optional: the exact lines. Never sent by itself (since 1.4.6), only by Details. Without a readable one no buttons |
| `offers/<id>/details.txt` | relay | optional: what the button Details sends |
| `offers/<id>/file` | relay | with `file=`: the document, sent before the text |
| `offers/<id>.progress` | relay | one deploy: lines `v=1`, `app`, `version`, `doing=deploy\|undo`, `steps` (names with `\|` between), `step` (the current one, from 1), `started`, `wait` (`until-HH:MM`, `test`, `build`, `deploy`, `start`), `result` (`live`, `back`, `stopped`, `cut`), `ended` |
| `offers/.status` | relay | `v=1`, `time` (the time stamp), `zone` (`+0530`), and any number of `now=deploy <app> <version> <since> <step>`, `now=test\|build\|image <app> <commit or version, or -> <since>`, `wait=<offer, tap or as above> <app> <version>`; at most one `last=<app> <version> <result> <time>`, `test=<app> <commit> <result> <time>` |
| `answers/<id>.card` | Omnimo | which message is this card: `v=1`, `message=`, `as=` (empty: the live card, `<id>`: that offer, `end`: it is over, relay may remove its file), `gone=1` (you deleted it), `extra=` (messages that go with it) |
| `answers/<id>.cmd` | Omnimo | your command: its message, its answers, and when they go |
| `answers/.cards` | Omnimo | since when cards are shown: a job that ended before that is not announced again |
| `offers/.trouble` | relay | all that is wrong now: `v=1` and a line `open=<test\|live\|offer\|act\|place>:<app>` for each. Not there: an older relay |
| `answers/.trouble` | Omnimo | the messages about failures: a line `bad=<message> <name> …` for each, with the names from `about=` in the end of its card |
| `answers/.results` | Omnimo | the last result about each thing: a line `last=<message> <slot>` for each |
| `answers/<id>.progress` | Omnimo | the id of the progress message, to go on with it after a restart |
| `answers/<id>.sent` | Omnimo | delivered; holds the id of the message with the buttons (empty for a notice) |
| `answers/<id>.ask` | Omnimo | a command: `ask=apps\|clean`, or `ask=link\|back\|offer\|restart\|logs` and `app=<name>`, one per line. `<id>` is the time in nanoseconds; relay takes none older than 10 minutes |
| `answers/<id>.answer` | Omnimo | exactly `id=<id>`, `code=<code>`, `answer=deploy\|cancel`, one per line |

`<id>` is 19 digits (nanoseconds), so names sort by time. Everything appears by
rename; dotfiles are ignored. relay removes offers and answers; Omnimo removes
`.sent` when its offer is gone, and takes the buttons off that message.

**Sending**: one goroutine from `Bot.Start`, every `outbox.poll_seconds`. Oldest
first, stops at the first failure and tries again after 30 s. If `answers` cannot
be written, nothing is sent. `offer` has the buttons Deploy and Cancel, `confirm`
(relay's second question) has "Yes, deploy" and Cancel. Where there is a `details.txt`,
Details comes last, for a refusal (a notice) alone.

**Text of relay** (`marks.go`) goes out as normal text without a preview. Omnimo sets no Markdown or HTML, so nothing is
escaped. Every word that Telegram could turn into a link, a mention, a hashtag, a command or a number to call is one inline
`code` entity. Telegram looks at 100 entities in a message only: with more than 90 the whole part is one. One exception, for a
download link: in a message without buttons, a line that is an `https://` address, followed by "Open for …", can be tapped.
`look.go` puts one emoji at the start and turns `!!` into ⚠️; the older texts of relay and of relay-updater go through it too.

**Cards** (`card.go`): relay writes `<id>.card` for each job and changes it; Omnimo looks each second. Lines `v=1` and, while it
goes on, `do=test|build|deploy|release|back|act|update|offer|claude`, `app`, `version`, `what` (letters and spaces), `step`,
`steps`, `started`, `usual` (seconds, only from earlier times), `wait` (as in `.progress`), `next=` (up to 10), `text=` (for
`claude`). `do=offer`: the message with `card=<id>` stands in its place. When it is over: `end=good|bad|back|warn` (a new message with
a sound, then the card is deleted), `edit` (the card changes) or `gone` (it is deleted), `say=` (one for each line),
`button=link|back|logs|offer <app>` (up to 4), `re=`, `ended=`, `slot=live|test|offer|act|place:<app>`.
- An edit only when something is different, and for one card at most every 5 seconds. A minute that passes is a difference
- The result is sent before the card is deleted, and noted in between: after a crash neither is missing and none comes twice
- 429: nothing is sent until `retry_after` is over (30 s when Telegram does not answer); then each pass looks at what is there
- A failure (`bad`, `back`) with `about=<name>` lines goes when none of its names is in `offers/.trouble` any more (`trouble.go`);
  when Telegram refuses to delete it, it becomes "✅ Fixed: <app>"
- `slot` is what a result is about. A newer result with the same slot deletes the older one; one about `live` also those about
  the test and the offer of that app (`results.go`). An older relay writes no slot: then results stay, as before
- What Details sends are messages of the card: they are deleted with it
- The picture and the next cell of the bar change with each edit, so a job that runs is seen to run. With several jobs only the
  newest moves, and for 10 minutes after a 429 none
- An edit makes no sound. So an offer and the question after an update come as a new message, and the card goes. The second
  question follows a tap: it is an edit
- A card that you deleted does not come back, an open offer or question does. The end always comes
- A message older than 48 hours cannot be deleted: it is changed, so that it no longer says that something runs
- The question of relay-updater knows no cards: Omnimo finds the one with `do=update` of that app and puts the question there.
  Five minutes before its end it comes once more, with a sound. How it ended gets friendlier words (`updateEnd` in `look.go`)

**Buttons under a result** (`ra:<word>:<app>`) are the command `/<word> <app>`, with the checks of `Courier.Command`. They need no
code: they change nothing, relay asks first.

**Your commands**: 👀 when Omnimo takes one, 👍 or 👎 when relay writes `.did`. Ten minutes later the command and its answers
(`re=`) are deleted. Never: a result, a failure, an open question, a warning (⚠️), a file.

**A tap** (`rl:<id>:<d|c|i>:<code>`) is looked at first in `bot.handleCallback`, by
`Courier.Tap`, and reaches nothing else. It counts only when the user id is
`NOTIFY_CHAT_ID`, that id is in `ALLOWED_USERS`, the chat is the private chat with
that user, the offer is there and not expired, its code is the one in the button,
and it was not answered yet. relay checks the code, the time and the commit again.
Details (`:i:`) passes the same checks and then only sends `details.txt`, over 4000 bytes as
a file, and `changes.txt` as a file; it writes nothing, so it can be tapped again and the offer stays open. While `.status`
says that a deploy runs, Deploy and Cancel are answered with "Waiting: another deploy is running";
relay reads the answer file afterwards.

**Progress** (`report.go`): a goroutine of its own, every second, that shares nothing with
offers and taps. Only for a relay without cards. One message per `<id>.progress`: sent silently, edited when anything but the
time changes, else every 15 s, never two calls within 3 s over all messages; 30 s pause after a
failure. A deploy that ended before it was ever shown is not shown. When the time stamp is older
than 60 s, the message says so instead of counting on.

**`/status`** (`Courier.Status`) formats `.status`; every value is checked against a pattern, a line
that does not fit is skipped. Times use relay's `zone`: the image has no time zone data. A time
stamp older than 60 s: "Relay does not answer since …", and nothing of `now` and `wait`.

**Commands for relay** (`command.go`): `/apps`, `/clean`, and `/link`, `/back`, `/offer`, `/restart`,
`/logs` with one name. `Courier.Command` checks the person and the chat like for a tap, the word against
its list, the name against a pattern, and that `.status` is fresh and has a line `relay=` (relay 1.1.0);
then it writes the `.ask` file. relay answers with a notice or a question, which come the usual way.

**Old and new**: a relay before 1.2.0 has no line `cards=1` in `.status`: then `.progress` and `text` are shown, as in 1.3.0. An
older one writes no details, progress or status either, and everything else works as in 1.1.0; Omnimo 1.1.0 skips the new files and lines (only names of 19 digits are offers).

**The AI has no way in**: `approve` imports neither `ai`, `brain`, `persona` nor
`bot`; offers are not in `/data`, are not added to memory or context; a typed text
is never an answer; the code of an offer is never logged.

**Off** (Omnimo works as before, the reason is logged at the start): no folder,
`NOTIFY_CHAT_ID` is not a user id (a group's is negative) or not in
`ALLOWED_USERS`, or a platform other than Telegram.

Tests: `approve_test.go`, `card_test.go` and `report_test.go` in `internal/approve/`, and the whole bot against a pretend
Telegram server in `internal/platform/adapters/telegram/` (`approve_test.go`, `report_test.go`, `command_test.go`).

## Shared events file (`internal/events/`)

Since the Kronos/Natlas-v2 cutover, `<data>/event.md` (container `/data/event.md`, host
`${NOTE_PATH}/data/event.md`) is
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

## Config loading (`internal/config/config.go`)

Two YAML files in `config/`: `nimo.yml` (brain: `ai.*`, `nimo.*`, `context.*`,
`briefing.*`) and `omnimo.yml` (chassis: `platform.*`, `events.*`, `trove.*`,
`outbox.*`, `reactions.*`, `message_routing`). `config.Load` merges their
top-level keys into one map read through dot-notation typed accessors.
Environment values (table above) are read by accessors in the same package —
nothing else calls `os.Getenv`. YAML holds **no** paths, secrets or names.

`ResolveConfigPaths`: `NIMO_CONFIG` / `OMNIMO_CONFIG` if set (compose sets
`/app/config/nimo.yml` and `/app/config/omnimo.yml`); only `OMNIMO_CONFIG` set
loads that one file for both; neither set → `/app/nimo.yml`, `/app/omnimo.yml`.
A missing file logs and falls back to defaults. `Validate()` warns about no
allowed users, a missing online key when online AI is enabled, and a missing
Trove token.

## Telegram-specific gotchas

- **Buttons of a preview**: `ev:save:<code>` and `ev:cancel:<code>`, 16 random hex digits per preview: an older
  preview, a second tap, another user or a group does nothing.
- **Reactions**: `setMessageReaction` is Bot API 7.0+; the
  `go-telegram-bot-api` library has no typed wrapper for it, so
  `telegram.Adapter.SetReaction` makes a raw HTTP POST instead. Telegram
  restricts reactions to a **fixed emoji allow-list** (not arbitrary
  Unicode) — a disallowed emoji 400s. Known-good ones currently in use:
  ❤ 👍 👎 🙈 🐳 👀 🎯 🚫 📊.
- **The bot token is part of every API URL**, so any raw library error
  or log line would leak it. `telegram.Adapter` installs a scrubbing
  logger (`tgbotapi.SetLogger`) and passes every error through
  `redactErr` — keep new Telegram calls on that path.
- **Updates are dispatched in parallel** (up to 8 goroutines), so shared
  state needs a lock (`Bot.cooldownMu`, `events.Store.pendingMu`, the
  events flock). Text is split on whole characters at 4000 bytes;
  `EditMessage` puts the first chunk in the edited message and sends the
  rest as new ones.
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

## Build & repo hygiene

- `go build ./cmd/omnimo`, `go vet ./...`, `go test -race ./...` — all must pass.
- `Dockerfile`: two stages, static binary, nothing installed in the runtime image.
- `gopkg.in/yaml.v3` and `gopkg.in/check.v1` use `replace` directives to GitHub
  mirrors in `go.mod` (built where `gopkg.in` was unreachable). Harmless; remove
  them where `gopkg.in` is reachable.
- `.gitignore` excludes `.env*` (except `.env.example`), runtime data, builds,
  logs, patches and zips. `.dockerignore` keeps `.env` out of the image build.
- Release: bump `internal/version/version.go`, add a `CHANGELOG.md` entry,
  update this file (and regenerate the function index). When it is live, the tag `v<version>` makes the release page on
  GitLab and GitHub from that entry (`.gitlab-ci.yml`, `.github/workflows/release.yml`); nothing else runs there.

## Commands → handler map

| Command | Alias | Handler (file) |
|---|---|---|
| `/start`, `/help` | — | `bot.handleStart` / `handleHelp` (`start.go`) |
| `/nimo [-e\|--offline] <text>` | — | `bot.handleNimo` (`nimo.go`) → `handleNimoEdit` / `handleNimoOffline` |
| `/note <text>` / `/note --new\|-n <text>` | `/n` | `bot.handleNote` (`note.go`) |
| `/event <text>`, `/event --list/--add/--edit/--close/--done/--delete/--confirm/--cancel` | `/e` | `bot.handleEvent` (`event.go`) |
| `/done [id or title]` | — | `bot.handleDone` (`done.go`) (+ `done:<id>` callback) |
| `/download [<link(s)>] [--audio\|-a] [--history]` | `/d` | `bot.handleDownload` (`download.go`) (+ `dl:<action>:<id>` callback) |
| Deploy / Cancel / Details buttons | — | `approve.Courier.Tap` (`rl:<id>:<d\|c\|i>:<code>` callback) |
| `/status` | — | `bot.handleStatus` (`status.go`) → `approve.Courier.Status` |
| `/apps`, `/clean`, `/link`, `/back`, `/offer`, `/restart`, `/logs` | — | `bot.handleRelay` (`relay.go`) → `approve.Courier.Command` |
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
status - What relay is doing
apps - Every app: version and health
link - A download link: /link <app>
offer - Show an offer again: /offer <app>
back - The version before: /back <app>
restart - Restart an app: /restart <app>
logs - The last lines of an app: /logs <app>
clean - What can be removed
help - Show help
```

## Function index (generated — `./scripts/gen-index.sh`)

Top-level types and functions per file (methods as `Type.Method`). Each file's
purpose is in the package map and sections above; tests sit next to code as
`*_test.go`.

- `cmd/omnimo/health.go`: cmdHealth checkOutbox checkEvents checkOllama checkTrove
- `cmd/omnimo/main.go`: main usage cmdServe ensureModelsInBackground notifyFirstAllowedUser cmdAsk preview stripThinkingCLI cmdNotify
- `cmd/omnimo/models.go`: cmdModels configuredModels pullModel modelsList orNone
- `cmd/omnimo/persona.go`: cmdPersona
- `internal/ai/provider.go`: Tier Message Request Request.Messages Usage Provider RefusedError RefusedError.Error unavailableError unavailableError.Error NewUnavailableError
- `internal/ai/providers/deepseek/deepseek.go`: Client New Client.Name Client.Ask Client.doRequest BalanceInfo Balance Client.GetBalance
- `internal/ai/providers/ollama/ensure.go`: EnsureResult EnsureModels EstimateSizeGB estimateSizeGB
- `internal/ai/providers/ollama/ollama.go`: Client New Client.Name Client.ModelFor Client.Ask chatRequest chatStreamChunk Client.AskStream ModelInfo Client.ListModels Client.Loaded Client.Unload Client.models PullProgress Client.Pull Client.Delete
- `internal/approve/approve.go`: Chat Courier New newCourier Courier.Start every Courier.owner Courier.mine offer offer.hasButtons offer.followsATap offer.isLate offer.words offer.keyboard trial Courier.load units readSmall Courier.pass Courier.sentFile Courier.show Courier.place Courier.readNotes Courier.reused Courier.tidy Owns Courier.Tap Courier.tap Courier.tapped Courier.sendDetails Courier.goesWith writeAnswer
- `internal/approve/card.go`: card loadCard commandButtons card.moves card.text held Courier.cardFile Courier.hold Courier.keep Courier.byOffer Courier.hasCards Courier.hush exists isGone Courier.cardPass Courier.newestCard Courier.showCard Courier.endCard Courier.over Courier.empty Courier.drop Courier.dropCards offer.isTrial Courier.updateCard firstWord Courier.trialPass Courier.askAgain
- `internal/approve/command.go`: Courier.Command Courier.react Courier.command asked Courier.cmdFile Courier.loadAsked Courier.keepAsked Courier.forget Courier.reply Courier.answerNow Courier.commandPass Courier.isDone
- `internal/approve/look.go`: look updateEnd offer.takenOut isTrouble headline minutes left bar
- `internal/approve/report.go`: readLines last unix took status Courier.readStatus status.isStale status.day status.silentSince status.deploys words status.text status.nowLine status.lastLines waitWord Courier.Status progress loadProgress progress.text progress.state live Courier.progressFile Courier.progressPass Courier.showProgress Courier.tidyProgress
- `internal/approve/results.go`: replaces Courier.results Courier.result Courier.takeAway
- `internal/approve/trouble.go`: failure failure.line topics Courier.failures Courier.keepFailures Courier.failed Courier.troublePass
- `internal/bot/bot.go`: Bot New Bot.Start Bot.recoverUpdate Bot.recoverCallback Bot.isAllowed Bot.deny Bot.handleCallback
- `internal/bot/chat.go`: chats turn newChats chats.add chats.recent public local messages followsPrivate
- `internal/bot/done.go`: Bot.handleDone
- `internal/bot/download.go`: Bot.handleDownload splitDownloadFlags duplicateLine Bot.listDownloads Bot.renderOpenList Bot.listHistory Bot.handleDownloadCallback statusLine jobTitle truncateRunes formatBytes formatSpeed formatETA jobButtons
- `internal/bot/event.go`: Bot.changeEvent Bot.readEvent Bot.plainEvent Bot.propose Bot.handleEventCallback Bot.apply Bot.parseEditIntent Bot.handleEvent Bot.closeEvent eventsBusyText Bot.confirmPending Bot.cancelPending
- `internal/bot/helpers.go`: headBytes tailBytes stripThinking extractJSON parseFactJSON asString plainText
- `internal/bot/know.go`: known known.private Bot.know known.public known.all known.found eventLines eventLine note Bot.noteLines readTail oneLine contentWords hits alike
- `internal/bot/nimo.go`: Bot.handleNimo Bot.answer Bot.localPrompt worthRemembering Bot.checkCooldown Bot.handleNimoOffline Bot.extractAndStoreFact Bot.handleNimoEdit
- `internal/bot/note.go`: Bot.handleNote Bot.appendNote Bot.saveNewNote Bot.ackNote
- `internal/bot/plaintext.go`: Bot.handlePlainText Bot.handleUnknown
- `internal/bot/relay.go`: Bot.handleRelay
- `internal/bot/router.go`: Bot.matchedSections Bot.gatherContext
- `internal/bot/start.go`: Bot.handleStart Bot.handleHelp
- `internal/bot/stats.go`: Bot.handleStats Bot.deepseekUsageLine
- `internal/bot/status.go`: Bot.handleStatus
- `internal/brain/brain.go`: Brain New Question Answer BusyError BusyError.Error Brain.Answer Brain.Background Brain.AskStream Brain.askOnline Brain.IsPrivate
- `internal/brain/budget.go`: Spend budgetError budgetError.Error Brain.Spent Brain.change Brain.price Brain.reserve
- `internal/brain/guard.go`: guard newGuard guard.relayWork guard.memory guard.blocked same Brain.local Brain.localOnce guard.freeForRelay
- `internal/config/config.go`: Config Load ResolveConfigPaths Config.Reload loadInto Config.Get Config.getString Config.getBool Config.getInt Config.getFloat Config.getAnySlice envString splitList Config.TelegramBotToken Config.OnlineAPIKey Config.allowedEntries isNumericID Config.AllowedUsers Config.IgnoredAllowedEntries Config.Validate Config.PlatformActive Config.OllamaHost Config.ModelFast Config.ModelDeep Config.InteractiveTimeoutSeconds Config.BackgroundTimeoutSeconds Config.OllamaEditIntervalSeconds Config.OllamaAutoPull Config.OllamaMemLimitGB Config.OllamaMemoryPercent Config.OllamaThreads Config.OllamaKeepAlive Config.OllamaContextTokens Config.OnlineEnabled Config.OnlineReady Config.OnlineTimeoutSeconds Config.OnlineMaxTokens Config.OnlineBudgetUSD Config.OnlinePrice Config.PrivateWords Config.OnlineProvider Config.OnlineBaseURL Config.OnlineTemperature Config.OnlineModelFast Config.OnlineModelDeep Config.BackendEmoji Config.NimoCooldownSeconds Config.NimoOfflineCooldownSeconds Config.ChatTurns Config.ChatMinutes Config.UserName Config.PersonaNicknames Config.DataDir Config.ApproveDir Config.dataPath Config.EventsFile Config.PendingFile Config.NoteFile Config.NotesDir Config.LTMFile Config.SpendFile Config.OutboxDir Config.PersonaDir Config.NimoPersonaFile Config.OmnimoVoiceFile Config.ContextFiles Config.ContextKeywords Config.ContextMaxChars Config.EventDefault Config.PendingTTLSeconds Config.TroveURL Config.TroveTimeoutSeconds Config.TroveToken Config.ReactionNimoAck Config.ReactionNote Config.ReactionDownloadAck Config.ReactionEvent Config.ReactionStatsAck RoutingRule Config.MessageRouting Config.OutboxPollSeconds Config.OutboxMaxAgeHours Config.NotifyChatID Config.BriefingPrompt
- `internal/events/events.go`: sanitizeID SlugID cleanStatus normalizeFrequency normalizePriority Event Data Store NewStore fileFormat BusyError BusyError.Error Store.busyError Store.withLock Store.Load Store.LoadOrEmpty Store.write Store.ListActiveText Store.Append Store.HasActive Store.Close Store.CloseExact Store.closeMatch Store.Edit Store.FormatPreview PendingIntent Store.LoadPending Store.SavePending Store.SetPending Store.PopPending Store.PopPendingToken Store.popPending
- `internal/filelock/filelock.go`: Lock
- `internal/outbox/outbox.go`: Message Write Sender Processor New Processor.Start Processor.loop Processor.ProcessOnce Processor.processOnce Processor.processFileSafe Processor.processFile Processor.finish Processor.wasDelivered Processor.setDelivered Processor.commentarySafe Processor.sendBriefingCommentary Processor.send Processor.moveToFailed Processor.recentlyFailed Processor.markFailed Processor.clearFailure stripThinking
- `internal/persona/files.go`: Default Path Seed Reset render
- `internal/persona/persona.go`: Persona New Persona.Load timeOfDay Persona.randomNickname Streak Persona.computeStreak isOverdue stripTime Persona.MoodLabel Fact Persona.AppendFact Persona.LoadFacts Persona.BuildSystemPrompt Persona.BuildFactsPrompt Persona.BuildOnlinePrompt Persona.prompt
- `internal/persona/voice.go`: Voice NewVoice Voice.Text sections
- `internal/platform/adapter.go`: Button Style Keyboard Message Callback Update CommandHandlers Adapter APIError APIError.Error WaitFor Refused ErrNotImplemented ErrNotImplemented.Error
- `internal/platform/adapters/discord/discord.go`: Adapter New Adapter.Name Adapter.Start Adapter.SendMessage Adapter.EditMessage Adapter.SetReaction Adapter.AnswerCallback
- `internal/platform/adapters/line/line.go`: Adapter New Adapter.Name Adapter.Start Adapter.SendMessage Adapter.EditMessage Adapter.SetReaction Adapter.AnswerCallback
- `internal/platform/adapters/telegram/marks.go`: marks head units codeSpans isPlain
- `internal/platform/adapters/telegram/telegram.go`: Adapter New Adapter.redact Adapter.redactErr safeLogger safeLogger.Println safeLogger.Printf Adapter.Name Adapter.Start Adapter.dispatch call splitArgs chatIDFrom keyboard button Adapter.toInlineKeyboard splitMessage Adapter.SendMessage Adapter.EditMessage Adapter.edit Adapter.SendText Adapter.EditText Adapter.DeleteMessage Adapter.apiErr Adapter.SendDocument Adapter.RemoveKeyboard Adapter.AnswerCallback Adapter.SetReaction
- `internal/stats/stats.go`: Report Collect readMemInfo readLoadAvg readUptime readTemp diskUsage Report.Format formatDuration
- `internal/trove/trove.go`: Job AddRequest AddResult APIError APIError.Error IsUnauthorized IsConflict IsNotFound hasStatus Client New Client.String Client.BaseURL Client.Add Client.List Client.Action Client.Delete Client.Health Client.do
- `internal/version/version.go`: —
- `internal/when/when.go`: Found re Day weekday month Parse Span Away
