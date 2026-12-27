// Package outbox implements the Kronos → Omnimo message-folder contract:
// Kronos (and other producers, e.g. `omnimo notify`) write message files
// into outbox.dir; Omnimo is the only thing that ever talks to Telegram,
// so it polls that folder and delivers each message in order. See
// ARCHITECTURE.md's "Outbox contract" section — Kronos is coded against
// that section plus this package's Message shape, so keep them in sync.
package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/persona"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// Version is the only supported Message.Version. A file with any other
// value is treated as malformed and moved to outbox/failed/.
const Version = 1

// Message is one outbox file's JSON shape (version 1). See the package doc
// comment and ARCHITECTURE.md for the full contract.
type Message struct {
	Version int    `json:"version"`
	Kind    string `json:"kind"`            // notice | alert | briefing
	Source  string `json:"source"`          // who sent it, e.g. "kronos", "omnimo-cli"
	Title   string `json:"title,omitempty"` // short label (job name for alerts)
	Text    string `json:"text"`            // plain text, non-empty
	Created string `json:"created"`         // RFC 3339 — used for the max-age check
}

var validKind = map[string]bool{"notice": true, "alert": true, "briefing": true}

// Write is the reference implementation of the outbox folder contract's
// producer side: marshal msg, write it to "<name>.json.tmp", then rename
// to "<name>.json" (name = "<unix-nanoseconds>-<kind>.json"), so a reader
// polling the directory never sees a partial file. Used by `omnimo notify`
// and by tests; Kronos implements the same contract independently.
func Write(dir string, msg Message) error {
	if msg.Version == 0 {
		msg.Version = Version
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("outbox: creating %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(msg, "", "  ")
	if err != nil {
		return fmt.Errorf("outbox: marshaling message: %w", err)
	}

	base := fmt.Sprintf("%d-%s.json", time.Now().UnixNano(), msg.Kind)
	tmp := filepath.Join(dir, base+".tmp")
	final := filepath.Join(dir, base)

	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("outbox: writing %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return fmt.Errorf("outbox: renaming %s: %w", tmp, err)
	}
	return nil
}

// Sender is the minimal platform.Adapter capability the outbox needs —
// satisfied directly by any platform.Adapter, and small enough to fake in
// tests without a real Telegram connection. SetReaction is here so the
// briefing commentary message can get the same ollama/deepseek backend
// emoji a normal /nimo reply gets (see sendBriefingCommentary) — without
// it, a fake Sender in tests can still skip reacting by returning nil.
type Sender interface {
	SendMessage(chatID, text string, kb *platform.Keyboard) (platform.Message, error)
	SetReaction(chatID, messageID, emoji string) error
}

// Processor polls outbox.dir and delivers each message, one at a time, in
// file-name order (oldest first — the unix-nanoseconds prefix makes
// lexical and chronological order the same thing).
type Processor struct {
	cfg     *config.Config
	sender  Sender
	brain   *brain.Brain
	persona *persona.Persona

	failMu    sync.Mutex
	lastFail  map[string]time.Time // absolute file path -> last send-failure time, for the 30s retry backoff
	delivered map[string]bool      // sent, but the file could not be removed — never send these again
}

// New builds a Processor. brain/persona may be nil if the caller never
// expects a "briefing" message (e.g. in tests exercising only
// notice/alert) — a nil brain/persona on a briefing message is handled
// gracefully (logged, commentary skipped) rather than panicking.
func New(cfg *config.Config, sender Sender, br *brain.Brain, p *persona.Persona) *Processor {
	return &Processor{
		cfg:       cfg,
		sender:    sender,
		brain:     br,
		persona:   p,
		lastFail:  map[string]time.Time{},
		delivered: map[string]bool{},
	}
}

// Start creates outbox.dir and outbox.dir/failed if missing, then — if
// NotifyChatID is configured — launches the single polling goroutine,
// stopped by ctx. If NotifyChatID is unset, it logs a warning and returns
// without starting the loop: files simply wait in the folder until it is.
func (p *Processor) Start(ctx context.Context) {
	dir := p.cfg.OutboxDir()
	failedDir := filepath.Join(dir, "failed")
	if err := os.MkdirAll(failedDir, 0o755); err != nil {
		log.Printf("outbox: creating %s: %v", failedDir, err)
		return
	}

	chatID := strings.TrimSpace(p.cfg.NotifyChatID())
	if chatID == "" {
		log.Printf("outbox: NOTIFY_CHAT_ID is not set — outbox delivery is paused; messages will wait in %s", dir)
		return
	}

	interval := time.Duration(p.cfg.OutboxPollSeconds()) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	go p.loop(ctx, chatID, dir, failedDir, interval)
}

func (p *Processor) loop(ctx context.Context, chatID, dir, failedDir string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.processOnce(ctx, chatID, dir, failedDir)
		}
	}
}

