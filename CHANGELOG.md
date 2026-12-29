# Changelog

## 1.4.6 - 2026-12-29

The file changes.txt no longer comes with an offer by itself. The button Details shows it when you want it.

- **Changed:** when a version changes something that decides what runs on your server, the message still says so. Details sends the
  summary and then the exact lines as a file, and both go together with the offer.

## 1.4.5 - 2026-12-29

Messages about builds are easier to read and move while something runs, and a question for you always comes with a sound.

- **New:** a small moving picture while an app is built, tested or waits. It rests when Telegram asks for fewer changes.
- **New:** names and versions in bold, green and blue buttons, and one plain sentence for how something ended.
- **New:** a [Try again] button when an update of Omnimo or Relay went back. Before, the text named a command that did nothing.
- **Fixed:** an offer and the question "It works" came without a sound, so an update could go back although you were there. The
  question comes once more, 5 minutes before the end.
- **Fixed:** old results and `changes.txt` files stayed in the chat. They go with their message, or when a newer result comes.
  It needs Relay 1.2.9; with an older one the messages stay as they were.
- The start message and `/help` read more simply.
- Ollama may use at most 512 processes.

## 1.4.4 - 2026-12-27

Nimo answers as before. Its container and Ollama now keep small logs and have limits, and Docker sees whether Ollama is well.

- **New:** Ollama has a health check (`ollama list`, once a minute), and both containers keep at most 3 log files of 10 MB.
- **New:** Omnimo may use at most 256 MB of memory and 128 processes. It needs about 15 MB.
- The image is called `omnimo:local`, before `omnimo-omnimo`. Another network than `homelab`: `OMNIMO_NETWORK` in `.env`.
- Ollama starts again with this update; its models stay.
- `docker-compose.yml`, `.env.example` and `Dockerfile`: a header with the date of the last change, and the same order and headings as the other apps.
- Code: one line above each long function says what it does.

## 1.4.3 - 2026-12-26

A red message about a failed test or deploy goes away by itself once that app works again, so only what is still wrong stays in the chat.

- **New:** an old failure message is deleted when the test passes, the deploy goes well or a newer version does. After 48 hours
  Telegram does not delete it any more: then it changes to "✅ Fixed". It needs Relay 1.2.4; with an older one all stays as it was.
- **New:** Relay's message now names the test or the download that failed.

## 1.4.2 - 2026-12-26

Omnimo is now free to use under the MIT licence, and every version gets a release page on GitLab and GitHub. Nimo itself is unchanged.

- **Licence:** MIT (`LICENSE`).
- **New:** a version's tag makes its release page, from its section in this file (`.gitlab-ci.yml`,
  `.github/workflows/release.yml`).
- **README:** what Omnimo is in one sentence, and the new logo.

## 1.4.1 - 2026-12-26

Nimo answers in seconds, looks in your events and notes, remembers the conversation, and saves "Dentist Friday 5pm" with one tap.

- **Answers.** DeepSeek first, Ollama if it fails. Before, the online AI was off and Ollama had only 15 seconds, too few
  for this kind of server. While Ollama works, you see that it does.
- **Your things.** "What is due this week?" and "What did I note about the bike?": plain code finds the lines, the AI only
  words the answer. The notes it used stand under it.
- **Follow-up questions** work: Nimo keeps the last 6 questions for an hour, in memory only.
- **New events.** Write "Dentist Friday 5pm" or `/event ...`, then tap Save or Cancel. It needs no AI. `/event --confirm` and
  `--cancel` still work.
- **What stays on the server**: notes, remembered facts, the briefing, and questions with a private word such as
  "password" or "bank" (`ai.private_words`). Only the question, the conversation, the persona text and matching events
  go to DeepSeek.
- **Limits.** Ollama may use 6 GB (was 12) and 3 cores, starts only if the server stays under 75 % of its memory, never
  while relay builds, tests or deploys, and leaves the memory after 2 minutes. The online AI may cost $2 a month; `/stats`
  shows it.
