// Package bot wires config, the AI brain, events, persona, the outbox and
// the Trove client to a platform.Adapter via platform.CommandHandlers.
// This is the only package that knows about all the pieces at once; it
// contains no platform-specific code (no Telegram types) and no AI-backend
// code (no HTTP calls) — just command logic.
//
// Each command's full handler chain lives in its own file (start.go,
// nimo.go, note.go, event.go, done.go, download.go (Trove front-end), stats.go, status.go,
// relay.go, plaintext.go); this file holds only the Bot type itself, wiring, and the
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

	"gitlab.com/niharokz/omnimo/internal/approve"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/events"
	"gitlab.com/niharokz/omnimo/internal/outbox"
	"gitlab.com/niharokz/omnimo/internal/persona"
	"gitlab.com/niharokz/omnimo/internal/platform"
	"gitlab.com/niharokz/omnimo/internal/trove"
)

type Bot struct {
	cfg     *config.Config
	brain   *brain.Brain
	events  *events.Store
	persona *persona.Persona
	voice   *persona.Voice // the bot's own fixed messages (persona/omnimo.md)
	trove   *trove.Client  // /download is a front-end for Trove; Omnimo downloads nothing itself
	outbox  *outbox.Processor
	approve *approve.Courier // relay's deploy offers and the taps on them; nil if the platform has none
	adapter platform.Adapter

	// Per-user cooldown tracking for /nimo and /nimo --offline (§6b) — kept
	// in memory only, reset on restart, which is fine for a "slow down"
	// rate limit.
	cooldownMu      sync.Mutex
	lastNimo        map[string]time.Time
	lastNimoOffline map[string]time.Time

	chats *chats // the last questions and answers, so that a follow-up works
}

func New(cfg *config.Config, br *brain.Brain, adapter platform.Adapter) *Bot {
	eventStore := events.NewStore(cfg)
	p := persona.New(cfg, eventStore)
	b := &Bot{
		cfg:             cfg,
		brain:           br,
		events:          eventStore,
		persona:         p,
		voice:           persona.NewVoice(cfg),
		adapter:         adapter,
		lastNimo:        map[string]time.Time{},
		lastNimoOffline: map[string]time.Time{},
		chats:           newChats(cfg),
	}
	b.trove = trove.New(cfg.TroveURL(), cfg.TroveToken(),
		time.Duration(cfg.TroveTimeoutSeconds())*time.Second)
	b.outbox = outbox.New(cfg, adapter, br, p)
	b.approve = approve.New(cfg, adapter)
	return b
}

// Start starts the outbox delivery loop (see internal/outbox) and blocks
// running the platform adapter until ctx is cancelled.
//
// Every handler is wrapped with panic recovery (§6a) here, in one place,
// rather than scattered through each command file: a panic anywhere in a
// handler is logged with its stack trace and answered with a generic
// apology instead of taking the whole bot process down.
func (b *Bot) Start(ctx context.Context) error {
	log.Printf("bot: /download goes through Trove at %s", b.trove.BaseURL())

	b.outbox.Start(ctx)
	b.approve.Start(ctx)

	return b.adapter.Start(ctx, platform.CommandHandlers{
		OnStart:     b.recoverUpdate(b.handleStart),
		OnHelp:      b.recoverUpdate(b.handleHelp),
		OnNimo:      b.recoverUpdate(b.handleNimo),
		OnNote:      b.recoverUpdate(b.handleNote),
		OnEvent:     b.recoverUpdate(b.handleEvent),
		OnDone:      b.recoverUpdate(b.handleDone),
		OnDownload:  b.recoverUpdate(b.handleDownload),
		OnStats:     b.recoverUpdate(b.handleStats),
		OnStatus:    b.recoverUpdate(b.handleStatus),
		OnRelay:     b.recoverUpdate(b.handleRelay),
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
				_, _ = b.adapter.SendMessage(u.ChatID, b.voice.Text("error", nil), nil)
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
				_, _ = b.adapter.SendMessage(cb.ChatID, b.voice.Text("error", nil), nil)
			}
		}()
		h(ctx, cb)
	}
}

// isAllowed checks the numeric Telegram user id only — never the @username,
// which can be changed and re-claimed by someone else.
func (b *Bot) isAllowed(u platform.Update) bool {
	if u.UserID != "" && b.cfg.AllowedUsers()[u.UserID] {
		return true
	}
	log.Printf("bot: refused user id=%s (@%s) — add the id to ALLOWED_USERS to allow them", u.UserID, u.Username)
	return false
}

func (b *Bot) deny(u platform.Update) {
	_, _ = b.adapter.SendMessage(u.ChatID, b.voice.Text("denied", nil), nil)
}

// ── Callback queries: rl:… (approvals), ev:<save|cancel>:<code>, done:<id>, dl:<action>:<id> ─────

func (b *Bot) handleCallback(ctx context.Context, cb platform.Callback) {
	// Deploy approvals first and on their own: stricter checks, no AI.
	if approve.Owns(cb.Data) {
		b.approve.Tap(cb)
		return
	}
	if strings.HasPrefix(cb.Data, "ev:") && b.cfg.AllowedUsers()[cb.UserID] {
		b.handleEventCallback(cb)
		return
	}
	defer func() { _ = b.adapter.AnswerCallback(cb.CallbackID, "") }()

	if cb.UserID == "" || !b.cfg.AllowedUsers()[cb.UserID] {
		return
	}

	switch {
	case strings.HasPrefix(cb.Data, "done:"):
		id := strings.TrimPrefix(cb.Data, "done:")
		closedID, err := b.events.CloseExact(id)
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
