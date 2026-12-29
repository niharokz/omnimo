package approve

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// end shows the end of a job and lets relay take its file away.
func (w *world) end(n int, end, say, slot string) {
	w.t.Helper()
	id := fmt.Sprintf("17981600705590114%02d", n)
	w.card(id, "end="+end+"\nsay="+say+"\nslot="+slot)
	w.tick(1)
	w.remove(id + ".card")
	w.tick(1)
}

// The newest word about an app is the only one.
func TestANewResultReplacesTheOldOne(t *testing.T) {
	w := newWorld(t)
	w.end(1, "good", "✅ kronos 1.0.0 is live", "live:kronos")
	w.end(2, "good", "✅ bezel 1.0.0 is live", "live:bezel")
	w.end(3, "bad", "❌ kronos 1.0.1 failed", "test:kronos")
	w.want("a test does not hide what is live", "✅ kronos 1.0.0 is live || ✅ bezel 1.0.0 is live || ❌ kronos 1.0.1 failed")
	w.restart()
	w.end(4, "bad", "❌ kronos 1.0.1 failed again", "test:kronos")
	w.want("a second failure, after a restart", "✅ kronos 1.0.0 is live || ✅ bezel 1.0.0 is live || ❌ kronos 1.0.1 failed again")
	w.end(5, "good", "✅ kronos 1.0.1 is live", "live:kronos")
	w.want("live", "✅ bezel 1.0.0 is live || ✅ kronos 1.0.1 is live")
	w.end(6, "good", "✅ old relay", "")
	w.end(7, "good", "✅ nonsense", "live:../x")
	w.want("without a name nothing goes", "✅ bezel 1.0.0 is live || ✅ kronos 1.0.1 is live || ✅ old relay || ✅ nonsense")

	w.fail["delete"] = refused // older than 48 hours
	w.end(8, "good", "✅ bezel 1.0.1 is live", "live:bezel")
	w.fail["delete"] = nil
	w.end(9, "good", "✅ bezel 1.0.2 is live", "live:bezel")
	if s := w.see(); !strings.HasPrefix(s, "✅ bezel 1.0.0 is live || ") || strings.Contains(s, "bezel 1.0.1") {
		t.Errorf("too old to delete: %q", s)
	}
}

func TestReplaces(t *testing.T) {
	for _, x := range []struct {
		new, old string
		want     bool
	}{
		{"live:a", "live:a", true}, {"live:a", "test:a", true}, {"live:a", "offer:a", true}, {"live:a", "act:a", false},
		{"test:a", "live:a", false}, {"test:a", "offer:a", true}, {"offer:a", "test:a", false}, {"live:a", "live:b", false},
	} {
		if got := replaces(x.new, x.old); got != x.want {
			t.Errorf("%s after %s: %v", x.new, x.old, got)
		}
	}
}

// changes.txt comes only with Details, and goes with its offer at the end.
func TestTheFileGoesWithTheJob(t *testing.T) {
	for _, end := range []string{"good\nsay=✅ trove 2 is live", "edit\nsay=⏳ trove 2: cancelled", "gone"} {
		w := newWorld(t)
		w.card(cardID, "do=offer")
		a := put(t, w.dir, 1, "offer", "🚀 trove 1 → 2", map[string]string{"changes.txt": "+ x", "details.txt": strings.Repeat("long ", 1000),
			"offer": fmt.Sprintf("v=1\nkind=offer\ncode=%s\nexpires=%d\ncard=%s\n", strings.Repeat("a", 32), w.clock.Add(time.Hour).Unix(), cardID)})
		w.tick(1)
		w.want("the offer", "🚀 trove 1 → 2 [Deploy] [Details] [Cancel]")
		w.tap(a, "i")
		if s := w.see(); !strings.Contains(s, "📄 details.txt") || !strings.Contains(s, "📄 changes.txt") {
			t.Errorf("Details shows not all: %q", s)
		}
		w.restart()
		w.tick(1)
		w.remove(a)
		w.card(cardID, "end="+end)
		w.tick(6)
		if s := w.see(); strings.Contains(s, "📄") {
			t.Errorf("%s: a file stays: %q", end, s)
		}
	}
}

