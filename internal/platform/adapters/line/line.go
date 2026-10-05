// Package line is a stub Adapter — see internal/platform/adapters/discord
// for the rationale. Not wired up or functional in this rewrite.
package line

import (
	"context"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

type Adapter struct{}

func New() *Adapter { return &Adapter{} }

func (a *Adapter) Name() string { return "line" }

func (a *Adapter) Start(ctx context.Context, handlers platform.CommandHandlers) error {
	return &platform.ErrNotImplemented{Platform: "line"}
}

func (a *Adapter) SendMessage(chatID, text string, kb *platform.Keyboard) (platform.Message, error) {
	return platform.Message{}, &platform.ErrNotImplemented{Platform: "line"}
}

func (a *Adapter) EditMessage(chatID, messageID, text string, kb *platform.Keyboard) error {
	return &platform.ErrNotImplemented{Platform: "line"}
}

func (a *Adapter) SetReaction(chatID, messageID, emoji string) error {
	return &platform.ErrNotImplemented{Platform: "line"}
}

func (a *Adapter) AnswerCallback(callbackID, text string) error {
	return &platform.ErrNotImplemented{Platform: "line"}
}
