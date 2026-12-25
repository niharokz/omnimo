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
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

type Adapter struct {
	token    string
	endpoint string // of the Bot API; tests use a pretend one
	bot      *tgbotapi.BotAPI
	http     *http.Client
}

// Timeouts: long-poll is 30s, so 90s never cuts a healthy getUpdates.
const (
	apiTimeout      = 90 * time.Second
	reactionTimeout = 20 * time.Second
	maxHandlers     = 8 // updates handled at once
)

func New(token string) *Adapter {
	return &Adapter{token: token, endpoint: tgbotapi.APIEndpoint, http: &http.Client{Timeout: reactionTimeout}}
}

// redact removes the bot token from any text (Telegram URLs embed it).
func (a *Adapter) redact(s string) string {
	if a.token == "" {
		return s
	}
	return strings.ReplaceAll(s, a.token, "<token>")
}

// redactErr returns err with the bot token removed from its message.
func (a *Adapter) redactErr(prefix string, err error) error {
	return fmt.Errorf("%s: %s", prefix, a.redact(err.Error()))
}

// safeLogger is the library's logger with the bot token stripped out.
type safeLogger struct{ a *Adapter }

func (l safeLogger) Println(v ...interface{}) { log.Print(l.a.redact(fmt.Sprintln(v...))) }
func (l safeLogger) Printf(format string, v ...interface{}) {
	log.Print(l.a.redact(fmt.Sprintf(format, v...)))
}

func (a *Adapter) Name() string { return "telegram" }

func (a *Adapter) Start(ctx context.Context, handlers platform.CommandHandlers) error {
	_ = tgbotapi.SetLogger(safeLogger{a})
	bot, err := tgbotapi.NewBotAPIWithClient(a.token, a.endpoint, &http.Client{Timeout: apiTimeout})
	if err != nil {
		return a.redactErr("telegram: connecting", err)
	}
	a.bot = bot
	log.Printf("telegram: connected as @%s", bot.Self.UserName)

	u := tgbotapi.NewUpdate(0)
	u.Timeout = 30
	updates := bot.GetUpdatesChan(u)

	// Each update runs on its own goroutine (capped), so one slow command
	// (/nimo --offline) never blocks /note or a button tap.
	slots := make(chan struct{}, maxHandlers)
	for {
		select {
		case <-ctx.Done():
			bot.StopReceivingUpdates()
			return nil
		case upd := <-updates:
			slots <- struct{}{}
			go func() {
				defer func() {
					<-slots
					if r := recover(); r != nil {
						log.Printf("telegram: panic dispatching update: %v\n%s", r, debug.Stack())
					}
				}()
				a.dispatch(ctx, upd, handlers)
			}()
		}
	}
}

func (a *Adapter) dispatch(ctx context.Context, upd tgbotapi.Update, h platform.CommandHandlers) {
	if upd.CallbackQuery != nil {
		cq := upd.CallbackQuery
		if cq.From == nil {
			return
		}
		chatID := int64(0)
		messageID := 0
		private := false
		if cq.Message != nil && cq.Message.Chat != nil {
			private = cq.Message.Chat.IsPrivate()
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
				Private:    private,
				CallbackID: cq.ID,
			})
		}
		return
	}

	if upd.Message == nil || upd.Message.From == nil || upd.Message.Chat == nil {
		return // channel posts etc. have no sender
	}
	msg := upd.Message
	base := platform.Update{
		ChatID:    strconv.FormatInt(msg.Chat.ID, 10),
		MessageID: strconv.Itoa(msg.MessageID),
		UserID:    strconv.FormatInt(msg.From.ID, 10),
		Username:  msg.From.UserName,
		Text:      msg.Text,
		Private:   msg.Chat.IsPrivate(),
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
		case "status":
			call(h.OnStatus, ctx, base)
		case "apps", "link", "back", "offer", "restart", "logs", "clean":
			call(h.OnRelay, ctx, base)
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
		cut := max
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut-- // never cut inside a multi-byte character
		}
		if cut == 0 {
			cut = max
		}
		if idx := strings.LastIndexByte(text[:cut], '\n'); idx > 0 {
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
			return platform.Message{}, a.redactErr("telegram: send", err)
		}
		last = platform.Message{ChatID: chatID, MessageID: strconv.Itoa(sent.MessageID)}
	}
	return last, nil
}

