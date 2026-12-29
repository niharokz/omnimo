// Package telegram implements platform.Adapter against the Telegram Bot
// API. It owns all the tgbotapi-specific translation (commands, callback
// queries, plain text, reactions) and calls into platform.CommandHandlers
// for everything else — core bot logic never imports this package's
// dependencies.
package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

type Adapter struct {
	token    string
	endpoint string // of the Bot API; tests use a pretend one
	bot      *tgbotapi.BotAPI
}

// Timeouts: long-poll is 30s, so 90s never cuts a healthy getUpdates.
const (
	apiTimeout  = 90 * time.Second
	maxHandlers = 8 // updates handled at once
)

func New(token string) *Adapter {
	return &Adapter{token: token, endpoint: tgbotapi.APIEndpoint}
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

// dispatch gives one Telegram update to the right handler: a tap, a command or plain text.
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

// keyboard and button are the library's own, with the colour that it does not
// know yet (Bot API 9.4).
type keyboard struct {
	Rows [][]button `json:"inline_keyboard"`
}
type button struct {
	Text  string `json:"text"`
	Data  string `json:"callback_data"`
	Style string `json:"style,omitempty"`
}

func (a *Adapter) toInlineKeyboard(kb *platform.Keyboard) *keyboard {
	if kb == nil || len(kb.Rows) == 0 {
		return nil
	}
	out := &keyboard{}
	for _, row := range kb.Rows {
		buttons := make([]button, 0, len(row))
		for _, b := range row {
			buttons = append(buttons, button{b.Label, b.CallbackData, string(b.Style)})
		}
		out.Rows = append(out.Rows, buttons)
	}
	return out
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
	chunks := splitMessage(text, telegramMaxChunk)
	params := tgbotapi.Params{"chat_id": chatID, "message_id": messageID, "text": chunks[0]}
	markup := a.toInlineKeyboard(kb)
	if len(chunks) > 1 {
		markup = nil
	}
	if err := a.edit(params, markup); err != nil {
		return a.redactErr("telegram: edit", err)
	}
	if len(chunks) > 1 {
		_, err := a.SendMessage(chatID, strings.Join(chunks[1:], ""), kb)
		return err
	}
	return nil
}

// edit sends editMessageText itself: the library's own has no colours.
// "Not modified" is a harmless race during fast edits.
func (a *Adapter) edit(params tgbotapi.Params, markup *keyboard) error {
	if markup != nil {
		if err := params.AddInterface("reply_markup", markup); err != nil {
			return err
		}
	}
	_, err := a.bot.MakeRequest("editMessageText", params)
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil
	}
	return err
}

// SendText is SendMessage for a text of another program: nothing in it
// becomes a link, a mention or a command (marks.go), and no preview appears.
// silent: without a sound.
func (a *Adapter) SendText(chatID, text string, kb *platform.Keyboard, silent bool) (platform.Message, error) {
	var last platform.Message
	chunks := splitMessage(text, telegramMaxChunk)
	for i, chunk := range chunks {
		msg := tgbotapi.NewMessage(chatIDFrom(chatID), chunk)
		msg.Entities, msg.DisableWebPagePreview, msg.DisableNotification = marks(chunk, kb == nil), true, silent
		if i == 0 {
			msg.Entities = head(chunk, msg.Entities)
		}
		if markup := a.toInlineKeyboard(kb); markup != nil && i == len(chunks)-1 {
			msg.ReplyMarkup = markup
		}
		sent, err := a.bot.Send(msg)
		if err != nil {
			return platform.Message{}, a.apiErr("telegram: send", err)
		}
		last = platform.Message{ChatID: chatID, MessageID: strconv.Itoa(sent.MessageID)}
	}
	return last, nil
}

// EditText replaces the text and the buttons of a message that SendText sent
// (one message). Without kb its buttons go.
func (a *Adapter) EditText(chatID, messageID, text string, kb *platform.Keyboard) error {
	markup := a.toInlineKeyboard(kb)
	if markup == nil {
		markup = &keyboard{Rows: [][]button{}}
	}
	params := tgbotapi.Params{"chat_id": chatID, "message_id": messageID, "text": text, "disable_web_page_preview": "true"}
	if err := params.AddInterface("entities", head(text, marks(text, false))); err != nil {
		return err
	}
	if err := a.edit(params, markup); err != nil {
		return a.apiErr("telegram: edit", err)
	}
	return nil
}

// DeleteMessage removes a message, also one that you sent in the private
// chat. Telegram allows it for 48 hours. One that is gone already is no error.
func (a *Adapter) DeleteMessage(chatID, messageID string) error {
	msgID, _ := strconv.Atoi(messageID)
	_, err := a.bot.Request(tgbotapi.NewDeleteMessage(chatIDFrom(chatID), msgID))
	if err != nil && !strings.Contains(err.Error(), "message to delete not found") {
		return a.apiErr("telegram: delete", err)
	}
	return nil
}

// apiErr keeps what Telegram said about trying again.
func (a *Adapter) apiErr(prefix string, err error) error {
	var te *tgbotapi.Error
	text := prefix + ": " + a.redact(err.Error())
	if !errors.As(err, &te) {
		return errors.New(text)
	}
	return &platform.APIError{Text: text, RetryAfter: time.Duration(te.RetryAfter) * time.Second, Refused: te.Code == http.StatusBadRequest}
}

// SendDocument sends data as a file, without a sound: it belongs to a message
// that has one, or to a tap.
func (a *Adapter) SendDocument(chatID, name string, data []byte) (platform.Message, error) {
	doc := tgbotapi.NewDocument(chatIDFrom(chatID), tgbotapi.FileBytes{Name: name, Bytes: data})
	doc.DisableNotification = true
	sent, err := a.bot.Send(doc)
	if err != nil {
		return platform.Message{}, a.apiErr("telegram: send file", err)
	}
	return platform.Message{ChatID: chatID, MessageID: strconv.Itoa(sent.MessageID)}, nil
}

// RemoveKeyboard takes the buttons off a message and leaves its text alone.
func (a *Adapter) RemoveKeyboard(chatID, messageID string) error {
	msgID, _ := strconv.Atoi(messageID)
	none := tgbotapi.InlineKeyboardMarkup{InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{}}
	_, err := a.bot.Request(tgbotapi.NewEditMessageReplyMarkup(chatIDFrom(chatID), msgID, none))
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		return a.apiErr("telegram: remove buttons", err)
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

// SetReaction puts one emoji on a message, in place of the one before. The
// library has no call for it (Bot API 7.0). Telegram allows a fixed list of
// emoji: https://core.telegram.org/bots/api#reactiontypeemoji
func (a *Adapter) SetReaction(chatID, messageID, emoji string) error {
	list, err := json.Marshal([]map[string]string{{"type": "emoji", "emoji": emoji}})
	if err != nil {
		return err
	}
	_, err = a.bot.MakeRequest("setMessageReaction", tgbotapi.Params{"chat_id": chatID, "message_id": messageID, "reaction": string(list)})
	if err != nil {
		return a.apiErr("telegram: reaction "+emoji, err)
	}
	return nil
}
