package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/events"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// parseEditIntent asks the fast-tier model to turn natural language into a
// structured add/edit/delete intent, mirroring the Python version's
// events.parse_edit_intent. It lives here rather than in nimo.go because
// it's genuinely shared — both /nimo -e (nimo.go's handleNimoEdit) and
// /event --add/--edit call into it — and the logic itself is about the
// events schema, not about /nimo.
func (b *Bot) parseEditIntent(ctx context.Context, query string) (events.PendingIntent, bool) {
	today := time.Now().Format("2006-01-02")
	var existing []string
	for _, e := range b.events.LoadOrEmpty().Active {
		existing = append(existing, e.ID)
	}

	system := "You are a data parser for an events YAML file. Parse the user's request into a JSON object.\n" +
		"Respond with ONLY a JSON object — no explanation, no markdown.\n\n" +
		`For 'add': {"action":"add", "id":"kebab-slug", "title":"...", "date":"YYYY-MM-DD", ` +
		`"status":"open|pending|closed", "frequency":"none|daily|weekly|monthly|yearly", ` +
		`"priority":"low|normal|high", "tags":null, "last_done":null, "note":null}` + "\n" +
		`For 'edit': {"action":"edit", "id":"existing-event-id", "field":"field_name", "value":"new_value"}` + "\n" +
		`For 'delete': {"action":"delete", "id":"existing-event-id"}` + "\n\n" +
		fmt.Sprintf("Today is %s.\n", today) +
		fmt.Sprintf("Existing event IDs: %v\n", existing) +
		"Match delete/edit targets against existing IDs by title similarity if needed."

	raw, _ := b.brain.Ask(ctx, query, system, ai.TierFast, brain.ModeInteractive)
	obj, ok := extractJSON(raw)
	if !ok {
		return events.PendingIntent{}, false
	}

	intent := events.PendingIntent{
		Action: asString(obj["action"]),
		ID:     asString(obj["id"]),
		Field:  asString(obj["field"]),
		Value:  asString(obj["value"]),
	}
	// Edit/delete must name an event that really exists (the model can
	// invent ids); an unknown id is blanked so callers ask again.
	if (intent.Action == "edit" || intent.Action == "delete") && !b.events.HasActive(intent.ID) {
		intent.ID = ""
	}
	if intent.Action == "add" {
		intent.ID = events.SlugID(asString(obj["id"]), asString(obj["title"]))
		intent.Event = events.Event{
			ID:        intent.ID,
			Title:     asString(obj["title"]),
			Date:      asString(obj["date"]),
			Status:    asString(obj["status"]),
			Frequency: asString(obj["frequency"]),
			Priority:  asString(obj["priority"]),
			Tags:      asString(obj["tags"]),
			Note:      asString(obj["note"]),
		}
	}
	return intent, true
}

// ── /event, /e ────────────────────────────────────────────────────────────

func (b *Bot) handleEvent(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}
	if len(u.Args) == 0 {
		_, _ = b.adapter.SendMessage(u.ChatID, b.events.ListActiveText(), nil)
		return
	}

	sub := u.Args[0]
	rest := strings.TrimSpace(strings.Join(u.Args[1:], " "))

	switch sub {
	case "--list":
		_, _ = b.adapter.SendMessage(u.ChatID, b.events.ListActiveText(), nil)

	case "--add":
		intent, ok := b.parseEditIntent(ctx, rest)
		if !ok || intent.Action != "add" {
			_, _ = b.adapter.SendMessage(u.ChatID, "Couldn't parse that into a new event.", nil)
			return
		}
		_ = b.events.SetPending(u.UserID, intent)
		preview := b.events.FormatPreview(intent.Event)
		_, _ = b.adapter.SendMessage(u.ChatID, "Here's what I'll add:\n\n```\n"+preview+"\n```\n\nReply /event --confirm or /event --cancel.", nil)

	case "--edit":
		intent, ok := b.parseEditIntent(ctx, rest)
		if !ok || intent.Action != "edit" || intent.ID == "" || intent.Field == "" || intent.Value == "" {
			_, _ = b.adapter.SendMessage(u.ChatID, "Couldn't parse that edit — I need an existing id (see /event --list), a field and a value.", nil)
			return
		}
		_ = b.events.SetPending(u.UserID, intent)
		_, _ = b.adapter.SendMessage(u.ChatID,
			fmt.Sprintf("I'll update `%s` — set `%s` to `%s`.\n\nReply /event --confirm or /event --cancel.", intent.ID, intent.Field, intent.Value), nil)

	case "--close", "--done":
		if rest == "" {
			_, _ = b.adapter.SendMessage(u.ChatID, "Usage: /event "+sub+" <id or title>", nil)
			return
		}
		b.closeEvent(u, rest)

	case "--delete":
		if rest == "" {
			_, _ = b.adapter.SendMessage(u.ChatID, "Usage: /event --delete <id or title>", nil)
			return
		}
		id, err := b.events.Close(rest)
		switch {
		case err != nil:
			_, _ = b.adapter.SendMessage(u.ChatID, eventsBusyText(err), nil)
		case id != "":
			_, _ = b.adapter.SendMessage(u.ChatID, "🗑️ Deleted "+id+".", nil)
		default:
			_, _ = b.adapter.SendMessage(u.ChatID, "Couldn't find "+rest+".", nil)
		}

	case "--confirm":
		b.confirmPending(u)

	case "--cancel":
		b.cancelPending(u)

	default:
		_, _ = b.adapter.SendMessage(u.ChatID, "Unknown /event subcommand. See /help.", nil)
	}
}

