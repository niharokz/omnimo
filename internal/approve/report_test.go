package approve

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

const pid = "1798160070559011157"

// t0 is 25 Dec 2026 09:30 on relay's host (+0530).
var t0 = time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "offers", name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func prog(step int, more string) string {
	return fmt.Sprintf("v=1\napp=kronos\nversion=1.2.9\ndoing=deploy\nsteps=backup|new files|build|config test|start|health check\nstep=%d\nstarted=%d\nwait=\nresult=\nended=\n%s",
		step, t0.Unix(), more)
}

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

func (f *fakeChat) last() string {
	if len(f.log) == 0 {
		return ""
	}
	return f.log[len(f.log)-1]
}

func TestProgressMessage(t *testing.T) {
	chat, start, dir := setup(t)
	c := start()
	file := pid + ".progress"
	waiting := func(w string) string {
		return "v=1\napp=kronos\nversion=1.2.9\ndoing=deploy\nsteps=\nstep=0\nstarted=\nwait=" + w + "\nresult=\nended=\n"
	}
	write(t, dir, file, waiting("until-04:05"))
	c.progressPass(at(-100))
	c.progressPass(at(-50)) // a wait has no time that runs: no edit
	if len(chat.log) != 1 || chat.last() != "text ⏳ kronos 1.2.9 · waiting until 04:05" || !chat.silent[0] {
		t.Fatalf("waiting: %q, silent %v", chat.log, chat.silent)
	}
	write(t, dir, file, waiting("test"))
	c.progressPass(at(-40))
	if chat.last() != "edit 5 ⏳ kronos 1.2.9 · waiting for a test" {
		t.Errorf("waiting for a test: %q", chat.last())
	}

	write(t, dir, file, prog(3, ""))
	c.progressPass(at(100))
	want := "edit 5 🔨 kronos 1.2.9 · deploying · 1m 40s\n✓ backup\n✓ new files\n▸ build\n· config test\n· start\n· health check"
	if chat.last() != want {
		t.Errorf("deploying: %q", chat.last())
	}
	t.Log("\n" + strings.TrimPrefix(chat.last(), "edit 5 "))
	n := len(chat.log)
	c.progressPass(at(110))
	if len(chat.log) != n {
		t.Error("edited after 10 s only for the time")
	}
	c.progressPass(at(115))
	if len(chat.log) != n+1 || !strings.Contains(chat.last(), "1m 55s") {
		t.Errorf("no new time after 15 s: %q", chat.last())
	}

	// Omnimo starts again: the same message.
	c = start()
	write(t, dir, file, prog(5, ""))
	c.progressPass(at(130))
	if !strings.HasPrefix(chat.last(), "edit 5 ") || !strings.Contains(chat.last(), "▸ start") {
		t.Errorf("after a restart: %q", chat.last())
	}
	write(t, dir, file, prog(6, fmt.Sprintf("result=live\nended=%d\n", at(192).Unix())))
	c.progressPass(at(200))
	if !strings.HasPrefix(chat.last(), "edit 5 ✅ kronos 1.2.9 · live · 3m 12s\n✓ backup") || strings.Count(chat.last(), "✓") != 6 {
		t.Errorf("live: %q", chat.last())
	}
	t.Log("\n" + strings.TrimPrefix(chat.last(), "edit 5 "))
	n = len(chat.log)
	c.progressPass(at(5000))
	if len(chat.log) != n {
		t.Error("edited after the end")
	}
	// relay removes it: so does Omnimo with its note
	if err := os.Remove(filepath.Join(dir, "offers", file)); err != nil {
		t.Fatal(err)
	}
	c.progressPass(at(5001))
	if _, err := os.Stat(filepath.Join(dir, "answers", file)); !os.IsNotExist(err) {
		t.Error("the note of the message stays")
	}
}

func TestProgressGoesBack(t *testing.T) {
	chat, start, dir := setup(t)
	c := start()
	write(t, dir, pid+".progress", prog(3, "doing=undo\n"))
	c.progressPass(at(65))
	if want := "text ↩️ kronos 1.2.9 · going back · 1m 05s\n✓ backup\n✓ new files\n✗ build\n· config test\n· start\n· health check"; chat.last() != want {
		t.Errorf("going back: %q", chat.last())
	}
	write(t, dir, pid+".progress", prog(3, fmt.Sprintf("doing=undo\nresult=back\nended=%d\n", at(70).Unix())))
	c.progressPass(at(71))
	if want := "edit 5 ↩️ kronos 1.2.9 · went back · 1m 10s\n✓ backup\n✓ new files\n✗ build\n"; !strings.HasPrefix(chat.last(), want) {
		t.Errorf("went back: %q", chat.last())
	}
}

