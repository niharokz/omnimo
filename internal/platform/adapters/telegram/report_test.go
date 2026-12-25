package telegram_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// Details, /status and progress, through the whole bot and the pretend Telegram.

func putDetails(t *testing.T, dir, id, kind, text, details string) {
	t.Helper()
	tmp := t.TempDir()
	for _, d := range []string{"offers", "answers"} {
		if err := os.MkdirAll(filepath.Join(tmp, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	putOffer(t, tmp, id, kind, time.Now().Add(time.Hour), text, "")
	d := filepath.Join(tmp, "offers", id)
	if kind == "notice" { // a refusal: it has a code, for Details alone
		head := fmt.Sprintf("v=1\nkind=notice\ncode=%s\nexpires=%d\n", code, time.Now().Add(time.Hour).Unix())
		if err := os.WriteFile(filepath.Join(d, "offer"), []byte(head), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(d, "details.txt"), []byte(details), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(d, filepath.Join(dir, "offers", id)); err != nil {
		t.Fatal(err)
	}
}

func replies(tg *fakeTelegram) int { return len(tg.all("answerCallbackQuery")) }

func TestDetails(t *testing.T) {
	tg, dir, ai := startBot(t, "42")
	details := "kronos 1.2.8 → 1.2.9\nM  README.md\nM  build.sh @me #1 /status https://example.org"
	putDetails(t, dir, id, "offer", "short", details)
	waitFor(t, "the offer", func() bool { return len(tg.all("sendMessage")) == 1 })
	if m := tg.all("sendMessage")[0]; !strings.Contains(m.markup, `"text":"Details"`) || !strings.Contains(m.markup, button(id, "i", code)) || m.silent == "true" {
		t.Errorf("the offer: %+v", m)
	}
	wrong := []struct {
		user, chat int
		kind, data string
	}{
		{43, 43, "private", button(id, "i", code)}, {43, me, "private", button(id, "i", code)}, {7, 7, "private", button(id, "i", code)},
		{me, -100, "group", button(id, "i", code)}, {me, me, "supergroup", button(id, "i", code)},
		{me, me, "private", button(id, "i", strings.Repeat("0", 32))}, {me, me, "private", button("1798160070559011111", "i", code)},
	}
	for i, w := range wrong {
		tg.tap(w.user, w.chat, w.kind, w.data)
		waitFor(t, "a reply", func() bool { return replies(tg) == i+1 })
	}
	if n := len(tg.all("sendMessage")); n != 1 {
		t.Fatalf("details were sent to the wrong person: %d messages", n)
	}
	for i := range 2 { // twice
		tg.tap(me, me, "private", button(id, "i", code))
		waitFor(t, "the details", func() bool { return replies(tg) == len(wrong)+i+1 })
		m := tg.all("sendMessage")
		if len(m) != i+2 || m[i+1].text != details || m[i+1].markup != "" || m[i+1].silent != "true" {
			t.Fatalf("details %d: %+v", i, m)
		}
	}
	if a := answers(t, dir); a != "" {
		t.Errorf("Details wrote an answer: %s", a)
	}
	// the offer is still open
	tg.tap(me, me, "private", button(id, "d", code))
	waitFor(t, "the answer", func() bool { return strings.Contains(answers(t, dir), "answer=deploy") })
	waitFor(t, "a reply", func() bool { return replies(tg) == len(wrong)+3 })
	// it has ended
	tg.tap(me, me, "private", button(id, "i", code))
	waitFor(t, "a reply", func() bool { return replies(tg) == len(wrong)+4 })
	if err := os.RemoveAll(filepath.Join(dir, "offers", id)); err != nil {
		t.Fatal(err)
	}
	tg.tap(me, me, "private", button(id, "i", code))
	waitFor(t, "a reply", func() bool { return replies(tg) == len(wrong)+5 })
	if n := len(tg.all("sendMessage")); n != 3 || ai.Load() != 0 {
		t.Errorf("after the end: %d messages, %d calls of the AI", n, ai.Load())
	}
}

func TestLongDetailsAndARefusal(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	long := strings.Repeat("M  a/file/with/a/name\n", 1000)
	putDetails(t, dir, id, "notice", "✗ kronos 1.2.9: conflict in kronos.yml.", long)
	waitFor(t, "the refusal", func() bool { return len(tg.all("sendMessage")) == 1 })
	if m := tg.all("sendMessage")[0].markup; strings.Contains(m, "Deploy") || strings.Contains(m, "Cancel") || !strings.Contains(m, "Details") {
		t.Errorf("buttons of a refusal: %s", m)
	}
	tg.tap(me, me, "private", button(id, "i", code))
	waitFor(t, "the file", func() bool { return len(tg.all("sendDocument")) == 1 })
	if d := tg.all("sendDocument")[0]; d.file != "details.txt: "+long {
		t.Error("the file is not what relay wrote")
	}
	tg.tap(me, me, "private", button(id, "d", code)) // a button that was never there
	waitFor(t, "a reply", func() bool { return replies(tg) == 2 })
	if a := answers(t, dir); a != "" {
		t.Errorf("a refusal was answered: %s", a)
	}
}

// Nothing in relay's text may become a link: every word that could be one is
// code. More than Telegram looks at (100 parts): all of it is. No preview.
func TestNoLinks(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	text := "README.md build.sh https://x.org @you #tag /cmd <b>*x*_y_`z` & 😀 हि\n" + strings.Repeat("notes.md 😀\n", 600)
	putOffer(t, dir, id, "offer", time.Now().Add(time.Hour), text, "")
	waitFor(t, "the message", func() bool { _, err := os.Stat(filepath.Join(dir, "answers", id+".sent")); return err == nil })
	var got strings.Builder
	for _, m := range tg.all("sendMessage") {
		got.WriteString(m.text)
		var e []struct {
			Type           string
			Offset, Length int
		}
		if err := json.Unmarshal([]byte(m.entities), &e); err != nil {
			t.Fatal(err)
		}
		units, free, at := utf16.Encode([]rune(m.text)), "", 0
		for _, x := range e {
			if x.Type != "code" {
				t.Errorf("entity %+v", x)
			}
			free += string(utf16.Decode(units[at:x.Offset]))
			at = x.Offset + x.Length
		}
		free += string(utf16.Decode(units[at:]))
		if strings.ContainsAny(free, "./@#`") || len(e) > 100 || m.noPreview != "true" {
			t.Errorf("%d entities, outside of them %q, no preview: %q", len(e), free, m.noPreview)
		}
	}
	if got.String() != "🚀 "+text {
		t.Error("the text was changed")
	}
}

func putFile(t *testing.T, dir, name, text string) {
	t.Helper()
	tmp := filepath.Join(dir, "offers", ".new.x")
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "offers", name)); err != nil {
		t.Fatal(err)
	}
}

func TestStatusCommand(t *testing.T) {
	tg, dir, ai := startBot(t, "42")
	now := time.Now().Unix()
	putFile(t, dir, ".status", fmt.Sprintf("v=1\ntime=%d\nzone=+0000\nnow=build kshan 0.0.9 %d\n", now, now-130))
	tg.say("/status")
	waitFor(t, "the status", func() bool { return len(tg.all("sendMessage")) == 1 })
	if m := tg.all("sendMessage")[0]; !strings.HasPrefix(m.text, "🔨 Now: building kshan 0.0.9 (2m 1") || !strings.HasSuffix(m.text, "\nWaiting: nothing") {
		t.Errorf("%q", m.text)
	}
	// a stranger, another allowed user, and me in a group: the usual refusal
	for i, w := range []struct {
		user, chat int
		kind       string
	}{{7, 7, "private"}, {43, 43, "private"}, {me, -100, "group"}, {me, me, "supergroup"}} {
		tg.sayAs(w.user, w.chat, w.kind, "/status")
		waitFor(t, "a refusal", func() bool { return len(tg.all("sendMessage")) == i+2 })
		if m := tg.all("sendMessage")[i+1]; !strings.Contains(m.text, "Not authorised") || strings.Contains(m.text, "kshan") {
			t.Errorf("%+v got %q", w, m.text)
		}
	}
	if ai.Load() != 0 {
		t.Error("the AI was asked")
	}
}

// A tap during another deploy is answered at once; the answer waits for relay.
func TestTapDuringADeploy(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	now := time.Now().Unix()
	putFile(t, dir, ".status", fmt.Sprintf("v=1\ntime=%d\nnow=deploy natlas 1.0 %d build\n", now, now))
	putOffer(t, dir, id, "offer", time.Now().Add(time.Hour), "offer", "")
	tg.tap(me, me, "private", button(id, "d", code))
	waitFor(t, "a reply", func() bool { return replies(tg) == 1 })
	if r := tg.all("answerCallbackQuery")[0].text; r != "Waiting: another deploy is running" {
		t.Errorf("reply %q", r)
	}
	if !strings.Contains(answers(t, dir), "answer=deploy") {
		t.Error("the tap was lost")
	}
}

// A deploy from the first step to the last: one message, edited. (The times,
// and a Telegram that is not reachable, are tested in internal/approve.)
func TestProgressThroughTelegram(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	start := time.Now().Unix()
	step := func(n int, more string) {
		putFile(t, dir, id+".progress", fmt.Sprintf("v=1\napp=kronos\nversion=1.2.9\ndoing=deploy\nsteps=backup|build|start\nstep=%d\nstarted=%d\n%s", n, start, more))
	}
	step(1, "")
	waitFor(t, "the message", func() bool { return len(tg.all("sendMessage")) == 1 })
	first := tg.all("sendMessage")[0]
	if !strings.Contains(first.text, "▸ backup") || first.silent != "true" || strings.Contains(first.entities, "pre") {
		t.Errorf("%+v", first)
	}
	step(2, "")
	waitFor(t, "an edit", func() bool { return len(tg.all("editMessageText")) == 1 })
	step(3, fmt.Sprintf("result=live\nended=%d\n", start+9))
	waitFor(t, "the end", func() bool {
		e := tg.all("editMessageText")
		return strings.HasPrefix(e[len(e)-1].text, "✅ kronos 1.2.9 · live · 9s\n✓ backup\n✓ build\n✓ start")
	})
	for _, e := range tg.all("editMessageText") {
		if e.edited != fmt.Sprint(first.message) || strings.Contains(e.entities, "pre") || e.noPreview != "true" {
			t.Errorf("edit %+v", e)
		}
	}
	if n := len(tg.all("sendMessage")); n != 1 {
		t.Errorf("%d messages", n)
	}
}
