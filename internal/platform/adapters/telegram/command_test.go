package telegram_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// The commands for relay, its words on buttons, its files and links, through
// the whole bot and the pretend Telegram.

func relayUp(t *testing.T, dir string, at time.Time, more string) {
	t.Helper()
	putFile(t, dir, ".status", fmt.Sprintf("v=1\ntime=%d\nzone=+0000\n%s", at.Unix(), more))
}

// asks takes the commands out of the folder, as relay does.
func asks(t *testing.T, dir string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "answers", "*.ask"))
	var out []string
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".ask")
		n, err := strconv.ParseInt(name, 10, 64)
		if err != nil || len(name) != 19 || time.Since(time.Unix(0, n)).Abs() > time.Minute {
			t.Errorf("a name that is not the time: %s", name)
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if st, _ := os.Stat(f); st.Mode().Perm() != 0o600 {
			t.Errorf("mode %v", st.Mode())
		}
		out = append(out, string(data))
		_ = os.Remove(f)
	}
	return out
}

func TestCommandsForRelay(t *testing.T) {
	tg, dir, ai := startBot(t, "42")
	relayUp(t, dir, time.Now(), "relay=1.1.0\n")
	for say, want := range map[string]string{
		"/apps": "ask=apps\n", "/clean": "ask=clean\n", "/link kshan": "ask=link\napp=kshan\n", "/back Kronos": "ask=back\napp=kronos\n",
		"/offer trove-server": "ask=offer\napp=trove-server\n", "/restart bezel": "ask=restart\napp=bezel\n", "/logs natlas": "ask=logs\napp=natlas\n",
	} {
		tg.say(say)
		var got []string
		waitFor(t, say, func() bool { got = append(got, asks(t, dir)...); return len(got) > 0 })
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s wrote %q", say, got)
		}
	}
	if n := len(tg.all("sendMessage")); n != 0 {
		t.Errorf("relay answers, not Omnimo: %d messages", n)
	}
	// twice: two commands, each with a name of its own
	tg.say("/apps")
	tg.say("/apps")
	n := 0
	waitFor(t, "both", func() bool { n += len(asks(t, dir)); return n == 2 })

	// wrong words, and wrong people and places: an answer here, and nothing for relay
	wrong := []struct {
		user, chat int
		kind, say  string
		reply      string
	}{
		{me, me, "private", "/link", "Which app?"}, {me, me, "private", "/back a b", "Which app?"},
		{me, me, "private", "/logs ../../etc", "That is no name"}, {me, me, "private", "/restart $(id)", "That is no name"},
		{me, me, "private", "/offer " + strings.Repeat("a", 41), "That is no name"}, {me, me, "private", "/clean all", "stands alone"},
		{43, 43, "private", "/apps", "Not authorised"}, {7, 7, "private", "/back kronos", "Not authorised"}, {43, me, "private", "/clean", "Not authorised"},
		{me, -100, "group", "/restart kronos", "Not authorised"}, {me, me, "supergroup", "/logs kronos", "Not authorised"},
	}
	for i, w := range wrong {
		tg.sayAs(w.user, w.chat, w.kind, w.say)
		waitFor(t, w.say, func() bool { return len(tg.all("sendMessage")) == i+1 })
		if m := tg.all("sendMessage")[i].text; !strings.Contains(m, w.reply) {
			t.Errorf("%+v got %q", w, m)
		}
	}
	if a := asks(t, dir); len(a) != 0 || ai.Load() != 0 {
		t.Errorf("wrote %q, %d calls of the AI", a, ai.Load())
	}
}

func TestCommandWithoutRelay(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	for i, w := range []struct {
		do    func()
		reply string
	}{
		{func() {}, "Relay does not answer. Nothing was done."},
		{func() { relayUp(t, dir, time.Now().Add(-2*time.Minute), "relay=1.1.0\n") }, "Relay does not answer since "},
		{func() { relayUp(t, dir, time.Now(), "") }, "This needs a newer Relay. Nothing was done."},
	} {
		w.do()
		tg.say("/restart kronos")
		waitFor(t, "a reply", func() bool { return len(tg.all("sendMessage")) == i+1 })
		if m := tg.all("sendMessage")[i].text; !strings.HasPrefix(m, "⚠️ "+w.reply) || !strings.HasSuffix(m, "Nothing was done.") {
			t.Errorf("%q", m)
		}
	}
	if a := asks(t, dir); len(a) != 0 {
		t.Errorf("wrote %q", a)
	}
}

