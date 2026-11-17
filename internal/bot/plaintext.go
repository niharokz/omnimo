package bot

import (
	"context"
	"strings"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── Plain text + unknown ────────────────────────────────────────────────

func (b *Bot) handlePlainText(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		return // stay silent for unauthorised plain text, matching command behavior minus the noise
	}
	route := "nimo"
	for _, rule := range b.cfg.MessageRouting() {
		if rule.Default {
			route = rule.Route
			continue
		}
		if rule.Pattern != nil && rule.Pattern.MatchString(u.Text) {
			route = rule.Route
			break
		}
	}

	switch route {
	case "note":
		u.Args = strings.Fields(u.Text)
		b.handleNote(ctx, u)
	default:
		u.Args = strings.Fields(u.Text)
		b.handleNimo(ctx, u)
	}
}

func (b *Bot) handleUnknown(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		return // don't confirm the bot exists to strangers
	}
	_, _ = b.adapter.SendMessage(u.ChatID, "Unknown command. Try /help.", nil)
}
