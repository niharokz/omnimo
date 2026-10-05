// Package download runs background download jobs: queueing, concurrency,
// pause/resume/cancel/delete/retry, and persistence across restarts.
//
// A Job is held in-memory (Manager.jobs) and mirrored to disk
// (config.DownloadJobsFile()) on every mutation, written atomically via a
// temp-file-then-rename so a crash mid-write can't corrupt it.
// `download.concurrency` worker goroutines pull job IDs off a channel and
// run the actual download, editing the job's own chat message with
// progress every config.DownloadProgressIntervalSeconds() seconds.
//
// Classification (see classify.go): magnet/`.torrent` → transmission-cli.
// An obvious direct-file URL (by extension) → the native resumable
// downloader (native.go). Everything else → yt-dlp first (it supports
// hundreds of sites); if yt-dlp itself reports the URL unsupported, the job
// falls back to the native downloader.
//
// Pause/resume for subprocess jobs (yt-dlp, transmission-cli) sends
// SIGSTOP/SIGCONT to the whole process group — OS level suspension, works
// identically across tools with no tool-specific support. Native-downloader
// jobs have no subprocess to signal, so they're paused/cancelled via a
// per-job context (see nativeControl in native.go) — the copy loop checks
// it between chunks, so shutdown is always clean at a byte boundary.
package download

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// Notifier is the subset of platform.Adapter the download manager needs to
// push status updates. Satisfied directly by any platform.Adapter.
type Notifier interface {
	SendMessage(chatID, text string, kb *platform.Keyboard) (platform.Message, error)
	EditMessage(chatID, messageID, text string, kb *platform.Keyboard) error
}

type Job struct {
	ID        string  `json:"id"`
	UserID    string  `json:"user_id"`
	ChatID    string  `json:"chat_id"`
	MessageID string  `json:"message_id"`
	URL       string  `json:"url"`
	Kind      string  `json:"kind"` // torrent | ytdlp | direct
	Audio     bool    `json:"audio,omitempty"`
	Dest      string  `json:"dest"`
	Status    string  `json:"status"` // queued|running|paused|completed|cancelled|interrupted|failed
	Pct       float64 `json:"pct"`
	HasPct    bool    `json:"has_pct"`
	Filename  string  `json:"filename"`
	Error     string  `json:"error"`
	CreatedAt string  `json:"created_at"`

	// Populated by the native downloader (native.go) and, where derivable,
	// by progress scanning on subprocess jobs — used for the live
	// speed/ETA line in status messages (§5g).
	TotalBytes int64   `json:"total_bytes,omitempty"`
	DoneBytes  int64   `json:"done_bytes,omitempty"`
	SpeedBps   float64 `json:"speed_bps,omitempty"`

	// FinishedAt marks when a job reached a terminal state, used by the
	// history auto-cleanup sweep and /download --history's ordering.
	FinishedAt string `json:"finished_at,omitempty"`
}

func isTerminal(status string) bool {
	switch status {
	case "completed", "cancelled", "interrupted", "failed":
		return true
	default:
		return false
	}
}

var (
	pctRe = regexp.MustCompile(`(\d{1,3}(?:\.\d+)?)\s*%`)

	filenamePatterns = map[string]*regexp.Regexp{
		KindYtdlp:   regexp.MustCompile(`(?:Destination:\s*|Merging formats into\s*")([^"\n]+)"?`),
		KindTorrent: regexp.MustCompile(`(?m)^Name:\s*(.+)$`),
	}
)

type Manager struct {
	cfg      *config.Config
	notifier Notifier

	mu      sync.Mutex
	jobs    map[string]*Job
	procs   map[string]*exec.Cmd
	natives map[string]*nativeControl

	queue       chan string
	workersOnce sync.Once
}

func NewManager(cfg *config.Config, notifier Notifier) *Manager {
	return &Manager{
		cfg:      cfg,
		notifier: notifier,
		jobs:     map[string]*Job{},
		procs:    map[string]*exec.Cmd{},
		natives:  map[string]*nativeControl{},
		queue:    make(chan string, 256),
	}
}

