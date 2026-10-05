package download

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// throttle is a simple sleep-based token-bucket rate limiter applied to the
// native downloader's io.Copy loop. limitBps<=0 means unlimited.
type throttle struct {
	limitBps float64
	start    time.Time
	sent     int64
}

func newThrottle(kbps int) *throttle {
	return &throttle{limitBps: float64(kbps) * 1024, start: time.Now()}
}

// account sleeps just enough to keep the average rate at or below the
// configured limit, given n more bytes were just transferred.
func (t *throttle) account(n int) {
	if t == nil || t.limitBps <= 0 || n <= 0 {
		return
	}
	t.sent += int64(n)
	expected := time.Duration(float64(t.sent) / t.limitBps * float64(time.Second))
	actual := time.Since(t.start)
	if expected > actual {
		time.Sleep(expected - actual)
	}
}

// freeBytes reports free disk space at path using the standard
// statfs(2)-based approach (same technique as internal/stats.diskUsage).
func freeBytes(path string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bfree) * int64(stat.Bsize), nil
}

// headContentLength issues a HEAD request and returns the advertised
// Content-Length, or (0, false) if it's absent/unknown. Used for the
// pre-flight size/disk-space check before a direct download starts.
func headContentLength(ctx context.Context, rawURL string) (int64, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return 0, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.ContentLength <= 0 {
		return 0, false
	}
	return resp.ContentLength, true
}

// preflightCheck does a HEAD request for size and compares it against free
// disk space at destDir, returning a human-readable error if it won't fit.
// Unknown size is not an error — many servers don't advertise it — it just
// skips the check.
func preflightCheck(ctx context.Context, rawURL, destDir string) error {
	size, known := headContentLength(ctx, rawURL)
	if !known {
		return nil
	}
	free, err := freeBytes(destDir)
	if err != nil {
		return nil // can't determine free space — don't block on it
	}
	if size > free {
		return fmt.Errorf("needs %s but only %s free on the destination filesystem",
			humanBytes(size), humanBytes(free))
	}
	return nil
}

func humanBytes(n int64) string {
	const (
		kb = 1024
		mb = kb * 1024
		gb = mb * 1024
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2fGB", float64(n)/gb)
	case n >= mb:
		return fmt.Sprintf("%.1fMB", float64(n)/mb)
	case n >= kb:
		return fmt.Sprintf("%.0fKB", float64(n)/kb)
	default:
		return fmt.Sprintf("%dB", n)
	}
}

// filenameFromURL derives a destination filename from a URL's path, or a
// generic fallback if the path is empty/root.
func filenameFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "download.bin"
	}
	base := filepath.Base(u.Path)
	if base == "" || base == "/" || base == "." {
		return "download.bin"
	}
	return base
}

// nativeControl lets Pause/Resume/Cancel reach into a running native
// (non-subprocess) download — there's no OS process to signal, so this is
// the download-package equivalent of Manager.procs for native jobs.
type nativeControl struct {
	cancel context.CancelFunc
	paused atomic.Bool
}

