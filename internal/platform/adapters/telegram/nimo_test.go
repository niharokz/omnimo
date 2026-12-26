package telegram_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai/providers/ollama"
	"gitlab.com/niharokz/omnimo/internal/bot"
	"gitlab.com/niharokz/omnimo/internal/brain"
	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/platform/adapters/telegram"
)

// Questions and events through the whole bot, with a pretend Telegram, a
// pretend DeepSeek and a pretend Ollama. The shipped config/nimo.yml is used,
// with only the addresses changed: these are the rules that go live.

type fakeAI struct {
	mu            sync.Mutex
	online, local []string
	onlineSays    string
	onlineDown    bool
}

func (f *fakeAI) sent() (online, local []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.online...), append([]string{}, f.local...)
}

func startNimo(t *testing.T, ai *fakeAI) (tg *fakeTelegram, data, approve string) {
	t.Helper()
	tg, data, approve = &fakeTelegram{}, t.TempDir(), t.TempDir()
	srv := httptest.NewServer(tg)
	srvAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ai.mu.Lock()
		defer ai.mu.Unlock()
		switch r.URL.Path {
		case "/chat/completions":
			ai.online = append(ai.online, string(body))
			if ai.onlineDown {
				w.WriteHeader(http.StatusPaymentRequired)
				return
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`, ai.onlineSays)
		case "/user/balance":
			w.WriteHeader(http.StatusNotFound)
		case "/api/chat":
			ai.local = append(ai.local, string(body))
			fmt.Fprint(w, `{"message":{"content":"LOCALANSWER"}}`+"\n"+`{"done":true}`)
		default:
			fmt.Fprint(w, `{"models":[]}`)
		}
	}))
	for _, d := range []string{"offers", "answers"} {
		if err := os.Mkdir(filepath.Join(approve, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{"OMNIMO_DATA_DIR": data, "OMNIMO_APPROVE_DIR": approve, "ALLOWED_USERS": "42,43", "NOTIFY_CHAT_ID": "42",
		"OLLAMA_MODEL_FAST": "", "OLLAMA_MODEL_DEEP": "", "OLLAMA_MAX_GB": "", "NIMO_ONLINE_API_KEY": "KEY"} {
		t.Setenv(k, v)
	}
	yml, err := os.ReadFile("../../../../config/nimo.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(yml)
	for from, to := range map[string]string{"http://ollama:11434": srvAI.URL, "https://api.deepseek.com": srvAI.URL,
		"memory_percent: 75": "memory_percent: 100", "cooldown_seconds: 5\n": "cooldown_seconds: 0\n"} { // the test machine may be full
		if !strings.Contains(text, from) {
			t.Fatalf("config/nimo.yml has no %q", from)
		}
		text = strings.ReplaceAll(text, from, to)
	}
	p := filepath.Join(t.TempDir(), "nimo.yml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p, "../../../../config/omnimo.yml")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	b := bot.New(cfg, brain.New(cfg, ollama.New(cfg)), telegram.NewAt("1:SECRET", srv.URL+"/bot%s/%s"))
	go func() { defer close(done); _ = b.Start(ctx) }()
	t.Cleanup(func() { cancel(); <-done; srv.CloseClientConnections(); srv.Close(); srvAI.Close() })
	return tg, data, approve
}

func day(n int) string { return time.Now().AddDate(0, 0, n).Format("2006-01-02") }

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ask says it and returns the next new message, as it is after its last edit.
func ask(t *testing.T, tg *fakeTelegram, text string) call {
	t.Helper()
	n, e := len(tg.all("sendMessage")), len(tg.all("editMessageText"))
	tg.say(text)
	waitFor(t, "an answer to "+text, func() bool {
		m := tg.all("sendMessage")
		return len(m) > n && (!strings.Contains(m[len(m)-1].text, "🙈") || len(tg.all("editMessageText")) > e)
	})
	m := tg.all("sendMessage")
	last := m[len(m)-1]
	if ed := tg.all("editMessageText"); len(ed) > e {
		last.text = ed[len(ed)-1].text
	}
	return last
}

func TestQuestionsAndWhatGoesOnline(t *testing.T) {
	ai := &fakeAI{onlineSays: "**The dentist** is first."}
	tg, data, approve := startNimo(t, ai)
	put(t, filepath.Join(data, "event.md"), fmt.Sprintf(`events:
- {id: dentist, title: Dentist 5 pm, date: '%s', status: open, frequency: none, priority: high, note: SECRETNOTE}
- {id: rent, title: Pay rent, date: '%s', status: pending, frequency: monthly, priority: medium}
- {id: far, title: Visa for Japan, date: '%s', status: open, frequency: none, priority: medium}
- {id: old, title: Old thing, date: '%s', status: closed, frequency: none, priority: medium}
`, day(1), day(-2), day(200), day(1)))
	put(t, filepath.Join(data, "notes.md"), "omnimo 2026-10-03 08:00:00: bike: new chain, 12 NOTEWORD\nomnimo 2026-11-01 08:00:00: buy milk\n\nold line about bikes\n")
	put(t, filepath.Join(data, "notes", "omnimo_note_1.md"), "# Note — 2026-12-01 10:00:00\n\nThe bike shop closes at 6\n")
	put(t, filepath.Join(data, "memory.jsonl"), `{"ts":"x","key":"goal","value":"FACTWORD run a marathon"}`+"\n")

	// Events: the online AI gets the lines that match, with the days worked out.
	if m := ask(t, tg, "What events do I have coming up?"); m.text != "The dentist is first." {
		t.Errorf("answer: %q", m.text)
	}
	on, loc := ai.sent()
	if len(on) != 1 || len(loc) != 0 {
		t.Fatalf("%d online, %d local", len(on), len(loc))
	}
	for _, w := range []string{"Dentist 5 pm", "tomorrow", "high priority", "Pay rent", "2 days ago", "overdue", "monthly"} {
		if !strings.Contains(on[0], w) {
			t.Errorf("no %q in what went online", w)
		}
	}
	for _, w := range []string{"SECRETNOTE", "FACTWORD", "NOTEWORD", "Japan", "Old thing", "Nickname"} {
		if strings.Contains(on[0], w) {
			t.Errorf("%q went online", w)
		}
	}
	if m := ask(t, tg, "when is the visa?"); m.text == "" {
		t.Error("no answer")
	}
	on, _ = ai.sent()
	if !strings.Contains(on[1], "Visa for Japan") || !strings.Contains(on[1], "What events do I have coming up?") || !strings.Contains(on[1], "The dentist is first.") {
		t.Errorf("the second question lacks its event or the conversation: %s", on[1])
	}

	// Notes: only Ollama, and the lines are shown with the answer.
	m := ask(t, tg, "What did I note about the bike?")
	if !strings.HasPrefix(m.text, "LOCALANSWER") || !strings.Contains(m.text, "3 October 2026: bike: new chain") || !strings.Contains(m.text, "The bike shop") || strings.Contains(m.text, "milk") {
		t.Errorf("notes: %q", m.text)
	}
	// A short question after it stays here too; a new subject goes online, without that turn.
	ask(t, tg, "and when was that?")
	ask(t, tg, "why is the sky blue")
	on, loc = ai.sent()
	if len(on) != 3 || len(loc) != 2 {
		t.Fatalf("%d online, %d local", len(on), len(loc))
	}
	if !strings.Contains(loc[0], "NOTEWORD") || !strings.Contains(loc[1], "LOCALANSWER") {
		t.Error("Ollama did not get the notes, or the conversation")
	}
	ask(t, tg, "do you remember my goal")
	ask(t, tg, "is my bank password safe")
	on, loc = ai.sent()
	if len(on) != 3 || len(loc) != 4 || !strings.Contains(loc[2], "FACTWORD") {
		t.Errorf("facts and passwords: %d online, %d local", len(on), len(loc))
	}
	for _, s := range on {
		for _, w := range []string{"NOTEWORD", "FACTWORD", "LOCALANSWER", "bike", "password"} {
			if strings.Contains(s, w) {
				t.Errorf("%q went online: %s", w, s)
			}
		}
	}
	if m := ask(t, tg, "what did I note about elephants?"); m.text != "I found nothing about “elephants” in your notes." {
		t.Errorf("%q", m.text)
	}

	// While relay builds: no Ollama, but the lines that were found.
	put(t, filepath.Join(approve, "offers", ".status"), fmt.Sprintf("time=%d\nnow=build kronos 1.0.0 1\n", time.Now().Unix()))
	if m := ask(t, tg, "What did I note about the bike?"); !strings.Contains(m.text, "new chain") || !strings.Contains(m.text, "busy with a build") {
		t.Errorf("during a build: %q", m.text)
	}
	if m := ask(t, tg, "why is water wet"); m.text != "The dentist is first." {
		t.Errorf("online during a build: %q", m.text)
	}
	if m := ask(t, tg, "/stats"); !regexp.MustCompile(`Online AI this month: \$0\.\d\d of \$2\.00, 4 answers`).MatchString(m.text) {
		t.Errorf("/stats: %q", m.text)
	}
}

// A message about you may hold a fact: Ollama looks for it, never the online AI.
func TestRemembersAFactHere(t *testing.T) {
	ai := &fakeAI{onlineSays: "Good luck!"}
	tg, _, _ := startNimo(t, ai)
	ask(t, tg, "I want to run a marathon next year")
	waitFor(t, "the look for a fact", func() bool { _, loc := ai.sent(); return len(loc) == 1 })
	on, loc := ai.sent()
	if len(on) != 1 || !strings.Contains(loc[0], "durable personal fact") || !strings.Contains(loc[0], `"format":"json"`) {
		t.Errorf("online %d, local %v", len(on), loc)
	}
}

func TestOnlineDownThenOllama(t *testing.T) {
	ai := &fakeAI{onlineDown: true}
	tg, data, _ := startNimo(t, ai)
	put(t, filepath.Join(data, "memory.jsonl"), `{"ts":"x","key":"goal","value":"FACTWORD"}`+"\n")
	if m := ask(t, tg, "why is the sky blue"); m.text != "LOCALANSWER" {
		t.Errorf("%q", m.text)
	}
	if m := tg.all("sendMessage")[0].text; !strings.HasPrefix(m, "The online AI did not answer. 🙈") {
		t.Errorf("while it waits: %q", m)
	}
	if _, loc := ai.sent(); len(loc) != 1 || strings.Contains(loc[0], "FACTWORD") {
		t.Errorf("local: %v", loc)
	}
}

var evButton = regexp.MustCompile(`ev:(save|cancel):[0-9a-f]{16}`)

func eventButtons(t *testing.T, m call) (save, cancel string) {
	t.Helper()
	b := evButton.FindAllString(m.markup, -1)
	if len(b) != 2 {
		t.Fatalf("buttons of %q: %s", m.text, m.markup)
	}
	return b[0], b[1]
}

func TestPlainTextEvent(t *testing.T) {
	ai := &fakeAI{onlineSays: "hello"}
	tg, data, _ := startNimo(t, ai)
	file := func() string { b, _ := os.ReadFile(filepath.Join(data, "event.md")); return string(b) }
	toasts := func() []call { return tg.all("answerCallbackQuery") }
	tap := func(user, chat int, kind, data string) string {
		n := len(toasts())
		tg.tap(user, chat, kind, data)
		waitFor(t, "a reply to the tap", func() bool { return len(toasts()) == n+1 })
		return toasts()[n].text
	}
	tomorrow := time.Now().AddDate(0, 0, 1)
	nice := "📅 Dentist 5 pm\n" + tomorrow.Format("Monday, 2 January 2006")

	m := ask(t, tg, "dentist tomorrow 5pm")
	save, _ := eventButtons(t, m)
	if m.text != nice || file() != "" {
		t.Fatalf("preview %q, file %q", m.text, file())
	}
	for _, w := range []struct {
		user, chat int
		kind, data string
	}{{43, 43, "private", save}, {7, 7, "private", save}, {me, -100, "group", save}, {me, me, "private", "ev:save:0000000000000000"}, {me, me, "private", "ev:save:"}, {me, me, "private", "ev:x:" + save[8:]}} {
		tap(w.user, w.chat, w.kind, w.data)
		if file() != "" {
			t.Fatalf("a wrong tap saved it: %+v", w)
		}
	}
	tap(me, me, "private", save)
	waitFor(t, "the edit", func() bool { return len(tg.all("editMessageText")) == 1 })
	if e := tg.all("editMessageText")[0]; e.text != "✅ Saved\n"+nice || strings.Contains(e.markup, "ev:") {
		t.Errorf("after Save: %+v", e)
	}
	if f := file(); !strings.Contains(f, "title: Dentist 5 pm") || !strings.Contains(f, tomorrow.Format("2006-01-02")) {
		t.Errorf("file: %s", f)
	}
	if s := tap(me, me, "private", save); !strings.Contains(s, "no longer open") || strings.Count(file(), "Dentist") != 1 {
		t.Errorf("a second tap: %q\n%s", s, file())
	}

	// Cancel, and an older preview.
	old, _ := eventButtons(t, ask(t, tg, "Party tomorrow 8pm"))
	_, cancel := eventButtons(t, ask(t, tg, "Water plants every friday"))
	if s := tap(me, me, "private", old); !strings.Contains(s, "no longer open") {
		t.Errorf("the older preview: %q", s)
	}
	tap(me, me, "private", cancel)
	waitFor(t, "the edit", func() bool { return len(tg.all("editMessageText")) == 2 })
	if e := tg.all("editMessageText")[1].text; e != "Not saved. To ask me instead: /nimo Water plants every friday" {
		t.Errorf("after Cancel: %q", e)
	}
	// The commands still work.
	eventButtons(t, ask(t, tg, "/event Gym tomorrow 7am"))
	ask(t, tg, "/event --confirm")
	eventButtons(t, ask(t, tg, "/event --add Swim tomorrow 7am"))
	ask(t, tg, "/event --cancel")
	if f := file(); !strings.Contains(f, "Gym 7 am") || strings.Contains(f, "Party") || strings.Contains(f, "Swim") || strings.Contains(f, "Water") {
		t.Errorf("file: %s", f)
	}
	if on, loc := ai.sent(); len(on)+len(loc) != 0 {
		t.Errorf("an AI was asked: %v %v", on, loc)
	}

	// These are for Nimo.
	for _, q := range []string{"What is due tomorrow?", "I am tired today", "explain what happened on 5 May 1945", "so tired today", "how was friday", "thanks, see you tomorrow"} {
		if m := ask(t, tg, q); m.text != "hello" {
			t.Errorf("%q was taken as an event: %q", q, m.text)
		}
	}
}

func TestChangeAnEvent(t *testing.T) {
	ai := &fakeAI{onlineSays: "```json\n{\"action\":\"edit\",\"id\":\"dentist\",\"field\":\"date\",\"value\":\"2030-01-31\"}\n```"}
	tg, data, _ := startNimo(t, ai)
	put(t, filepath.Join(data, "event.md"), "events:\n- {id: dentist, title: Dentist, date: '2030-01-01', status: open, natlas: keep}\n- {id: clinic, title: PRIVATEVISIT, date: '2030-01-01', status: open}\n")
	m := ask(t, tg, "/nimo -e move the dentist to 31 January 2030")
	save, _ := eventButtons(t, m)
	if m.text != "✏️ Dentist\nNew date: 2030-01-31" {
		t.Errorf("%q", m.text)
	}
	if on, _ := ai.sent(); len(on) != 1 || strings.Contains(on[0], "PRIVATEVISIT") {
		t.Errorf("online: %v", on)
	}
	tg.tap(me, me, "private", save)
	waitFor(t, "the change", func() bool {
		b, _ := os.ReadFile(filepath.Join(data, "event.md"))
		return strings.Contains(string(b), "2030-01-31") && strings.Contains(string(b), "natlas: keep")
	})
	// What the AI makes up is not shown with a button.
	for _, says := range []string{`{"action":"edit","id":"ghost","field":"date","value":"2030-01-31"}`, `{"action":"edit","id":"dentist","field":"date","value":"next week"}`,
		`{"action":"deploy","id":"dentist"}`, `no idea`, `{"action":"add","title":"X","date":"soon"}`} {
		ai.mu.Lock()
		ai.onlineSays = says
		ai.mu.Unlock()
		if m := ask(t, tg, "/nimo -e change the dentist"); m.markup != "" {
			t.Errorf("%s: %q has buttons", says, m.text)
		}
	}
}
