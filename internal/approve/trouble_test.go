package approve

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const red = "❌ kronos 1.3.0: the test found an error: TestFoo"

// bad shows a failure that names what went wrong, and takes its card away.
func (w *world) bad(id, end, say, about string) {
	w.t.Helper()
	w.card(id, "end="+end+"\nsay="+say+"\nbutton=logs kronos\nabout="+about)
	w.tick(1)
	w.remove(id + ".card")
	w.tick(1)
}

func TestAFailureGoesWhenItIsFixed(t *testing.T) {
	w := newWorld(t)
	open := func(names ...string) {
		write(t, w.dir, ".trouble", "v=1\nopen="+strings.Join(names, "\nopen=")+"\n")
	}
	open("test:kronos", "test:trove", "test:trove-server", "live:bezel")
	w.bad(cardID, "bad", red, "test:kronos")
	w.bad("1798160070559011201", "bad", "❌ trove 1.2.0: both", "test:trove\nabout=test:trove-server")
	w.bad("1798160070559011202", "back", "↩️ bezel 1.0.7 went back", "live:bezel")
	w.bad("1798160070559011203", "bad", "❌ something else", "evil:kronos\nabout=test:../x")
	all := red + " [Logs] || ❌ trove 1.2.0: both [Logs] || ↩️ bezel 1.0.7 went back [Logs] || ❌ something else [Logs]"
	w.want("all is still wrong", all)
	w.restart()
	w.tick(1)
	w.want("… after a restart", all)

	open("test:trove-server", "live:bezel", "live:kronos")
	w.tick(1)
	w.want("a test passed; of two things one is left", "❌ trove 1.2.0: both [Logs] || ↩️ bezel 1.0.7 went back [Logs] || ❌ something else [Logs]")

	w.fail["delete"] = tooMany
	open("live:bezel")
	w.tick(1)
	w.tick(1)
	w.want("Telegram is busy: not forgotten", "❌ trove 1.2.0: both [Logs] || ↩️ bezel 1.0.7 went back [Logs] || ❌ something else [Logs]")
	delete(w.fail, "delete")
	w.restart()
	w.tick(60)
	w.want("… and gone later", "↩️ bezel 1.0.7 went back [Logs] || ❌ something else [Logs]")

	w.fail["delete"] = refused // older than 48 hours
	open("test:kronos")
	w.tick(1)
	w.want("too old to delete", "✅ Fixed: bezel || ❌ something else [Logs]")
	if _, err := os.Stat(filepath.Join(w.dir, "answers", troubleFile)); !os.IsNotExist(err) {
		t.Error("the note stays, with nothing in it")
	}
}

func TestFailuresWithAnOlderRelay(t *testing.T) {
	w := newWorld(t)
	w.bad(cardID, "bad", red, "test:kronos") // no list at all
	w.tick(5)
	w.want("without the list nothing is known", red+" [Logs]")
	write(t, w.dir, ".trouble", "garbage")
	w.tick(1)
	w.want("a broken list", red+" [Logs]")
	write(t, w.dir, ".trouble", "v=1\n")
	w.tick(1)
	w.want("an empty one: all is well", "")
	w.bad(cardID, "bad", red, "\n")
	w.want("an end that names nothing stays", red+" [Logs]")
}

// A message that you deleted yourself, and a note that somebody broke.
func TestFailureThatIsNotThere(t *testing.T) {
	w := newWorld(t)
	write(t, w.dir, ".trouble", "v=1\nopen=test:kronos\n")
	w.bad(cardID, "bad", red, "test:kronos")
	w.gone(w.order[0])
	w.fail["delete"] = refused
	write(t, w.dir, ".trouble", "v=1\n")
	w.tick(1)
	n := w.calls
	w.tick(1)
	if w.calls != n {
		t.Error("it is tried again and again")
	}
	delete(w.fail, "delete")
	note := filepath.Join(w.dir, "answers", troubleFile)
	if err := os.WriteFile(note, []byte("v=1\nbad=\nbad=x test:kronos\nbad=12\nbad=12 ../x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := w.c.failures(); got != nil {
		t.Errorf("%v", got)
	}
	w.fail["delete"] = errors.New("must not be asked")
	n = w.calls
	w.tick(1)
	if w.calls != n {
		t.Error("a broken note deletes something")
	}
}