// save persists the job map atomically: write to a temp file in the same
// directory, then rename over the real path. This mirrors
// internal/events.Store.write's pattern so a crash or a concurrent save
// mid-write can never leave a half-written, corrupt jobs file.
func (m *Manager) save() {
	path := m.cfg.DownloadJobsFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	m.mu.Lock()
	data, err := json.Marshal(m.jobs)
	m.mu.Unlock()
	if err != nil {
		return
	}

	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// RecoverOnStartup loads persisted jobs and marks anything that was
// running/paused as interrupted — its subprocess (or native download) is
// gone. It also runs the history-retention sweep once at startup.
func (m *Manager) RecoverOnStartup() int {
	path := m.cfg.DownloadJobsFile()
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var loaded map[string]*Job
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return 0
	}
	m.mu.Lock()
	changed := false
	for id, job := range loaded {
		if job.Status == "running" || job.Status == "paused" {
			job.Status = "interrupted"
			job.Error = "bot restarted mid-download"
			job.SpeedBps = 0
			if job.FinishedAt == "" {
				job.FinishedAt = time.Now().Format(time.RFC3339)
			}
			changed = true
		}
		m.jobs[id] = job
	}
	count := len(m.jobs)
	m.mu.Unlock()
	if changed {
		m.save()
	}
	m.pruneHistory()
	return count
}

func buildCmd(kind, url, dest string, audio bool, rateLimitKBps int) *exec.Cmd {
	switch kind {
	case KindTorrent:
		// transmission-cli has no reliable cross-version bandwidth-limit
		// flag, so download.rate_limit_kbps is not applied to torrent jobs
		// — documented limitation, see ARCHITECTURE.md.
		return exec.Command("transmission-cli", "-w", dest, url)
	default: // KindYtdlp
		job := &Job{Audio: audio, URL: url}
		return exec.Command("yt-dlp", buildYtdlpArgs(job, dest, rateLimitKBps)...)
	}
}

func jobLabel(j *Job) string {
	emoji := map[string]string{KindYtdlp: "🎬", KindDirect: "🔗", KindTorrent: "🧲"}[j.Kind]
	if emoji == "" {
		emoji = "📥"
	}
	url := j.URL
	if len(url) > 40 {
		url = url[:37] + "…"
	}
	if j.Audio {
		return fmt.Sprintf("%s 🎵 %s", emoji, url)
	}
	return fmt.Sprintf("%s %s", emoji, url)
}

func statusText(j *Job) string {
	label := jobLabel(j)
	switch j.Status {
	case "queued":
		return "⏳ Queued — " + label
	case "running":
		pct := "working…"
		if j.HasPct {
			pct = fmt.Sprintf("%.0f%%", j.Pct)
		}
		return fmt.Sprintf("⬇️ Downloading… %s%s — %s", pct, formatSpeedETA(j), label)
	case "paused":
		pct := "paused"
		if j.HasPct {
			pct = fmt.Sprintf("%.0f%%", j.Pct)
		}
		return fmt.Sprintf("⏸️ Paused at %s — %s", pct, label)
	case "completed":
		name := "(see downloads folder)"
		if j.Filename != "" {
			name = filepath.Base(j.Filename)
		}
		return "✅ Saved: " + name
	case "cancelled":
		return "⏹️ Cancelled — " + label
	case "interrupted":
		return "⚠️ Interrupted (bot restarted) — " + label
	case "failed":
		return fmt.Sprintf("❌ Failed (%s) — %s", j.Error, label)
	default:
		return label
	}
}

func buildKeyboard(j *Job) *platform.Keyboard {
	var row []platform.Button
	switch j.Status {
	case "running":
		row = append(row,
			platform.Button{Label: "⏸️", CallbackData: "dl:pause:" + j.ID},
			platform.Button{Label: "⏹️", CallbackData: "dl:cancel:" + j.ID})
	case "paused":
		row = append(row,
			platform.Button{Label: "▶️", CallbackData: "dl:resume:" + j.ID},
			platform.Button{Label: "⏹️", CallbackData: "dl:cancel:" + j.ID})
	case "queued":
		row = append(row, platform.Button{Label: "⏹️", CallbackData: "dl:cancel:" + j.ID})
	case "cancelled", "failed", "interrupted":
		row = append(row, platform.Button{Label: "🔁", CallbackData: "dl:retry:" + j.ID})
	}
	if j.Status != "running" {
		row = append(row, platform.Button{Label: "🗑️", CallbackData: "dl:delete:" + j.ID})
	}
	if len(row) == 0 {
		return nil
	}
	return &platform.Keyboard{Rows: [][]platform.Button{row}}
}