// The question after an update makes a sound, and once more before it is too late.
func TestTheTrialAsksTwice(t *testing.T) {
	w := newWorld(t)
	w.card(cardID, "do=update\napp=relay\nversion=1.2.1\nwhat=being put in\nstarted="+fmt.Sprint(w.clock.Unix()))
	w.tick(1)
	id := put9(t, w, "confirm", "relay 1.2.1 runs now (before: 1.2.0).", "yes=It works\nno=Go back\n")
	w.tick(1)
	first := w.order[0]
	if len(w.order) != 1 || w.msgs[first].silent {
		t.Fatalf("no sound: %q", w.see())
	}
	w.tick(9 * 60)
	if w.order[0] != first {
		t.Error("it came again too early")
	}
	w.tick(90)
	second := w.order[0]
	if len(w.order) != 1 || second == first || w.msgs[second].silent || !strings.Contains(w.see(), "5 min left [It works] [Go back]") {
		t.Fatalf("the last call: %q", w.see())
	}
	w.tick(60)
	if w.order[0] != second || !strings.Contains(w.see(), "4 min left") {
		t.Errorf("a minute later: %q", w.see())
	}
	w.tap(id, "d")
	w.remove(id)
	w.tick(6)
	put9(t, w, "notice", "✓ relay 1.2.1 stays.", "code=\n")
	w.tick(6)
	w.want("the end", "✅ relay 1.2.1 is live")
}

// Of an update that went back only the last word stays.
func TestUpdatesReplaceEachOther(t *testing.T) {
	w := newWorld(t)
	put9(t, w, "notice", "✗ relay 1.2.1 was taken out again: there was no tap in time. relay 1.2.0 runs. To try again: /offer relay", "code=\n")
	w.tick(1)
	w.want("it went back", "↩️ relay 1.2.1 went back: nobody tapped \"It works\" in 15 minutes\nrelay 1.2.0 runs, as before [Try again]")
	if got := w.msgs[w.order[0]].kb.Rows[0][0].CallbackData; got != "ra:offer:relay" {
		t.Errorf("the button: %s", got)
	}
	put(t, w.dir, 95, "notice", "✓ relay 1.2.1 stays.", map[string]string{"offer": fmt.Sprintf("v=1\nkind=notice\ncode=\nexpires=%d\n", w.clock.Add(time.Hour).Unix())})
	w.tick(1)
	w.want("then it stays", "✅ relay 1.2.1 is live")
}

// The picture moves, but only of one job, and not after "too many requests".
func TestMovingPicture(t *testing.T) {
	w := newWorld(t)
	other := "1798160070559011201"
	build := "do=build\napp=kshan\nversion=1.0.0\nwhat=building\nstep=1\nsteps=2\nstarted=" + fmt.Sprint(w.clock.Unix())
	w.card(cardID, w.running(1, ""))
	w.card(other, build)
	w.tick(1)
	seen := map[string]bool{}
	for range 6 {
		w.tick(6)
		if text := w.msgs[w.order[0]].text; !strings.HasPrefix(text, "🧪 ") {
			t.Errorf("the older one moves too: %q", text)
		}
		pic, _, _ := strings.Cut(w.msgs[w.order[1]].text, " ")
		seen[pic] = true
	}
	if len(seen) != len(work) {
		t.Errorf("pictures: %v", seen)
	}
	w.fail["edit"] = tooMany
	w.tick(6)
	w.fail["edit"] = nil
	w.tick(10)
	pic, _, _ := strings.Cut(w.msgs[w.order[1]].text, " ")
	for range 5 {
		w.tick(6)
		if text := w.msgs[w.order[1]].text; !strings.HasPrefix(text, pic+" ") {
			t.Errorf("it still moves after Telegram asked for less: %q", text)
		}
	}
	w.tick(600)
	w.tick(6)
	if text := w.msgs[w.order[1]].text; strings.HasPrefix(text, pic+" ") {
		t.Errorf("it never moves again: %q", text)
	}
}

// A notice about a Git site: silent, once, and gone when relay takes it off its list.
func TestANoticeWithASlot(t *testing.T) {
	w := newWorld(t)
	trouble := func(names string) { write(t, w.dir, ".trouble", "v=1\n"+names) }
	trouble("open=place:kronos\n")
	w.offer(1, "notice", "code=\nsilent=1\nslot=place:kronos\n", "Kronos: Gitlab does not answer")
	w.tick(1)
	w.offer(2, "notice", "code=\nsilent=1\nslot=place:kronos\n", "Kronos: Gitlab does not take the push")
	w.tick(1)
	w.want("the newer one", "⚠️ Kronos: Gitlab does not take the push")
	w.end(1, "good", "✅ bezel 1 is live", "live:bezel")
	trouble("")
	w.tick(1)
	w.want("it is right again", "✅ bezel 1 is live")
}
