// Package ai defines the provider abstraction shared by every AI backend
// (local Ollama, DeepSeek, and any future online provider). Concrete
// providers live in internal/ai/providers/*; the orchestration that picks
// between them (interactive vs background mode, fast vs deep tier, fallback
// rules) lives in internal/brain, which imports this package plus the
// concrete providers — never the other way around, so there's no import
// cycle.
package ai

import "context"

// Tier selects which configured model size to use.
type Tier string

const (
	TierFast Tier = "fast"
	TierDeep Tier = "deep"
)

// Mode controls how patient a call is and whether it may fall back online.
type Mode string

const (
	// ModeInteractive: someone is waiting right now. Give Ollama a short
	// window, then fall back online if configured to.
	ModeInteractive Mode = "interactive"
	// ModeBackground: nobody's watching (a scheduled digest, /nimo --offline).
	// Ollama only, patient, never falls back online.
	ModeBackground Mode = "background"
)

// Provider is a single AI backend: local or online, streaming or not.
type Provider interface {
	// Name is the backend label used in logs and reaction lookups
	// (config.BackendEmoji(Name())), e.g. "ollama" or "deepseek".
	Name() string
	// Ask performs a single-shot completion. Implementations should respect
	// ctx cancellation/deadline rather than imposing their own timeout.
	Ask(ctx context.Context, prompt, system string, tier Tier) (string, error)
}

// StreamingProvider is implemented by providers that can stream tokens as
// they're generated (currently just Ollama, used by /nimo --offline).
type StreamingProvider interface {
	Provider
	// AskStream calls onChunk with the full accumulated text so far every
	// time new tokens arrive. Returns the final accumulated text.
	AskStream(ctx context.Context, prompt, system string, tier Tier, onChunk func(string)) (string, error)
}

// ErrUnavailable is returned by a provider that cannot currently serve a
// request (e.g. Ollama unreachable). Callers (internal/brain) use this to
// decide whether a fallback applies.
var ErrUnavailable = &unavailableError{}

type unavailableError struct{ msg string }

func (e *unavailableError) Error() string {
	if e.msg == "" {
		return "ai: provider unavailable"
	}
	return e.msg
}

// NewUnavailableError wraps a reason as an ErrUnavailable-compatible error.
func NewUnavailableError(reason string) error { return &unavailableError{msg: reason} }