// BuildKeyboard exposes the per-job button row for callers that need to
// render several jobs' keyboards flattened into one message (e.g. the
// Telegram /download list view).
func BuildKeyboard(j *Job) *platform.Keyboard { return buildKeyboard(j) }

// StatusText exposes the human-readable status line for a job.
func StatusText(j *Job) string { return statusText(j) }

func (m *Manager) refreshMessage(j *Job) {
	if j.MessageID == "" {
		return
	}
	_ = m.notifier.EditMessage(j.ChatID, j.MessageID, statusText(j), buildKeyboard(j))
}

// Enqueue creates a new job, sends its initial status message, and queues
// it for a worker to pick up. audio requests yt-dlp's audio-only extraction
// (§5c) — ignored for torrent/direct jobs.
func (m *Manager) Enqueue(chatID, userID, url string, audio bool) (*Job, error) {
	kind := classify(url)
	dest := m.cfg.DownloadDir()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, fmt.Errorf("download: creating dest dir: %w", err)
	}

	job := &Job{
		ID:        randomID(),
		UserID:    userID,
		ChatID:    chatID,
		URL:       url,
		Kind:      kind,
		Audio:     audio && kind != KindDirect,
		Dest:      dest,
		Status:    "queued",
		CreatedAt: time.Now().Format(time.RFC3339),
	}

	msg, err := m.notifier.SendMessage(chatID, statusText(job), buildKeyboard(job))
	if err != nil {
		return nil, err
	}
	job.MessageID = msg.MessageID

	m.mu.Lock()
	m.jobs[job.ID] = job
	m.mu.Unlock()
	m.save()

	m.queue <- job.ID
	return job, nil
}

func (m *Manager) getJob(id string) *Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id]
}

// StartWorkers launches `concurrency` worker goroutines plus the periodic
// history-retention sweep. Safe to call once; subsequent calls are no-ops.
func (m *Manager) StartWorkers(ctx context.Context, concurrency int) {
	m.workersOnce.Do(func() {
		if concurrency < 1 {
			concurrency = 1
		}
		for i := 0; i < concurrency; i++ {
			go m.workerLoop(ctx, i)
		}
		go m.historySweepLoop(ctx)
	})
}

func (m *Manager) workerLoop(ctx context.Context, n int) {
	for {
		select {
		case <-ctx.Done():
			return
		case jobID := <-m.queue:
			job := m.getJob(jobID)
			if job == nil || job.Status != "queued" {
				continue // deleted, or cancelled while still waiting in the queue
			}
			m.runJob(ctx, job)
		}
	}
}

// runJob dispatches a queued job to the right execution path: the native
// resumable downloader for direct files, or a subprocess (yt-dlp,
// transmission-cli) otherwise — with a yt-dlp → native fallback when yt-dlp
// itself reports the URL unsupported.
func (m *Manager) runJob(ctx context.Context, job *Job) {
	job.Status = "running"
	m.save()
	m.refreshMessage(job)

	if job.Kind == KindDirect {
		m.runNativeManaged(ctx, job)
		return
	}
	m.runSubprocess(ctx, job)
}

// runNativeManaged wraps runNativeDownload with the per-job cancel/pause
// context so Pause/Resume/Cancel can reach a download that has no OS
// process to signal.
func (m *Manager) runNativeManaged(ctx context.Context, job *Job) {
	nativeCtx, cancel := context.WithCancel(ctx)
	ctrl := &nativeControl{cancel: cancel}
	m.mu.Lock()
	m.natives[job.ID] = ctrl
	m.mu.Unlock()

	m.runNativeDownload(nativeCtx, job)

	m.mu.Lock()
	delete(m.natives, job.ID)
	m.mu.Unlock()
}

