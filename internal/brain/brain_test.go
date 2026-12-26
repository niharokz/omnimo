package brain

import (
	"context"
	"encoding/json"
	"errors"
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

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/ai/providers/ollama"
	"gitlab.com/niharokz/omnimo/internal/config"
)

// fake is a pretend DeepSeek and a pretend Ollama; it keeps what each was sent.
type fake struct {
	mu             sync.Mutex
	online, local  []string // bodies of the questions
	unloaded       int
	loaded         string // JSON of /api/ps
	onlineStatus   int
	noUsage        bool
	block          chan struct{} // Ollama answers when it is closed
	running, worst atomic.Int32
}

func (f *fake) count() (online, local, unloaded int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.online), len(f.local), f.unloaded
}

func setup(t *testing.T, f *fake, extra string) *Brain {
	t.Helper()
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.online = append(f.online, string(body))
		status := f.onlineStatus
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		usage := `{"prompt_tokens":1000,"prompt_cache_hit_tokens":400,"completion_tokens":100}`
		if f.noUsage {
			usage = "{}"
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"from the net"}}],"usage":%s}`, usage)
	}))
	ol := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			fmt.Fprint(w, `{"models":[{"name":"deep","size":4831838208},{"name":"fast","size":1073741824}]}`) // 4.5 and 1 GB
		case "/api/ps":
			f.mu.Lock()
			defer f.mu.Unlock()
			fmt.Fprint(w, `{"models":[`+f.loaded+`]}`)
		case "/api/generate":
			f.mu.Lock()
			f.unloaded++
			f.mu.Unlock()
		case "/api/chat":
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.local = append(f.local, string(body))
			f.mu.Unlock()
			n := f.running.Add(1)
			defer f.running.Add(-1)
			for w := f.worst.Load(); n > w && !f.worst.CompareAndSwap(w, n); w = f.worst.Load() {
			}
			if f.block != nil {
				select {
				case <-f.block:
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprint(w, `{"message":{"content":"from here"}}`+"\n"+`{"done":true}`+"\n")
		}
	}))
	t.Cleanup(func() { ol.CloseClientConnections(); ol.Close(); ds.Close() })
	dir := t.TempDir()
	t.Setenv("OMNIMO_DATA_DIR", dir)
	t.Setenv("OMNIMO_APPROVE_DIR", dir)
	t.Setenv("NIMO_ONLINE_API_KEY", "k")
	t.Setenv("OLLAMA_MODEL_FAST", "")
	t.Setenv("OLLAMA_MODEL_DEEP", "")
	t.Setenv("OLLAMA_MAX_GB", "")
	if err := os.Mkdir(filepath.Join(dir, "offers"), 0o700); err != nil {
		t.Fatal(err)
	}
	yml := filepath.Join(dir, "c.yml")
	text := fmt.Sprintf(`ai:
  private_words: [password, salary]
  ollama: {host: %q, models: {fast: fast, deep: deep}}
  online: {enabled: true, base_url: %q, models: {fast: m, deep: m}, max_tokens: 1000%s}