// runNativeDownload is the resumable, rate-limited, pausable HTTP
// downloader used for KindDirect jobs (and any KindYtdlp job that yt-dlp
// itself reported as unsupported). It writes to a "<name>.part" file,
// resuming from that file's existing size via a Range request, and renames
// to the final name on success.
//
// Graceful shutdown: when nativeCtx is cancelled (bot shutdown, or an
// explicit Pause), the copy loop finishes writing its current chunk, then
// returns with the job left as "paused" rather than "interrupted" — the
// .part file is always in a consistent, resumable state because we never
// hold a chunk only in memory across an iteration.
func (m *Manager) runNativeDownload(nativeCtx context.Context, job *Job) {
	if err := os.MkdirAll(job.Dest, 0o755); err != nil {
		m.failJob(job, err)
		return
	}

	if err := preflightCheck(nativeCtx, job.URL, job.Dest); err != nil {
		m.failJob(job, fmt.Errorf("download: %s", err))
		return
	}

	filename := filenameFromURL(job.URL)
	finalPath := filepath.Join(job.Dest, filename)
	partPath := finalPath + ".part"

	var resumeFrom int64
	if st, err := os.Stat(partPath); err == nil {
		resumeFrom = st.Size()
	}

	req, err := http.NewRequestWithContext(nativeCtx, http.MethodGet, job.URL, nil)
	if err != nil {
		m.failJob(job, err)
		return
	}
	if resumeFrom > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", resumeFrom))
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		m.failJob(job, err)
		return
	}
	defer resp.Body.Close()

	if resumeFrom > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		// File already complete, or server state changed — start over.
		resumeFrom = 0
		_ = os.Remove(partPath)
	} else if resumeFrom > 0 && resp.StatusCode != http.StatusPartialContent {
		// Server doesn't support ranges; restart from scratch rather than
		// risk duplicating/corrupting the file.
		resumeFrom = 0
		_ = os.Remove(partPath)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		m.failJob(job, fmt.Errorf("download: server returned HTTP %d", resp.StatusCode))
		return
	}

	if total := resp.ContentLength; total > 0 {
		if resp.StatusCode == http.StatusPartialContent {
			job.TotalBytes = total + resumeFrom
		} else {
			job.TotalBytes = total
		}
	}
	job.DoneBytes = resumeFrom
	job.Filename = finalPath

	flags := os.O_CREATE | os.O_WRONLY
	if resumeFrom > 0 && resp.StatusCode == http.StatusPartialContent {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	out, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		m.failJob(job, err)
		return
	}
	defer out.Close()

	rl := newThrottle(m.cfg.DownloadRateLimitKBps())
	interval := time.Duration(m.cfg.DownloadProgressIntervalSeconds()) * time.Second
	lastEdit := time.Now()
	lastSampleAt := time.Now()
	lastSampleBytes := job.DoneBytes

	buf := make([]byte, 32*1024)
	for {
		if err := nativeCtx.Err(); err != nil {
			// Shutdown/pause requested — stop between chunks, never mid-chunk,
			// so the .part file is always resumable from a byte boundary.
			job.Status = "paused"
			m.save()
			m.refreshMessage(job)
			return
		}

		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				m.failJob(job, werr)
				return
			}
			job.DoneBytes += int64(n)
			if job.TotalBytes > 0 {
				job.Pct = 100 * float64(job.DoneBytes) / float64(job.TotalBytes)
				job.HasPct = true
			}
			rl.account(n)
		}

		if time.Since(lastSampleAt) >= time.Second {
			elapsed := time.Since(lastSampleAt).Seconds()
			if elapsed > 0 {
				job.SpeedBps = float64(job.DoneBytes-lastSampleBytes) / elapsed
			}
			lastSampleAt = time.Now()
			lastSampleBytes = job.DoneBytes
		}

		if time.Since(lastEdit) >= interval {
			lastEdit = time.Now()
			m.save()
			m.refreshMessage(job)
		}

		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			m.failJob(job, readErr)
			return
		}
	}

	if err := out.Close(); err != nil {
		m.failJob(job, err)
		return
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		m.failJob(job, err)
		return
	}

	job.Status = "completed"
	job.Filename = finalPath
	job.SpeedBps = 0
	job.FinishedAt = time.Now().Format(time.RFC3339)
	m.save()
	m.refreshMessage(job)
}

// buildYtdlpArgs assembles yt-dlp's flags, including the audio-only
// extraction flag (§5c) and the rate-limit flag (§5f) when configured.
func buildYtdlpArgs(job *Job, dest string, rateLimitKBps int) []string {
	args := []string{"-o", filepath.Join(dest, "%(title)s.%(ext)s")}
	if job.Audio {
		args = append(args, "-x", "--audio-format", "mp3")
	}
	if rateLimitKBps > 0 {
		args = append(args, "--limit-rate", strconv.Itoa(rateLimitKBps)+"K")
	}
	args = append(args, job.URL)
	return args
}

// formatSpeedETA renders a short " 1.2MB/s, ETA 3m12s" suffix for the
// status line, or "" when there's nothing useful to show yet.
func formatSpeedETA(j *Job) string {
	if j.SpeedBps <= 0 {
		return ""
	}
	speed := fmt.Sprintf("%.0fKB/s", j.SpeedBps/1024)
	if j.SpeedBps >= 1024*1024 {
		speed = fmt.Sprintf("%.1fMB/s", j.SpeedBps/1024/1024)
	}
	s := " " + speed
	if j.TotalBytes > 0 && j.DoneBytes > 0 && j.DoneBytes < j.TotalBytes {
		remain := j.TotalBytes - j.DoneBytes
		etaSec := float64(remain) / j.SpeedBps
		s += ", ETA " + formatETA(etaSec)
	}
	return s
}

func formatETA(seconds float64) string {
	d := time.Duration(seconds) * time.Second
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

// LooksLikeURL is a light heuristic used by the bot's batch-download parsing
// to tell a URL token apart from a flag or stray word.
func LooksLikeURL(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "magnet:")
}
