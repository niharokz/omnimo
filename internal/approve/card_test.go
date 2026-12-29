package approve

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// room is a pretend private chat: what is in it, and what each call did.
type room struct {
	t     *testing.T
	msgs  map[string]*said
	order []string
	next  int
	fail  map[string]error // per method, until it is taken out
	edits []time.Time
	react map[string][]string
	files []string
	calls int
	clock time.Time
}

type said struct {
	text   string
	kb     *platform.Keyboard
	silent bool
}

func (r *room) err(m string) error { r.calls++; return r.fail[m] }
func (r *room) SendText(_, text string, kb *platform.Keyboard, silent bool) (platform.Message, error) {
	if err := r.err("send"); err != nil {
		return platform.Message{}, err
	}
	r.next++
	id := fmt.Sprint(100 + r.next)
	r.msgs[id] = &said{text, kb, silent}
	r.order = append(r.order, id)
	return platform.Message{MessageID: id}, nil
}
func (r *room) EditText(_, id, text string, kb *platform.Keyboard) error {
	if err := r.err("edit"); err != nil {
		return err
	}
	if r.msgs[id] == nil {
		return &platform.APIError{Text: "Bad Request: message to edit not found", Refused: true}
	}
	r.msgs[id].text, r.msgs[id].kb = text, kb
	r.edits = append(r.edits, r.clock)
	return nil
}
func (r *room) DeleteMessage(_, id string) error {
	if err := r.err("delete"); err != nil {
		return err
	}
	r.gone(id)
	return nil
}
func (r *room) SetReaction(_, id, emoji string) error {
	if err := r.err("react"); err != nil {
		return err
	}
	r.react[id] = append(r.react[id], emoji)
	return nil
}
func (r *room) SendDocument(_, name string, _ []byte) (platform.Message, error) {
	if err := r.err("file"); err != nil {
		return platform.Message{}, err
	}
	r.files = append(r.files, name)
	return r.SendText("", "📄 "+name, nil, true)
}
func (r *room) RemoveKeyboard(_, id string) error {
	if r.msgs[id] != nil {
		r.msgs[id].kb = nil
	}
	return nil
}
func (r *room) AnswerCallback(string, string) error { return nil }
func (r *room) gone(id string) {
	delete(r.msgs, id)
	r.order = slices.DeleteFunc(r.order, func(x string) bool { return x == id })
}

// see is the whole chat: each message with its buttons.
func (r *room) see() string {
	var out []string
	for _, id := range r.order {
		s := r.msgs[id].text
		if kb := r.msgs[id].kb; kb != nil {
			for _, b := range kb.Rows[0] {
				s += " [" + b.Label + "]"
			}
		}
		out = append(out, s)
	}
	return strings.Join(out, " || ")
}

func (r *room) want(what, want string) {
	r.t.Helper()
	if got := r.see(); got != want {
		r.t.Errorf("%s\n got %q\nwant %q", what, got, want)
	}
}

type world struct {
	*room
	c     *Courier
	dir   string
	cfg   *config.Config
	cards string // the line in .status: "" = an older relay
	still bool   // relay's time stamp stands still
}

func newWorld(t *testing.T) *world {
	_, _, dir := setup(t)
	cfg, err := config.Load("/nonexistent/n.yml", "/nonexistent/o.yml")
	if err != nil {
		t.Fatal(err)
	}
	r := &room{t: t, msgs: map[string]*said{}, fail: map[string]error{}, react: map[string][]string{}, clock: time.Now()}
	w := &world{room: r, dir: dir, cfg: cfg, cards: "cards=1\n"}
	w.restart()
	w.tick(0)
	return w
}

func (w *world) restart() { w.c = newCourier(w.cfg, w.room) }

// tick lets time pass and then does one round of everything.
func (w *world) tick(s int) {
	w.t.Helper()
	w.clock = w.clock.Add(time.Duration(s) * time.Second)
	if !w.still {
		write(w.t, w.dir, ".status", fmt.Sprintf("v=1\ntime=%d\nzone=+0000\nrelay=1.2.0\n%s", w.clock.Unix(), w.cards))
	}
	if w.clock.After(w.c.waitUntil) {
		w.c.waitUntil = time.Time{} // pass asks the real clock
	}
	w.c.pass()
	w.c.cardPass(w.clock)
	w.c.progressPass(w.clock)
}

