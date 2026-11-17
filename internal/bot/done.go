package bot

import (
	"context"
	"strings"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /done ─────────────────────────────────────────────────────────────────

func (b *Bot) handleDone(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}
	query := strings.TrimSpace(strings.Join(u.Args, " "))
	if query != "" {
		b.closeEvent(u, query)
		return
	}

	active := b.events.LoadOrEmpty().Active
	if len(active) == 0 {
		_, _ = b.adapter.SendMessage(u.ChatID, "No active events to close.", nil)
		return
	}
	const maxButtons = 15
	var rows [][]platform.Button
	for _, e := range active {
		if len(rows) >= maxButtons {
			break
		}
		if e.ID == "" {
			continue // can't be addressed by a button; close it by title
		}
		rows = append(rows, []platform.Button{{Label: e.Title, CallbackData: "done:" + e.ID}})
	}
	_, _ = b.adapter.SendMessage(u.ChatID, "Tap one to close it:", &platform.Keyboard{Rows: rows})
}