// ProcessOnce runs a single poll pass synchronously — the entry point
// tests use, and a reasonable hook for a future manual "flush the outbox
// now" affordance. It's a no-op (after ensuring the folders exist) if
// NotifyChatID isn't set.
func (p *Processor) ProcessOnce(ctx context.Context) {
	dir := p.cfg.OutboxDir()
	failedDir := filepath.Join(dir, "failed")
	if err := os.MkdirAll(failedDir, 0o755); err != nil {
		log.Printf("outbox: creating %s: %v", failedDir, err)
		return
	}
	chatID := strings.TrimSpace(p.cfg.NotifyChatID())
	if chatID == "" {
		return
	}
	p.processOnce(ctx, chatID, dir, failedDir)
}

// processOnce lists outbox.dir (ignoring dotfiles, *.tmp, and
// subdirectories like failed/), sorts by file name — which, since names
// start with unix-nanoseconds, is also oldest-first — and processes each
// one in turn.
func (p *Processor) processOnce(ctx context.Context, chatID, dir, failedDir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("outbox: reading %s: %v", dir, err)
		return
	}

	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if strings.HasPrefix(n, ".") || !strings.HasSuffix(n, ".json") {
			continue // dotfiles and *.tmp (and anything else non-.json) are ignored
		}
		names = append(names, n)
	}
	sort.Strings(names)

	for _, n := range names {
		p.processFileSafe(ctx, chatID, dir, failedDir, n)
	}
}

// processFileSafe wraps processFile in panic recovery — one bad message
// must never stop the loop (or take the whole bot down, since this runs on
// its own goroutine with no other recovery wrapper above it).
func (p *Processor) processFileSafe(ctx context.Context, chatID, dir, failedDir, name string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("outbox: panic processing %s: %v\n%s", name, r, debug.Stack())
		}
	}()
	p.processFile(ctx, chatID, dir, failedDir, name)
}

// processFile sends one file of the outbox, once, and then removes it.
func (p *Processor) processFile(ctx context.Context, chatID, dir, failedDir, name string) {
	path := filepath.Join(dir, name)

	// Already sent but still on disk (remove failed earlier): just retry the
	// cleanup, never the send.
	if p.wasDelivered(path) {
		p.finish(path, failedDir, name)
		return
	}

	// Send-failure backoff: don't retry a file in a tight loop — wait at
	// least 30s between attempts on the same file.
	if p.recentlyFailed(path) {
		return
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		// Most likely gone already (deleted/moved by a previous pass);
		// nothing to do.
		return
	}

	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		p.moveToFailed(path, failedDir, name, fmt.Sprintf("bad JSON: %v", err))
		return
	}
	if msg.Version != Version {
		p.moveToFailed(path, failedDir, name, fmt.Sprintf("unsupported version %d", msg.Version))
		return
	}
	if !validKind[msg.Kind] {
		p.moveToFailed(path, failedDir, name, fmt.Sprintf("unknown kind %q", msg.Kind))
		return
	}
	if strings.TrimSpace(msg.Source) == "" {
		p.moveToFailed(path, failedDir, name, "missing source")
		return
	}
	if strings.TrimSpace(msg.Text) == "" {
		p.moveToFailed(path, failedDir, name, "empty text")
		return
	}
	created, err := time.Parse(time.RFC3339, msg.Created)
	if err != nil {
		p.moveToFailed(path, failedDir, name, fmt.Sprintf("bad created timestamp %q: %v", msg.Created, err))
		return
	}
	if maxAge := time.Duration(p.cfg.OutboxMaxAgeHours()) * time.Hour; maxAge > 0 && time.Since(created) > maxAge {
		p.moveToFailed(path, failedDir, name, fmt.Sprintf("older than max_age_hours (created %s)", msg.Created))
		return
	}

	switch msg.Kind {
	case "notice":
		if err := p.send(chatID, msg.Text); err != nil {
			p.markFailed(path, err)
			return
		}

	case "alert":
		text := "⚠️ " + msg.Source
		if strings.TrimSpace(msg.Title) != "" {
			text += ": " + msg.Title
		}
		text += "\n" + msg.Text
		if err := p.send(chatID, text); err != nil {
			p.markFailed(path, err)
			return
		}

	case "briefing":
		if err := p.send(chatID, msg.Text); err != nil {
			p.markFailed(path, err)
			return
		}
		// The slow AI commentary runs on its own goroutine so alerts queued
		// behind the briefing are not held up for minutes.
		go p.commentarySafe(ctx, chatID, msg.Text)
	}

	log.Printf("outbox: sent %s (%s, %s)", name, msg.Kind, msg.Source)
	p.clearFailure(path)
	p.finish(path, failedDir, name)
}

