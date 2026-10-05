package bot

import (
	"context"
	"fmt"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai/providers/deepseek"
	"gitlab.com/niharokz/omnimo/internal/platform"
	"gitlab.com/niharokz/omnimo/internal/stats"
)

// ── /stats ──────────────────────────────────────────────────────────────

func (b *Bot) handleStats(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}
	report := stats.Collect([]string{"/"})
	text := report.Format() + b.deepseekUsageLine(ctx)
	sent, err := b.adapter.SendMessage(u.ChatID, text, nil)
	if err != nil {
		return
	}
	if reaction := b.cfg.ReactionStatsAck(); reaction != "" {
		_ = b.adapter.SetReaction(u.ChatID, sent.MessageID, reaction)
	}
}

// deepseekUsageLine appends DeepSeek's account balance to /stats. DeepSeek's
// API exposes no token-usage history, only a live balance, so that's what
// "usage" means here. Only attempted when DeepSeek is actually the
// configured online provider and an API key is set (there's otherwise
// nothing to query, or it's a different OpenAI-compatible provider that
// doesn't have this endpoint at all) — and on any failure (network, bad
// key, DeepSeek's API down) this is skipped silently rather than breaking
// the rest of /stats, since it's a nice-to-have, not core functionality.
func (b *Bot) deepseekUsageLine(ctx context.Context) string {
	if b.cfg.OnlineProvider() != "deepseek" || b.cfg.OnlineAPIKey() == "" {
		return ""
	}
	bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	bal, err := deepseek.New(b.cfg).GetBalance(bctx)
	if err != nil || len(bal.BalanceInfos) == 0 {
		return ""
	}
	info := bal.BalanceInfos[0]
	status := "✅"
	if !bal.IsAvailable {
		status = "⚠️"
	}
	return fmt.Sprintf("\n🐳 DeepSeek balance: %s %s %s", info.TotalBalance, info.Currency, status)
}
