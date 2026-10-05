package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// fakeSender is a minimal Sender for tests — no real Telegram connection.
type fakeSender struct {
	mu   sync.Mutex
	sent []string
	err  error
}

func (f *fakeSender) SendMessage(chatID, text string, kb *platform.Keyboard) (platform.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return platform.Message{}, f.err
	}
	f.sent = append(f.sent, text)
	return platform.Message{ChatID: chatID, MessageID: "1"}, nil
}

func (f *fakeSender) SetReaction(chatID, messageID, emoji string) error {
	return nil
}

func (f *fakeSender) sentTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.sent...)
}

// testConfig builds a *config.Config pointing outbox.dir at dir, with
// NOTIFY_CHAT_ID set so Processor.ProcessOnce actually runs.
func testConfig(t *testing.T, dir string) *config.Config {
	t.Helper()
	yml := fmt.Sprintf("outbox:\n  dir: %q\n  poll_seconds: 1\n  max_age_hours: 24\n", dir)
	cfgPath := filepath.Join(t.TempDir(), "omnimo.yml")
	if err := os.WriteFile(cfgPath, []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath, cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOTIFY_CHAT_ID", "12345")
	return cfg
}

func writeRaw(t *testing.T, dir, name string, msg Message) {
	t.Helper()
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWriteProducesFileTheReaderAccepts(t *testing.T) {
	dir := t.TempDir()
	msg := Message{Version: 1, Kind: "notice", Source: "omnimo-cli", Text: "hello from Write", Created: time.Now().Format(time.RFC3339)}
	if err := Write(dir, msg); err != nil {
		t.Fatalf("Write: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var jsonFiles []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			jsonFiles = append(jsonFiles, e.Name())
		}
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("leftover .tmp file: %s", e.Name())
		}
	}
	if len(jsonFiles) != 1 {
		t.Fatalf("want 1 .json file, got %v", jsonFiles)
	}

	cfg := testConfig(t, dir)
	sender := &fakeSender{}
	p := New(cfg, sender, nil, nil)
	p.ProcessOnce(context.Background())

	if got := sender.sentTexts(); len(got) != 1 || got[0] != "hello from Write" {
		t.Errorf("sent = %v, want [%q]", got, "hello from Write")
	}
}

func TestValidNoticeIsSentAndDeleted(t *testing.T) {
	dir := t.TempDir()
	writeRaw(t, dir, "1-notice.json", Message{Version: 1, Kind: "notice", Source: "kronos", Text: "hi there", Created: time.Now().Format(time.RFC3339)})

	cfg := testConfig(t, dir)
	sender := &fakeSender{}
	p := New(cfg, sender, nil, nil)
	p.ProcessOnce(context.Background())

	if got := sender.sentTexts(); len(got) != 1 || got[0] != "hi there" {
		t.Errorf("sent = %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "1-notice.json")); !os.IsNotExist(err) {
		t.Errorf("sent file should have been deleted, stat err = %v", err)
	}
}

func TestAlertFormatting(t *testing.T) {
	dir := t.TempDir()
	writeRaw(t, dir, "1-alert.json", Message{Version: 1, Kind: "alert", Source: "kronos", Title: "backup-job", Text: "disk full", Created: time.Now().Format(time.RFC3339)})

	cfg := testConfig(t, dir)
	sender := &fakeSender{}
	p := New(cfg, sender, nil, nil)
	p.ProcessOnce(context.Background())

	want := "⚠️ kronos: backup-job\ndisk full"
	if got := sender.sentTexts(); len(got) != 1 || got[0] != want {
		t.Errorf("sent = %v, want [%q]", got, want)
	}
}

func TestMalformedJSONMovesToFailed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "1-bad.json"), []byte("{not valid json"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig(t, dir)
	p := New(cfg, &fakeSender{}, nil, nil)
	p.ProcessOnce(context.Background())

	if _, err := os.Stat(filepath.Join(dir, "1-bad.json")); !os.IsNotExist(err) {
		t.Errorf("malformed file should be gone from outbox dir, err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "failed", "1-bad.json")); err != nil {
		t.Errorf("malformed file should be in failed/: %v", err)
	}
}

func TestUnknownKindMovesToFailed(t *testing.T) {
	dir := t.TempDir()
	writeRaw(t, dir, "1-bogus.json", Message{Version: 1, Kind: "bogus", Source: "kronos", Text: "hi", Created: time.Now().Format(time.RFC3339)})

	cfg := testConfig(t, dir)
	p := New(cfg, &fakeSender{}, nil, nil)
	p.ProcessOnce(context.Background())

	if _, err := os.Stat(filepath.Join(dir, "failed", "1-bogus.json")); err != nil {
		t.Errorf("unknown-kind file should be in failed/: %v", err)
	}
}

func TestUnknownVersionMovesToFailed(t *testing.T) {
	dir := t.TempDir()
	writeRaw(t, dir, "1-v2.json", Message{Version: 2, Kind: "notice", Source: "kronos", Text: "hi", Created: time.Now().Format(time.RFC3339)})

	cfg := testConfig(t, dir)
	p := New(cfg, &fakeSender{}, nil, nil)
	p.ProcessOnce(context.Background())

	if _, err := os.Stat(filepath.Join(dir, "failed", "1-v2.json")); err != nil {
		t.Errorf("unsupported-version file should be in failed/: %v", err)
	}
}

func TestSendFailureKeepsFile(t *testing.T) {
	dir := t.TempDir()
	writeRaw(t, dir, "1-notice.json", Message{Version: 1, Kind: "notice", Source: "kronos", Text: "hi", Created: time.Now().Format(time.RFC3339)})

	cfg := testConfig(t, dir)
	sender := &fakeSender{err: errors.New("telegram boom")}
	p := New(cfg, sender, nil, nil)
	p.ProcessOnce(context.Background())

	if _, err := os.Stat(filepath.Join(dir, "1-notice.json")); err != nil {
		t.Errorf("file should remain in outbox dir after a send failure: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "failed", "1-notice.json")); !os.IsNotExist(err) {
		t.Errorf("a send failure should not move the file to failed/")
	}
}

func TestTooOldMovesToFailed(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-48 * time.Hour).Format(time.RFC3339)
	writeRaw(t, dir, "1-notice.json", Message{Version: 1, Kind: "notice", Source: "kronos", Text: "stale briefing", Created: old})

	cfg := testConfig(t, dir) // max_age_hours: 24
	sender := &fakeSender{}
	p := New(cfg, sender, nil, nil)
	p.ProcessOnce(context.Background())

	if len(sender.sentTexts()) != 0 {
		t.Errorf("a too-old message should never be sent")
	}
	if _, err := os.Stat(filepath.Join(dir, "failed", "1-notice.json")); err != nil {
		t.Errorf("too-old file should be in failed/: %v", err)
	}
}

func TestProcessedInNameOrder(t *testing.T) {
	dir := t.TempDir()
	// Deliberately written out of order on disk.
	writeRaw(t, dir, "3-notice.json", Message{Version: 1, Kind: "notice", Source: "kronos", Text: "third", Created: time.Now().Format(time.RFC3339)})
	writeRaw(t, dir, "1-notice.json", Message{Version: 1, Kind: "notice", Source: "kronos", Text: "first", Created: time.Now().Format(time.RFC3339)})
	writeRaw(t, dir, "2-notice.json", Message{Version: 1, Kind: "notice", Source: "kronos", Text: "second", Created: time.Now().Format(time.RFC3339)})

	cfg := testConfig(t, dir)
	sender := &fakeSender{}
	p := New(cfg, sender, nil, nil)
	p.ProcessOnce(context.Background())

	want := []string{"first", "second", "third"}
	if got := sender.sentTexts(); !reflect.DeepEqual(got, want) {
		t.Errorf("sent order = %v, want %v", got, want)
	}
}

func TestTmpFilesIgnored(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "1-notice.json.tmp"), []byte(`{"version":1,"kind":"notice","source":"kronos","text":"x","created":"2026-01-01T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig(t, dir)
	sender := &fakeSender{}
	p := New(cfg, sender, nil, nil)
	p.ProcessOnce(context.Background())

	if len(sender.sentTexts()) != 0 {
		t.Errorf("a .tmp file should never be read/sent")
	}
	if _, err := os.Stat(filepath.Join(dir, "1-notice.json.tmp")); err != nil {
		t.Errorf(".tmp file should be left alone, not moved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "failed", "1-notice.json.tmp")); !os.IsNotExist(err) {
		t.Errorf(".tmp file should not end up in failed/")
	}
}

func TestNoNotifyChatIDIsNoOp(t *testing.T) {
	dir := t.TempDir()
	writeRaw(t, dir, "1-notice.json", Message{Version: 1, Kind: "notice", Source: "kronos", Text: "hi", Created: time.Now().Format(time.RFC3339)})

	yml := fmt.Sprintf("outbox:\n  dir: %q\n", dir)
	cfgPath := filepath.Join(t.TempDir(), "omnimo.yml")
	if err := os.WriteFile(cfgPath, []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath, cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOTIFY_CHAT_ID", "")

	sender := &fakeSender{}
	p := New(cfg, sender, nil, nil)
	p.ProcessOnce(context.Background())

	if len(sender.sentTexts()) != 0 {
		t.Errorf("without NOTIFY_CHAT_ID nothing should be sent")
	}
	if _, err := os.Stat(filepath.Join(dir, "1-notice.json")); err != nil {
		t.Errorf("file should be left untouched: %v", err)
	}
}
