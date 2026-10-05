// Package telegram implements platform.Adapter against the Telegram Bot
// API. It owns all the tgbotapi-specific translation (commands, callback
// queries, plain text, reactions) and calls into platform.CommandHandlers
// for everything else — core bot logic never imports this package's
// dependencies.
package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

type Adapter struct {
	token string
	bot   *tgbotapi.BotAPI
	http  *http.Client
}

func New(token string) *Adapter {
	return &Adapter{token: token, http: &http.Client{}}
}

func (a *Adapter) Name() string { return "telegram" }

func (a *Adapter) Start(ctx context.Context, handlers platform.CommandHandlers) error {
	bot, err := tgbotapi.NewBotAPI(a.token)
	if err != nil {
		return fmt.Errorf("telegram: connecting: %w", err)
	}
	a.bot = bot
	log.Printf("telegram: connected as @%s", bot.Self.UserName)

	u := tgbotapi.NewUpdate(0)
	u.Timeout = 30
	updates := bot.GetUpdatesChan(u)

	for {
		select {
		case <-ctx.Done():
			bot.StopReceivingUpdates()
			return nil
		case upd := <-updates:
			a.dispatch(ctx, upd, handlers)
		}
	}
}

func (a *Adapter) dispatch(ctx context.Context, upd tgbotapi.Update, h platform.CommandHandlers) {
	if upd.CallbackQuery != nil {
		cq := upd.CallbackQuery
		chatID := int64(0)
		messageID := 0
		if cq.Message != nil {
			chatID = cq.Message.Chat.ID
			messageID = cq.Message.MessageID
		}
		if h.OnCallback != nil {
			h.OnCallback(ctx, platform.Callback{
				ChatID:     strconv.FormatInt(chatID, 10),
				MessageID:  strconv.Itoa(messageID),
				UserID:     strconv.FormatInt(cq.From.ID, 10),
				Username:   cq.From.UserName,
				Data:       cq.Data,
				CallbackID: cq.ID,
			})
		}
		return
	}

	if upd.Message == nil {
		return
	}
	msg := upd.Message
	base := platform.Update{
		ChatID:    strconv.FormatInt(msg.Chat.ID, 10),
		MessageID: strconv.Itoa(msg.MessageID),
		UserID:    strconv.FormatInt(msg.From.ID, 10),
		Username:  msg.From.UserName,
		Text:      msg.Text,
	}

	if msg.IsCommand() {
		base.Command = msg.Command()
		base.Args = splitArgs(msg.CommandArguments())
		switch base.Command {
		case "start":
			call(h.OnStart, ctx, base)
		case "help":
			call(h.OnHelp, ctx, base)
		case "nimo":
			call(h.OnNimo, ctx, base)
		case "note", "n":
			call(h.OnNote, ctx, base)
		case "event", "e":
			call(h.OnEvent, ctx, base)
		case "done":
			call(h.OnDone, ctx, base)
		case "download", "d":
			call(h.OnDownload, ctx, base)
		case "stats":
			call(h.OnStats, ctx, base)
		default:
			call(h.OnUnknown, ctx, base)
		}
		return
	}

	call(h.OnPlainText, ctx, base)
}

func call(fn func(context.Context, platform.Update), ctx context.Context, u platform.Update) {
	if fn != nil {
		fn(ctx, u)
	}
}

func splitArgs(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return strings.Fields(s)
}

func chatIDFrom(s string) int64 {
	id, _ := strconv.ParseInt(s, 10, 64)
	return id
}

func (a *Adapter) toInlineKeyboard(kb *platform.Keyboard) *tgbotapi.InlineKeyboardMarkup {
	if kb == nil || len(kb.Rows) == 0 {
		return nil
	}
	rows := make([][]tgbotapi.InlineKeyboardButton, 0, len(kb.Rows))
	for _, row := range kb.Rows {
		buttons := make([]tgbotapi.InlineKeyboardButton, 0, len(row))
		for _, btn := range row {
			buttons = append(buttons, tgbotapi.NewInlineKeyboardButtonData(btn.Label, btn.CallbackData))
		}
		rows = append(rows, buttons)
	}
	markup := tgbotapi.NewInlineKeyboardMarkup(rows...)
	return &markup
}

