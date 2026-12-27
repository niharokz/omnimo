package bot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/events"
	"gitlab.com/niharokz/omnimo/internal/platform"
	"gitlab.com/niharokz/omnimo/internal/when"
)

// changeEvent reads a request like "Dentist Friday 5pm" or "move the dentist
// to Monday" and shows what it would do, with the buttons Save and Cancel.
// only: "add" or "edit" when the command said so, else "".
func (b *Bot) changeEvent(ctx context.Context, u platform.Update, query, only string) {
	if query == "" {
		_, _ = b.adapter.SendMessage(u.ChatID, "Tell me what and when, for example: /event Dentist Friday 5pm", nil)
		return
	}
	if !changeWordRe.MatchString(query) && only != "edit" {
		if intent, ok := b.readEvent(query, time.Now()); ok {
			b.propose(u, intent)
			return
		}
	}
	intent, err := b.parseEditIntent(ctx, u, query, only == "edit" || changeWordRe.MatchString(query))
	if err != nil {
		_, _ = b.adapter.SendMessage(u.ChatID, "⚠️ "+err.Error(), nil)
		return
	}
	if only != "" && intent.Action != only {
		intent = events.PendingIntent{}
	}
	b.propose(u, intent)
}

var (
	changeWordRe = regexp.MustCompile(`(?i)^\s*(?:change|edit|move|delete|remove|cancel|rename|update|set|postpone|shift|reschedule|close|finish)\b`)
	addWordRe    = regexp.MustCompile(`(?i)^\s*(?:please\s+)?(?:add|remind me(?:\s+(?:to|about|of))?|schedule|create|new)(?:\s+(?:an?\s+)?(?:new\s+)?(?:event|reminder|appointment))?\s*:?\s+`)
	remindRe     = regexp.MustCompile(`(?i)^\s*(?:please\s+)?(?:remind me|(?:add|create|new|schedule)\s+(?:an?\s+)?(?:new\s+)?(?:event|reminder|appointment))\b`)
	// what a plain message must not have to be taken as an event
	talkRe = regexp.MustCompile(`(?i)\?|^\s*(?:what|when|where|who|whom|why|how|which|do|does|did|can|could|will|would|should|shall|may|tell|show|list|give|explain|write|translate|summari[sz]e|compare|calculate|convert|find|search|suggest|help|please|define|draft|let|hi|hey|hello|thanks?|good|ok|okay|yes|no|i|i'm|im|i've|it|it's|we|you|he|she|they|there)\b|\b(?:is|was|were|am|are|has|had|have|feel|think)\b`)
)

// readEvent reads a new event without an AI. false: no day in it, or nothing else.
func (b *Bot) readEvent(text string, now time.Time) (events.PendingIntent, bool) {
	f := when.Parse(addWordRe.ReplaceAllString(text, ""), now)
	if f.Day.IsZero() || f.Rest == "" {
		return events.PendingIntent{}, false
	}
	r, n := utf8.DecodeRuneInString(f.Rest)
	title := string(unicode.ToUpper(r)) + f.Rest[n:]
	if f.Clock != "" { // events have no field for the time: every app shows the title
		title += " " + f.Clock
	}
	e := events.Event{ID: events.SlugID("", f.Rest), Title: title, Date: f.Day.Format("2006-01-02"),
		Status: b.cfg.EventDefault("status"), Frequency: b.cfg.EventDefault("frequency"), Priority: b.cfg.EventDefault("priority")}
	if f.Every != "" {
		e.Frequency = f.Every
	}
	if f.High {
		e.Priority = "high"
	}
	return events.PendingIntent{Action: "add", ID: e.ID, Event: e}, true
}

// plainEvent reports whether a message without a command is a new event, for
// example "Dentist Friday 5pm". In doubt it is a question for Nimo.
func (b *Bot) plainEvent(text string, now time.Time) (events.PendingIntent, bool) {
	asked := addWordRe.MatchString(text)
	if strings.Contains(text, "\n") || len(strings.Fields(text)) > 14 || !asked && talkRe.MatchString(text) || strings.Contains(text, "?") {
		return events.PendingIntent{}, false
	}
	intent, ok := b.readEvent(text, now)
	if !ok {
		return intent, false
	}
	f := when.Parse(text, now)
	if !asked && (len(strings.Fields(f.Rest)) > 8 || f.Day.Before(when.Day(now)) || f.Day.Equal(when.Day(now)) && f.Clock == "" && f.Every == "") {
		return intent, false // "tired today" is no event
	}
	intent.Said = text
	return intent, true
}