// finish removes a delivered file. If that fails (e.g. the file belongs to
// another user), it is parked in failed/ or, failing that too, remembered
// so it is never sent twice by this process.
func (p *Processor) finish(path, failedDir, name string) {
	err := os.Remove(path)
	if err == nil || os.IsNotExist(err) {
		p.setDelivered(path, false)
		return
	}
	if os.Rename(path, filepath.Join(failedDir, name+".sent")) == nil {
		p.setDelivered(path, false)
		return
	}
	if !p.wasDelivered(path) {
		log.Printf("outbox: %s was sent but cannot be removed (%v) — fix the folder permissions; it will not be re-sent", name, err)
	}
	p.setDelivered(path, true)
}

func (p *Processor) wasDelivered(path string) bool {
	p.failMu.Lock()
	defer p.failMu.Unlock()
	return p.delivered[path]
}

func (p *Processor) setDelivered(path string, on bool) {
	p.failMu.Lock()
	defer p.failMu.Unlock()
	if on {
		p.delivered[path] = true
	} else {
		delete(p.delivered, path)
	}
}

// commentarySafe is sendBriefingCommentary with panic recovery (it runs on
// its own goroutine, outside processFileSafe's recovery).
func (p *Processor) commentarySafe(ctx context.Context, chatID, agenda string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("outbox: panic in briefing commentary: %v\n%s", r, debug.Stack())
		}
	}()
	p.sendBriefingCommentary(ctx, chatID, agenda)
}

// sendBriefingCommentary generates Nimo's commentary on an already-sent
// briefing agenda and sends it as a follow-up message. Best-effort: the
// agenda has already gone out by the time this runs, so a failure here is
// logged and otherwise ignored.
func (p *Processor) sendBriefingCommentary(ctx context.Context, chatID, agenda string) {
	if p.brain == nil || p.persona == nil {
		log.Printf("outbox: briefing commentary skipped — no brain/persona configured")
		return
	}
	system := p.persona.BuildSystemPrompt("")
	prompt := p.cfg.BriefingPrompt() + "\n\nSchedule:\n\n" + agenda

	// It waits while relay works or the memory is full.
	text, err := p.brain.Background(ctx, ai.Request{System: system, Prompt: prompt, Tier: ai.TierDeep, MaxTokens: 800}, true)
	if err != nil {
		log.Printf("outbox: briefing commentary failed: %v", err)
		return
	}
	cleaned := stripThinking(text)
	if cleaned == "" {
		return
	}
	sent, err := p.sender.SendMessage(chatID, cleaned, nil)
	if err != nil {
		log.Printf("outbox: sending briefing commentary: %v", err)
		return
	}
	// Same backend-emoji reaction a normal /nimo reply gets (see
	// bot.handleNimo) — was previously missing here because Sender only
	// exposed SendMessage, so there was nothing to react on with.
	if reaction := p.cfg.BackendEmoji("ollama"); reaction != "" {
		if err := p.sender.SetReaction(chatID, sent.MessageID, reaction); err != nil {
			log.Printf("outbox: reacting to briefing commentary: %v", err)
		}
	}
}

func (p *Processor) send(chatID, text string) error {
	_, err := p.sender.SendMessage(chatID, text, nil)
	return err
}

func (p *Processor) moveToFailed(path, failedDir, name, reason string) {
	dest := filepath.Join(failedDir, name)
	if err := os.Rename(path, dest); err != nil {
		log.Printf("outbox: moving %s to failed/: %v", name, err)
		return
	}
	p.clearFailure(path)
	log.Printf("outbox: %s moved to failed/ (%s)", name, reason)
}

func (p *Processor) recentlyFailed(path string) bool {
	p.failMu.Lock()
	defer p.failMu.Unlock()
	t, ok := p.lastFail[path]
	return ok && time.Since(t) < 30*time.Second
}

func (p *Processor) markFailed(path string, err error) {
	log.Printf("outbox: sending %s failed, will retry: %v", filepath.Base(path), err)
	p.failMu.Lock()
	p.lastFail[path] = time.Now()
	p.failMu.Unlock()
}

func (p *Processor) clearFailure(path string) {
	p.failMu.Lock()
	delete(p.lastFail, path)
	p.failMu.Unlock()
}

// thinkTagRe/stripThinking mirror internal/bot's stripThinking exactly —
// duplicated rather than imported to avoid an import cycle (internal/bot
// imports internal/outbox to wire the processor into Bot.Start), the same
// tradeoff cmd/omnimo/main.go already makes for the same reason (see its
// stripThinkingCLI).
var thinkTagRe = regexp.MustCompile(`(?s)<think>.*?</think>`)

func stripThinking(text string) string {
	cleaned := strings.TrimSpace(thinkTagRe.ReplaceAllString(text, ""))
	if cleaned == "" {
		return strings.TrimSpace(text)
	}
	return cleaned
}
