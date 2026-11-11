# Changelog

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