// Steps that change every second, for two deploys at once: 3 s between edits.
func TestNoMoreThanOneEditInThreeSeconds(t *testing.T) {
	chat, start, dir := setup(t)
	c := start()
	other := "1798160070559011158"
	var times []int
	for s := range 60 {
		write(t, dir, pid+".progress", prog(s%6+1, ""))
		write(t, dir, other+".progress", prog(s%5+1, ""))
		n := len(chat.log)
		c.progressPass(at(s))
		if len(chat.log) > n+1 {
			t.Fatalf("second %d: %d calls", s, len(chat.log)-n)
		}
		if len(chat.log) > n {
			times = append(times, s)
		}
	}
	for i := 1; i < len(times); i++ {
		if times[i]-times[i-1] < 3 {
			t.Errorf("calls at %d and %d s", times[i-1], times[i])
		}
	}
	if len(times) < 15 {
		t.Errorf("only %d calls in a minute", len(times))
	}
}

func TestProgressWhenTelegramIsNotReachable(t *testing.T) {
	chat, start, dir := setup(t)
	c := start()
	write(t, dir, pid+".progress", prog(1, ""))
	chat.down["text"], chat.down["edit"] = true, true
	c.progressPass(at(0))
	put(t, dir, 1, "offer", "an offer", nil)
	chat.down["text"] = false
	c.pass() // offers go their own way
	if chat.last() != "text 🚀 an offer" {
		t.Errorf("the offer waited for the progress: %q", chat.log)
	}
	c.progressPass(at(10)) // it waits 30 s
	if len(chat.log) != 1 {
		t.Errorf("no pause after a failure: %q", chat.log)
	}
	c.progressPass(at(31))
	if !strings.HasPrefix(chat.last(), "text 🔨 kronos") {
		t.Errorf("not sent later: %q", chat.log)
	}
	write(t, dir, pid+".progress", prog(6, fmt.Sprintf("result=live\nended=%d\n", at(40).Unix())))
	c.progressPass(at(41)) // the edit fails
	chat.down["edit"] = false
	c.progressPass(at(300))
	if !strings.Contains(chat.last(), "· live · 40s") {
		t.Errorf("the end was lost: %q", chat.last())
	}

	// over before it could be shown at all: only the result, which is a message of its own
	n := len(chat.log)
	start().progressPass(at(310)) // the known message is edited once more at most
	write(t, dir, "1798160070559011159.progress", prog(6, "result=live\nended=9\n"))
	start().progressPass(at(320))
	for _, l := range chat.log[n:] {
		if strings.HasPrefix(l, "text") {
			t.Errorf("a finished deploy was shown as new: %q", l)
		}
	}
}

func TestProgressOfASilentRelay(t *testing.T) {
	chat, start, dir := setup(t)
	write(t, dir, pid+".progress", prog(3, ""))
	write(t, dir, ".status", fmt.Sprintf("v=1\ntime=%d\nzone=+0530\nnow=deploy kronos 1.2.9 %d build\n", at(0).Unix(), at(0).Unix()))
	c := start()
	c.progressPass(at(30))
	c.progressPass(at(90))
	if chat.last() != "edit 5 ⚠️ kronos 1.2.9 · relay does not answer since 09:30" {
		t.Errorf("%q", chat.last())
	}
}

func TestBrokenProgressIsNotShown(t *testing.T) {
	chat, start, dir := setup(t)
	for i, text := range []string{"", "v=2\n", prog(1, "app=../../etc\n"), prog(1, "version=1 2\n"), prog(1, "steps=http://x.y|z\n"), strings.Repeat("x", maxReport+1)} {
		write(t, dir, fmt.Sprintf("17981600705590111%02d.progress", i), text)
	}
	write(t, dir, "x.progress", prog(1, ""))
	c := start()
	c.progressPass(at(0))
	if len(chat.log) != 0 {
		t.Errorf("shown: %q", chat.log)
	}
	write(t, dir, pid+".progress", prog(99, "step=-5\nnew-thing=1\n")) // unknown lines, a step that is none
	c.progressPass(at(1))
	if !strings.Contains(chat.last(), "· backup") {
		t.Errorf("%q", chat.log)
	}
}