// propose shows a change and stages it until Save, Cancel or 30 minutes.
func (b *Bot) propose(u platform.Update, intent events.PendingIntent) {
	say := func(text string) { _, _ = b.adapter.SendMessage(u.ChatID, text, nil) }
	var text string
	switch intent.Action {
	case "add":
		if _, err := time.Parse("2006-01-02", intent.Event.Date); err != nil || strings.TrimSpace(intent.Event.Title) == "" {
			say("I need a name and a day, for example: /event Dentist Friday 5pm")
			return
		}
		text = b.events.FormatPreview(intent.Event)
	case "edit", "delete":
		title := ""
		for _, e := range b.events.LoadOrEmpty().Active {
			if e.ID == intent.ID {
				title = e.Title
			}
		}
		if title == "" {
			say("I am not sure which event you mean. See /event --list.")
			return
		}
		if intent.Action == "delete" {
			text = "🗑️ Delete: " + title
			break
		}
		if intent.Field == "" || intent.Value == "" {
			say("I need to know what to change, for example: /nimo -e move " + title + " to Monday")
			return
		}
		if intent.Field == "date" {
			if _, err := time.Parse("2006-01-02", intent.Value); err != nil {
				say("I did not understand the new day. Write it like 2027-01-31.")
				return
			}
		}
		text = fmt.Sprintf("✏️ %s\nNew %s: %s", title, intent.Field, intent.Value)
	default:
		say("I did not understand that. For example:\n/event Dentist Friday 5pm\n/nimo -e move the dentist to Monday\n/nimo -e delete the dentist")
		return
	}
	code := make([]byte, 8)
	_, _ = rand.Read(code)
	intent.Token = hex.EncodeToString(code)
	if err := b.events.SetPending(u.UserID, intent); err != nil {
		log.Printf("bot: pending event: %v", err)
		say("⚠️ I could not keep that. Please try again.")
		return
	}
	_, _ = b.adapter.SendMessage(u.ChatID, text, &platform.Keyboard{Rows: [][]platform.Button{{
		{Label: "Save", CallbackData: "ev:save:" + intent.Token}, {Label: "Cancel", CallbackData: "ev:cancel:" + intent.Token}}}})
}

// handleEventCallback is a tap on Save or Cancel: from an allowed user, in
// the private chat, on the preview that is still the newest one, once.
func (b *Bot) handleEventCallback(cb platform.Callback) {
	toast := func(text string) { _ = b.adapter.AnswerCallback(cb.CallbackID, text) }
	what, token, _ := strings.Cut(strings.TrimPrefix(cb.Data, "ev:"), ":")
	if !cb.Private || what != "save" && what != "cancel" {
		toast("Not possible here.")
		return
	}
	intent, ok := b.events.PopPendingToken(cb.UserID, token)
	if !ok {
		toast("This is no longer open. Write it again.")
		return
	}
	text := "Not saved."
	if what == "cancel" {
		if intent.Said != "" {
			text += " To ask me instead: /nimo " + intent.Said
		}
	} else if done, err := b.apply(intent); err != nil {
		if err := b.events.SetPending(cb.UserID, intent); err != nil { // the buttons still work
			log.Printf("bot: pending event: %v", err)
		}
		toast("Not saved yet.")
		_, _ = b.adapter.SendMessage(cb.ChatID, eventsBusyText(err), nil)
		return
	} else {
		text = done
	}
	toast("")
	if err := b.adapter.EditMessage(cb.ChatID, cb.MessageID, text, nil); err != nil {
		_, _ = b.adapter.SendMessage(cb.ChatID, text, nil)
	}
}

