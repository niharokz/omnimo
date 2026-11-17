package bot

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /nimo, /nimo -e, /nimo --offline ───────────────────────────────────

func (b *Bot) handleNimo(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}

	if reaction := b.cfg.ReactionNimoAck(); reaction != "" && u.MessageID != "" {
		_ = b.adapter.SetReaction(u.ChatID, u.MessageID, reaction)
	}

	args := append([]string{}, u.Args...)

	offline := false
	if len(args) > 0 && (args[0] == "-of" || args[0] == "--offline") {
		offline = true
		args = args[1:]
	}

	editMode := false
	if len(args) > 0 && (args[0] == "-e" || args[0] == "--edit") {
		editMode = true
		args = args[1:]
	}

	if wait := b.checkCooldown(u.UserID, offline); wait > 0 {
		_, _ = b.adapter.SendMessage(u.ChatID, b.voice.Text("slowdown", map[string]string{"seconds": strconv.Itoa(int(wait.Seconds() + 0.999))}), nil)
		return
	}

	query := strings.TrimSpace(strings.Join(args, " "))
	if query == "" {
		hint := "/nimo what events do I have today?"
		switch {
		case offline:
			hint = "/nimo --offline explain how the taskmaster cron pipeline works"
		case editMode:
			hint = "/nimo -e add 3k run tomorrow 7am JP Nagar"
		}
		_, _ = b.adapter.SendMessage(u.ChatID, "Ask me something!\ne.g. "+hint, nil)
		return
	}

	if offline {
		b.handleNimoOffline(ctx, u, query)
		return
	}
	if editMode {
		b.handleNimoEdit(ctx, u, query)
		return
	}

	extra := b.gatherContext(query)
	text, backend := b.brain.Ask(ctx, query, b.persona.BuildSystemPrompt(extra), ai.TierDeep, brain.ModeInteractive)

	sent, err := b.adapter.SendMessage(u.ChatID, text, nil)
	if err != nil {
		return
	}
	if reaction := b.cfg.BackendEmoji(backend); reaction != "" {
		_ = b.adapter.SetReaction(u.ChatID, sent.MessageID, reaction)
	} else {
		log.Printf("bot: no reaction configured for backend=%q — check ai.backend_emoji in nimo.yml", backend)
	}

	if backend != "none" {
		go b.extractAndStoreFact(query, text)
	}
}

// checkCooldown enforces the per-user cooldown on /nimo (and a separate,
// longer one for /nimo --offline, since that call is far more expensive).
// Returns how much longer the caller must wait, or 0 if the call is
// allowed (which also records this call's timestamp).
func (b *Bot) checkCooldown(userID string, offline bool) time.Duration {
	window := time.Duration(b.cfg.NimoCooldownSeconds()) * time.Second
	bucket := b.lastNimo
	if offline {
		window = time.Duration(b.cfg.NimoOfflineCooldownSeconds()) * time.Second
		bucket = b.lastNimoOffline
	}
	if window <= 0 {
		return 0
	}

	b.cooldownMu.Lock()
	defer b.cooldownMu.Unlock()

	now := time.Now()
	if last, ok := bucket[userID]; ok {
		if elapsed := now.Sub(last); elapsed < window {
			return window - elapsed
		}
	}
	bucket[userID] = now
	return 0
}

