package bot

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /note, /n ───────────────────────────────────────────────────────────

func (b *Bot) handleNote(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}

	args := u.Args
	asNew := false
	if len(args) > 0 && (args[0] == "--new" || args[0] == "-n") {
		asNew = true
		args = args[1:]
	}

	text := strings.TrimSpace(strings.Join(args, " "))
	if text == "" {
		_, _ = b.adapter.SendMessage(u.ChatID, "Usage: /note <text>  (or /note --new/-n <text> for a separate timestamped note file)", nil)
		return
	}

	if asNew {
		b.saveNewNote(u, text)
		return
	}
	b.appendNote(u, text)
}

// appendNote is the original /note behavior: one line appended to the
// single running paths.note_file.
func (b *Bot) appendNote(u platform.Update, text string) {
	path := b.cfg.NoteFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("bot: /note: creating dir for %s: %v", path, err)
		b.ackNote(u, false)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("bot: /note: opening %s: %v", path, err)
		b.ackNote(u, false)
		return
	}
	defer f.Close()

	line := fmt.Sprintf("omnimo %s: %s\n", time.Now().Format("2006-01-02 15:04:05"), text)
	if _, err := f.WriteString(line); err != nil {
		log.Printf("bot: /note: writing %s: %v", path, err)
		b.ackNote(u, false)
		return
	}
	b.ackNote(u, true)
}

// saveNewNote is the /note --new / -n feature: instead of appending to the
// single note file, write a brand new timestamped markdown file into
// paths.notes_dir, named omnimo_note_DDMMYYYYHH24MISS.md.
func (b *Bot) saveNewNote(u platform.Update, text string) {
	dir := b.cfg.NotesDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("bot: /note --new: creating dir %s: %v", dir, err)
		b.ackNote(u, false)
		return
	}

	now := time.Now()
	filename := fmt.Sprintf("omnimo_note_%s.md", now.Format("02012006150405"))
	path := filepath.Join(dir, filename)

	content := fmt.Sprintf("# Note — %s\n\n%s\n", now.Format("2006-01-02 15:04:05"), text)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		log.Printf("bot: /note --new: writing %s: %v", path, err)
		b.ackNote(u, false)
		return
	}
	b.ackNote(u, true)
}

// ackNote reacts on the user's own message rather than replying with text,
// keeping /note out of the way.
func (b *Bot) ackNote(u platform.Update, ok bool) {
	kind := "failure"
	if ok {
		kind = "success"
	}
	reaction := b.cfg.ReactionNote(kind)
	if reaction == "" || u.MessageID == "" {
		return
	}
	_ = b.adapter.SetReaction(u.ChatID, u.MessageID, reaction)
}