func (b *Bot) closeEvent(u platform.Update, idOrTitle string) {
	id, err := b.events.Close(idOrTitle)
	if err != nil {
		_, _ = b.adapter.SendMessage(u.ChatID, eventsBusyText(err), nil)
		return
	}
	reaction := b.cfg.ReactionEvent("failure")
	text := "Couldn't find " + idOrTitle + "."
	if id != "" {
		reaction = b.cfg.ReactionEvent("success")
		text = "✅ Closed " + id + "."
	}
	sent, sendErr := b.adapter.SendMessage(u.ChatID, text, nil)
	if sendErr == nil && reaction != "" {
		_ = b.adapter.SetReaction(u.ChatID, sent.MessageID, reaction)
	}
}

// eventsBusyText turns an events.Store load/write/lock error into the
// user-facing reply: a BusyError (lock contention — Kronos/Natlas/another
// Omnimo call mid-write) gets a "try again in a moment" reply, anything
// else (an unreadable or invalid events.md) gets a "go fix it" reply.
func eventsBusyText(err error) string {
	var busy *events.BusyError
	if errors.As(err, &busy) {
		return "⏳ " + err.Error() + "."
	}
	return fmt.Sprintf("⚠️ %s — fix it and try again.", err)
}

// ── Pending confirm/cancel ──────────────────────────────────────────────

func (b *Bot) confirmPending(u platform.Update) {
	intent, ok := b.events.PopPending(u.UserID)
	if !ok {
		_, _ = b.adapter.SendMessage(u.ChatID, "Nothing pending to confirm.", nil)
		return
	}

	var ok2 bool
	var mutErr error
	switch intent.Action {
	case "add":
		mutErr = b.events.Append(intent.Event)
		ok2 = mutErr == nil
	case "edit":
		mutErr = b.events.Edit(intent.ID, intent.Field, intent.Value)
		ok2 = mutErr == nil
	case "delete":
		var id string
		id, mutErr = b.events.CloseExact(intent.ID) // exact id only: this came from the model
		ok2 = id != ""
	}

	reaction := b.cfg.ReactionEvent("failure")
	text := "❌ Something went wrong applying that change."
	switch {
	case mutErr != nil:
		text = eventsBusyText(mutErr)
	case ok2:
		reaction = b.cfg.ReactionEvent("success")
		text = "✅ Done."
	}
	sent, err := b.adapter.SendMessage(u.ChatID, text, nil)
	if err == nil && reaction != "" {
		_ = b.adapter.SetReaction(u.ChatID, sent.MessageID, reaction)
	}
}

func (b *Bot) cancelPending(u platform.Update) {
	if _, ok := b.events.PopPending(u.UserID); !ok {
		_, _ = b.adapter.SendMessage(u.ChatID, "Nothing pending to cancel.", nil)
		return
	}
	_, _ = b.adapter.SendMessage(u.ChatID, "Discarded.", nil)
}
