package bot

import (
	"context"
	"fmt"
	"log"
	"strings"

	"gitlab.com/niharokz/omnimo/internal/platform"
	"gitlab.com/niharokz/omnimo/internal/trove"
)

// ── /download, /d ───────────────────────────────────────────────────────
//
// Omnimo downloads nothing itself: this file is a thin Telegram front-end
// for Trove (internal/trove). The commands are unchanged from before:
//
//	/download <link(s)>   queue everything in the message (Trove finds the links)
//	/download --audio <link>   (-a) same with preset "audio"
//	/download             unfinished jobs with pause/resume/cancel/retry/delete buttons
//	/download --history   the last few finished jobs
//
// Completion and failure messages are not sent from here: Trove writes them
// into the outbox folder itself, and the outbox consumer delivers them.

const (
	downloadListMax = 25 // jobs shown in one list message (keeps it under Telegram's limit)
	downloadHistory = 15 // jobs shown by --history
)

// handleDownload gives the links of a message to Trove; --history lists the last ones.
func (b *Bot) handleDownload(ctx context.Context, u platform.Update) {
	if !b.isAllowed(u) {
		b.deny(u)
		return
	}

	if len(u.Args) > 0 && u.Args[0] == "--history" {
		b.listHistory(ctx, u)
		return
	}

	audio, rest := splitDownloadFlags(u.Args)
	if len(rest) == 0 {
		b.listDownloads(ctx, u)
		return
	}

	if reaction := b.cfg.ReactionDownloadAck(); reaction != "" && u.MessageID != "" {
		_ = b.adapter.SetReaction(u.ChatID, u.MessageID, reaction)
	}

	// Trove extracts the links itself, so it gets the message as typed
	// (including any --audio flag, which is not a link and is ignored there).
	text := u.Text
	if strings.TrimSpace(text) == "" {
		text = strings.Join(rest, " ")
	}
	req := trove.AddRequest{Text: text}
	if audio {
		req.Preset = "audio"
	}

	results, err := b.trove.Add(ctx, req)
	if err != nil {
		_, _ = b.adapter.SendMessage(u.ChatID, "❌ "+err.Error(), nil)
		return
	}

	// Success is silent (the 👀 reaction is the ack); only refused links and
	// duplicates get a reply, all in one message.
	var notes []string
	for _, r := range results {
		switch {
		case r.Error != "":
			notes = append(notes, "❌ "+truncateRunes(r.URL, 60)+": "+r.Error)
		case r.Duplicate && r.Job != nil:
			notes = append(notes, duplicateLine(*r.Job))
		}
	}
	if len(results) == 0 {
		notes = append(notes, "❌ Trove didn't return a result for that message.")
	}
	if len(notes) > 0 {
		_, _ = b.adapter.SendMessage(u.ChatID, strings.Join(notes, "\n"), nil)
	}
}

// splitDownloadFlags pulls --audio/-a out of /download's arguments and
// returns what's left (the links and any other words).
func splitDownloadFlags(args []string) (audio bool, rest []string) {
	for _, a := range args {
		switch a {
		case "--audio", "-a":
			audio = true
		default:
			rest = append(rest, a)
		}
	}
	return audio, rest
}

// duplicateLine is the reply for a link Trove already has. A finished job
// is "already downloaded"; one still in flight is reported as what it is.
func duplicateLine(j trove.Job) string {
	switch j.Status {
	case trove.StatusCompleted, trove.StatusPartial:
		return "already downloaded: " + jobTitle(j)
	default:
		return fmt.Sprintf("already in Trove (%s): %s", j.Status, jobTitle(j))
	}
}

func (b *Bot) listDownloads(ctx context.Context, u platform.Update) {
	text, kb, err := b.renderOpenList(ctx)
	if err != nil {
		_, _ = b.adapter.SendMessage(u.ChatID, "❌ "+err.Error(), nil)
		return
	}
	_, _ = b.adapter.SendMessage(u.ChatID, text, kb)
}

