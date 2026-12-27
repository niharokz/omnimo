package bot

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /nimo, /nimo -e, /nimo --offline ───────────────────────────────────

// handleNimo answers a question to the assistant, with the persona and what it remembers.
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

	b.answer(ctx, u, query)
}

// answer is a question to Nimo: the code finds the events and notes that
// belong to it, the online AI answers, or Ollama if it must stay here or the
// online AI does not answer.
func (b *Bot) answer(ctx context.Context, u platform.Update, query string) {
	who := u.ChatID + "/" + u.UserID
	turns := b.chats.recent(who)
	k := b.know(query, time.Now())
	if k.askNotes && len(k.notes) == 0 && len(k.events) == 0 {
		text := "I found nothing in your notes."
		if k.about != "" {
			text = "I found nothing about “" + k.about + "” in your notes."
		}
		_, _ = b.adapter.SendMessage(u.ChatID, text, nil)
		return
	}
	private := k.private() || followsPrivate(turns, query)

	// Ollama needs a minute or more: say so, and show what was found already.
	status, interval, last := "", time.Duration(b.cfg.OllamaEditIntervalSeconds())*time.Second, time.Now()
	found := k.found()
	head := func(s string) string {
		if found == "" {
			return s
		}
		return found + "\n\n" + s
	}
	a := b.brain.Answer(ctx, brain.Question{
		Prompt: query, Tier: ai.TierDeep, Private: private,
		System: b.persona.BuildOnlinePrompt(k.public()), History: public(turns),
		PrivateSystem: b.localPrompt(k), PrivateHistory: local(turns),
		OnLocal: func(why string) {
			if m, err := b.adapter.SendMessage(u.ChatID, head(strings.TrimSpace(why+" 🙈 I think here on the server, this takes a minute or more…")), nil); err == nil {
				status = m.MessageID
			}
		},
		OnChunk: func(text string) {
			if status != "" && time.Since(last) >= interval {
				last = time.Now()
				_ = b.adapter.EditMessage(u.ChatID, status, head("🙈 "+tailBytes(text, 2500)+" …"), nil)
			}
		},
	})
	text := plainText(stripThinking(a.Text))
	if a.Err != nil {
		log.Printf("bot: /nimo: %v", a.Err)
		text = head("⚠️ " + a.Err.Error())
	} else if len(k.notes) > 0 {
		text += "\n\n" + found // to check the answer against
	}

	sent := platform.Message{ChatID: u.ChatID, MessageID: status}
	if status == "" || b.adapter.EditMessage(u.ChatID, status, text, nil) != nil {
		var err error
		if sent, err = b.adapter.SendMessage(u.ChatID, text, nil); err != nil {
			return
		}
	}
	if a.Err != nil {
		return
	}
	if reaction := b.cfg.BackendEmoji(a.Backend); reaction != "" {
		_ = b.adapter.SetReaction(u.ChatID, sent.MessageID, reaction)
	} else {
		log.Printf("bot: no reaction configured for backend=%q — check ai.backend_emoji in nimo.yml", a.Backend)
	}
	b.chats.add(who, query, plainText(stripThinking(a.Text)), a.Private)
	if worthRemembering(query) && !b.brain.IsPrivate(query) {
		go b.extractAndStoreFact(query, a.Text)
	}
}

// localPrompt is what Ollama is told: events, notes and facts.
func (b *Bot) localPrompt(k known) string {
	if len(k.facts) > 0 {
		return b.persona.BuildFactsPrompt(k.all(), k.facts)
	}
	return b.persona.BuildSystemPrompt(k.all())
}

var aboutMeRe = regexp.MustCompile(`(?i)\b(?:i|i'm|im|i've|my|me|mine)\b`)

// questionRe: a question asks for something, it does not tell it.
var questionRe = regexp.MustCompile(`(?i)\?\s*$|^\s*(?:and\s+)?(?:what|when|where|who|whose|why|how|which|do|does|did|is|are|was|were|am|can|could|will|would|should|have|has|tell|show|list|give|explain)\b`)

// worthRemembering: only a message about you can have a fact about you, and
// each look for one costs the server half a minute.
func worthRemembering(query string) bool {
	return aboutMeRe.MatchString(query) && len(strings.Fields(query)) >= 4 && !questionRe.MatchString(query)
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

	who := u.ChatID + "/" + u.UserID
	raw, err := b.brain.AskStream(ctx, ai.Request{System: b.localPrompt(b.know(query, time.Now())),
		History: local(b.chats.recent(who)), Prompt: query, Tier: ai.TierDeep}, onChunk)
	if err != nil {
		_ = b.adapter.EditMessage(u.ChatID, status.MessageID, "⚠️ "+err.Error(), nil)
		return
	}

	final := strings.TrimSpace(stripThinking(raw))
	if final == "" {
		final = "(empty response)"
	}
	b.chats.add(who, query, final, true) // asked for here, so it stays here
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
	// Ollama only: memory extraction never goes online.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// Not worth waiting for: a busy server means no fact this time.
	raw, err := b.brain.Background(ctx, ai.Request{System: system, Tier: ai.TierFast, JSON: true, MaxTokens: 120,
		Prompt: fmt.Sprintf("User: %s\nNimo: %s", query, headBytes(response, turnBytes))}, false)
	if err != nil {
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
	b.changeEvent(ctx, u, query, "")
}