func TestStatusText(t *testing.T) {
	_, start, dir := setup(t)
	c := start()
	sec := func(s int) int64 { return at(s).Unix() }
	head := fmt.Sprintf("v=1\ntime=%d\nzone=+0530\n", sec(0))
	last := fmt.Sprintf("last=omnimo 1.1.0 live %d\n", sec(-59*60))
	tested := fmt.Sprintf("test=kronos 7a27eb0 success %d\n", sec(-41*60))
	for _, tc := range []struct{ name, file, want string }{
		{"deploy", head + fmt.Sprintf("now=deploy kronos 1.2.9 %d build\n", sec(-100)) + last,
			"🔨 Now: deploying kronos 1.2.9 (build, 1m 40s)\nWaiting: nothing\nLast: omnimo 1.1.0, live, today 08:31"},
		{"test", head + fmt.Sprintf("now=test omnimo 1cf8dc4 %d\n", sec(-52)) + last + tested,
			"🧪 Now: testing omnimo 1cf8dc4 (52s)\nWaiting: nothing\nLast: omnimo 1.1.0, live, today 08:31\nLast test: kronos 7a27eb0, passed, today 08:49"},
		{"build", head + fmt.Sprintf("now=build kshan 0.0.9 %d\n", sec(-130)), "🔨 Now: building kshan 0.0.9 (2m 10s)\nWaiting: nothing"},
		{"image", head + fmt.Sprintf("now=image kshan - %d\n", sec(-130)), "🔨 Now: building the image of kshan (2m 10s)\nWaiting: nothing"},
		{"nothing", head + "last=kronos 1.2.9 back " + fmt.Sprint(sec(-86400)) + "\n", "✅ Now: nothing is running\nWaiting: nothing\nLast: kronos 1.2.9, went back, yesterday 09:30"},
		{"waiting", head + "wait=until-04:05 kronos 1.2.9\nwait=offer natlas 2.0.0\nwait=tap rahi 3.0\n",
			"✅ Now: nothing is running\nWaiting: kronos 1.2.9 (waiting until 04:05), natlas 2.0.0 (your answer), rahi 3.0 (your tap, after what runs now)"},
		{"unknown and broken lines", head + "new=thing\nnow=dance kronos 1.0 5\nnow=deploy ../x 1.0 5 build\nwait=zzz kronos 1.0\nlast=kronos\ntest=x\n",
			"✅ Now: nothing is running\nWaiting: kronos 1.0 (waiting)"},
		{"old", fmt.Sprintf("v=1\ntime=%d\nzone=+0530\nnow=deploy kronos 1.2.9 %d build\nwait=offer a 1\n", sec(-18*60), sec(-19*60)) + last,
			"⚠️ Relay does not answer since 09:12\nLast known: omnimo 1.1.0, live, today 08:31"},
	} {
		write(t, dir, ".status", tc.file)
		s, err := c.readStatus()
		if err != nil {
			t.Fatal(tc.name, err)
		}
		if got := s.text(t0); got != tc.want {
			t.Errorf("%s:\n%s\nwanted:\n%s", tc.name, got, tc.want)
		} else {
			t.Logf("%s:\n%s", tc.name, got)
		}
	}
	// at 60 s it still counts, after that not
	write(t, dir, ".status", head)
	if s, _ := c.readStatus(); s.isStale(at(60)) || !s.isStale(at(61)) {
		t.Error("the limit is not 60 s")
	}
}

func TestStatusIsOnlyForTheOwner(t *testing.T) {
	chat, start, dir := setup(t)
	write(t, dir, ".status", fmt.Sprintf("v=1\ntime=%d\n", time.Now().Unix()))
	c := start()
	for _, u := range []platform.Update{{UserID: "43", ChatID: "43", Private: true}, {UserID: "42", ChatID: "-7"}, {UserID: "42", ChatID: "42"}, {UserID: "43", ChatID: "42", Private: true}} {
		if c.Status(u) {
			t.Errorf("answered %+v", u)
		}
	}
	if len(chat.log) != 0 {
		t.Errorf("sent %q", chat.log)
	}
	if !c.Status(platform.Update{UserID: "42", ChatID: "42", Private: true}) || !strings.Contains(strings.Join(chat.log, "|"), "text ✅ Now: nothing is running") {
		t.Errorf("the owner got %q", chat.log)
	}
	// a relay from before: no .status
	if err := os.Remove(filepath.Join(dir, "offers", ".status")); err != nil {
		t.Fatal(err)
	}
	if !c.Status(platform.Update{UserID: "42", ChatID: "42", Private: true}) || !strings.Contains(strings.Join(chat.log, "|"), "Relay does not say what it does") {
		t.Errorf("without a status: %q", chat.log)
	}
	var none *Courier
	if none.Status(platform.Update{UserID: "42", ChatID: "42", Private: true}) {
		t.Error("no courier answered")
	}
}

func TestSilentAndDetailsInAnOffer(t *testing.T) {
	chat, start, dir := setup(t)
	line := func(kind, more string) map[string]string {
		return map[string]string{"offer": fmt.Sprintf("v=1\nkind=%s\ncode=\nexpires=%d\n%s", kind, time.Now().Add(time.Hour).Unix(), more)}
	}
	put(t, dir, 1, "notice", "approved", line("notice", "silent=1\n"))
	put(t, dir, 2, "notice", "result", line("notice", "unknown=1\n"))
	put(t, dir, 3, "offer", "offer", nil)
	start().pass()
	if got := fmt.Sprint(chat.silent); got != "[true false false]" {
		t.Errorf("silent: %s", got)
	}
}