const (
	cardID = "1798160070559011200"
	askTo  = "1798160070559011300"
)

func (w *world) card(id, text string) { write(w.t, w.dir, id+".card", "v=1\n"+text+"\n") }
func (w *world) remove(name string) {
	w.t.Helper()
	if err := os.RemoveAll(filepath.Join(w.dir, "offers", name)); err != nil {
		w.t.Fatal(err)
	}
}

// offer: n is its number, lines more keys, say the short text.
func (w *world) offer(n int, kind, lines, say string) string {
	w.t.Helper()
	return put(w.t, w.dir, n, kind, "old text", map[string]string{"say": say, "details.txt": "the details of a.md",
		"offer": fmt.Sprintf("v=1\nkind=%s\ncode=%s\nexpires=%d\n%s", kind, strings.Repeat("a", 32), w.clock.Add(15*time.Minute).Unix(), lines)})
}

func (w *world) tap(id, what string) string {
	return w.c.tap(platform.Callback{UserID: "42", ChatID: "42", Private: true, MessageID: w.order[len(w.order)-1], Data: "rl:" + id + ":" + what + ":" + strings.Repeat("a", 32)})
}

func (w *world) say(text string) string {
	w.next++
	id := fmt.Sprint(100 + w.next)
	w.msgs[id] = &said{text: text}
	w.order = append(w.order, id)
	f := strings.Fields(strings.TrimPrefix(text, "/"))
	u := platform.Update{UserID: "42", ChatID: "42", Private: true, MessageID: id, Command: f[0], Args: f[1:]}
	if ok := map[bool]func(platform.Update) bool{true: w.c.Status, false: w.c.Command}[f[0] == "status"](u); !ok {
		w.t.Errorf("%s was refused", text)
	}
	return id
}

func (w *world) running(step int, more string) string {
	return fmt.Sprintf("do=test\napp=trove\nversion=1.1.2\nwhat=testing the app\nstep=%d\nsteps=5\nstarted=%d\nusual=300\n%s", step, w.clock.Unix(), more)
}

var (
	tooMany = &platform.APIError{Text: "Too Many Requests: retry after 7", RetryAfter: 7 * time.Second}
	refused = &platform.APIError{Text: "Bad Request: no", Refused: true}
)