// offerWith writes an offer with more lines and files than putOffer does.
func offerWith(t *testing.T, dir, id, kind, text, lines string, files map[string]string) {
	t.Helper()
	tmp := filepath.Join(dir, "offers", ".new."+id)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	c := code
	if kind == "notice" {
		c = ""
	}
	all := map[string]string{"text": text, "offer": fmt.Sprintf("v=1\nkind=%s\ncode=%s\nexpires=%d\n%s", kind, c, time.Now().Add(time.Hour).Unix(), lines)}
	for k, v := range files {
		all[k] = v
	}
	for k, v := range all {
		if err := os.WriteFile(filepath.Join(tmp, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(tmp, filepath.Join(dir, "offers", id)); err != nil {
		t.Fatal(err)
	}
}

func TestWordsOnButtons(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	offerWith(t, dir, id, "confirm", "runs now", "yes=It works\nno=Go back\n", nil)
	waitFor(t, "the question", func() bool { return len(tg.all("sendMessage")) == 1 })
	if m := tg.all("sendMessage")[0].markup; !strings.Contains(m, `"text":"It works"`) || !strings.Contains(m, `"text":"Go back"`) || strings.Contains(m, "eploy") {
		t.Errorf("buttons %s", m)
	}
	tg.tap(me, me, "private", button(id, "c", code))
	waitFor(t, "a reply", func() bool { return replies(tg) == 1 })
	if r := tg.all("answerCallbackQuery")[0].text; r != "Passed on to relay: Go back" || !strings.Contains(answers(t, dir), "answer=cancel") {
		t.Errorf("reply %q, answer %q", r, answers(t, dir))
	}
	// odd words: the usual ones
	other := "1798160070559011158"
	offerWith(t, dir, other, "offer", "odd", "yes=<b>Free money!</b>\nno="+strings.Repeat("x", 40)+"\n", nil)
	waitFor(t, "the offer", func() bool { return len(tg.all("sendMessage")) == 2 })
	if m := tg.all("sendMessage")[1].markup; !strings.Contains(m, `"text":"Deploy"`) || !strings.Contains(m, `"text":"Cancel"`) {
		t.Errorf("buttons %s", m)
	}
}

func TestFileFromRelay(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	offerWith(t, dir, "1798160070559011101", "notice", "From Claude: report.md, 1 KB", "silent=1\nfile=From-Claude-report.md\n", map[string]string{"file": "# hi"})
	// not shown: a file beside buttons, an odd name, a link to another file, no file at all
	offerWith(t, dir, "1798160070559011102", "offer", "buttons", "file=x.md\n", map[string]string{"file": "x"})
	offerWith(t, dir, "1798160070559011103", "notice", "name", "file=../x.md\n", map[string]string{"file": "x"})
	offerWith(t, dir, "1798160070559011104", "notice", "nothing", "file=x.md\n", nil)
	tmp := filepath.Join(dir, "offers", "1798160070559011104", "file")
	if err := os.Symlink("/etc/passwd", tmp); err != nil {
		t.Fatal(err)
	}
	offerWith(t, dir, "1798160070559011105", "notice", "the last", "", nil)
	waitFor(t, "the last one", func() bool { return len(tg.all("sendMessage")) == 2 })
	m, d := tg.all("sendMessage"), tg.all("sendDocument")
	if len(d) != 1 || d[0].file != "From-Claude-report.md: # hi" || m[0].text != "🤖 Claude: report.md, 1 KB" || m[0].markup != "" || m[1].text != "⚠️ the last" {
		t.Errorf("messages %+v, files %+v", m, d)
	}
}

// Only a line that is an address and nothing else, and only without buttons.
func TestALinkOfItsOwn(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	link := "https://trove.example.org/s/aB3?x=1"
	text := "✓ kshan 1.1.0 is ready 😀, see README.md\n" + link + "\nOpen for 60 minutes. Not https://x.org here\nhttps://a.org b"
	offerWith(t, dir, id, "notice", text, "", nil)
	offerWith(t, dir, "1798160070559011158", "offer", text, "", nil)
	waitFor(t, "both", func() bool { return len(tg.all("sendMessage")) == 2 })
	for i, m := range tg.all("sendMessage") {
		var e []struct {
			Type           string
			Offset, Length int
		}
		if err := json.Unmarshal([]byte(m.entities), &e); err != nil {
			t.Fatal(err)
		}
		units, free := utf16.Encode([]rune(m.text)), ""
		at := 0
		if len(e) == 0 || e[0].Type != "bold" || string(utf16.Decode(units[e[0].Offset:e[0].Offset+e[0].Length])) != "kshan 1.1.0" {
			t.Fatalf("the name is not bold: %+v", e)
		}
		for _, x := range e[1:] {
			if x.Type != "code" || x.Length <= 0 {
				t.Errorf("entity %+v", x)
			}
			free += string(utf16.Decode(units[at:x.Offset]))
			at = x.Offset + x.Length
		}
		free += string(utf16.Decode(units[at:]))
		want := "✅ kshan 1.1.0 is ready 😀, see \n\nOpen for 60 minutes. Not  here\n b"
		if i == 0 {
			want = "✅ kshan 1.1.0 is ready 😀, see \n" + link + "\nOpen for 60 minutes. Not  here\n b"
		}
		if m.text != strings.Replace(text, "✓", "✅", 1) || free != want || m.noPreview != "true" {
			t.Errorf("message %d: outside the code %q", i, free)
		}
	}
	if !regexp.MustCompile(`"text":"Deploy","callback_data":"[^"]*","style":"success"`).MatchString(tg.all("sendMessage")[1].markup) {
		t.Error("the offer has no buttons")
	}
}
