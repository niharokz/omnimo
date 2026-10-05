# omnimo — personal AI companion + chat bot

omnimo is a self-hosted AI companion ("Nimo") exposed over Telegram and the
host shell, backed by plain YAML/JSON files instead of a database. It's a
full Go rewrite of two earlier projects (`nimo` CLI/server + `telegrambot`),
merged into one binary and one `docker-compose.yml`.

## Features

- **Ask anything** (`/nimo`, or `omnimo ask` from the host) — routed context
  from your notes, persona-driven tone, mood/streak awareness, long-term
  fact memory. Tries local Ollama first; falls back online fast when
  someone's waiting on an answer, or stays Ollama-only and patient when
  nobody's watching (a scheduled/unattended call).
- **`/nimo --offline` / `-of`** (also `omnimo ask --offline`) — Ollama only,
  up to 15 minutes, streams the model's raw output live, then shows the
  final cleaned answer.
- **`/note` / `/n`** — quick capture, acknowledged with a reaction instead
  of a reply. `/note --new <text>` (also `-n`) writes a brand new
  timestamped markdown file instead of appending to the running note log.
- **`/event` / `/e`** — list/add/edit/close/delete events via natural
  language, with a confirm/cancel safety step.
- **`/done`** — close an event by id/title, or tap from a button list.
- **`/download` / `/d`** — queue one or more downloads in a single message
  (YouTube/hundreds of yt-dlp sites/direct files/torrents); runs in the
  background, supports pause/resume/cancel/retry/delete via inline
  buttons, survives a restart, multiple downloads run concurrently, shows
  live speed/ETA while running. `--audio`/`-a` extracts audio only;
  `--history` shows recently finished jobs. Direct-file downloads use a
  native resumable Go downloader with a pre-flight disk-space check, no
  `wget` subprocess involved.
- **`/stats`** — host health: memory, disk, load average, uptime,
  temperature (best-effort), plus DeepSeek's account balance when
  `ai.online.provider: deepseek` and an API key is set (DeepSeek's API has
  no usage-history endpoint, only a live balance, so that's what's shown).
- **Outbox delivery** — Omnimo is the only thing that sends Telegram
  messages. Kronos (the homelab scheduler) and `omnimo notify` hand it
  messages by dropping a file into a shared folder instead of talking to
  Telegram directly; Omnimo delivers notices/alerts as-is and, for the
  morning briefing, adds its own AI commentary after the agenda. See
  `omnimo notify` below and `ARCHITECTURE.md`'s "Outbox contract" section.
- **Per-user cooldown** on `/nimo` and `/nimo --offline` — a repeat call
  inside the cooldown window gets a "slow down" reply instead of being
  processed.
- **Plain-text routing** — a message with no `/` command is routed to
  `/nimo` or `/note` by configurable regex rules.
- **Model management** — `omnimo models list/pull/rm/update`, plus
  automatic background pulling of whatever's configured, respecting a RAM
  budget so it won't try to load something your machine can't hold.
- **Plugin-style platform & AI backend** — Telegram is fully implemented;
  Discord and LINE have the same interface stubbed in for later. DeepSeek
  is the online AI backend today; adding another is a new package plus one
  registry line.

## Requirements

