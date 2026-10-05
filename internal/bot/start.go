package bot

import (
	"context"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /start, /help ───────────────────────────────────────────────────────

func (b *Bot) handleStart(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}
	_, _ = b.adapter.SendMessage(u.ChatID, "Hey, I'm Nimo. Send /help to see what I can do.", nil)
}

func (b *Bot) handleHelp(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}
	text := b.cfg.HelpText()
	if text == "" {
		text = "No help text configured yet — add one under help_text in omnimo.yml."
	}
	_, _ = b.adapter.SendMessage(u.ChatID, text, nil)
}