// telegramMaxChunk is comfortably under Telegram's hard 4096-character
// message limit.
const telegramMaxChunk = 4000

// splitMessage breaks text into chunks of at most max characters, each
// preferring to end at a newline near the boundary (so paragraphs/lines
// don't get cut mid-sentence where avoidable) rather than always hard-
// cutting at exactly max. A text within the limit comes back as one chunk.
func splitMessage(text string, max int) []string {
	if max <= 0 {
		max = telegramMaxChunk
	}
	if len(text) <= max {
		return []string{text}
	}
	var chunks []string
	for len(text) > max {
		window := text[:max]
		cut := max
		if idx := strings.LastIndexByte(window, '\n'); idx > 0 {
			cut = idx + 1 // keep the newline with the chunk it ends
		}
		chunks = append(chunks, text[:cut])
		text = text[cut:]
	}
	if text != "" {
		chunks = append(chunks, text)
	}
	return chunks
}

// SendMessage splits text into Telegram-sized chunks (§ Long messages —
// Telegram rejects anything over 4096 characters) and sends them in order.
// Only the last chunk carries the inline keyboard, since that's the
// message the keyboard is conceptually attached to; the returned
// platform.Message is that last chunk's.
func (a *Adapter) SendMessage(chatID, text string, kb *platform.Keyboard) (platform.Message, error) {
	chunks := splitMessage(text, telegramMaxChunk)
	markup := a.toInlineKeyboard(kb)

	var last platform.Message
	for i, chunk := range chunks {
		msg := tgbotapi.NewMessage(chatIDFrom(chatID), chunk)
		if i == len(chunks)-1 && markup != nil {
			msg.ReplyMarkup = markup
		}
		sent, err := a.bot.Send(msg)
		if err != nil {
			return platform.Message{}, fmt.Errorf("telegram: send: %w", err)
		}
		last = platform.Message{ChatID: chatID, MessageID: strconv.Itoa(sent.MessageID)}
	}
	return last, nil
}

func (a *Adapter) EditMessage(chatID, messageID, text string, kb *platform.Keyboard) error {
	msgID, _ := strconv.Atoi(messageID)
	edit := tgbotapi.NewEditMessageText(chatIDFrom(chatID), msgID, text)
	if markup := a.toInlineKeyboard(kb); markup != nil {
		edit.ReplyMarkup = markup
	}
	_, err := a.bot.Send(edit)
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil // harmless race during fast progress edits
	}
	return err
}

func (a *Adapter) AnswerCallback(callbackID, text string) error {
	cfg := tgbotapi.NewCallback(callbackID, text)
	_, err := a.bot.Request(cfg)
	return err
}

// SetReaction calls Telegram's setMessageReaction directly — the
// telegram-bot-api library has no typed wrapper for this Bot API 7.0+
// endpoint, so this is a small raw HTTP call instead of a library method.
func (a *Adapter) SetReaction(chatID, messageID, emoji string) error {
	msgID, _ := strconv.Atoi(messageID)
	payload := map[string]any{
		"chat_id":    chatIDFrom(chatID),
		"message_id": msgID,
		"reaction": []map[string]string{
			{"type": "emoji", "emoji": emoji},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("https://api.telegram.org/bot%s/setMessageReaction", a.token)
	resp, err := a.http.Post(url, "application/json", strings.NewReader(string(body)))
	if err != nil {
		return fmt.Errorf("telegram: setMessageReaction request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegram: setMessageReaction HTTP %d (emoji=%q — Telegram only allows a fixed reaction list)", resp.StatusCode, emoji)
	}
	return nil
}
