# Omnimo

<img src="assets/logo.svg" width="96" align="right" alt="Omnimo logo: a small robot">

**A self-hosted AI companion on Telegram.** It knows your notes and events, and private things
stay with your local [Ollama](https://ollama.com).

It is called Nimo, and it also answers in the host's shell. Everything is kept in plain YAML, JSON
and Markdown files, without a database. One Go binary, one `docker-compose.yml`.

**Maintainers / AI assistants: read [ARCHITECTURE.md](ARCHITECTURE.md)** — the complete
map of files, settings and data. Release notes: [CHANGELOG.md](CHANGELOG.md).

## Features

- **Just write** (or `/nimo`, or `omnimo ask`) — answers in seconds from DeepSeek if you give it a key, else from
  the local Ollama, which also takes over when DeepSeek fails. Nimo looks in your events ("What is due this week?")
  and notes ("What did I note about the bike?") and knows what you talked about before.
- **Private things stay home** — notes, remembered facts and questions with a private word are answered by Ollama
  only. `/nimo --offline` (`-of`): Ollama only, up to 15 min, live progress.
- **Limits** — Ollama starts only when the server has room and relay does nothing; the online AI has a budget per
  month. [How it works](ARCHITECTURE.md#how-a-question-is-answered-internalbotnimogo-internalbrain).
- **New events** — write "Dentist Friday 5pm" and tap Save. `/nimo -e <text>`: change or delete one in plain language.
- **`/note`** (`/n`) quick capture, acknowledged with a reaction; `--new` (`-n`) writes a new file.
- **`/event`** (`/e`), **`/done`** — events in a YAML file shared with Kronos and Natlas.
- **`/download`** (`/d`) — front-end for [Trove](ARCHITECTURE.md#downloads-via-trove-internaltrove-internalbotdownloadgo);
  Omnimo downloads nothing itself. Lists jobs with pause/resume/cancel/retry/delete buttons.
- **`/stats`** — host health, what the online AI cost this month and its balance.
- **Outbox** — Omnimo is the only sender of Telegram messages; Kronos, Trove and
  `omnimo notify` drop files in `<data>/outbox` and Omnimo delivers them.
- **Deploy approvals** (optional) — shows the tested versions that relay offers, with Deploy and
  Cancel, and passes your tap back. relay decides and deploys; the AI has no part in it.
- **Editable personality** — two markdown files, live-reloaded (see below).
- **Models** — `omnimo models list` shows what is installed and what each tier uses.

## Setup

Requirements: Docker + Compose, a Telegram bot token (from @BotFather), the external Docker
network `homelab` (`docker network create homelab`), optionally a running Trove.

```bash
git clone https://gitlab.com/niharokz/omnimo.git && cd omnimo
cp .env.example .env          # then edit: see the comments in the file
mkdir -p "$NOTE_PATH/data"    # the NOTE_PATH you put in .env; must belong to PUID:PGID
docker compose up -d --build
docker compose logs -f omnimo
docker exec -it omnimo /app/omnimo health
```

Everything secret or specific to you (tokens, allowed users, your name, model names, the host
data folder) lives in `.env`, which git ignores. Behaviour defaults live in `config/*.yml`.
Compose passes only the variables Omnimo needs into the container.

### Handy host aliases

```bash
alias nimo='docker exec -it omnimo /app/omnimo ask'
alias tel='docker exec -i omnimo /app/omnimo notify'
```

## Personality

Created on first start in `${NOTE_PATH}/data/persona/` and re-read on every message — edit, save,
no restart:

| File | Controls |
|---|---|
| `nimo.md` | how the AI thinks and talks (the system prompt) |
| `omnimo.md` | the bot's fixed messages: `start`, `help`, `denied`, `error`, `slowdown` |

`{{user}}` becomes `OMNIMO_USER_NAME`. See what is live with `omnimo persona show`, where the files
are with `omnimo persona path`, and restore a default (old file kept as `.bak`) with
`omnimo persona reset nimo|omnimo`.

## Models

```bash
docker exec -it omnimo /app/omnimo models list          # installed, fast/deep roles, missing, oversized
docker exec -it omnimo /app/omnimo models pull <name>
docker exec -it omnimo /app/omnimo models update        # re-pull the configured models
docker exec -it omnimo /app/omnimo models rm <name>
```

Switch a tier: set `OLLAMA_MODEL_FAST` / `OLLAMA_MODEL_DEEP` in `.env`, then
`docker compose up -d`. The new model is pulled automatically if it fits `OLLAMA_MAX_GB` (6).

## Deploy approvals (optional)

relay, the build and deploy tool on the host, can ask on Telegram before it puts a new version of
an app live. Omnimo is only the messenger.

A message has what you need to decide; **Details** sends the full changelog, file list and config
change. With relay 1.2.0 or newer a whole job, from the test to the result, is one message that changes by
itself; at the end one short message stays, with buttons for what you may want next. `/status`
says what relay does now, what waits, and how the last deploy and test ended.

With relay 1.1.0 or newer, more commands go to relay: `/apps`, `/link`, `/back`, `/offer`, `/restart`,
`/logs`, `/clean`. relay does them and answers; what changes something it asks once more. Only you can
use them, in your private chat, and the AI sees none of it.

1. In relay: `./build.sh approve on`. It makes the shared folder (`RELAY_APPROVE_DIR`, by default
   `relay-approve` in `DATA_PATH`), readable only by you. Do this **before** Omnimo starts with
   1.1.0, or Docker makes the folder as root and relay refuses it.
2. In `.env`: `NOTIFY_CHAT_ID` is your own user id, which is also in `ALLOWED_USERS`;
   `PUID` is the user that runs relay; `RELAY_APPROVE_DIR` only if relay has it too.
3. `docker compose up -d --build`, then in relay `./build.sh approve test`: a test message with
   both buttons, and nothing behind it.

`docker compose logs omnimo` says `approve: on` or why it is off. How it works:
[ARCHITECTURE.md](ARCHITECTURE.md#deploy-approvals-internalapprove).

## Commands

```
/nimo <q> · /nimo -e <text> · /nimo --offline <q>
/note <text> · /note --new <text>
/event <text> · /event --list|--add|--edit|--close|--delete|--confirm|--cancel
/done [id] · /download [links] [--audio] [--history] · /stats · /help
/status        what relay builds, tests and deploys (only you, in your private chat)
/apps · /link <app> · /offer <app> · /back <app> · /restart <app> · /logs <app> · /clean
               passed on to relay (only you, in your private chat)
```

BotFather command list: see ARCHITECTURE.md. `/help` shows your own `persona/omnimo.md`, which an
update never changes: add the lines of `/status` and below there yourself, or restore the default.

## Development

```bash
go vet ./... && go test -race ./...
./scripts/gen-index.sh        # refresh the function index in ARCHITECTURE.md
```

## Security notes

- `.env` is git-ignored and excluded from the Docker build context; never commit it.
- Only the numeric Telegram user ids in `ALLOWED_USERS` can use the bot (usernames are ignored).
- The Telegram and Trove tokens are never logged.
- Deploy approvals: only your own id in your private chat; Omnimo sees offers read-only, writes
  answers, and has no Docker access. relay treats every answer as untrusted and checks it again.
- The container runs as `PUID:PGID` (not root), read-only, with all capabilities dropped.
- Without `NIMO_ONLINE_API_KEY` nothing is sent to an online AI. With it, notes, remembered facts and the words of
  `ai.private_words` never are; `ai.online.enabled: false` in `config/nimo.yml` switches it off.
- Rotate any token that was ever committed — git history keeps it.

## License

[MIT](LICENSE) © 2026 niharokz
