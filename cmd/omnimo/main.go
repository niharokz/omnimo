// Command omnimo is the single binary for both the bot service
// (`omnimo serve`) and the host-exposed CLI (`omnimo ask`, `omnimo models`).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/ai/providers/ollama"
	"gitlab.com/niharokz/omnimo/internal/bot"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/events"
	"gitlab.com/niharokz/omnimo/internal/outbox"
	"gitlab.com/niharokz/omnimo/internal/persona"
	"gitlab.com/niharokz/omnimo/internal/platform"
	"gitlab.com/niharokz/omnimo/internal/platform/adapters/discord"
	"gitlab.com/niharokz/omnimo/internal/platform/adapters/line"
	"gitlab.com/niharokz/omnimo/internal/platform/adapters/telegram"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "serve":
		cmdServe(os.Args[2:])
	case "ask":
		cmdAsk(os.Args[2:])
	case "notify":
		cmdNotify(os.Args[2:])
	case "models":
		cmdModels(os.Args[2:])
	case "health":
		cmdHealth(os.Args[2:])
	case "version":
		fmt.Println("omnimo (dev)")
	default:
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `omnimo — personal AI companion + chat bot

Usage:
  omnimo serve                     run the bot service (config: see below)
  omnimo ask [--offline] "<text>"  one-shot question from the host shell
  omnimo notify [--kind notice|alert] [--title T] "<text>"
                                    write a message into the outbox folder for
                                    Omnimo to deliver (replaces the old tel.sh);
                                    reads text from stdin if no argument given
  omnimo models list               list installed Ollama models
  omnimo models pull <name>        pull a model
  omnimo models rm <name>          remove a model
  omnimo models update <name>      re-pull a model (picks up upstream changes)
  omnimo health                    PASS/FAIL check: Ollama/disk/outbox/events; non-zero exit on failure

Config: two files, nimo.yml (AI/persona/memory/context) and omnimo.yml
(platform/paths/events/download/reactions/stats/routing), resolved as:
  - NIMO_CONFIG and/or OMNIMO_CONFIG set: used verbatim (unset one defaults)
  - only OMNIMO_CONFIG set: back-compat, that one file is loaded for both
  - neither set: /app/nimo.yml and /app/omnimo.yml`)
}

// ── serve ──────────────────────────────────────────────────────────────

func cmdServe(args []string) {
	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}
	cfg.Validate()

	ollamaClient := ollama.New(cfg)
	br := brain.New(cfg, ollamaClient)

	var adapter platform.Adapter
	switch cfg.PlatformActive() {
	case "telegram":
		token := cfg.TelegramBotToken()
		if token == "" {
			log.Fatal("omnimo: platform.active is \"telegram\" but TELEGRAM_BOT_TOKEN is not set")
		}
		adapter = telegram.New(token)
	case "discord":
		adapter = discord.New()
	case "line":
		adapter = line.New()
	default:
		log.Fatalf("omnimo: unknown platform.active %q", cfg.PlatformActive())
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if cfg.OllamaAutoPull() {
		go ensureModelsInBackground(ctx, cfg, ollamaClient, adapter)
	}

	b := bot.New(cfg, br, adapter)
	log.Printf("omnimo: starting on platform %q", adapter.Name())
	if err := b.Start(ctx); err != nil {
		log.Fatalf("omnimo: %v", err)
	}
}

// ensureModelsInBackground pulls any configured-but-missing models without
// blocking startup, respecting the RAM guard, and best-effort notifies the
// first allowed chat it can reach if something was skipped as too large.
// Serving continues on whatever model is already present throughout.
func ensureModelsInBackground(ctx context.Context, cfg *config.Config, client *ollama.Client, adapter platform.Adapter) {
	wanted := []string{cfg.ModelFast(), cfg.ModelDeep()}
	results := ollama.EnsureModels(ctx, client, wanted, cfg.OllamaMemLimitGB(), func(model string, p ollama.PullProgress) {
		log.Printf("omnimo: pulling %s: %s (%d/%d)", model, p.Status, p.Completed, p.Total)
	})
	for _, r := range results {
		switch r.Action {
		case "pulled", "size-unknown-pulling":
			log.Printf("omnimo: model %s ready (%s)", r.Model, r.Action)
		case "skipped-too-large":
			msg := fmt.Sprintf("⚠️ Configured model %s is ~%.1fGB — too large for the %.0fGB Ollama cap, so I didn't auto-pull it. Run `omnimo models pull %s` manually if you want to override.",
				r.Model, r.EstimatedGB, cfg.OllamaMemLimitGB(), r.Model)
			log.Println("omnimo: " + msg)
			notifyFirstAllowedUser(cfg, adapter, msg)
		case "pull-failed":
			log.Printf("omnimo: pulling %s failed: %v", r.Model, r.Err)
		}
	}
}

func notifyFirstAllowedUser(cfg *config.Config, adapter platform.Adapter, text string) {
	for userID := range cfg.AllowedUsers() {
		if _, err := adapter.SendMessage(userID, text, nil); err == nil {
			return
		}
	}
}