// apply does a staged change and says what was done.
func (b *Bot) apply(intent events.PendingIntent) (string, error) {
	switch intent.Action {
	case "add":
		if err := b.events.Append(intent.Event); err != nil {
			return "", err
		}
		return "✅ Saved\n" + b.events.FormatPreview(intent.Event), nil
	case "edit":
		if err := b.events.Edit(intent.ID, intent.Field, intent.Value); err != nil {
			return "", err
		}
		return fmt.Sprintf("✅ Changed %s: %s is now %s.", intent.ID, intent.Field, intent.Value), nil
	case "delete":
		id, err := b.events.CloseExact(intent.ID) // exact id only: this came from the model
		if err != nil {
			return "", err
		}
		if id == "" {
			return "It is gone already: " + intent.ID, nil
		}
		return "🗑️ Deleted " + id + ".", nil
	}
	return "", fmt.Errorf("unknown change %q", intent.Action)
}

// parseEditIntent asks the AI to turn a request into a structured change,
// for what readEvent cannot read. A change or a delete needs the events that
// it may mean: online go only those with a word of the request in the title;
// when there is none, Ollama gets the whole list.
func (b *Bot) parseEditIntent(ctx context.Context, u platform.Update, query string, change bool) (events.PendingIntent, error) {
	today := time.Now().Format("2006-01-02, a Monday")
	today = strings.Replace(today, "Monday", time.Now().Format("Monday"), 1)

	system := "You are a data parser for an events file. Turn the user's request into one JSON object.\n" +
		"Respond with ONLY the JSON object — no explanation, no markdown.\n\n" +
		`For 'add': {"action":"add", "title":"...", "date":"YYYY-MM-DD", ` +
		`"frequency":"none|daily|weekly|monthly|quarterly|yearly", ` +
		`"priority":"low|medium|high", "tags":null, "note":null}` + "\n" +
		`For 'edit': {"action":"edit", "id":"existing-event-id", "field":"title|date|status|frequency|priority|tags|note", "value":"new value"}` + "\n" +
		`For 'delete': {"action":"delete", "id":"existing-event-id"}` + "\n\n" +
		"A time of day belongs at the end of the title, for example \"Dentist 5 pm\". A date is always YYYY-MM-DD.\n" +
		fmt.Sprintf("Today is %s.\n", today)
	private := false
	if change {
		system += "Events (id, date, title):\n"
		active := b.events.LoadOrEmpty().Active
		var named []events.Event
		for _, e := range active {
			if hits(contentWords(query), contentWords(e.Title+" "+strings.ReplaceAll(e.ID, "-", " "))) > 0 {
				named = append(named, e)
			}
		}
		if len(named) == 0 {
			named, private = active, true
		}
		for _, e := range named {
			system += fmt.Sprintf("%s, %s, %s\n", e.ID, e.Date, oneLine(e.Title, 100))
		}
		system += "For edit and delete, take the id from this list, by the most similar title.\n"
	}

	a := b.brain.Answer(ctx, brain.Question{Prompt: query, System: system, PrivateSystem: system, Private: private, Tier: ai.TierFast, JSON: true,
		OnLocal: func(why string) {
			_, _ = b.adapter.SendMessage(u.ChatID, strings.TrimSpace(why+" 🙈 I read that here on the server, this takes a minute…"), nil)
		}})
	if a.Err != nil {
		return events.PendingIntent{}, a.Err
	}
	obj, ok := extractJSON(a.Text)
	if !ok {
		return events.PendingIntent{}, nil // propose says that it was not understood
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
	return intent, nil
}

// ── /event, /e ────────────────────────────────────────────────────────────

// handleEvent answers /event: list, add, change, close or delete.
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
	case "--list", "list":
		_, _ = b.adapter.SendMessage(u.ChatID, b.events.ListActiveText(), nil)

	case "--add":
		b.changeEvent(ctx, u, rest, "add")

	case "--edit":
		b.changeEvent(ctx, u, rest, "edit")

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
		if !strings.HasPrefix(sub, "-") && !strings.HasPrefix(sub, "—") { // a phone may write -- as one long dash
			b.changeEvent(ctx, u, strings.Join(u.Args, " "), "")
			return
		}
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

	reaction := b.cfg.ReactionEvent("success")
	text, err := b.apply(intent)
	if err != nil {
		reaction, text = b.cfg.ReactionEvent("failure"), eventsBusyText(err)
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
