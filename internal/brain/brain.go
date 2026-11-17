// Package brain orchestrates the AI providers: which model tier to use,
// how patient to be, and whether to fall back from Ollama to an online
// provider. This is the only package that imports both internal/ai and
// concrete provider packages, so provider.go itself stays dependency-free.
package brain

import (
	"context"
	"fmt"
	"log"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/ai/providers/deepseek"
	"gitlab.com/niharokz/omnimo/internal/ai/providers/ollama"
	"gitlab.com/niharokz/omnimo/internal/config"
)

// onlineFactory constructs an online ai.Provider by name. Adding a new
// online provider later is: write its package (same shape as deepseek),
// then add one line here — nothing else in this file changes.
var onlineFactories = map[string]func(*config.Config) ai.Provider{
	"deepseek": func(cfg *config.Config) ai.Provider { return deepseek.New(cfg) },
}

type Brain struct {
	cfg    *config.Config
	ollama *ollama.Client
}

func New(cfg *config.Config, ollamaClient *ollama.Client) *Brain {
	return &Brain{cfg: cfg, ollama: ollamaClient}
}

func (b *Brain) onlineProvider() (ai.Provider, error) {
	name := b.cfg.OnlineProvider()
	factory, ok := onlineFactories[name]
	if !ok {
		return nil, fmt.Errorf("brain: unknown online provider %q (not registered)", name)
	}
	return factory(b.cfg), nil
}

// Ask resolves one AI call per the configured mode/tier rules:
//
//	ModeInteractive: try Ollama up to InteractiveTimeoutSeconds; on timeout
//	  or failure, fall back online only if OnlineAutoFallback is switched on
//	  (or always online if OnlineEnabled forces it).
//	ModeBackground: Ollama only, up to BackgroundTimeoutSeconds, never
//	  falls back online — used for /nimo --offline and unattended/scheduled
//	  calls where nobody's waiting and a slow-but-local answer is fine.
//
// Returns the response text and which backend actually answered (for the
// reaction-emoji lookup), or a user-presentable error string as the first
// return in the "no backend available" case, mirroring the Python
// ai_client.ask()'s "never raises" contract.
func (b *Brain) Ask(ctx context.Context, prompt, system string, tier ai.Tier, mode Mode) (text, backend string) {
	// Background first: it must stay local even when online is forced on.
	if mode == ModeBackground {
		bgCtx, cancel := context.WithTimeout(ctx, time.Duration(b.cfg.BackgroundTimeoutSeconds())*time.Second)
		defer cancel()
		result, err := b.ollama.Ask(bgCtx, prompt, system, tier)
		if err != nil {
			return fmt.Sprintf("[error: offline/background Ollama call failed: %v]", err), "none"
		}
		return result, "ollama"
	}

	if b.cfg.OnlineEnabled() {
		return b.askOnline(ctx, prompt, system, tier)
	}

	// Interactive: short patience window on Ollama first.
	intCtx, cancel := context.WithTimeout(ctx, time.Duration(b.cfg.InteractiveTimeoutSeconds())*time.Second)
	result, err := b.ollama.Ask(intCtx, prompt, system, tier)
	cancel()
	if err == nil {
		return result, "ollama"
	}

	if !b.cfg.OnlineAutoFallback() {
		return fmt.Sprintf("[error: Ollama unavailable/timed out and online fallback is disabled: %v]", err), "none"
	}
	return b.askOnline(ctx, prompt, system, tier)
}

func (b *Brain) askOnline(ctx context.Context, prompt, system string, tier ai.Tier) (string, string) {
	provider, err := b.onlineProvider()
	if err != nil {
		return fmt.Sprintf("[error: %v]", err), "none"
	}
	log.Printf("brain: sending this request to the online provider %q", provider.Name())
	result, err := provider.Ask(ctx, prompt, system, tier)
	if err != nil {
		return fmt.Sprintf("[error: %s failed: %v]", provider.Name(), err), "none"
	}
	return result, provider.Name()
}

// AskStream is Ollama-only, streaming, no fallback — the engine behind
// /nimo --offline. onChunk receives the full accumulated text each time new
// tokens arrive so the caller can edit a status message with live progress.
func (b *Brain) AskStream(ctx context.Context, prompt, system string, tier ai.Tier, onChunk func(string)) (string, error) {
	bgCtx, cancel := context.WithTimeout(ctx, time.Duration(b.cfg.BackgroundTimeoutSeconds())*time.Second)
	defer cancel()
	return b.ollama.AskStream(bgCtx, prompt, system, tier, onChunk)
}

// Mode mirrors ai.Mode so callers outside this package don't need to import
// internal/ai just to say ModeInteractive/ModeBackground.
type Mode = ai.Mode

const (
	ModeInteractive = ai.ModeInteractive
	ModeBackground  = ai.ModeBackground
)