`, ol.URL, ds.URL, extra)
	if err := os.WriteFile(yml, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(yml, yml)
	if err != nil {
		t.Fatal(err)
	}
	b := New(cfg, ollama.New(cfg))
	b.guard.meminfo = filepath.Join(dir, "meminfo")
	b.guard.look, b.guard.retry = 10*time.Millisecond, 20*time.Millisecond
	memory(t, b, 12)
	return b
}

// memory writes a machine of 16 GB with so much available.
func memory(t *testing.T, b *Brain, free float64) {
	t.Helper()
	text := fmt.Sprintf("MemTotal: %d kB\nMemFree: 1 kB\nMemAvailable: %d kB\n", 16<<20, int(free*(1<<20)))
	if err := os.WriteFile(b.guard.meminfo, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func relay(t *testing.T, b *Brain, now string, at time.Time) {
	t.Helper()
	p := filepath.Join(b.cfg.ApproveDir(), "offers", ".status")
	if err := os.WriteFile(p+".n", []byte(fmt.Sprintf("v=1\ntime=%d\n%s\n", at.Unix(), now)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p+".n", p); err != nil {
		t.Fatal(err)
	}
}

func question() Question {
	return Question{Prompt: "why is the sky blue", System: "open", PrivateSystem: "MYNOTES", Tier: ai.TierDeep,
		History:        []ai.Message{{Role: "user", Content: "before"}},
		PrivateHistory: []ai.Message{{Role: "user", Content: "MYPAST"}}}
}

func TestOnlineFirst(t *testing.T) {
	f := &fake{}
	b := setup(t, f, "")
	a := b.Answer(context.Background(), question())
	if a.Err != nil || a.Text != "from the net" || a.Backend != "deepseek" || a.Private {
		t.Fatalf("%+v", a)
	}
	if o, l, _ := f.count(); o != 1 || l != 0 {
		t.Errorf("%d online, %d local", o, l)
	}
	var sent struct {
		Messages []ai.Message
		Thinking struct{ Type string }
		Max      int `json:"max_tokens"`
	}
	if err := json.Unmarshal([]byte(f.online[0]), &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Messages) != 3 || sent.Messages[0].Content != "open" || sent.Messages[1].Content != "before" ||
		sent.Thinking.Type != "disabled" || sent.Max != 1000 || strings.Contains(f.online[0], "MY") {
		t.Errorf("sent online: %s", f.online[0])
	}
	// 600 new, 400 cached, 100 written
	s, err := b.Spent()
	want := (600*0.30 + 400*0.006 + 100*1.20) / 1e6
	if err != nil || s.Answers != 1 || s.USD < want*0.999 || s.USD > want*1.001 {
		t.Errorf("spent %+v (%v), want %g", s, err, want)
	}
}

func TestOnlineFailsThenOllama(t *testing.T) {
	f := &fake{onlineStatus: 401}
	b := setup(t, f, "")
	why := "-"
	q := question()
	q.OnLocal = func(w string) { why = w }
	a := b.Answer(context.Background(), q)
	if a.Err != nil || a.Text != "from here" || a.Backend != "ollama" || a.Private || why != "The online AI did not answer." {
		t.Fatalf("%+v, why %q", a, why)
	}
	// Its answer may go online later, so it must not have seen anything private.
	if strings.Contains(f.local[0], "MY") {
		t.Errorf("Ollama got private things for a public question: %s", f.local[0])
	}
	for _, w := range []string{`"num_thread":3`, `"keep_alive":"120s"`, `"num_ctx":4096`} {
		if !strings.Contains(f.local[0], w) {
			t.Errorf("no %s in %s", w, f.local[0])
		}
	}
	if s, _ := b.Spent(); s.USD != 0 || s.Answers != 0 {
		t.Errorf("a refused call costs nothing: %+v", s)
	}
}

func TestPrivateNeverGoesOnline(t *testing.T) {
	f := &fake{}
	b := setup(t, f, "")
	marked := question()
	marked.Private = true
	word, key := question(), question()
	word.Prompt = "is my Password hunter2 good?"
	key.Prompt = "what is sk4f9a8b7c6d5e4f3a2b1c for"
	for i, q := range []Question{marked, word, key} {
		a := b.Answer(context.Background(), q)
		if a.Err != nil || a.Backend != "ollama" || !a.Private {
			t.Fatalf("%d: %+v", i, a)
		}
		if !strings.Contains(f.local[i], "MYNOTES") || !strings.Contains(f.local[i], "MYPAST") {
			t.Errorf("%d: Ollama did not get the private part", i)
		}
	}
	// also when Ollama cannot answer
	relay(t, b, "now=build kronos 1.0.0 1", time.Now())
	if a := b.Answer(context.Background(), marked); a.Err == nil || a.Backend != "none" {
		t.Errorf("%+v", a)
	}
	if o, _, _ := f.count(); o != 0 {
		t.Errorf("%d private questions went online", o)
	}
	for text, want := range map[string]bool{"passwords": true, "passwordless": false, "my salary": true, "supercalifragilisticexpialidocious": false, "hello": false} {
		if b.IsPrivate(text) != want {
			t.Errorf("IsPrivate(%q) = %v", text, !want)
		}
	}
}

func TestNoKeyMeansOllama(t *testing.T) {
	f := &fake{}
	b := setup(t, f, "")
	t.Setenv("NIMO_ONLINE_API_KEY", "")
	if a := b.Answer(context.Background(), question()); a.Err != nil || a.Backend != "ollama" || !a.Private || !strings.Contains(f.local[0], "MYNOTES") {
		t.Errorf("%+v", a)
	}
	if o, _, _ := f.count(); o != 0 {
		t.Error("it went online without a key")
	}
}

func TestBudget(t *testing.T) {
	f := &fake{noUsage: true}
	b := setup(t, f, ", budget_usd_per_month: 0.003") // a call books 1000 × $1.20 / 1M = $0.0012 and a little
	for i := range 2 {
		if a := b.Answer(context.Background(), question()); a.Backend != "deepseek" {
			t.Fatalf("%d: %+v", i, a)
		}
	}
	why := ""
	q := question()
	q.OnLocal = func(w string) { why = w }
	if a := b.Answer(context.Background(), q); a.Backend != "ollama" || !strings.Contains(why, "used up") {
		t.Errorf("over the budget: %+v, %q", a, why)
	}
	// A restart does not forget it, a new month does.
	b2 := New(b.cfg, b.ollama)
	if s, _ := b2.Spent(); s.USD < 0.0024 || s.Answers != 2 {
		t.Errorf("after a restart: %+v", s)
	}
	if err := os.WriteFile(b.cfg.SpendFile(), []byte(`{"month":"2020-01","usd":99,"answers":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a := b.Answer(context.Background(), question()); a.Backend != "deepseek" {
		t.Errorf("a new month: %+v", a)
	}
	// A count that cannot be read: nothing is spent.
	if err := os.WriteFile(b.cfg.SpendFile(), []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a := b.Answer(context.Background(), question()); a.Backend != "ollama" {
		t.Errorf("a broken count: %+v", a)
	}
	if o, _, _ := f.count(); o != 3 {
		t.Errorf("%d calls online, want 3", o)
	}
}

func TestBudgetWithManyAtOnce(t *testing.T) {
	f := &fake{noUsage: true}
	b := setup(t, f, ", budget_usd_per_month: 0.005")
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _ = b.askOnline(context.Background(), ai.Request{Prompt: "x", MaxTokens: 1000})
		}()
	}
	wg.Wait()
	if o, _, _ := f.count(); o != 4 {
		t.Errorf("%d calls for a budget of 4", o)
	}
	if s, _ := b.Spent(); s.USD > 0.005 {
		t.Errorf("spent %g", s.USD)
	}
}

