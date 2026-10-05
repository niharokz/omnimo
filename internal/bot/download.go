package bot

import (
	"context"
	"fmt"
	"strings"

	"gitlab.com/niharokz/omnimo/internal/download"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// ── /download, /d ───────────────────────────────────────────────────────
//
// Supports: a single URL, several URLs in one message (space or newline
// separated — one job each), --audio/-a for yt-dlp audio-only extraction,
// and --history to see recently finished jobs instead of active ones.

func (b *Bot) handleDownload(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}

	if len(u.Args) == 0 {
		b.listDownloads(u)
		return
	}
	if u.Args[0] == "--history" {
		b.listHistory(u)
		return
	}

	audio := false
	var urls []string
	for _, tok := range splitDownloadTokens(u.Args) {
		switch tok {
		case "--audio", "-a":
			audio = true
		default:
			if download.LooksLikeURL(tok) {
				urls = append(urls, tok)
			}
		}
	}

	if len(urls) == 0 {
		b.listDownloads(u)
		return
	}

	if reaction := b.cfg.ReactionDownloadAck(); reaction != "" && u.MessageID != "" {
		_ = b.adapter.SetReaction(u.ChatID, u.MessageID, reaction)
	}

	queued := 0
	var failures []string
	for _, url := range urls {
		if _, err := b.downloads.Enqueue(u.ChatID, u.UserID, url, audio); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", url, err))
			continue
		}
		queued++
	}

	if len(urls) > 1 {
		msg := fmt.Sprintf("Queued %d download(s).", queued)
		if len(failures) > 0 {
			msg += fmt.Sprintf(" %d failed:\n%s", len(failures), strings.Join(failures, "\n"))
		}
		_, _ = b.adapter.SendMessage(u.ChatID, msg, nil)
	} else if len(failures) > 0 {
		_, _ = b.adapter.SendMessage(u.ChatID, "❌ Couldn't start that download: "+failures[0], nil)
	}
}

// splitDownloadTokens splits /download's arguments on whitespace AND
// newlines, since multiple URLs may arrive separated either way depending
// on how the platform delivers multi-line messages.
func splitDownloadTokens(args []string) []string {
	var out []string
	for _, a := range args {
		for _, line := range strings.Split(a, "\n") {
			if f := strings.Fields(line); len(f) > 0 {
				out = append(out, f...)
			}
		}
	}
	return out
}

func (b *Bot) listDownloads(u platform.Update) {
	jobs := b.downloads.ListJobs(u.UserID)
	if len(jobs) == 0 {
		_, _ = b.adapter.SendMessage(u.ChatID, "No downloads yet. Send /download <link> to start one.", nil)
		return
	}

	var lines []string
	var rows [][]platform.Button
	for i, job := range jobs {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, download.StatusText(job)))
		if kb := download.BuildKeyboard(job); kb != nil {
			rows = append(rows, kb.Rows...)
		}
	}
	var kb *platform.Keyboard
	if len(rows) > 0 {
		kb = &platform.Keyboard{Rows: rows}
	}
	_, _ = b.adapter.SendMessage(u.ChatID, strings.Join(lines, "\n"), kb)
}

// listHistory shows recently completed/failed/cancelled/interrupted jobs
// (§5h) — jobs that have fallen out of the active list but are still kept
// around until download.history_retention_hours prunes them.
func (b *Bot) listHistory(u platform.Update) {
	const limit = 15
	jobs := b.downloads.ListHistory(u.UserID, limit)
	if len(jobs) == 0 {
		_, _ = b.adapter.SendMessage(u.ChatID, "No download history yet.", nil)
		return
	}
	var lines []string
	for i, job := range jobs {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, download.StatusText(job)))
	}
	_, _ = b.adapter.SendMessage(u.ChatID, "Recent downloads:\n"+strings.Join(lines, "\n"), nil)
}

func (b *Bot) handleDownloadCallback(ctx context.Context, cb platform.Callback) {
	parts := strings.SplitN(cb.Data, ":", 3)
	if len(parts) != 3 {
		return
	}
	action, jobID := parts[1], parts[2]

	var ok bool
	switch action {
	case "pause":
		ok = b.downloads.Pause(jobID)
	case "resume":
		ok = b.downloads.Resume(jobID)
	case "cancel":
		ok = b.downloads.Cancel(jobID)
	case "retry":
		ok = b.downloads.Retry(jobID)
	case "delete":
		ok = b.downloads.Delete(jobID)
	}
	if !ok {
		_, _ = b.adapter.SendMessage(cb.ChatID, "That action couldn't be applied — the job may have moved on already.", nil)
	}
}
