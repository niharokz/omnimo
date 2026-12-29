// Package platform defines the chat-platform abstraction. Core bot logic
// (internal/bot) talks only to the Adapter interface and the
// CommandHandlers it registers — never to a platform SDK directly. Adding
// a new platform later is: implement Adapter in a new adapters/<name>
// package, register it in the registry, done.
package platform

import (
	"context"
	"errors"
	"time"
)

// Button is one tappable inline button. CallbackData follows the existing
// "<namespace>:<action>:<id>" convention (e.g. "dl:pause:ab12cd34").
type Button struct {
	Label        string
	CallbackData string
	Style        Style // "" = like the app
}

// Style is the colour of a button, where the platform has one.
type Style string

const (
	Green Style = "success"
	Blue  Style = "primary"
)

// Keyboard is a grid of buttons, one row at a time — matches Telegram's
// inline keyboard shape, which every platform we care about (Discord
// components, LINE's quick replies) can be adapted to.
type Keyboard struct {
	Rows [][]Button
}

// Message identifies a sent message on whatever platform sent it, so the
// core logic can edit/react to it later without caring how the platform
// addresses messages internally.
type Message struct {
	ChatID    string
	MessageID string
}

// Callback is an inline-button tap.
type Callback struct {
	ChatID     string
	MessageID  string
	UserID     string
	Username   string
	Data       string
	Private    bool   // tapped in a private chat, not in a group
	CallbackID string // platform-specific id needed to ack the tap (e.g. Telegram's callback_query_id)
}

// Update is a plain-text or command message from a user.
type Update struct {
	ChatID    string
	MessageID string // the triggering message's own id — used to react on it directly (ack emoji, note success/failure)
	UserID    string
	Username  string
	Command   string   // "" for plain text
	Args      []string // command arguments, already split
	Text      string   // full text (for plain-text routing)
	Private   bool     // sent in a private chat, not in a group
}

// CommandHandlers is the set of callbacks core bot logic registers once at
// startup. An Adapter's job is purely translation: platform event in,
// Update/Callback out, call the matching handler.
type CommandHandlers struct {
	OnStart     func(ctx context.Context, u Update)
	OnHelp      func(ctx context.Context, u Update)
	OnNimo      func(ctx context.Context, u Update)
	OnNote      func(ctx context.Context, u Update)
	OnEvent     func(ctx context.Context, u Update)
	OnDone      func(ctx context.Context, u Update)
	OnDownload  func(ctx context.Context, u Update)
	OnStats     func(ctx context.Context, u Update)
	OnStatus    func(ctx context.Context, u Update)
	OnRelay     func(ctx context.Context, u Update) // the commands that go to relay; u.Command says which
	OnPlainText func(ctx context.Context, u Update)
	OnUnknown   func(ctx context.Context, u Update)
	OnCallback  func(ctx context.Context, cb Callback)
}

// Adapter is one chat platform (Telegram, Discord, LINE, ...).
type Adapter interface {
	Name() string

	// Start connects, registers handlers, and blocks (polling or
	// websocket) until ctx is cancelled or an unrecoverable error occurs.
	Start(ctx context.Context, handlers CommandHandlers) error

	SendMessage(chatID, text string, kb *Keyboard) (Message, error)
	EditMessage(chatID, messageID, text string, kb *Keyboard) error
	SetReaction(chatID, messageID, emoji string) error

	// AnswerCallback acknowledges an inline-button tap (e.g. stops
	// Telegram's client-side loading spinner). text is an optional short
	// toast shown to the user; may be ignored by platforms without one.
	AnswerCallback(callbackID, text string) error
}

// APIError is what a platform answered to a call that it did not take. An
// error of another type means that nothing arrived, or no answer came.
type APIError struct {
	Text       string        // for a log: no token in it
	RetryAfter time.Duration // "too many requests": how long to wait; 0 = it was something else
	Refused    bool          // trying the same again changes nothing: the message is gone, too old, …
}

func (e *APIError) Error() string { return e.Text }

// WaitFor returns how long the platform wants to hear nothing; 0 = it did not say so.
func WaitFor(err error) time.Duration {
	var e *APIError
	if errors.As(err, &e) {
		return e.RetryAfter
	}
	return 0
}

// Refused reports whether the platform said no for good.
func Refused(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Refused
}

// ErrNotImplemented is returned by stub adapters (Discord, LINE) for this
// rewrite — the interface exists so wiring one up later needs no core
// changes, but no bot logic runs against them yet.
type ErrNotImplemented struct{ Platform string }

func (e *ErrNotImplemented) Error() string {
	return e.Platform + ": not implemented yet"
}