func (b *Bot) handleNimoOffline(ctx context.Context, u platform.Update, query string) {
	extra := b.gatherContext(query)
	system := b.persona.BuildSystemPrompt(extra)

	status, err := b.adapter.SendMessage(u.ChatID, "🙈 thinking offline (Ollama only, up to 15 min)…", nil)
	if err != nil {
		return
	}

	lastEdit := time.Time{}
	interval := time.Duration(b.cfg.OllamaEditIntervalSeconds()) * time.Second

	onChunk := func(accumulated string) {
		if time.Since(lastEdit) < interval {
			return
		}
		lastEdit = time.Now()
		_ = b.adapter.EditMessage(u.ChatID, status.MessageID, "🙈 …\n\n"+tailBytes(accumulated, 3500), nil)
	}

	raw, err := b.brain.AskStream(ctx, query, system, ai.TierDeep, onChunk)
	if err != nil {
		_ = b.adapter.EditMessage(u.ChatID, status.MessageID, fmt.Sprintf("❌ Offline answer failed: %v", err), nil)
		return
	}

	final := strings.TrimSpace(stripThinking(raw))
	if final == "" {
		final = "(empty response)"
	}
	// A long answer is split by the adapter: first part here, rest as new messages.
	if err := b.adapter.EditMessage(u.ChatID, status.MessageID, final, nil); err != nil {
		log.Printf("bot: /nimo --offline: delivering the answer: %v", err)
		_, _ = b.adapter.SendMessage(u.ChatID, final, nil)
	}
	if reaction := b.cfg.BackendEmoji("ollama"); reaction != "" {
		_ = b.adapter.SetReaction(u.ChatID, status.MessageID, reaction)
	}
}

func (b *Bot) extractAndStoreFact(query, response string) {
	system := `Extract one durable personal fact (goal, preference, recurring struggle) ` +
		`from this exchange, if any. Respond ONLY with JSON: ` +
		`{"has_fact": true|false, "key": "...", "value": "..."}. No explanation.`
	// Background mode = local Ollama only: memory extraction never goes online.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	raw, backend := b.brain.Ask(ctx, fmt.Sprintf("User: %s\nNimo: %s", query, response), system, ai.TierFast, brain.ModeBackground)
	if backend == "none" {
		return
	}
	key, value, hasFact := parseFactJSON(raw)
	if hasFact && key != "" && value != "" {
		if err := b.persona.AppendFact(key, value, "chat"); err != nil {
			log.Printf("bot: appending fact failed: %v", err)
		}
	}
}

// ── /nimo -e <natural language> — parse into an add/edit/delete intent ──

func (b *Bot) handleNimoEdit(ctx context.Context, u platform.Update, query string) {
	intent, ok := b.parseEditIntent(ctx, query)
	if !ok {
		_, _ = b.adapter.SendMessage(u.ChatID,
			"Couldn't parse that. Try:\n"+
				"/nimo -e add dentist 15 July 10am\n"+
				"/nimo -e delete birthday-mother\n"+
				"/nimo -e change marathon priority to high", nil)
		return
	}

	const confirmHint = "\n\nReply /event --confirm to save or /event --cancel to discard."

	switch intent.Action {
	case "add":
		_ = b.events.SetPending(u.UserID, intent)
		preview := b.events.FormatPreview(intent.Event)
		_, _ = b.adapter.SendMessage(u.ChatID, "Here's what I'll add:\n\n```\n"+preview+"\n```"+confirmHint, nil)

	case "edit":
		if intent.ID == "" || intent.Field == "" || intent.Value == "" {
			_, _ = b.adapter.SendMessage(u.ChatID, "Couldn't figure out what to edit — I need an existing id (see /event --list), a field and a value.", nil)
			return
		}
		_ = b.events.SetPending(u.UserID, intent)
		_, _ = b.adapter.SendMessage(u.ChatID,
			fmt.Sprintf("I'll update `%s` — set `%s` to `%s`.%s", intent.ID, intent.Field, intent.Value, confirmHint), nil)

	case "delete":
		if intent.ID == "" {
			_, _ = b.adapter.SendMessage(u.ChatID, "Which event? I couldn't match that to an existing id — see /event --list.", nil)
			return
		}
		_ = b.events.SetPending(u.UserID, intent)
		_, _ = b.adapter.SendMessage(u.ChatID, fmt.Sprintf("I'll delete `%s`.%s", intent.ID, confirmHint), nil)

	default:
		_, _ = b.adapter.SendMessage(u.ChatID, "Unknown action. Try add, edit, or delete.", nil)
	}
}
