package bot

import (
	"context"
	"log"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /status ─────────────────────────────────────────────────────────────

// handleStatus shows what relay is doing. Only the owner sees it, and only
// in the private chat: the same check as for a deploy button, no AI.
func (b *Bot) handleStatus(_ context.Context, u platform.Update) {
	if !b.approve.Status(u) {
		log.Printf("bot: refused /status of user id=%s in chat %s", u.UserID, u.ChatID)
		b.deny(u)
	}
}