- Docker + Docker Compose
- A Telegram bot token (via [@BotFather](https://t.me/BotFather))
- A local [Ollama](https://ollama.com) instance (brought up by the same
  compose file)
- (Optional) an OpenAI-compatible API key for online fallback (DeepSeek by
  default)

## Setup

1. Clone the repo.
2. `cp .env.example .env` and fill in real values (see below).
3. Config is split across two files — copy both and adjust:
   - `cp nimo.yml.example nimo.yml` — AI backends/models, persona,
     long-term memory, `/nimo` context routing, cooldowns.
   - `cp omnimo.yml.example omnimo.yml` — platform, file paths, events,
     downloads, reactions, message routing, help text.
   No secrets go in either file; both are safe to edit freely and are kept
   out of git (already in `.gitignore`). `config.yml`/`config.yml.example`
   are gone — see that file's deprecation note if you still have an old
   single `config.yml` to migrate from (it's a straight split, no schema
   changes within each section).
4. `docker compose up -d --build`
5. Message your bot — `/start` to confirm it's alive.

## Environment variables (`.env`)

| Variable | Required | Purpose |
|---|---|---|
| `DATA_PATH` | yes | Your homelab's data root on the host — `docker-compose.yml` reads this for the `/downloads` mount, so no host path is hardcoded in a committed file |
| `NOTE_PATH` | yes | Your notes vault on the host (often `$DATA_PATH/notes`, kept separate in case it isn't) — used for the `/notes` and `/notes/data` mounts |
| `TELEGRAM_BOT_TOKEN` | when `platform.active: telegram` | Bot token from BotFather |
| `ALLOWED_USERS` | yes | Comma-separated usernames and/or numeric chat IDs |
| `NIMO_ONLINE_API_KEY` | if online is ever reached | API key for the online fallback provider |
| `NOTIFY_CHAT_ID` | for outbox delivery (briefings/alerts/notices) | Numeric Telegram chat id — without it, outbox files just wait |

`DATA_PATH`/`NOTE_PATH` are read by `docker compose` itself for `${...}`
substitution in `docker-compose.yml` (compose reads `.env` in the project
directory for this automatically — separate from the container's own env,
which comes from `env_file:`). Omnimo's Go code never reads them; inside
the container everything is just `/notes`, `/notes/data`, `/downloads`.

Config file paths are resolved from `NIMO_CONFIG` / `OMNIMO_CONFIG` (not
secrets, but env-driven for the same reason the config path always was):
if only `OMNIMO_CONFIG` is set, that one file is loaded for *both* halves
(back-compat with the old single `config.yml`); if either/both are set
otherwise, they're used as the two separate paths; if neither is set, they
default to `/app/nimo.yml` and `/app/omnimo.yml` — which is what
`docker-compose.yml` mounts `nimo.yml`/`omnimo.yml` to.

## Host CLI

```
alias nimo='docker exec -it omnimo /app/omnimo ask'
```
```
nimo "what events do I have today?"
nimo --offline "explain how the download queue works"
```

## Pushing a message (`omnimo notify`)

```
alias telegramsend='docker exec -i omnimo /app/omnimo notify'
```
```
telegramsend "the backup finished"
telegramsend --kind alert --title backup-job "disk is almost full"
echo "piped text works too" | telegramsend
```

(Any alias name works — `tel` is just as fine as `telegramsend`; pick
whichever you'll actually remember. Delivery goes through the outbox, so
there's up to `outbox.poll_seconds` (default 5s) of latency — lower it in
`omnimo.yml` if that matters for your use.)

Writes one message file into the outbox folder (`outbox.dir`) and exits —
it never talks to Telegram itself; the running `omnimo serve` process
delivers it. This is also how Kronos (the homelab scheduler) sends
briefings, alerts and notices — Omnimo is the only thing that ever
actually calls the Telegram API. Requires `NOTIFY_CHAT_ID` to be set for
delivery to happen (see Environment variables above); without it, written
messages just wait in the outbox until it's set and the bot restarts. See
`ARCHITECTURE.md`'s "Outbox contract" section for the full file format.

## Model management

```
docker exec -it omnimo /app/omnimo models list
docker exec -it omnimo /app/omnimo models pull qwen2.5:7b-instruct-q4_K_M
docker exec -it omnimo /app/omnimo models rm old-model:tag
docker exec -it omnimo /app/omnimo models update qwen2.5:7b-instruct-q4_K_M
```

Whatever's set under `ai.ollama.models.fast` / `.deep` in `nimo.yml` is
auto-pulled on startup if missing (`ai.ollama.auto_pull: true`), without
blocking the bot from serving on whatever's already loaded. If a configured
model looks too large for `ai.ollama.mem_limit_gb`, it's skipped with a
warning (in the logs and as a Telegram message) rather than pulled blindly.

## Health check

```
docker exec -it omnimo /app/omnimo health
```

Dependency-light PASS/FAIL report — checks Ollama reachability
(`/api/tags`), free disk space on `download.dir`, stuck/failed outbox
deliveries, and that `paths.events` parses — exits non-zero if anything
fails. Meant to be polled by your own dashboard/monitoring script rather
than read by a human every time.

## Project layout

See `ARCHITECTURE.md` for the internal design (interfaces, config schema,
module responsibilities) — written so future chats can work from that
instead of pasting the full source.

## License

Personal project. No license granted for reuse or redistribution.
