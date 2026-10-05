// Package bot wires config, the AI brain, events, persona, and the
// download manager to a platform.Adapter via platform.CommandHandlers.
// This is the only package that knows about all the pieces at once; it
// contains no platform-specific code (no Telegram types) and no AI-backend
// code (no HTTP calls) — just command logic.
//
// Each command's full handler chain lives in its own file (start.go,
// nimo.go, note.go, event.go, done.go, download.go, stats.go,
// plaintext.go); this file holds only the Bot type itself, wiring, and the
// cross-cutting bits every handler goes through (auth, the top-level
// callback dispatcher, panic recovery). helpers.go and router.go hold
// shared, stateless helpers used by more than one command file.
package bot

import (
	"context"
	"log"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/download"
	"gitlab.com/niharokz/omnimo/internal/events"
	"gitlab.com/niharokz/omnimo/internal/outbox"
	"gitlab.com/niharokz/omnimo/internal/persona"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

type Bot struct {
	cfg       *config.Config
	brain     *brain.Brain
	events    *events.Store
	persona   *persona.Persona
	downloads *download.Manager
	outbox    *outbox.Processor
	adapter   platform.Adapter

	// Per-user cooldown tracking for /nimo and /nimo --offline (§6b) — kept
	// in memory only, reset on restart, which is fine for a "slow down"
	// rate limit.
	cooldownMu      sync.Mutex
	lastNimo        map[string]time.Time
	lastNimoOffline map[string]time.Time
}

func New(cfg *config.Config, br *brain.Brain, adapter platform.Adapter) *Bot {
	eventStore := events.NewStore(cfg)
	p := persona.New(cfg, eventStore)
	b := &Bot{
		cfg:             cfg,
		brain:           br,
		events:          eventStore,
		persona:         p,
		adapter:         adapter,
		lastNimo:        map[string]time.Time{},
		lastNimoOffline: map[string]time.Time{},
	}
	b.downloads = download.NewManager(cfg, adapter)
	b.outbox = outbox.New(cfg, adapter, br, p)
	return b
}

// Start recovers persisted download jobs, starts download workers, starts
// the outbox delivery loop (next to the download workers — see
// internal/outbox), and blocks running the platform adapter until ctx is
// cancelled.
//
// Every handler is wrapped with panic recovery (§6a) here, in one place,
// rather than scattered through each command file: a panic anywhere in a
// handler is logged with its stack trace and answered with a generic
// apology instead of taking the whole bot process down.
func (b *Bot) Start(ctx context.Context) error {
	recovered := b.downloads.RecoverOnStartup()
	log.Printf("bot: recovered %d download job(s) from disk", recovered)
	b.downloads.StartWorkers(ctx, b.cfg.DownloadConcurrency())
	log.Printf("bot: started %d download worker(s)", b.cfg.DownloadConcurrency())

	b.outbox.Start(ctx)

	return b.adapter.Start(ctx, platform.CommandHandlers{
		OnStart:     b.recoverUpdate(b.handleStart),
		OnHelp:      b.recoverUpdate(b.handleHelp),
		OnNimo:      b.recoverUpdate(b.handleNimo),
		OnNote:      b.recoverUpdate(b.handleNote),
		OnEvent:     b.recoverUpdate(b.handleEvent),
		OnDone:      b.recoverUpdate(b.handleDone),
		OnDownload:  b.recoverUpdate(b.handleDownload),
		OnStats:     b.recoverUpdate(b.handleStats),
		OnPlainText: b.recoverUpdate(b.handlePlainText),
		OnUnknown:   b.recoverUpdate(b.handleUnknown),
		OnCallback:  b.recoverCallback(b.handleCallback),
	})
}

// recoverUpdate wraps a platform.Update handler with panic recovery: a
// panic is logged (with stack trace) and the user gets a short generic
// reply instead of the bot process crashing.
func (b *Bot) recoverUpdate(h func(context.Context, platform.Update)) func(context.Context, platform.Update) {
	return func(ctx context.Context, u platform.Update) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("bot: panic in handler for chat %s: %v\n%s", u.ChatID, r, debug.Stack())
				_, _ = b.adapter.SendMessage(u.ChatID, "⚠️ Something went wrong handling that — I logged it and I'm still here.", nil)
			}
		}()
		h(ctx, u)
	}
}

// recoverCallback is recoverUpdate's counterpart for callback-query
// handlers (inline button taps), which carry a platform.Callback instead
// of a platform.Update.
func (b *Bot) recoverCallback(h func(context.Context, platform.Callback)) func(context.Context, platform.Callback) {
	return func(ctx context.Context, cb platform.Callback) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("bot: panic in callback handler for chat %s: %v\n%s", cb.ChatID, r, debug.Stack())
				_, _ = b.adapter.SendMessage(cb.ChatID, "⚠️ Something went wrong handling that — I logged it and I'm still here.", nil)
			}
		}()
		h(ctx, cb)
	}
}

func (b *Bot) isAllowed(u platform.Update) bool {
	allowed := b.cfg.AllowedUsers()
	return allowed[u.Username] || allowed[u.UserID]
}

func (b *Bot) deny(u platform.Update) {
	_, _ = b.adapter.SendMessage(u.ChatID, "🚫 Not authorised.", nil)
}

// ── Callback queries: done:<id>, dl:<action>:<id> ───────────────────────

func (b *Bot) handleCallback(ctx context.Context, cb platform.Callback) {
	defer func() { _ = b.adapter.AnswerCallback(cb.CallbackID, "") }()

	allowed := b.cfg.AllowedUsers()
	if !allowed[cb.Username] && !allowed[cb.UserID] {
		return
	}

	switch {
	case strings.HasPrefix(cb.Data, "done:"):
		id := strings.TrimPrefix(cb.Data, "done:")
		closedID, err := b.events.Close(id)
		text := "Couldn't close that — it may already be closed."
		switch {
		case err != nil:
			text = eventsBusyText(err)
		case closedID != "":
			text = "✅ Closed " + closedID + "."
		}
		_, _ = b.adapter.SendMessage(cb.ChatID, text, nil)

	case strings.HasPrefix(cb.Data, "dl:"):
		b.handleDownloadCallback(ctx, cb)
	}
}
