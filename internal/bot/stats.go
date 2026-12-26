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

// deepseekUsageLine appends what the online AI cost this month, as Omnimo
// counts it (brain/budget.go), and DeepSeek's account balance to /stats.
// The balance is only asked for when DeepSeek is actually the
// configured online provider and an API key is set (there's otherwise
// nothing to query, or it's a different OpenAI-compatible provider that
// doesn't have this endpoint at all) — and on any failure (network, bad
// key, DeepSeek's API down) this is skipped silently rather than breaking
// the rest of /stats, since it's a nice-to-have, not core functionality.
func (b *Bot) deepseekUsageLine(ctx context.Context) string {
	spent := ""
	if b.cfg.OnlineReady() {
		s, err := b.brain.Spent()
		spent = fmt.Sprintf("\n🐳 Online AI this month: $%.2f of $%.2f, %d answers", s.USD, b.cfg.OnlineBudgetUSD(), s.Answers)
		if err != nil {
			spent = "\n⚠️ Online AI is off: I cannot read what it cost this month (" + err.Error() + ")"
		}
	}
	if b.cfg.OnlineProvider() != "deepseek" || b.cfg.OnlineAPIKey() == "" {
		return spent
	}
	bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	bal, err := deepseek.New(b.cfg).GetBalance(bctx)
	if err != nil || len(bal.BalanceInfos) == 0 {
		return spent
	}
	info := bal.BalanceInfos[0]
	status := "✅"
	if !bal.IsAvailable {
		status = "⚠️"
	}
	return spent + fmt.Sprintf("\n🐳 DeepSeek balance: %s %s %s", info.TotalBalance, info.Currency, status)
}