// From the test to the result: one message, and at the end one other.
func TestOneCardPerJob(t *testing.T) {
	w := newWorld(t)
	run := w.running(2, "next=kshan\n")
	w.card(cardID, run)
	w.tick(1)
	w.want("the test begins", "🧪 trove 1.1.2\n░░░░░░░░ testing the app · 2 of 5\nless than a minute, usually about 5 min\n⏳ next: kshan")
	first := w.order[0]
	if !w.msgs[first].silent {
		t.Error("a card makes a sound")
	}
	w.tick(183)
	w.want("after three minutes", "🔬 trove 1.1.2\n▓▓▓▓▓▒░░ testing the app · 2 of 5\n3 min, usually about 5\n⏳ next: kshan")
	n := len(w.edits)
	for range 10 {
		w.tick(2)
	}
	if d := len(w.edits) - n; d < 3 || d > 4 { // only the picture moves
		t.Errorf("%d edits in 20 seconds", d)
	}

	w.card(cardID, "do=offer")
	a := w.offer(1, "offer", "card="+cardID+"\nyes=Deploy\n", "🚀 trove 1.1.1 → 1.1.2\nBrings the phone app along.\nServer + app · 6 files\n!! Read this")
	w.tick(1)
	if w.order[0] == first || w.msgs[w.order[0]].silent {
		t.Error("the offer came without a sound")
	}
	first = w.order[0]
	w.want("the offer", "🚀 trove 1.1.1 → 1.1.2\nBrings the phone app along.\nServer + app · 6 files\n⚠️ Read this [Deploy] [Details] [Cancel]")
	w.tap(a, "i")
	if len(w.order) != 2 {
		t.Error("no Details")
	}
	w.order = []string{w.order[1], w.order[0]}
	w.tap(a, "d")
	if got := w.msgs[first]; got.text != "🚀 trove 1.1.1 → 1.1.2\n⏳ Deploy: passed on to Relay" || got.kb != nil {
		t.Errorf("after the tap: %+v", got)
	}
	w.remove(a)
	b := w.offer(2, "confirm", "card="+cardID+"\n", "⚠️ trove 1.1.1 → 1.1.2\nDid you read it?")
	w.tick(1)
	if got := w.msgs[first]; got.text != "⚠️ trove 1.1.1 → 1.1.2\nDid you read it?" || got.kb == nil {
		t.Errorf("the second question: %+v", got)
	}
	w.tap(b, "d")
	w.remove(b)
	w.card(cardID, strings.Replace(w.running(3, ""), "do=test", "do=deploy", 1))
	w.tick(6)
	if got := w.msgs[first]; !strings.HasPrefix(got.text, "🔨 trove 1.1.2\n") || got.kb != nil {
		t.Errorf("the deploy: %+v", got)
	}
	w.card(cardID, "end=good\nsay=✅ trove 1.1.2 is live, the app is ready\nbutton=link trove\nbutton=back trove-server\nbutton=rm all")
	w.tick(1)
	w.want("the end", "✅ trove 1.1.2 is live, the app is ready [Download] [Go back]")
	if last := w.msgs[w.order[0]]; last.silent || w.order[0] == first {
		t.Error("the result is not a new message with a sound")
	}
	w.tick(5)
	w.restart()
	w.tick(5)
	w.want("later, and after a restart", "✅ trove 1.1.2 is live, the app is ready [Download] [Go back]")
	w.remove(cardID + ".card")
	w.tick(5)
	if left, _ := filepath.Glob(filepath.Join(w.dir, "answers", "*.card")); len(left) != 0 {
		t.Errorf("notes stay: %v", left)
	}
}

// Changes in each second: an edit in five.
func TestCardGap(t *testing.T) {
	w := newWorld(t)
	for i := range 60 {
		w.card(cardID, w.running(i%5+1, ""))
		w.tick(1)
	}
	if len(w.edits) < 8 || len(w.order) != 1 {
		t.Errorf("%d edits, %d messages", len(w.edits), len(w.order))
	}
	for i := 1; i < len(w.edits); i++ {
		if d := w.edits[i].Sub(w.edits[i-1]); d < cardGap {
			t.Errorf("%v between two edits", d)
		}
	}
}

// Buttons under a result are the commands, for the same person only.
func TestResultButtons(t *testing.T) {
	w := newWorld(t)
	w.card(cardID, "end=bad\nsay=❌ trove 1.1.2 was not deployed: the build failed\nbutton=logs trove-server\nbutton=offer trove-server")
	w.tick(1)
	w.want("a failure", "❌ trove 1.1.2 was not deployed: the build failed [Logs] [Try again]")
	data := w.msgs[w.order[0]].kb.Rows[0][1].CallbackData
	asks := func() string {
		files, _ := filepath.Glob(filepath.Join(w.dir, "answers", "*.ask"))
		out := ""
		for _, f := range files {
			b, _ := os.ReadFile(f)
			out += string(b)
		}
		return out
	}
	for _, cb := range []platform.Callback{{UserID: "43", ChatID: "43", Private: true}, {UserID: "43", ChatID: "42", Private: true}, {UserID: "42", ChatID: "-7"}, {UserID: "42", ChatID: "42"}} {
		cb.Data = data
		if got := w.c.tap(cb); got != "Not allowed." || asks() != "" {
			t.Errorf("%+v: %q, %q", cb, got, asks())
		}
	}
	for _, bad := range []string{"ra:clean:all", "ra:offer:../x", "ra:offer:x\n", "ra:restart:kronos", "ra:offer:" + strings.Repeat("a", 41)} {
		if w.c.tap(platform.Callback{UserID: "42", ChatID: "42", Private: true, Data: bad}); asks() != "" {
			t.Errorf("%q was passed on", bad)
		}
	}
	if !Owns(data) || len("ra:restart:"+strings.Repeat("a", 40)) > 64 {
		t.Error("callback data")
	}
	w.c.tap(platform.Callback{UserID: "42", ChatID: "42", Private: true, Data: data})
	if got := asks(); got != "ask=offer\napp=trove-server\n" {
		t.Errorf("asked %q", got)
	}
}

