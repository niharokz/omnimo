// Command omnimo is the single binary for both the bot service
// (`omnimo serve`) and the host-exposed CLI (`omnimo ask`, `omnimo models`).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no time zones: without it, "today" would be the day in UTC
	"unicode/utf8"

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
	"gitlab.com/niharokz/omnimo/internal/version"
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
	case "persona":
		cmdPersona(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println("omnimo " + version.Version)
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
  omnimo models list               installed Ollama models, which are fast/deep, what is missing
  omnimo models pull <name>        pull a model
  omnimo models rm <name>          remove a model
  omnimo models update [name]      re-pull a model (no name: every configured model)
  omnimo persona show [nimo|omnimo]  print the persona file as it is used right now
  omnimo persona path              where the persona files live (edit them there; live, no restart)
  omnimo persona reset <nimo|omnimo> restore a persona file to the shipped default (keeps a .bak)
  omnimo health                    PASS/FAIL check: Ollama/Trove/outbox/events; non-zero exit on failure
  omnimo version                   print the version

Settings come from .env (secrets, user name, model names, data dir) plus two
YAML files of behaviour: NIMO_CONFIG (default /app/nimo.yml) and
OMNIMO_CONFIG (default /app/omnimo.yml). See .env.example and ARCHITECTURE.md.`)
}

// ── serve ──────────────────────────────────────────────────────────────

// cmdServe sets everything up and runs the bot until a stop signal.
func cmdServe(args []string) {
	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}
	cfg.Validate()

	if created, err := persona.Seed(cfg); err != nil {
		log.Printf("omnimo: seeding persona files: %v", err)
	} else {
		for _, p := range created {
			log.Printf("omnimo: created default persona file %s — edit it to change my personality", p)
		}
	}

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
	log.Printf("omnimo %s: starting on platform %q", version.Version, adapter.Name())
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

// cmdAsk answers one question in the terminal; --offline uses only Ollama.
func cmdAsk(args []string) {
	fs := flag.NewFlagSet("ask", flag.ExitOnError)
	offline := fs.Bool("offline", false, "Ollama-only, patient, streams progress to stdout")
	offlineShort := fs.Bool("of", false, "alias for --offline")
	_ = fs.Parse(args)
	*offline = *offline || *offlineShort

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

	if *offline {
		fmt.Println("🙈 thinking offline (Ollama only, up to 15 min)…")
		lastPrint := time.Now()
		text, err := br.AskStream(ctx, ai.Request{System: p.BuildSystemPrompt(""), Prompt: query, Tier: ai.TierDeep}, func(acc string) {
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

	a := br.Answer(ctx, brain.Question{Prompt: query, Tier: ai.TierDeep,
		System: p.BuildOnlinePrompt(""), PrivateSystem: p.BuildSystemPrompt(""),
		OnLocal: func(why string) {
			fmt.Fprintln(os.Stderr, strings.TrimSpace(why+" 🙈 thinking on the server, this takes a minute or more…"))
		}})
	if a.Err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", a.Err)
		os.Exit(1)
	}
	fmt.Printf("[%s] %s\n", a.Backend, a.Text)
}

// preview is the last n bytes of s, starting on a whole character.
func preview(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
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

// cmdNotify puts one message into the outbox.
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