// renderOpenList builds the unfinished-jobs message and its keyboard:
// everything Trove has in open.md (running) followed by pending.md (queued,
// paused, retrying). Used both for a fresh /download and to refresh the
// same message after a button tap.
func (b *Bot) renderOpenList(ctx context.Context) (string, *platform.Keyboard, error) {
	open, err := b.trove.List(ctx, "open", downloadListMax)
	if err != nil {
		return "", nil, err
	}
	pending, err := b.trove.List(ctx, "pending", downloadListMax)
	if err != nil {
		return "", nil, err
	}
	jobs := append(open, pending...)
	if len(jobs) == 0 {
		return "No unfinished downloads. Send /download <link> to start one.", nil, nil
	}

	extra := 0
	if len(jobs) > downloadListMax {
		extra = len(jobs) - downloadListMax
		jobs = jobs[:downloadListMax]
	}

	var lines []string
	var rows [][]platform.Button
	for i, j := range jobs {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, statusLine(j)))
		if row := jobButtons(i+1, j); len(row) > 0 {
			rows = append(rows, row)
		}
	}
	if extra > 0 {
		lines = append(lines, fmt.Sprintf("…and %d more", extra))
	}
	var kb *platform.Keyboard
	if len(rows) > 0 {
		kb = &platform.Keyboard{Rows: rows}
	}
	return strings.Join(lines, "\n"), kb, nil
}

// listHistory shows the most recently finished jobs (completed, partial,
// failed, cancelled). Trove keeps them; how long is its own setting.
func (b *Bot) listHistory(ctx context.Context, u platform.Update) {
	jobs, err := b.trove.List(ctx, "closed", downloadHistory)
	if err != nil {
		_, _ = b.adapter.SendMessage(u.ChatID, "❌ "+err.Error(), nil)
		return
	}
	if len(jobs) == 0 {
		_, _ = b.adapter.SendMessage(u.ChatID, "No download history yet.", nil)
		return
	}
	var lines []string
	for i, j := range jobs {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, statusLine(j)))
	}
	_, _ = b.adapter.SendMessage(u.ChatID, "Recent downloads:\n"+strings.Join(lines, "\n"), nil)
}

// handleDownloadCallback runs a button tap (dl:<action>:<id>) against
// Trove, then redraws the list in place so the tap visibly did something.
func (b *Bot) handleDownloadCallback(ctx context.Context, cb platform.Callback) {
	parts := strings.SplitN(cb.Data, ":", 3)
	if len(parts) != 3 {
		return
	}
	action, jobID := parts[1], parts[2]

	var err error
	switch action {
	case "pause", "resume", "cancel", "retry":
		_, err = b.trove.Action(ctx, jobID, action)
	case "delete":
		err = b.trove.Delete(ctx, jobID, false)
	default:
		return
	}

	if err != nil {
		msg := "❌ " + err.Error()
		if trove.IsConflict(err) || trove.IsNotFound(err) {
			msg = "That action no longer applies — the job has moved on."
		}
		_, _ = b.adapter.SendMessage(cb.ChatID, msg, nil)
	}

	text, kb, rerr := b.renderOpenList(ctx)
	if rerr != nil {
		log.Printf("bot: /download: refreshing list after %q: %v", action, rerr)
		return
	}
	if eerr := b.adapter.EditMessage(cb.ChatID, cb.MessageID, text, kb); eerr != nil {
		log.Printf("bot: /download: editing list message: %v", eerr)
	}
}

// ── Status text ─────────────────────────────────────────────────────────

// statusLine is the one-line description of a job, e.g.
//
//	▶ 62.4% · 412 MB/660 MB · 8.2 MB/s · 30s — Some video
func statusLine(j trove.Job) string {
	title := jobTitle(j)
	switch j.Status {
	case trove.StatusDownloading:
		var parts []string
		if j.Kind == "playlist" && j.ChildrenTotal > 0 {
			parts = append(parts, fmt.Sprintf("%d/%d items", j.ChildrenDone, j.ChildrenTotal))
		}
		if j.Percent > 0 || j.TotalBytes > 0 {
			parts = append(parts, fmt.Sprintf("%.1f%%", j.Percent))
		}
		switch {
		case j.TotalBytes > 0:
			parts = append(parts, formatBytes(j.DoneBytes)+"/"+formatBytes(j.TotalBytes))
		case j.DoneBytes > 0:
			parts = append(parts, formatBytes(j.DoneBytes))
		}
		if j.SpeedBps > 0 {
			parts = append(parts, formatSpeed(j.SpeedBps))
		}
		if j.EtaSeconds > 0 {
			parts = append(parts, formatETA(j.EtaSeconds))
		}
		if len(parts) == 0 {
			return "▶ downloading — " + title
		}
		return "▶ " + strings.Join(parts, " · ") + " — " + title
	case trove.StatusResolving:
		return "🔍 resolving — " + title
	case trove.StatusQueued:
		return "⏳ queued — " + title
	case trove.StatusPaused:
		if j.Percent > 0 {
			return fmt.Sprintf("⏸ paused at %.1f%% — %s", j.Percent, title)
		}
		return "⏸ paused — " + title
	case trove.StatusRetrying:
		line := fmt.Sprintf("🔄 retrying (attempt %d) — %s", j.Attempts, title)
		if j.Error != "" {
			line += ": " + truncateRunes(j.Error, 100)
		}
		return line
	case trove.StatusSeeding:
		return "🌱 seeding — " + title
	case trove.StatusCompleted:
		return "✅ " + title
	case trove.StatusPartial:
		if j.ChildrenTotal > 0 {
			return fmt.Sprintf("⚠️ partial (%d/%d) — %s", j.ChildrenDone, j.ChildrenTotal, title)
		}
		return "⚠️ partial — " + title
	case trove.StatusFailed:
		line := "❌ failed — " + title
		if j.Error != "" {
			line += ": " + truncateRunes(j.Error, 100)
		}
		return line
	case trove.StatusCancelled:
		return "⏹ cancelled — " + title
	default:
		return fmt.Sprintf("• %s — %s", j.Status, title)
	}
}

