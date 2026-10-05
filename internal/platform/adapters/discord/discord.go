// Package discord is a stub Adapter — the interface seam exists so Discord
// support later is "fill this file in", not a core-logic change. Not wired
// up or functional in this rewrite.
package discord

import (
	"context"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

type Adapter struct{}

func New() *Adapter { return &Adapter{} }

func (a *Adapter) Name() string { return "discord" }

func (a *Adapter) Start(ctx context.Context, handlers platform.CommandHandlers) error {
	return &platform.ErrNotImplemented{Platform: "discord"}
}

func (a *Adapter) SendMessage(chatID, text string, kb *platform.Keyboard) (platform.Message, error) {
	return platform.Message{}, &platform.ErrNotImplemented{Platform: "discord"}
}

func (a *Adapter) EditMessage(chatID, messageID, text string, kb *platform.Keyboard) error {
	return &platform.ErrNotImplemented{Platform: "discord"}
}

func (a *Adapter) SetReaction(chatID, messageID, emoji string) error {
	return &platform.ErrNotImplemented{Platform: "discord"}
}

func (a *Adapter) AnswerCallback(callbackID, text string) error {
	return &platform.ErrNotImplemented{Platform: "discord"}
}
