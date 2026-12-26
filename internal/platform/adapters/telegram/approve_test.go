package telegram_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai/providers/ollama"
	"gitlab.com/niharokz/omnimo/internal/bot"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/platform/adapters/telegram"
)

// These tests run the whole bot against a pretend Telegram server: from an
// offer in relay's folder to the message, and from a tap to the answer file.

const (
	me   = 42
	id   = "1798160070559011157"
	code = "0123456789abcdef0123456789abcdef"
)

type call struct {
	method, chat, text, markup, file string
	entities, noPreview, silent      string
	edited                           string // message_id of an edit
	message                          int
}

type fakeTelegram struct {
	mu      sync.Mutex
	calls   []call
	updates []map[string]any
	next    int
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": v}) }
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "getMe":
		reply(map[string]any{"id": 1, "is_bot": true, "first_name": "o", "username": "omnimo_bot"})
	case "getUpdates":
		up := f.updates
		f.updates = nil
		if len(up) == 0 {
			f.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			f.mu.Lock()
			up = []map[string]any{}
		}
		reply(up)
	default:
		c := call{method: method, chat: r.FormValue("chat_id"), text: r.FormValue("text"), markup: r.FormValue("reply_markup"),
			entities: r.FormValue("entities"), noPreview: r.FormValue("disable_web_page_preview"),
			silent: r.FormValue("disable_notification"), edited: r.FormValue("message_id")}
		if file, head, err := r.FormFile("document"); err == nil {
			data, _ := io.ReadAll(file)
			c.file = head.Filename + ": " + string(data)
		}
		f.next++
		c.message = f.next
		f.calls = append(f.calls, c)
		if method == "answerCallbackQuery" {
			reply(true)
			return
		}
		reply(map[string]any{"message_id": f.next, "date": 1, "chat": map[string]any{"id": me, "type": "private"}})
	}
}

func (f *fakeTelegram) tap(user, chat int, chatType, data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.updates = append(f.updates, map[string]any{"update_id": f.next, "callback_query": map[string]any{
		"id": "q", "from": map[string]any{"id": user, "first_name": "x"}, "data": data,
		"message": map[string]any{"message_id": 7, "date": 1, "chat": map[string]any{"id": chat, "type": chatType}},
	}})
}

func (f *fakeTelegram) say(text string) { f.sayAs(me, me, "private", text) }

func (f *fakeTelegram) sayAs(user, chat int, chatType, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	entities := []map[string]any{}
	if strings.HasPrefix(text, "/") { // as Telegram marks a command
		entities = append(entities, map[string]any{"type": "bot_command", "offset": 0, "length": len(strings.Fields(text)[0])})
	}
	f.updates = append(f.updates, map[string]any{"update_id": f.next, "message": map[string]any{
		"message_id": 8, "date": 1, "text": text, "from": map[string]any{"id": user, "first_name": "x"},
		"chat":     map[string]any{"id": chat, "type": chatType},
		"entities": entities,
	}})
}

func (f *fakeTelegram) all(method string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited too long for: %s", what)
}

// putOffer writes an offer the way relay does.
func putOffer(t *testing.T, dir, id, kind string, expires time.Time, text, changes string) {
	t.Helper()
	tmp := filepath.Join(dir, "offers", ".new."+id)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	c := code
	if kind == "notice" {
		c = ""
	}
	files := map[string]string{"offer": fmt.Sprintf("v=1\nkind=%s\ncode=%s\nexpires=%d\n", kind, c, expires.Unix()), "text": text}
	if changes != "" {
		files["changes.txt"] = changes
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(tmp, filepath.Join(dir, "offers", id)); err != nil {
		t.Fatal(err)
	}
}

// startBot runs the real bot; aiCalls counts requests to the local AI.
func startBot(t *testing.T, notify string) (tg *fakeTelegram, dir string, aiCalls *atomic.Int32) {
	t.Helper()
	dir, aiCalls = t.TempDir(), &atomic.Int32{}
	for _, d := range []string{"offers", "answers"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return startBotIn(t, notify, dir, aiCalls), dir, aiCalls
}

func startBotIn(t *testing.T, notify, dir string, aiCalls *atomic.Int32) *fakeTelegram {
	t.Helper()
	tg := &fakeTelegram{}
	srv := httptest.NewServer(tg)
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aiCalls.Add(1)
		fmt.Fprint(w, `{"message":{"content":"hi"},"done":true}`)
	}))
	t.Setenv("OMNIMO_DATA_DIR", t.TempDir())
	t.Setenv("OMNIMO_APPROVE_DIR", dir)
	t.Setenv("ALLOWED_USERS", "42,43")
	t.Setenv("NOTIFY_CHAT_ID", notify)
	t.Setenv("OLLAMA_MODEL_FAST", "m")
	t.Setenv("OLLAMA_MODEL_DEEP", "m")
	yml := filepath.Join(t.TempDir(), "c.yml")
	if err := os.WriteFile(yml, []byte("outbox: {poll_seconds: 1}\nai: {ollama: {host: \""+ai.URL+"\", memory_percent: 100}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(yml, yml)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	b := bot.New(cfg, brain.New(cfg, ollama.New(cfg)), telegram.NewAt("1:SECRET", srv.URL+"/bot%s/%s"))
	go func() { defer close(done); _ = b.Start(ctx) }()
	t.Cleanup(func() { cancel(); <-done; srv.CloseClientConnections(); srv.Close(); ai.Close() })
	return tg
}

func button(id, what, code string) string { return "rl:" + id + ":" + what + ":" + code }

func answers(t *testing.T, dir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "answers", "*.answer"))
	var out []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.Base(f)+"|"+string(data))
	}
	return strings.Join(out, "\n")
}

