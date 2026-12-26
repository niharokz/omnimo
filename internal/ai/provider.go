// Package ai defines the provider abstraction shared by every AI backend
// (local Ollama, DeepSeek, and any future online provider). Concrete
// providers live in internal/ai/providers/*; the orchestration that picks
// between them (what may go online, limits, fallback) lives in
// internal/brain, which imports this package plus the concrete providers —
// never the other way around, so there's no import cycle.
package ai

import "context"

// Tier selects which configured model size to use.
type Tier string

const (
	TierFast Tier = "fast"
	TierDeep Tier = "deep"
)

// Message is one earlier line of a conversation.
type Message struct {
	Role    string `json:"role"` // system | user | assistant
	Content string `json:"content"`
}

// Request is one call: what to answer, and what the model is told about it.
type Request struct {
	System    string
	History   []Message // oldest first
	Prompt    string
	Tier      Tier
	JSON      bool // the answer must be one JSON object
	MaxTokens int  // 0 = the provider's own limit
}

// Messages is the request in the form every chat API takes.
func (r Request) Messages() []Message {
	var out []Message
	if r.System != "" {
		out = append(out, Message{Role: "system", Content: r.System})
	}
	out = append(out, r.History...)
	return append(out, Message{Role: "user", Content: r.Prompt})
}

// Usage is what a call cost, in tokens. Zero for a local model.
type Usage struct {
	Input  int64 // not from the provider's cache
	Cached int64
	Output int64
}

// Provider is a single AI backend: local or online, streaming or not.
type Provider interface {
	// Name is the backend label used in logs and reaction lookups
	// (config.BackendEmoji(Name())), e.g. "ollama" or "deepseek".
	Name() string
	// Ask performs a single-shot completion. Implementations should respect
	// ctx cancellation/deadline rather than imposing their own timeout.
	Ask(ctx context.Context, r Request) (string, Usage, error)
}

// RefusedError is a request that the provider turned down with an answer:
// nothing was written by the model, so nothing is charged.
type RefusedError struct{ Msg string }

func (e *RefusedError) Error() string { return e.Msg }

// unavailableError marks a provider that cannot serve a request right now
// (e.g. Ollama unreachable).
type unavailableError struct{ msg string }

func (e *unavailableError) Error() string { return e.msg }

// NewUnavailableError wraps a reason as a "provider unavailable" error.
func NewUnavailableError(reason string) error { return &unavailableError{msg: reason} }
