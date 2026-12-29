package approve

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

// The way through a pretend Telegram server is tested in
// internal/platform/adapters/telegram/approve_test.go.

type fakeChat struct {
	log    []string
	silent []bool
	down   map[string]bool // methods that fail
}

func (f *fakeChat) do(method, what string) error {
	if f.down[method] {
		return errors.New("not reachable")
	}
	f.log = append(f.log, method+" "+what)
	return nil
}
func (f *fakeChat) SendText(_, text string, _ *platform.Keyboard, silent bool) (platform.Message, error) {
	f.silent = append(f.silent, silent)
	return platform.Message{MessageID: "5"}, f.do("text", text)
}
func (f *fakeChat) EditText(_, id, text string, _ *platform.Keyboard) error {
	return f.do("edit", id+" "+text)
}
func (f *fakeChat) DeleteMessage(_, id string) error      { return f.do("delete", id) }
func (f *fakeChat) SetReaction(_, id, emoji string) error { return f.do("react", id+" "+emoji) }
func (f *fakeChat) SendDocument(_, name string, _ []byte) (platform.Message, error) {
	return platform.Message{MessageID: "6"}, f.do("file", name)
}
func (f *fakeChat) RemoveKeyboard(_, id string) error   { return f.do("bare", id) }
func (f *fakeChat) AnswerCallback(string, string) error { return nil }

func setup(t *testing.T) (*fakeChat, func() *Courier, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("OMNIMO_APPROVE_DIR", dir)
	t.Setenv("ALLOWED_USERS", "42")
	t.Setenv("NOTIFY_CHAT_ID", "42")
	for _, d := range []string{"offers", "answers"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load("/nonexistent/n.yml", "/nonexistent/o.yml")
	if err != nil {
		t.Fatal(err)
	}
	chat := &fakeChat{down: map[string]bool{}}
	return chat, func() *Courier { return newCourier(cfg, chat) }, dir
}

func put(t *testing.T, dir string, n int, kind, text string, files map[string]string) string {
	t.Helper()
	id := fmt.Sprintf("17981600705590111%02d", n)
	d := filepath.Join(dir, "offers", id)
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"text": text, "offer": fmt.Sprintf("v=1\nkind=%s\ncode=%s\nexpires=%d\n",
		kind, strings.Repeat("a", 32), time.Now().Add(time.Hour).Unix())}
	for k, v := range files {
		all[k] = v
	}
	for k, v := range all {
		if err := os.WriteFile(filepath.Join(d, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func TestTelegramNotReachable(t *testing.T) {
	chat, start, dir := setup(t)
	put(t, dir, 1, "notice", "one", nil)
	put(t, dir, 2, "notice", "two", map[string]string{"file": "x", "offer": fmt.Sprintf("v=1\nkind=notice\ncode=\nexpires=%d\nfile=log.txt\n", time.Now().Add(time.Hour).Unix())})
	put(t, dir, 3, "notice", "three", nil)
	c := start()
	chat.down["text"] = true
	c.pass()
	chat.down["text"] = false
	c.pass()
	if len(chat.log) != 0 {
		t.Fatalf("it did not wait before the next try: %v", chat.log)
	}
	c.waitUntil = time.Time{}
	chat.down["file"] = true // the file does not go: no text either
	c.pass()
	if got := strings.Join(chat.log, ","); got != "text ⚠️ one" {
		t.Fatalf("sent %q", got)
	}
	chat.down["file"] = false
	chat.down["text"] = true
	c.waitUntil = time.Time{}
	c.pass() // now the file goes, the text does not
	chat.down["text"] = false
	c.waitUntil = time.Time{}
	c.pass()
	c.pass()
	start().pass() // a restart
	if got := strings.Join(chat.log, ","); got != "text ⚠️ one,file log.txt,text ✅ two,text ⚠️ three" {
		t.Errorf("each once, in order; sent %q", got)
	}
}

// If answers cannot be written, buttons would be useless and "sent" could
// not be remembered: nothing is sent.
func TestAnswersNotWritable(t *testing.T) {
	chat, start, dir := setup(t)
	put(t, dir, 1, "offer", "one", nil)
	if err := os.Remove(filepath.Join(dir, "answers")); err != nil {
		t.Fatal(err)
	}
	start().pass()
	if len(chat.log) != 0 {
		t.Errorf("sent %v", chat.log)
	}
}

func TestBrokenOffersAreNotShown(t *testing.T) {
	chat, start, dir := setup(t)
	put(t, dir, 1, "offer", "", nil)
	put(t, dir, 2, "surprise", "kind", nil)
	put(t, dir, 3, "offer", "no code", map[string]string{"offer": "v=1\nkind=offer\ncode=\nexpires=99999999999\n"})
	put(t, dir, 4, "offer", "version", map[string]string{"offer": "v=2\nkind=offer\n"})
	put(t, dir, 5, "offer", strings.Repeat("x", maxText+1), nil)
	id := put(t, dir, 6, "offer", "a link", nil)
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "offers", id, "changes.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "offers", "stray"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	put(t, dir, 7, "notice", "good", nil)
	start().pass()
	if got := strings.Join(chat.log, ","); got != "text ⚠️ good" {
		t.Errorf("sent %q", got)
	}
}

// This package must stay out of the AI's reach.
func TestNoAIImport(t *testing.T) {
	for _, name := range []string{"approve.go", "card.go", "command.go", "look.go", "report.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range f.Imports {
			for _, bad := range []string{"/ai", "/brain", "/persona", "/bot"} {
				if strings.Contains(i.Path.Value, "omnimo/internal"+bad) {
					t.Errorf("%s imports %s", name, i.Path.Value)
				}
			}
		}
	}
}