// ── ask ────────────────────────────────────────────────────────────────

func cmdAsk(args []string) {
	fs := flag.NewFlagSet("ask", flag.ExitOnError)
	offline := fs.Bool("offline", false, "Ollama-only, patient, streams progress to stdout")
	_ = fs.Bool("of", false, "alias for --offline")
	_ = fs.Parse(args)

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		fmt.Fprintln(os.Stderr, `Usage: omnimo ask [--offline] "<question>"`)
		os.Exit(1)
	}

	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}

	ollamaClient := ollama.New(cfg)
	br := brain.New(cfg, ollamaClient)
	eventStore := events.NewStore(cfg)
	p := persona.New(cfg, eventStore)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	system := p.BuildSystemPrompt("")

	if *offline {
		fmt.Println("🙈 thinking offline (Ollama only, up to 15 min)…")
		lastPrint := time.Now()
		text, err := br.AskStream(ctx, query, system, ai.TierDeep, func(acc string) {
			if time.Since(lastPrint) < 2*time.Second {
				return
			}
			lastPrint = time.Now()
			fmt.Print("\r\033[K" + preview(acc, 120))
		})
		fmt.Println()
		if err != nil {
			fmt.Fprintf(os.Stderr, "❌ %v\n", err)
			os.Exit(1)
		}
		fmt.Println(stripThinkingCLI(text))
		return
	}

	text, backend := br.Ask(ctx, query, system, ai.TierDeep, brain.ModeInteractive)
	fmt.Printf("[%s] %s\n", backend, text)
}

func preview(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func stripThinkingCLI(s string) string {
	// Minimal inline copy of bot.stripThinking to avoid importing the bot
	// package (which pulls in platform/adapter deps) just for this.
	for {
		start := strings.Index(s, "<think>")
		if start == -1 {
			break
		}
		end := strings.Index(s[start:], "</think>")
		if end == -1 {
			break
		}
		s = s[:start] + s[start+end+len("</think>"):]
	}
	return strings.TrimSpace(s)
}

// ── notify ─────────────────────────────────────────────────────────────
//
// Writes one message into the outbox folder for the running omnimo serve
// process to deliver — it never talks to Telegram itself. Replaces the old
// tel.sh push script:
//
//	alias tel='docker exec -i omnimo /app/omnimo notify'

func cmdNotify(args []string) {
	fs := flag.NewFlagSet("notify", flag.ExitOnError)
	kind := fs.String("kind", "notice", "notice | alert")
	title := fs.String("title", "", "short label (job name for alerts)")
	_ = fs.Parse(args)

	if *kind != "notice" && *kind != "alert" {
		fmt.Fprintf(os.Stderr, "omnimo notify: --kind must be notice or alert (got %q)\n", *kind)
		os.Exit(1)
	}

	text := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if text == "" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "omnimo notify: reading stdin: %v\n", err)
			os.Exit(1)
		}
		text = strings.TrimSpace(string(data))
	}
	if text == "" {
		fmt.Fprintln(os.Stderr, `Usage: omnimo notify [--kind notice|alert] [--title T] "<text>"`)
		os.Exit(1)
	}

	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}

	msg := outbox.Message{
		Version: outbox.Version,
		Kind:    *kind,
		Source:  "omnimo-cli",
		Title:   *title,
		Text:    text,
		Created: time.Now().Format(time.RFC3339),
	}
	if err := outbox.Write(cfg.OutboxDir(), msg); err != nil {
		fmt.Fprintf(os.Stderr, "omnimo notify: %v\n", err)
		os.Exit(1)
	}
}

// ── models ─────────────────────────────────────────────────────────────

func cmdModels(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: omnimo models <list|pull|rm|update> [name]")
		os.Exit(1)
	}

	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}
	client := ollama.New(cfg)
	ctx := context.Background()

	switch args[0] {
	case "list":
		models, err := client.ListModels(ctx)
		if err != nil {
			log.Fatalf("omnimo: %v", err)
		}
		if len(models) == 0 {
			fmt.Println("No models installed.")
			return
		}
		for _, m := range models {
			fmt.Printf("%-40s %8.2f GB   %s\n", m.Name, float64(m.Size)/(1024*1024*1024), m.ModifiedAt.Format("2006-01-02 15:04"))
		}

	case "pull", "update":
		if len(args) < 2 {
			log.Fatalf("Usage: omnimo models %s <name>", args[0])
		}
		name := args[1]
		fmt.Printf("Pulling %s...\n", name)
		err := client.Pull(ctx, name, func(p ollama.PullProgress) {
			if p.Total > 0 {
				fmt.Printf("\r\033[K%s: %s (%.1f%%)", name, p.Status, 100*float64(p.Completed)/float64(p.Total))
			} else {
				fmt.Printf("\r\033[K%s: %s", name, p.Status)
			}
		})
		fmt.Println()
		if err != nil {
			log.Fatalf("omnimo: pull failed: %v", err)
		}
		fmt.Println("Done.")

	case "rm":
		if len(args) < 2 {
			log.Fatalf("Usage: omnimo models rm <name>")
		}
		if err := client.Delete(ctx, args[1]); err != nil {
			log.Fatalf("omnimo: %v", err)
		}
		fmt.Println("Removed.")

	default:
		fmt.Fprintln(os.Stderr, "Usage: omnimo models <list|pull|rm|update> [name]")
		os.Exit(1)
	}
}

