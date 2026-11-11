package bot

import (
	"context"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /start, /help ───────────────────────────────────────────────────────
//
// Both texts live in <data>/persona/omnimo.md (sections "start" and "help"),
// not in code or YAML — edit that file to change what the bot says.

func (b *Bot) handleStart(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}
	_, _ = b.adapter.SendMessage(u.ChatID, b.voice.Text("start", nil), nil)
}

func (b *Bot) handleHelp(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}
	_, _ = b.adapter.SendMessage(u.ChatID, b.voice.Text("help", nil), nil)
}