// EditMessage replaces a message's text. Text over Telegram's limit is
// split: the first chunk goes into the edited message, the rest follow as
// new messages (the keyboard rides on the last one).
func (a *Adapter) EditMessage(chatID, messageID, text string, kb *platform.Keyboard) error {
	msgID, _ := strconv.Atoi(messageID)
	chunks := splitMessage(text, telegramMaxChunk)
	edit := tgbotapi.NewEditMessageText(chatIDFrom(chatID), msgID, chunks[0])
	if markup := a.toInlineKeyboard(kb); markup != nil && len(chunks) == 1 {
		edit.ReplyMarkup = markup
	}
	_, err := a.bot.Send(edit)
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		return a.redactErr("telegram: edit", err)
	}
	if len(chunks) > 1 {
		_, err = a.SendMessage(chatID, strings.Join(chunks[1:], ""), kb)
		return err
	}
	return nil // "not modified" is a harmless race during fast progress edits
}

// literal is the entity for a text that arrives as it is: inside a "pre"
// block Telegram looks for no links, mentions, hashtags or commands, so
// README.md stays a file name. The text itself is not changed or escaped.
func literal(text string) []tgbotapi.MessageEntity {
	return []tgbotapi.MessageEntity{{Type: "pre", Length: len(utf16.Encode([]rune(text)))}} // Telegram counts UTF-16
}

// linked is literal with one exception: a line that is an https address and
// nothing else stays outside the "pre" blocks, so it can be tapped.
func linked(text string) []tgbotapi.MessageEntity {
	var out []tgbotapi.MessageEntity
	from, at := 0, 0
	block := func(to int) {
		if to > from {
			out = append(out, tgbotapi.MessageEntity{Type: "pre", Offset: from, Length: to - from})
		}
	}
	for _, line := range strings.SplitAfter(text, "\n") {
		n := len(utf16.Encode([]rune(line)))
		if linkRe.MatchString(strings.TrimSuffix(line, "\n")) {
			block(at)
			from = at + n
		}
		at += n
	}
	block(at)
	return out
}

var linkRe = regexp.MustCompile(`^https://[A-Za-z0-9./:_~%?=&-]+$`)

// SendText is SendMessage for a text of another program: nothing in it
// becomes a link, but for a line of its own in a message without buttons; no
// preview appears. silent: without a sound.
func (a *Adapter) SendText(chatID, text string, kb *platform.Keyboard, silent bool) (platform.Message, error) {
	var last platform.Message
	chunks := splitMessage(text, telegramMaxChunk)
	for i, chunk := range chunks {
		msg := tgbotapi.NewMessage(chatIDFrom(chatID), chunk)
		msg.Entities, msg.DisableWebPagePreview, msg.DisableNotification = literal(chunk), true, silent
		if kb == nil {
			msg.Entities = linked(chunk)
		}
		if markup := a.toInlineKeyboard(kb); markup != nil && i == len(chunks)-1 {
			msg.ReplyMarkup = markup
		}
		sent, err := a.bot.Send(msg)
		if err != nil {
			return platform.Message{}, a.redactErr("telegram: send", err)
		}
		last = platform.Message{ChatID: chatID, MessageID: strconv.Itoa(sent.MessageID)}
	}
	return last, nil
}

// EditText replaces the text of a message that SendText sent (one message).
func (a *Adapter) EditText(chatID, messageID, text string) error {
	msgID, _ := strconv.Atoi(messageID)
	edit := tgbotapi.NewEditMessageText(chatIDFrom(chatID), msgID, text)
	edit.Entities, edit.DisableWebPagePreview = literal(text), true
	if _, err := a.bot.Send(edit); err != nil && !strings.Contains(err.Error(), "message is not modified") {
		return a.redactErr("telegram: edit", err)
	}
	return nil
}

// SendDocument sends data as a file, without a sound: it belongs to a message
// that has one, or to a tap.
func (a *Adapter) SendDocument(chatID, name string, data []byte) error {
	doc := tgbotapi.NewDocument(chatIDFrom(chatID), tgbotapi.FileBytes{Name: name, Bytes: data})
	doc.DisableNotification = true
	if _, err := a.bot.Send(doc); err != nil {
		return a.redactErr("telegram: send file", err)
	}
	return nil
}

// RemoveKeyboard takes the buttons off a message and leaves its text alone.
func (a *Adapter) RemoveKeyboard(chatID, messageID string) error {
	msgID, _ := strconv.Atoi(messageID)
	none := tgbotapi.InlineKeyboardMarkup{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{}}
	_, err := a.bot.Request(tgbotapi.NewEditMessageReplyMarkup(chatIDFrom(chatID), msgID, none))
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		return a.redactErr("telegram: remove buttons", err)
	}
	return nil
}

func (a *Adapter) AnswerCallback(callbackID, text string) error {
	cfg := tgbotapi.NewCallback(callbackID, text)
	if _, err := a.bot.Request(cfg); err != nil {
		return a.redactErr("telegram: answer callback", err)
	}
	return nil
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
		return a.redactErr("telegram: setMessageReaction request", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegram: setMessageReaction HTTP %d (emoji=%q — Telegram only allows a fixed reaction list)", resp.StatusCode, emoji)
	}
	return nil
}