- **Fixed:** "today" was the day in UTC, whatever `TZ` said, also in the times of `/note`.
- **Settings:** `OLLAMA_MAX_GB` takes the place of `OLLAMA_MEM_LIMIT_GB`, which is not read any more; `OLLAMA_NUM_THREADS` is
  gone. `ai.online.auto_fallback` is gone. Nothing must be added to `.env`.

## 1.4.0 - 2026-12-25

Messages of relay look friendly: one message for each job that changes by itself, short results with buttons, no grey boxes.

- **Cards.** A test, its offer, the deploy and the release of the phone app are one message, edited in place without a
  sound, at most every 5 seconds. At the end it goes, and one short message comes: Download, Go back, Logs, Try again.
  These buttons are the commands `/link`, `/back`, `/logs` and `/offer`, with the same checks and the same question.
- **Your commands** get 👀 at once, then 👍 or 👎. The command and its answer go 10 minutes later. Results, failures,
  open questions, warnings and files stay.
- **Offers are shorter.** Names of files and the time limit are under Details. Every warning stays, with ⚠️.
- **Normal text** instead of code blocks. Only a word that could become a link, a mention or a command is inline code.
- **One emoji at the start**, always with the same meaning: 🧪 test, 🔨 build, 🚀 offer, ✅ good, ❌ failed, ⏳ waits,
  ↩️ went back, ⚠️ warning.
- **An update of relay or Omnimo** shows the minutes that are left for "It works".
- "Too many requests" from Telegram: Omnimo waits as long as it says, and nothing is lost. When an edit, a delete or a
  reaction fails, the result comes as a normal message.
- Works with an older relay as before: it has no cards, so each deploy has its progress message. No new setting.

## 1.3.0 - 2026-12-25

New commands for relay: /apps, /link, /back, /offer, /restart, /logs and /clean, only for you and without AI.

- **The commands** are passed on as one small file, `answers/<id>.ask`: a fixed word and the name of an
  app, never free text. relay checks it again, does it, and asks once more before it changes something.
  When relay is silent for more than 60 seconds, or too old, nothing is passed on and the answer says so.
- **Words on buttons** can come from relay, for example "Release", or "It works" and "Go back".
- **Files from relay**: a log, or a report "From Claude", comes as a document with a message without buttons.
- **A link can be tapped** when it stands alone on a line of a message without buttons. Everything else
  in relay's texts stays plain text, without a preview.
- Works with an older relay as before. No new setting, folder, port or token. Add the new lines to your
  own `persona/omnimo.md` if you want them in `/help`.

## 1.2.0

Deploy messages are short, a running deploy shows its steps in one message, and /status says what relay is doing.

- **Details button.** Sends the full changelog, file list and config change, as a file when they are
  too long. It answers nothing: the offer stays open. It has the same checks as Deploy.
- **Progress.** One message per deploy, edited when a step changes, else every 15 seconds, never twice
  within 3 seconds. After a restart Omnimo goes on with the same message. relay waits for none of it.
- **/status** shows what runs, what waits, and the last deploy and test. Plain code, no AI; only for
  you, in your private chat. When relay is silent for more than 60 seconds, it says so.
- **Sound** only for offers, the second question, results and problems. Progress, "approved",
  "cancelled" and "expired" are silent.
- **No links in relay's texts**: `README.md` stays a file name, there is no preview, and every
  character arrives unchanged.
- A tap during a deploy is answered with `Waiting: another deploy is running`, and counts afterwards.
- Works with an older relay as before, without Details, progress and status. No new setting,
  folder, port or token.

## 1.1.0

Deploy approvals: when relay (the build and deploy tool on the host) has a tested new version of
an app, Omnimo shows it with **Deploy** and **Cancel** and passes the tap back.

- **Omnimo only shows and passes on.** relay writes the text, decides, checks everything again and
  deploys. Omnimo gets two folders and nothing else: `offers` (read-only) and `answers`. No Docker
  access, no relay files, no deploy command.
- **Separate from the AI.** The buttons are handled in plain code (`internal/approve`) before every
  other button; the AI cannot create, see or answer an approval, and a typed text never counts.
- **Only you, only in your private chat.** `NOTIFY_CHAT_ID` must be your own user id and be in
  `ALLOWED_USERS`. Other allowed users, groups and old or used buttons are refused.
