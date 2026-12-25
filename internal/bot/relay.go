package bot

import (
	"context"
	"log"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /apps /link /back /offer /restart /logs /clean ──────────────────────

// handleRelay passes a command on to relay, which does it and answers. The
// same check as for a deploy button, no AI.
func (b *Bot) handleRelay(_ context.Context, u platform.Update) {
	if !b.approve.Command(u) {
		log.Printf("bot: refused /%s of user id=%s in chat %s", u.Command, u.UserID, u.ChatID)
		b.deny(u)
	}
}