// ── health ─────────────────────────────────────────────────────────────
//
// Dependency-light on purpose — it's meant to be polled by the user's own
// dashboard/monitoring script, so it avoids pulling in anything beyond
// net/http and syscall. Checks Ollama reachability and disk free space on
// the download destination; prints a short PASS/FAIL report and exits
// non-zero if anything fails.

func cmdHealth(args []string) {
	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}

	ok := true

	// Print the resolved paths first — the most common "it's not working"
	// report turns out to be a stale omnimo.yml/docker-compose.yml pointing
	// at a path that isn't actually mounted (or isn't where the data really
	// lives), not a code bug. Seeing these up front makes that obvious.
	fmt.Println("paths:")
	fmt.Printf("  events:      %s\n", cfg.EventsFile())
	fmt.Printf("  persona:     %s\n", cfg.PersonaFile())
	fmt.Printf("  note_file:   %s\n", cfg.NoteFile())
	fmt.Printf("  notes_dir:   %s\n", cfg.NotesDir())
	fmt.Printf("  outbox.dir:  %s\n", cfg.OutboxDir())
	fmt.Printf("  download.dir: %s\n", cfg.DownloadDir())
	if _, err := os.Stat(cfg.EventsFile()); err != nil {
		fmt.Printf("  (note: %s does not exist at that path — check the mount and paths.events in omnimo.yml)\n", cfg.EventsFile())
	}
	fmt.Println()

	if err := checkOllama(cfg.OllamaHost()); err != nil {
		fmt.Printf("FAIL  ollama: %v\n", err)
		ok = false
	} else {
		fmt.Println("PASS  ollama: reachable")
	}

	if freeGB, totalGB, err := checkDiskSpace(cfg.DownloadDir()); err != nil {
		fmt.Printf("FAIL  disk (%s): %v\n", cfg.DownloadDir(), err)
		ok = false
	} else {
		fmt.Printf("PASS  disk (%s): %.1f / %.1f GB free\n", cfg.DownloadDir(), freeGB, totalGB)
	}

	if outboxOK, msg := checkOutbox(cfg); !outboxOK {
		fmt.Printf("FAIL  outbox: %s\n", msg)
		ok = false
	} else {
		fmt.Printf("PASS  outbox: %s\n", msg)
	}

	if eventsOK, msg := checkEvents(cfg); !eventsOK {
		fmt.Printf("FAIL  events: %s\n", msg)
		ok = false
	} else {
		fmt.Printf("PASS  events: %s\n", msg)
	}

	if !ok {
		os.Exit(1)
	}
}

// checkOutbox fails if any *.json in outbox.dir is older than 1 hour (a
// stuck delivery — the poll loop should have picked it up long since) or
// if outbox.dir/failed has anything newer than 24h (a recent delivery
// failure worth looking at).
func checkOutbox(cfg *config.Config) (ok bool, msg string) {
	dir := cfg.OutboxDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return true, "not created yet"
		}
		return false, err.Error()
	}

	now := time.Now()
	var stuck []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > time.Hour {
			stuck = append(stuck, e.Name())
		}
	}
	sort.Strings(stuck)

	var recentFailed int
	if failedEntries, err := os.ReadDir(filepath.Join(dir, "failed")); err == nil {
		for _, e := range failedEntries {
			if e.IsDir() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			if now.Sub(info.ModTime()) < 24*time.Hour {
				recentFailed++
			}
		}
	}

	if len(stuck) == 0 && recentFailed == 0 {
		return true, "no stuck or recently failed deliveries"
	}
	var parts []string
	if len(stuck) > 0 {
		parts = append(parts, fmt.Sprintf("%d stuck >1h (oldest: %s)", len(stuck), stuck[0]))
	}
	if recentFailed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed in the last 24h", recentFailed))
	}
	return false, strings.Join(parts, "; ")
}

// checkEvents fails only if paths.events exists but doesn't parse — a
// missing file is fine (first run / nothing written yet).
func checkEvents(cfg *config.Config) (ok bool, msg string) {
	path := cfg.EventsFile()
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return true, "not created yet"
		}
		return false, err.Error()
	}
	if _, err := events.NewStore(cfg).Load(); err != nil {
		return false, err.Error()
	}
	return true, "parses OK"
}

func checkOllama(host string) error {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(strings.TrimRight(host, "/") + "/api/tags")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func checkDiskSpace(path string) (freeGB, totalGB float64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, err
	}
	const gb = 1024 * 1024 * 1024
	blockSize := float64(stat.Bsize)
	totalGB = float64(stat.Blocks) * blockSize / gb
	freeGB = float64(stat.Bfree) * blockSize / gb
	return freeGB, totalGB, nil
}