// jobTitle is the job's title, or its link, or its id — whichever exists.
func jobTitle(j trove.Job) string {
	switch {
	case strings.TrimSpace(j.Title) != "":
		return truncateRunes(strings.TrimSpace(j.Title), 80)
	case j.URL != "":
		return truncateRunes(j.URL, 80)
	default:
		return j.ID
	}
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// formatBytes uses binary units labelled MB/GB, matching what Trove's own
// progress strings show: 432013312 → "412 MB".
func formatBytes(n int64) string {
	const (
		kb = int64(1) << 10
		mb = int64(1) << 20
		gb = int64(1) << 30
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gb))
	case n >= 10*mb:
		return fmt.Sprintf("%.0f MB", float64(n)/float64(mb))
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.0f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatSpeed(bps int64) string {
	const (
		kb = int64(1) << 10
		mb = int64(1) << 20
	)
	switch {
	case bps >= mb:
		return fmt.Sprintf("%.1f MB/s", float64(bps)/float64(mb))
	case bps >= kb:
		return fmt.Sprintf("%.0f KB/s", float64(bps)/float64(kb))
	default:
		return fmt.Sprintf("%d B/s", bps)
	}
}

func formatETA(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
	default:
		return fmt.Sprintf("%dh%02dm", sec/3600, (sec%3600)/60)
	}
}

// ── Buttons ─────────────────────────────────────────────────────────────

// jobButtons is the button row for one job, per Trove's status table
// (API.md). n is the job's number in the list message; it is part of every
// label so a button can be matched to its line ("⏸ 2" pauses job 2).
//
//	queued                  pause · cancel · delete
//	paused                  resume · cancel · delete
//	retrying                resume (= now) · cancel · delete
//	resolving, downloading  pause · cancel
//	seeding                 cancel (stops seeding, keeps files)
//	partial, failed,
//	cancelled               retry · delete
//	completed               delete
//
// Delete is not offered while a job is active, and restart (which wipes
// partial data) is deliberately not offered at all.
func jobButtons(n int, j trove.Job) []platform.Button {
	btn := func(emoji, action string) platform.Button {
		return platform.Button{
			Label:        fmt.Sprintf("%s %d", emoji, n),
			CallbackData: "dl:" + action + ":" + j.ID,
		}
	}
	switch j.Status {
	case trove.StatusQueued:
		return []platform.Button{btn("⏸", "pause"), btn("⏹", "cancel"), btn("🗑", "delete")}
	case trove.StatusPaused, trove.StatusRetrying:
		return []platform.Button{btn("▶️", "resume"), btn("⏹", "cancel"), btn("🗑", "delete")}
	case trove.StatusResolving, trove.StatusDownloading:
		return []platform.Button{btn("⏸", "pause"), btn("⏹", "cancel")}
	case trove.StatusSeeding:
		return []platform.Button{btn("⏹", "cancel")}
	case trove.StatusPartial, trove.StatusFailed, trove.StatusCancelled:
		return []platform.Button{btn("🔁", "retry"), btn("🗑", "delete")}
	case trove.StatusCompleted:
		return []platform.Button{btn("🗑", "delete")}
	default:
		return nil
	}
}