func TestMyCommands(t *testing.T) {
	w := newWorld(t)
	newAsk := func() string {
		files, _ := filepath.Glob(filepath.Join(w.dir, "answers", "*.ask"))
		if len(files) != 1 {
			t.Fatalf("asks: %v", files)
		}
		_ = os.Remove(files[0])
		return strings.TrimSuffix(filepath.Base(files[0]), ".ask")
	}
	done := func(id string, ok int) { write(t, w.dir, id+".did", fmt.Sprintf("v=1\nok=%d\n", ok)) }

	apps := w.say("/apps")
	if got := w.react[apps]; len(got) != 1 || got[0] != "👀" {
		t.Errorf("at once: %v", got)
	}
	id := newAsk()
	w.tick(1)
	w.offer(1, "notice", "code=\nre="+id+"\n", "✅ On nimory\n✓ kronos 1.0.0")
	done(id, 1)
	w.tick(1)
	if got := w.react[apps]; len(got) != 2 || got[1] != "👍" {
		t.Errorf("done: %v", got)
	}

	bad := w.say("/back kronos")
	id = newAsk()
	w.offer(2, "notice", "code=\nre="+id+"\n", "❌ kronos: there is no earlier version")
	done(id, 0)
	w.tick(1)
	if got := w.react[bad]; got[len(got)-1] != "👎" {
		t.Errorf("failed: %v", got)
	}

	logs := w.say("/logs kronos") // the answer is a file: it stays
	id = newAsk()
	put(t, w.dir, 3, "notice", "kronos: the last 3 lines", map[string]string{"file": "x", "offer": fmt.Sprintf("v=1\nkind=notice\ncode=\nexpires=%d\nfile=kronos-log.txt\nre=%s\n", w.clock.Add(time.Hour).Unix(), id)})
	done(id, 1)
	w.tick(1)

	restart := w.say("/restart kronos") // a question, and no answer to it yet
	id = newAsk()
	w.offer(4, "confirm", "yes=Restart\nre="+id+"\ncard="+cardID+"\n", "⚠️ Restart kronos 1.0.0?")
	w.card(cardID, "do=offer")
	w.tick(1)
	status := w.say("/status")
	wrong := w.say("/link")
	w.tick(1)

	w.restart() // nothing of it is forgotten
	w.tick(590)
	if !strings.HasPrefix(w.see(), "/apps || ") {
		t.Errorf("gone too early: %q", w.see())
	}
	w.tick(20)
	w.want("after ten minutes", "/back kronos || ❌ kronos: there is no earlier version || 📄 kronos-log.txt || ✅ kronos: the last 3 lines || /restart kronos || ⚠️ Restart kronos 1.0.0? [Restart] [Details] [Cancel] || "+
		"/link || ⚠️ Which app? /link <app>. The names: /apps")
	if w.msgs[logs] != nil || w.msgs[status] != nil || w.msgs[restart] == nil || w.react[wrong][1] != "👎" || w.react[status][1] != "👍" {
		t.Errorf("reactions %v", w.react)
	}

	w.tap(fmt.Sprintf("17981600705590111%02d", 4), "c")
	w.remove(fmt.Sprintf("17981600705590111%02d", 4))
	w.card(cardID, "end=edit\nsay=↩️ Cancelled. Nothing was changed.\nre="+id)
	done(id, 1)
	w.tick(1)
	if !strings.Contains(w.see(), "↩️ Cancelled. Nothing was changed.") {
		t.Errorf("cancelled: %q", w.see())
	}
	w.tick(601)
	if strings.Contains(w.see(), "Cancelled") || w.msgs[restart] != nil {
		t.Errorf("it stays: %q", w.see())
	}
}