func TestMemoryLimit(t *testing.T) {
	f := &fake{}
	b := setup(t, f, "")
	ask := func() Answer { q := question(); q.Private = true; return b.Answer(context.Background(), q) }
	var busy *BusyError
	memory(t, b, 9.1) // 6.9 in use + 4.5 + 0.5 = 11.9 of the 12 that 75 % are
	if a := ask(); a.Err != nil {
		t.Errorf("it fits: %v", a.Err)
	}
	memory(t, b, 8.9)
	if a := ask(); !errors.As(a.Err, &busy) || !strings.Contains(a.Err.Error(), "memory") {
		t.Errorf("it does not fit: %+v", a)
	}
	f.mu.Lock()
	f.loaded = `{"name":"deep:latest","size":5000000000}`
	f.mu.Unlock()
	if a := ask(); a.Err != nil {
		t.Errorf("it is loaded already: %v", a.Err)
	}
	_ = os.Remove(b.guard.meminfo)
	f.mu.Lock()
	f.loaded = ""
	f.mu.Unlock()
	if a := ask(); a.Err == nil {
		t.Error("memory unknown, and it started")
	}
	memory(t, b, 15)
	t.Setenv("OLLAMA_MAX_GB", "4")
	if a := ask(); a.Err == nil || errors.As(a.Err, &busy) {
		t.Errorf("a model over the limit of the container: %+v", a)
	}
}

func TestNotWhileRelayWorks(t *testing.T) {
	f := &fake{}
	b := setup(t, f, "")
	ask := func() error { q := question(); q.Private = true; return b.Answer(context.Background(), q).Err }
	for _, w := range []string{"now=build kronos 1.0.0 1", "now=image kronos - 1", "now=test kronos abcdef0 1", "now=deploy kronos 1.0.0 1 start", "now=somethingnew x"} {
		relay(t, b, w, time.Now())
		var busy *BusyError
		if err := ask(); !errors.As(err, &busy) {
			t.Errorf("%s: %v", w, err)
		}
	}
	if _, l, _ := f.count(); l != 0 {
		t.Errorf("Ollama ran %d times", l)
	}
	relay(t, b, "wait=offer kronos 1.0.0", time.Now())
	if err := ask(); err != nil {
		t.Errorf("relay only waits: %v", err)
	}
	relay(t, b, "now=build kronos 1.0.0 1", time.Now().Add(-2*time.Minute))
	if err := ask(); err != nil {
		t.Errorf("relay is off: %v", err)
	}
}

func TestStopsWhenRelayStarts(t *testing.T) {
	f := &fake{block: make(chan struct{})}
	b := setup(t, f, "")
	done := make(chan error)
	go func() { q := question(); q.Private = true; done <- b.Answer(context.Background(), q).Err }()
	for _, l, _ := f.count(); l == 0; _, l, _ = f.count() {
		time.Sleep(5 * time.Millisecond)
	}
	relay(t, b, "now=build kronos 1.0.0 1", time.Now())
	var busy *BusyError
	if err := <-done; !errors.As(err, &busy) {
		t.Errorf("%v", err)
	}
	unloads(t, f, 1)

	// Work that nobody waits for starts again after it.
	go func() {
		_, err := b.Background(context.Background(), ai.Request{Prompt: "x", Tier: ai.TierFast}, true)
		done <- err
	}()
	time.Sleep(80 * time.Millisecond)
	if _, l, _ := f.count(); l != 1 {
		t.Errorf("it ran during the build: %d", l)
	}
	close(f.block)
	relay(t, b, "", time.Now())
	if err := <-done; err != nil {
		t.Error(err)
	}
	// The model is still in memory; the next build gets it free.
	relay(t, b, "now=test kronos abcdef0 1", time.Now())
	unloads(t, f, 2)
	if _, err := b.Background(context.Background(), ai.Request{Prompt: "x", Tier: ai.TierFast}, false); err == nil {
		t.Error("work that does not wait ran")
	}
}

func unloads(t *testing.T, f *fake, want int) {
	t.Helper()
	for range 200 {
		if _, _, u := f.count(); u == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _, u := f.count()
	t.Errorf("unloaded %d times, want %d", u, want)
}

func TestOneAtATime(t *testing.T) {
	f := &fake{}
	b := setup(t, f, "")
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.Background(context.Background(), ai.Request{Prompt: "x", Tier: ai.TierFast}, true); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if _, l, _ := f.count(); l != 5 || f.worst.Load() != 1 {
		t.Errorf("%d runs, %d at once", l, f.worst.Load())
	}
}