func TestOfferIsShownAndAnswered(t *testing.T) {
	tg, dir, ai := startBot(t, "42")
	text := "kronos 1.0.0 → 1.1.0\n\n── CHANGELOG ──\n* *bold* _x_ [a](b) <b>&amp;\n" + strings.Repeat("- और एक\n", 700) + "\n  end."
	putOffer(t, dir, id, "offer", time.Now().Add(time.Hour), text, "+evil")
	waitFor(t, "the message", func() bool { _, err := os.Stat(filepath.Join(dir, "answers", id+".sent")); return err == nil })

	// Exactly relay's text, only cut into Telegram's sizes; the file before the buttons.
	var got strings.Builder
	msgs := tg.all("sendMessage")
	for i, m := range msgs {
		got.WriteString(m.text)
		if (m.markup != "") != (i == len(msgs)-1) || m.chat != "42" {
			t.Errorf("message %d: chat %s, buttons %q", i, m.chat, m.markup)
		}
	}
	if got.String() != "🚀 "+text {
		t.Error("the text is not exactly relay's text, after the one sign")
	}
	docs := tg.all("sendDocument")
	if len(docs) != 1 || docs[0].file != "changes.txt: +evil" || docs[0].message > msgs[0].message {
		t.Errorf("changes.txt = %+v", docs)
	}
	last := msgs[len(msgs)-1]
	for _, w := range []string{`"text":"Deploy"`, `"text":"Cancel"`, button(id, "d", code), button(id, "c", code)} {
		if !strings.Contains(last.markup, w) {
			t.Errorf("buttons %s lack %s", last.markup, w)
		}
	}
	if n := len(button(id, "d", code)); n > 64 {
		t.Errorf("callback data has %d bytes, Telegram takes 64", n)
	}

	// Wrong people, wrong places, wrong buttons: no answer file.
	wrong := []struct {
		name       string
		user, chat int
		kind, data string
	}{
		{"another allowed user", 43, 43, "private", button(id, "d", code)},
		{"another user in my chat", 43, me, "private", button(id, "d", code)},
		{"a stranger", 7, 7, "private", button(id, "d", code)},
		{"me in a group", me, -100, "group", button(id, "d", code)},
		{"a group that has my number", me, me, "supergroup", button(id, "d", code)},
		{"a wrong code", me, me, "private", button(id, "d", strings.Repeat("0", 32))},
		{"an old offer", me, me, "private", button("1798160070559011111", "d", code)},
		{"a path", me, me, "private", "rl:../../x:d:" + code},
		{"something added", me, me, "private", button(id, "d", code) + "0"},
		{"another word", me, me, "private", button(id, "x", code)},
	}
	for i, w := range wrong {
		tg.tap(w.user, w.chat, w.kind, w.data)
		waitFor(t, "the reply to "+w.name, func() bool { return len(tg.all("answerCallbackQuery")) == i+1 })
		if a := answers(t, dir); a != "" {
			t.Fatalf("%s: an answer was written: %s", w.name, a)
		}
		if r := tg.all("answerCallbackQuery")[i].text; strings.Contains(r, "Passed on") {
			t.Errorf("%s: %q", w.name, r)
		}
	}

	// My tap: one answer file, in the format relay reads. A second tap changes nothing.
	tg.tap(me, me, "private", button(id, "d", code))
	want := id + ".answer|id=" + id + "\ncode=" + code + "\nanswer=deploy\n"
	waitFor(t, "the answer", func() bool { return answers(t, dir) == want })
	tg.tap(me, me, "private", button(id, "c", code))
	waitFor(t, "the reply to the second tap", func() bool { return len(tg.all("answerCallbackQuery")) == len(wrong)+2 })
	if a := answers(t, dir); a != want {
		t.Errorf("after a second tap: %q", a)
	}
	if st, err := os.Stat(filepath.Join(dir, "answers", id+".answer")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("answer file: %v %v", st.Mode(), err)
	}
	if e := tg.all("editMessageReplyMarkup"); len(e) == 0 {
		t.Error("the buttons were not taken off")
	}

	// relay has read it: a reused button is dead, also when relay takes the file away.
	_ = os.Remove(filepath.Join(dir, "answers", id+".answer"))
	tg.tap(me, me, "private", button(id, "d", code))
	waitFor(t, "the reply to a reused button", func() bool { return len(tg.all("answerCallbackQuery")) == len(wrong)+3 })
	if a := answers(t, dir); a != "" {
		t.Errorf("a reused button wrote %q", a)
	}
	if ai.Load() != 0 {
		t.Errorf("the AI was asked %d times", ai.Load())
	}
}