func (m *Manager) runSubprocess(ctx context.Context, job *Job) {
	rateLimit := m.cfg.DownloadRateLimitKBps()
	cmd := buildCmd(job.Kind, job.URL, job.Dest, job.Audio, rateLimit)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var output strings.Builder
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		cmd.Stderr = cmd.Stdout // merge stderr into the same stream we scan for progress
	}
	if err != nil {
		m.failJob(job, err)
		return
	}

	if err := cmd.Start(); err != nil {
		m.failJob(job, err)
		return
	}

	m.mu.Lock()
	m.procs[job.ID] = cmd
	m.mu.Unlock()

	timeout := time.Duration(m.cfg.DownloadTimeoutSeconds()) * time.Second
	timer := time.AfterFunc(timeout, func() {
		_ = m.signal(job.ID, syscall.SIGKILL)
	})
	defer timer.Stop()

	m.scanProgress(job, stdout, &output)

	err = cmd.Wait()

	m.mu.Lock()
	delete(m.procs, job.ID)
	m.mu.Unlock()

	// A job cancelled/deleted while running already has its terminal status
	// set by Cancel()/Delete() — don't overwrite it with "failed" just
	// because the killed process exited non-zero.
	current := m.getJob(job.ID)
	if current == nil || current.Status == "cancelled" {
		return
	}

	if err != nil {
		if job.Kind == KindYtdlp && ytdlpUnsupported(output.String()) {
			// yt-dlp doesn't know this site — fall back to the native
			// direct downloader rather than failing the job outright.
			job.Kind = KindDirect
			job.Pct, job.HasPct = 0, false
			m.save()
			m.runNativeManaged(ctx, job)
			return
		}
		m.failJob(job, err)
		return
	}

	job.Status = "completed"
	job.SpeedBps = 0
	job.FinishedAt = time.Now().Format(time.RFC3339)
	if job.Filename == "" {
		job.Filename = job.Dest
	}
	m.save()
	m.refreshMessage(job)
}

func (m *Manager) scanProgress(job *Job, r io.Reader, tee *strings.Builder) {
	pattern := filenamePatterns[job.Kind]
	interval := time.Duration(m.cfg.DownloadProgressIntervalSeconds()) * time.Second
	lastEdit := time.Time{}
	lastSampleAt := time.Now()
	lastSamplePct := 0.0

	scanner := bufio.NewScanner(r)
	scanner.Split(scanLinesOrCR) // many download tools use \r for progress, not \n
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if tee != nil {
			tee.WriteString(line)
			tee.WriteByte('\n')
		}

		if m := pctRe.FindStringSubmatch(line); m != nil {
			if pct, err := parsePercent(m[1]); err == nil {
				job.Pct, job.HasPct = pct, true
			}
		}
		if pattern != nil {
			if m := pattern.FindStringSubmatch(line); m != nil {
				job.Filename = m[1]
			}
		}

		// Best-effort speed estimate from % progression when we don't have
		// byte counts (generic subprocess jobs) — only meaningful once we
		// know a total size, which we don't for yt-dlp/transmission, so
		// this mainly benefits jobs that later carry TotalBytes (fallback
		// to native). Kept simple and safe to skip when unknown.
		if job.HasPct && job.TotalBytes > 0 {
			elapsed := time.Since(lastSampleAt).Seconds()
			if elapsed >= 1 {
				deltaPct := job.Pct - lastSamplePct
				job.SpeedBps = deltaPct / 100 * float64(job.TotalBytes) / elapsed
				lastSampleAt = time.Now()
				lastSamplePct = job.Pct
			}
		}

		if time.Since(lastEdit) >= interval {
			lastEdit = time.Now()
			m.save()
			m.refreshMessage(job)
		}
	}
}

func parsePercent(s string) (float64, error) {
	var f float64
	_, err := fmt.Sscanf(s, "%f", &f)
	return f, err
}

// scanLinesOrCR is a bufio.SplitFunc that breaks on either \n or \r, so
// carriage-return-driven progress bars (wget, yt-dlp) are scanned the same
// as newline-driven tool output (transmission-cli).
func scanLinesOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (m *Manager) failJob(job *Job, err error) {
	job.Status = "failed"
	job.Error = err.Error()
	job.SpeedBps = 0
	job.FinishedAt = time.Now().Format(time.RFC3339)
	m.save()
	m.refreshMessage(job)
}

func (m *Manager) signal(jobID string, sig syscall.Signal) error {
	m.mu.Lock()
	cmd, ok := m.procs[jobID]
	m.mu.Unlock()
	if !ok || cmd.Process == nil {
		return fmt.Errorf("download: no live process for job %s", jobID)
	}
	return syscall.Kill(-cmd.Process.Pid, sig) // negative pid: whole process group
}

func (m *Manager) nativeCtrl(jobID string) *nativeControl {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.natives[jobID]
}