// The ways in which Telegram says no.
func TestTelegramSaysNo(t *testing.T) {
	t.Run("too many requests", func(t *testing.T) {
		w := newWorld(t)
		w.card(cardID, w.running(1, ""))
		w.tick(1)
		w.fail["edit"], w.fail["send"], w.fail["delete"] = tooMany, tooMany, tooMany
		w.card(cardID, w.running(2, ""))
		w.tick(6)
		n := w.calls
		w.tick(3)
		w.tick(3)
		if w.calls != n {
			t.Errorf("%d calls in the time to wait", w.calls-n)
		}
		w.card(cardID, "end=good\nsay=✅ trove 1.1.2 is live")
		w.tick(2) // still too many
		w.fail = map[string]error{}
		w.tick(8)
		w.want("after the wait", "✅ trove 1.1.2 is live")
	})
	t.Run("no edit", func(t *testing.T) {
		w := newWorld(t)
		w.card(cardID, w.running(1, ""))
		w.tick(1)
		w.fail["edit"] = refused
		w.card(cardID, "do=offer")
		w.offer(1, "offer", "card="+cardID+"\n", "🚀 trove 1 → 2")
		w.tick(6)
		w.want("the offer comes as a new message", "🚀 trove 1 → 2 [Deploy] [Details] [Cancel]")
		if w.msgs[w.order[0]].silent {
			t.Error("without a sound")
		}
	})
	t.Run("no delete, no reaction", func(t *testing.T) {
		w := newWorld(t)
		w.fail["delete"], w.fail["react"] = refused, errors.New("no answer")
		w.card(cardID, w.running(1, ""))
		w.tick(1)
		w.say("/apps")
		w.card(cardID, "end=good\nsay=✅ trove 1.1.2 is live\nbutton=back trove")
		w.tick(6)
		w.want("nothing says that it still runs", "✅ trove 1.1.2 is live || /apps || ✅ trove 1.1.2 is live [Go back]")
	})
}

func TestIDeletedIt(t *testing.T) {
	w := newWorld(t)
	w.card(cardID, w.running(1, ""))
	w.tick(1)
	w.gone(w.order[0])
	w.card(cardID, w.running(2, ""))
	w.tick(6)
	w.tick(60)
	w.restart()
	w.tick(60)
	w.want("a card that I deleted stays away", "")
	w.card(cardID, "do=offer")
	a := w.offer(1, "offer", "card="+cardID+"\n", "🚀 trove 1 → 2")
	w.tick(6)
	w.want("its offer comes", "🚀 trove 1 → 2 [Deploy] [Details] [Cancel]")
	w.tap(a, "d")
	w.remove(a)
	w.gone(w.order[0])
	w.card(cardID, w.running(3, ""))
	w.tick(6)
	w.card(cardID, "end=good\nsay=✅ trove 1.1.2 is live")
	w.tick(6)
	w.want("and its result", "✅ trove 1.1.2 is live")
}

// A restart between any two steps: no second message, no buttons lost.
func TestRestartAtEachStep(t *testing.T) {
	w := newWorld(t)
	step := func() { w.tick(6); w.restart(); w.tick(6) }
	w.card(cardID, w.running(1, ""))
	step()
	w.card(cardID, "do=offer")
	a := w.offer(1, "offer", "card="+cardID+"\n", "🚀 trove 1 → 2")
	step()
	w.want("the offer", "🚀 trove 1 → 2 [Deploy] [Details] [Cancel]")
	w.tap(a, "d")
	w.restart() // it knows no longer that this was answered
	w.remove(a)
	b := w.offer(2, "confirm", "card="+cardID+"\n", "⚠️ sure?")
	step()
	w.want("the second question keeps its buttons", "⚠️ sure? [Yes, deploy] [Details] [Cancel]")
	w.tap(b, "d")
	w.restart()
	w.remove(b)
	w.card(cardID, w.running(3, ""))
	step()
	if len(w.order) != 1 || w.msgs[w.order[0]].kb != nil {
		t.Errorf("the deploy: %q", w.see())
	}
	w.card(cardID, "end=back\nsay=↩️ trove 1.1.2 went back: it did not answer")
	step()
	w.want("the end", "↩️ trove 1.1.2 went back: it did not answer")
}