- relay's text is sent exactly as given; the full diff comes as a file before the buttons. When
  Telegram is not reachable, messages wait and are sent once, in order.
- New optional setting `RELAY_APPROVE_DIR`, the folder shared with relay. Without the folder
  Omnimo works as before.

## 1.0.2

Security and reliability pass. **Before upgrading:** `ALLOWED_USERS` must hold your numeric
Telegram id, and the data folder must belong to `PUID:PGID` (see README).

- **Bot token no longer reaches the logs.** Telegram URLs embed the token; the library's logger
  and every Telegram error are now scrubbed.
- **Access is by numeric user id only.** Usernames in `ALLOWED_USERS` are ignored (and warned
  about at startup); a refused user's id is logged. Strangers get no reply to unknown commands.
- **Container hardening.** Runs as `PUID:PGID` instead of root, read-only root filesystem, all
  capabilities dropped, `no-new-privileges`. Build on Go 1.26, run on Alpine 3.23.
  `OLLAMA_IMAGE_TAG` pins the Ollama image.
- **Online AI is opt-in.** `ai.online.auto_fallback` now defaults to `false`. Briefings and memory
  extraction never go online (briefings wrongly did when `ai.online.enabled` was true). Every
  online request is logged.
- **Commands run in parallel** (up to 8), so `/nimo --offline` no longer blocks `/note` or button
  taps. All Telegram HTTP calls have timeouts. `pending.json` is guarded by a lock.
- **Events:** an empty query can no longer close the first event; buttons and AI-staged deletes
  match the exact id only; AI edits/deletes must name an existing id; new events always get a
  non-empty, unique id (non-Latin titles included). `/event --delete` reports the id it closed.
- **Long messages** are split on whole characters (Hindi/emoji text is no longer rejected), and a
  long `/nimo --offline` answer continues in follow-up messages instead of being lost.
- **Outbox:** a sent message whose file can't be removed is never re-sent; briefing commentary no
  longer delays queued alerts.
- Small fixes: `omnimo ask -of` works; updates without a sender are ignored; Ollama list checks the
  HTTP status; DeepSeek retries 5xx and tolerates a trailing `/` in `base_url`; a lock file that
  can't be opened is reported as such, not as "busy". Removed dead code (`registry.go`,
  `formatGB`, `ReactionOfflineAck`, `ai.ErrUnavailable`).

## 1.0.1

- **No secrets, host paths or personal names in the repo.** All of them come from `.env`;
  the committed code, YAML and docs are generic.
- **One data directory.** Every file Omnimo writes lives under `/data` (host `${NOTE_PATH}/data`)
  with fixed names; the per-file `paths.*`, `outbox.dir` and `memory.ltm_file` YAML keys are gone.
- **Compose passes an explicit variable list** instead of `env_file: .env`, so a shared global
  `.env` no longer leaks other stacks' secrets into the container.
- **Personality is two editable markdown files** (`persona/nimo.md`, `persona/omnimo.md`) in the
  data directory, seeded from defaults embedded in the binary, live-reloaded on every message.
  `omnimo persona show|path|reset`. `help_text` moved out of YAML into `omnimo.md`.
- **Models:** `omnimo models list` shows installed models, fast/deep roles, missing and oversized
  models; `OLLAMA_MODEL_FAST` / `OLLAMA_MODEL_DEEP` / `OLLAMA_MEM_LIMIT_GB` in `.env` override YAML;
  `omnimo models update` with no name refreshes every configured model.
- `config/nimo.yml` and `config/omnimo.yml` are now the committed defaults (the `*.example`
  copies and the tracked live files are gone). `main.go` split into `health.go`, `models.go`,
  `persona.go`. Added `omnimo version`.
- Removed dead files: stub `download_cmd.go`/`events_cmd.go`, migration patch, empty dirs,
  duplicate env/config examples. Hardened `.gitignore`, added `.dockerignore`.
- ARCHITECTURE.md rewritten as a complete map (files, env vars, data files, function index).

## 1.0.0

- `/download` became a front-end for Trove; Omnimo no longer downloads anything itself.