func (m *Manager) Pause(jobID string) bool {
	job := m.getJob(jobID)
	if job == nil || job.Status != "running" {
		return false
	}
	if ctrl := m.nativeCtrl(jobID); ctrl != nil {
		ctrl.paused.Store(true)
		ctrl.cancel() // the copy loop sees ctx.Err() and exits cleanly as "paused"
		return true
	}
	if err := m.signal(jobID, syscall.SIGSTOP); err != nil {
		return false
	}
	job.Status = "paused"
	m.save()
	m.refreshMessage(job)
	return true
}

func (m *Manager) Resume(jobID string) bool {
	job := m.getJob(jobID)
	if job == nil || job.Status != "paused" {
		return false
	}
	if job.Kind == KindDirect {
		// The native downloader's context was already cancelled by Pause;
		// resuming means re-launching it fresh — it picks up from the
		// .part file's existing size.
		job.Status = "queued"
		m.save()
		m.queue <- job.ID
		return true
	}
	if err := m.signal(jobID, syscall.SIGCONT); err != nil {
		return false
	}
	job.Status = "running"
	m.save()
	m.refreshMessage(job)
	return true
}

func (m *Manager) Cancel(jobID string) bool {
	job := m.getJob(jobID)
	if job == nil || (job.Status != "running" && job.Status != "paused" && job.Status != "queued") {
		return false
	}
	job.Status = "cancelled"
	job.SpeedBps = 0
	job.FinishedAt = time.Now().Format(time.RFC3339)
	if ctrl := m.nativeCtrl(jobID); ctrl != nil {
		ctrl.cancel()
	}
	_ = m.signal(jobID, syscall.SIGKILL) // no-op (and fine) if it was only queued or native
	m.save()
	m.refreshMessage(job)
	return true
}

func (m *Manager) Retry(jobID string) bool {
	job := m.getJob(jobID)
	if job == nil {
		return false
	}
	switch job.Status {
	case "cancelled", "failed", "interrupted":
	default:
		return false
	}
	job.Status = "queued"
	job.Error = ""
	job.Pct, job.HasPct = 0, false
	job.FinishedAt = ""
	m.save()
	m.refreshMessage(job)
	m.queue <- job.ID
	return true
}

func (m *Manager) Delete(jobID string) bool {
	job := m.getJob(jobID)
	if job == nil || job.Status == "running" {
		return false // must cancel first
	}
	m.mu.Lock()
	delete(m.jobs, jobID)
	m.mu.Unlock()
	m.save()
	return true
}

// ListJobs returns every non-terminal (plus just-finished, still visible)
// job belonging to userID. For the full history of old completed/failed
// jobs, see ListHistory.
func (m *Manager) ListJobs(userID string) []*Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Job
	for _, j := range m.jobs {
		if j.UserID == userID {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].CreatedAt > out[k].CreatedAt })
	return out
}

// ListHistory returns the most recent `limit` terminal (completed/failed/
// cancelled/interrupted) jobs for userID, newest-finished first (§5h).
func (m *Manager) ListHistory(userID string, limit int) []*Job {
	m.mu.Lock()
	var out []*Job
	for _, j := range m.jobs {
		if j.UserID == userID && isTerminal(j.Status) {
			out = append(out, j)
		}
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, k int) bool { return out[i].FinishedAt > out[k].FinishedAt })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// pruneHistory removes terminal jobs older than
// download.history_retention_hours. Called at startup and periodically by
// historySweepLoop — this is the auto-cleanup half of §5h (jobs are kept,
// not removed on completion, so /download --history has something to show;
// they just don't accumulate forever).
func (m *Manager) pruneHistory() {
	retention := m.cfg.DownloadHistoryRetentionHours()
	if retention <= 0 {
		return
	}
	cutoff := time.Now().Add(-time.Duration(retention) * time.Hour)

	m.mu.Lock()
	changed := false
	for id, j := range m.jobs {
		if !isTerminal(j.Status) || j.FinishedAt == "" {
			continue
		}
		finished, err := time.Parse(time.RFC3339, j.FinishedAt)
		if err != nil || finished.After(cutoff) {
			continue
		}
		delete(m.jobs, id)
		changed = true
	}
	m.mu.Unlock()

	if changed {
		m.save()
	}
}

func (m *Manager) historySweepLoop(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.pruneHistory()
		}
	}
}

var idCounter uint64
var idMu sync.Mutex

func randomID() string {
	idMu.Lock()
	defer idMu.Unlock()
	idCounter++
	return fmt.Sprintf("%08x", time.Now().UnixNano()^int64(idCounter))[:8]
}