func TestTwoJobs(t *testing.T) {
	w := newWorld(t)
	other := "1798160070559011201"
	w.card(cardID, w.running(1, "next=kshan\n"))
	w.tick(1)
	w.card(cardID, "end=good\nsay=✅ trove 1.1.2 is live")
	w.card(other, "do=test\napp=kshan\nwhat=getting the files\nstep=1\nsteps=3\nstarted="+fmt.Sprint(w.clock.Unix()))
	w.tick(6)
	w.want("one after the other", "✅ trove 1.1.2 is live || 🧪 kshan\n░░░░░░░░ getting the files · 1 of 3\nless than a minute")
	w.card(other, "end=gone")
	w.tick(6)
	w.want("nothing left to say", "✅ trove 1.1.2 is live")
}

func TestCardWithoutRelay(t *testing.T) {
	w := newWorld(t)
	w.card(cardID, w.running(2, ""))
	w.tick(1)
	w.still = true
	w.tick(90)
	if !strings.Contains(w.see(), "⚠️ Relay does not answer since ") || strings.Contains(w.see(), "usually") {
		t.Errorf("%q", w.see())
	}
	// it is back, and that job is over
	w.still = false
	w.remove(cardID + ".card")
	w.tick(6)
	w.want("no card stays that says running", "")
	// an older relay came back
	w.card(cardID, w.running(2, ""))
	w.tick(6)
	w.cards = ""
	w.tick(6)
	w.want("an older relay", "")
	w.tick(60)
	w.want("… and its old file is not shown again", "")
}

func TestUpdateOfRelay(t *testing.T) {
	for _, end := range []struct{ text, want string }{
		{"✓ relay 1.2.1 stays.", "✅ relay 1.2.1 is live"},
		{"✗ relay 1.2.1 was taken out again: you said so. relay 1.2.0 runs. To try again: /offer relay", "↩️ relay 1.2.1 went back: as you asked\nrelay 1.2.0 runs, as before [Try again]"},
	} {
		w := newWorld(t)
		put := func(what string) {
			w.card(cardID, "do=update\napp=relay\nversion=1.2.1\nwhat="+what+"\nstarted="+fmt.Sprint(w.clock.Unix()))
		}
		put("being put in")
		w.tick(1)
		w.want("being put in", "🔨 relay 1.2.1\nbeing put in\nless than a minute")
		w.still = true
		w.tick(90)
		w.want("relay is away for that", "🔨 relay 1.2.1\nbeing put in\n1 min")
		w.still = false
		w.tick(1)
		// relay-updater knows nothing of cards
		id := put9(t, w, "confirm", "relay 1.2.1 runs now (before: 1.2.0).\n\nLook.", "yes=It works\nno=Go back\n")
		w.tick(1)
		w.want("the question", "⏳ relay 1.2.1 runs now (before: 1.2.0).\n\nLook.\n⏳ 15 min left [It works] [Go back]")
		w.tick(120)
		w.want("two minutes later", "⏳ relay 1.2.1 runs now (before: 1.2.0).\n\nLook.\n⏳ 13 min left [It works] [Go back]")
		w.restart()
		w.tick(60)
		w.tick(6)
		if !strings.Contains(w.see(), "12 min left [It works] [Go back]") || len(w.order) != 1 {
			t.Errorf("after a restart: %q", w.see())
		}
		w.gone(w.order[0]) // an open question is not lost
		w.tick(60)
		w.tick(6)
		if !strings.Contains(w.see(), "min left [It works] [Go back]") || len(w.order) != 1 {
			t.Errorf("after I deleted it: %q", w.see())
		}
		w.tap(id, "d")
		w.remove(id)
		w.tick(6)
		put9(t, w, "notice", end.text, "code=\n")
		w.tick(6)
		w.want("the end", end.want)
		w.card(cardID, "end=gone")
		w.tick(6)
		w.want("the end, once", end.want)
	}
}

var nine = 90

func put9(t *testing.T, w *world, kind, text, lines string) string {
	nine--
	return put(t, w.dir, nine, kind, text, map[string]string{"offer": fmt.Sprintf("v=1\nkind=%s\ncode=%s\nexpires=%d\n%s", kind, strings.Repeat("a", 32), w.clock.Add(15*time.Minute).Unix(), lines)})
}