func TestExpiredAndSecondQuestion(t *testing.T) {
	tg, dir, _ := startBot(t, "42")
	second := "1798160070559011158"
	putOffer(t, dir, id, "offer", time.Now().Add(-time.Second), "too late", "")
	putOffer(t, dir, second, "confirm", time.Now().Add(time.Hour), "second question", "")
	waitFor(t, "the second question", func() bool { return len(tg.all("sendMessage")) == 1 })
	if m := tg.all("sendMessage")[0]; m.text != "⚠️ second question" || !strings.Contains(m.markup, "Yes, deploy") {
		t.Errorf("sent %+v", m)
	}
	tg.tap(me, me, "private", button(id, "d", code))
	waitFor(t, "a reply", func() bool { return len(tg.all("answerCallbackQuery")) == 1 })
	if a := answers(t, dir); a != "" || tg.all("answerCallbackQuery")[0].text != "This offer is no longer valid." {
		t.Errorf("an expired offer was answered: %q", a)
	}
	// The offer goes (a newer version): its buttons go too, and the note of it.
	if err := os.RemoveAll(filepath.Join(dir, "offers", second)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the note to go", func() bool {
		_, err := os.Stat(filepath.Join(dir, "answers", second+".sent"))
		return os.IsNotExist(err)
	})
	if len(tg.all("editMessageReplyMarkup")) < 2 { // the expired tap, the offer that went
		t.Error("the buttons of an offer that is gone stay")
	}
}

// What I type goes to the AI as before, and can never answer an offer.
func TestTextIsNoApproval(t *testing.T) {
	tg, dir, ai := startBot(t, "42")
	putOffer(t, dir, id, "offer", time.Now().Add(time.Hour), "offer", "")
	waitFor(t, "the offer", func() bool { return len(tg.all("sendMessage")) == 1 })
	tg.say("Deploy")
	tg.say(button(id, "d", code))
	waitFor(t, "the AI to be asked", func() bool { return ai.Load() > 0 })
	waitFor(t, "a reply", func() bool { return len(tg.all("sendMessage")) > 1 })
	if a := answers(t, dir); a != "" {
		t.Errorf("a typed text wrote %q", a)
	}
}

// NOTIFY_CHAT_ID is a group, or no allowed user: nothing is shown there.
func TestOnlyAPrivateChat(t *testing.T) {
	for _, notify := range []string{"-100", "44", ""} {
		t.Run("notify="+notify, func(t *testing.T) {
			tg, dir, _ := startBot(t, notify)
			putOffer(t, dir, id, "offer", time.Now().Add(time.Hour), "offer", "")
			tg.tap(me, me, "private", button(id, "d", code))
			waitFor(t, "a reply", func() bool { return len(tg.all("answerCallbackQuery")) == 1 })
			time.Sleep(1200 * time.Millisecond) // longer than one poll
			if n := len(tg.all("sendMessage")); n != 0 || answers(t, dir) != "" {
				t.Errorf("%d messages, answers %q", n, answers(t, dir))
			}
		})
	}
}

func TestWithoutTheFolder(t *testing.T) {
	var ai atomic.Int32
	tg := startBotIn(t, "42", filepath.Join(t.TempDir(), "missing"), &ai)
	tg.tap(me, me, "private", button(id, "d", code))
	waitFor(t, "a reply", func() bool { return len(tg.all("answerCallbackQuery")) == 1 })
	tg.say("/help")
	waitFor(t, "/help to work", func() bool { return len(tg.all("sendMessage")) == 1 })
}
