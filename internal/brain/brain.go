// Package brain decides which AI answers: what may go online and what stays
// on the server, what it may cost, and when the server has room for Ollama.
// This is the only package that imports both internal/ai and concrete
// provider packages, so provider.go itself stays dependency-free.
//
//	brain.go   the way of a question: online first, then Ollama
//	guard.go   when Ollama may start: memory, relay's work, one at a time
//	budget.go  what the online provider may cost in a month
package brain

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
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
	guard  guard
}

func New(cfg *config.Config, ollamaClient *ollama.Client) *Brain {
	return &Brain{cfg: cfg, ollama: ollamaClient, guard: newGuard(cfg, ollamaClient)}
}

// localTokens is the longest answer of Ollama to someone who waits: on a
// CPU each hundred tokens take about 20 seconds.
const localTokens = 500

// Question is one question of a person who waits for the answer.
type Question struct {
	Prompt  string
	System  string       // may go online: nothing of the notes, facts or money in it
	History []ai.Message // may go online

	// PrivateSystem and PrivateHistory are for Ollama only. They are used
	// when the question is private, or when there is no online AI at all.
	PrivateSystem  string
	PrivateHistory []ai.Message
	Private        bool // never online

	Tier ai.Tier
	JSON bool

	OnLocal func(why string) // Ollama starts now, which takes minutes. why: "" or why not online
	OnChunk func(text string)
}

// Answer is the text and who wrote it: "ollama", "deepseek", or "none" with Err.
type Answer struct {
	Text    string
	Backend string
	Private bool // it may hold private things: keep it from the online AI
	Err     error
}

// BusyError says in plain words why Ollama may not run now.
type BusyError struct{ Why string }

func (e *BusyError) Error() string { return e.Why }

// Answer asks the online AI first and Ollama if that fails. A private
// question, or one with a private word in it, goes to Ollama only.
func (b *Brain) Answer(ctx context.Context, q Question) Answer {
	private := q.Private || b.IsPrivate(q.Prompt)
	why := ""
	if !private && b.cfg.OnlineReady() {
		text, name, err := b.askOnline(ctx, ai.Request{System: q.System, History: q.History, Prompt: q.Prompt,
			Tier: q.Tier, JSON: q.JSON, MaxTokens: b.cfg.OnlineMaxTokens()})
		if err == nil {
			return Answer{Text: text, Backend: name}
		}
		log.Printf("brain: online: %v", err)
		why = "The online AI did not answer."
		if _, over := err.(*budgetError); over {
			why = err.Error()
		}
	}

	r := ai.Request{System: q.System, History: q.History, Prompt: q.Prompt, Tier: q.Tier, JSON: q.JSON, MaxTokens: localTokens}
	if private || !b.cfg.OnlineReady() {
		private = true
		if q.PrivateSystem != "" {
			r.System = q.PrivateSystem
		}
		r.History = q.PrivateHistory
	}
	lctx, cancel := context.WithTimeout(ctx, time.Duration(b.cfg.InteractiveTimeoutSeconds())*time.Second)
	defer cancel()
	text, err := b.local(lctx, r, false, func() {
		if q.OnLocal != nil {
			q.OnLocal(why)
		}
	}, q.OnChunk)
	if err != nil {
		if why != "" {
			err = fmt.Errorf("%s %w", why, err)
		}
		return Answer{Backend: "none", Private: private, Err: err}
	}
	return Answer{Text: text, Backend: b.ollama.Name(), Private: private}
}

// Background is for work nobody waits for: Ollama only, never online. wait:
// it waits for a free server, at most background_timeout_seconds; else it is
// left out when the server is busy.
func (b *Brain) Background(ctx context.Context, r ai.Request, wait bool) (string, error) {
	return b.local(ctx, r, wait, nil, nil)
}

// AskStream is Ollama only, as long as background_timeout_seconds — the
// engine behind /nimo --offline. It does not wait for a busy server.
func (b *Brain) AskStream(ctx context.Context, r ai.Request, onChunk func(string)) (string, error) {
	return b.local(ctx, r, false, nil, onChunk)
}

func (b *Brain) askOnline(ctx context.Context, r ai.Request) (text, name string, err error) {
	name = b.cfg.OnlineProvider()
	factory, ok := onlineFactories[name]
	if !ok {
		return "", name, fmt.Errorf("unknown online provider %q (not registered)", name)
	}
	settle, err := b.reserve(r)
	if err != nil {
		return "", name, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(b.cfg.OnlineTimeoutSeconds())*time.Second)
	defer cancel()
	log.Printf("brain: sending this request to the online provider %q", name)
	text, usage, err := factory(b.cfg).Ask(ctx, r)
	settle(usage, err)
	if err != nil {
		return "", name, fmt.Errorf("%s: %w", name, err)
	}
	return text, name, nil
}

// secretRe finds what looks like a key or a token: 20 characters or more
// without a space, with letters and digits.
var secretRe = regexp.MustCompile(`[A-Za-z0-9_\-+/=]{20,}`)

// IsPrivate reports whether a text has one of ai.private_words in it, or
// something that looks like a key.
func (b *Brain) IsPrivate(text string) bool {
	for _, s := range secretRe.FindAllString(text, -1) {
		if strings.ContainsAny(s, "0123456789") && strings.ContainsAny(strings.ToLower(s), "abcdefghijklmnopqrstuvwxyz") {
			return true
		}
	}
	for _, w := range b.cfg.PrivateWords() {
		if re, err := regexp.Compile(`(?i)\b` + regexp.QuoteMeta(w) + `s?\b`); err == nil && re.MatchString(text) {
			return true
		}
	}
	return false
}