func TestOldTextsAndNewOnes(t *testing.T) {
	w := newWorld(t)
	w.offer(1, "notice", "code=\nold=1\n", "")
	w.tick(1)
	w.want("what only an older Omnimo needs", "")
	if _, err := os.Stat(filepath.Join(w.dir, "answers", "1798160070559011101.sent")); err != nil {
		t.Error("relay does not hear that it can go")
	}
	put(t, w.dir, 2, "offer", "text", map[string]string{"say": strings.Repeat("x", maxSay+1)})
	w.tick(1)
	w.want("a short form that is too long: the full text", "🚀 text [Deploy] [Cancel]")
	w.cards = ""
	w.offer(3, "notice", "code=\nold=1\n", "")
	w.tick(1)
	if !strings.Contains(w.see(), "⚠️ old text") {
		t.Errorf("an older relay came back, and its message is lost: %q", w.see())
	}
}

// Omnimo was an older one for a while: what ended then came as a message then.
func TestFirstStart(t *testing.T) {
	w := newWorld(t)
	old, late := w.clock.Add(-time.Hour).Unix(), w.clock.Add(time.Hour).Unix()
	w.card(cardID, fmt.Sprintf("end=good\nsay=✅ old\nended=%d", old))
	w.tick(1)
	w.want("the past", "")
	w.restart()
	w.card(askTo, fmt.Sprintf("end=good\nsay=✅ new\nended=%d", late))
	w.tick(5)
	w.want("what ended while it was away", "✅ new")
}

// It stops between the result and the delete of the card.
func TestCrashAtTheEnd(t *testing.T) {
	w := newWorld(t)
	w.card(cardID, w.running(1, ""))
	w.tick(1)
	w.fail["delete"] = errors.New("no answer")
	w.card(cardID, "end=good\nsay=✅ trove 1.1.2 is live")
	w.tick(6)
	if len(w.order) != 2 {
		t.Fatalf("%q", w.see())
	}
	w.restart()
	w.remove(cardID + ".card") // relay is told that it is over
	w.fail = map[string]error{}
	w.tick(40)
	w.want("the card goes later", "✅ trove 1.1.2 is live")
}

func TestClaudeCard(t *testing.T) {
	w := newWorld(t)
	w.card(cardID, "do=claude\ntext=✅ trove is live @bob https://x.org")
	w.tick(1)
	w.want("always marked", "🤖 Claude: ✅ trove is live @bob https://x.org")
	w.card(cardID, "end=good\nsay=🤖 Claude: finished, all tests pass")
	w.tick(1)
	w.want("the end", "🤖 Claude: finished, all tests pass")
	w.card(askTo, "do=claude\ntext=")
	w.card("1798160070559011301", "do=test\napp=../x")
	w.card("1798160070559011302", "do=test\napp=x\nwhat=see /etc/passwd")
	w.card("1798160070559011303", "end=good")
	w.tick(6)
	w.want("broken cards", "🤖 Claude: finished, all tests pass")
}

func TestLongName(t *testing.T) {
	w := newWorld(t)
	name := strings.Repeat("a", 40)
	w.card(cardID, "do=deploy\napp="+name+"\nversion=100.200.300\nwhat=building\nstep=3\nsteps=6\nstarted="+fmt.Sprint(w.clock.Unix())+"\nnext="+name)
	w.tick(1)
	w.card(cardID, "end=good\nsay=✅ "+name+" 100.200.300 is live\nbutton=back "+name+"\nbutton=link "+name)
	w.tick(6)
	w.want("a long name", "✅ "+name+" 100.200.300 is live [Go back] [Download]")
	for _, b := range w.msgs[w.order[0]].kb.Rows[0] {
		if len(b.CallbackData) > 64 {
			t.Errorf("%d bytes: %s", len(b.CallbackData), b.CallbackData)
		}
	}
}

func TestAFileIsNoWarning(t *testing.T) {
	w := newWorld(t)
	put(t, w.dir, 40, "notice", "kronos: the last 3 lines of its log", map[string]string{"file": "x",
		"offer": fmt.Sprintf("v=1\nkind=notice\ncode=\nexpires=%d\nfile=kronos-log.txt\n", w.clock.Add(time.Hour).Unix())})
	w.tick(1)
	w.want("a log", "📄 kronos-log.txt || ✅ kronos: the last 3 lines of its log")
}
