package brain

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/ai/providers/ollama"
	"gitlab.com/niharokz/omnimo/internal/config"
)

// guard decides when Ollama may start. The server has other work: a build of
// relay may take most of its memory, and both together do not fit.
type guard struct {
	cfg    *config.Config
	ollama *ollama.Client

	one     chan struct{} // one answer at a time
	runs    *atomic.Int64 // counts them: the watcher of an older one ends
	meminfo string
	look    time.Duration // how often relay is looked at while a model is loaded
	retry   time.Duration // how often work that waits tries again
}

func newGuard(cfg *config.Config, o *ollama.Client) guard {
	return guard{cfg: cfg, ollama: o, one: make(chan struct{}, 1), runs: &atomic.Int64{},
		meminfo: "/proc/meminfo", look: 3 * time.Second, retry: 20 * time.Second}
}

const (
	gb            = float64(1 << 30)
	contextGB     = 0.5              // what a model needs beside its file
	statusTooOld  = 60 * time.Second // relay writes .status every few seconds; older = it is off
	busyRelayText = "The server is busy with a %s now, so I leave Ollama off. Try again when it is over."
)

// relayWork returns what relay does now: "build", "test" or "deploy"; ""
// when it does nothing, or is not there.
func (g guard) relayWork() string {
	data, err := os.ReadFile(filepath.Join(g.cfg.ApproveDir(), "offers", ".status"))
	if err != nil {
		return ""
	}
	work, at := "", int64(0)
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(l, "time="); ok {
			at, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		}
		if v, ok := strings.CutPrefix(l, "now="); ok && work == "" {
			switch w, _, _ := strings.Cut(strings.TrimSpace(v), " "); w {
			case "":
			case "test", "deploy":
				work = w
			default: // build, image, and what a newer relay may add
				work = "build"
			}
		}
	}
	if time.Since(time.Unix(at, 0)) > statusTooOld {
		return ""
	}
	return work
}

// memory returns the memory of the machine and what is in use, in GB.
func (g guard) memory() (total, used float64, err error) {
	data, err := os.ReadFile(g.meminfo)
	if err != nil {
		return 0, 0, err
	}
	var free float64
	for _, l := range strings.Split(string(data), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		kb, _ := strconv.ParseFloat(f[1], 64)
		switch f[0] {
		case "MemTotal:":
			total = kb * 1024 / gb
		case "MemAvailable:":
			free = kb * 1024 / gb
		}
	}
	if total == 0 || free == 0 {
		return 0, 0, errors.New("no MemTotal or MemAvailable")
	}
	return total, total - free, nil
}

// blocked says why this model may not start now; nil = it may. A
// *BusyError passes with time, another error does not.
func (g guard) blocked(ctx context.Context, model string) error {
	if w := g.relayWork(); w != "" {
		return &BusyError{fmt.Sprintf(busyRelayText, w)}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	installed, err := g.ollama.ListModels(ctx)
	if err != nil {
		log.Printf("brain: %v", err)
		return errors.New("Ollama does not answer.")
	}
	need, known := ollama.EstimateSizeGB(model)
	for _, m := range installed {
		if same(m.Name, model) && m.Size > 0 {
			need, known = float64(m.Size)/gb, true
		}
	}
	if !known {
		need = g.cfg.OllamaMemLimitGB() // the most that it can take
	}
	if known && need+contextGB > g.cfg.OllamaMemLimitGB() {
		return fmt.Errorf("The model %s needs about %.1f GB, more than Ollama may use (%.0f GB).", model, need+contextGB, g.cfg.OllamaMemLimitGB())
	}
	percent := g.cfg.OllamaMemoryPercent()
	if percent >= 100 {
		return nil
	}
	need += contextGB
	if loaded, err := g.ollama.Loaded(ctx); err == nil {
		for _, m := range loaded {
			if same(m.Name, model) {
				return nil // its memory is taken already
			}
			need -= float64(m.Size) / gb // it makes room for the new one
		}
	}
	total, used, err := g.memory()
	if err != nil {
		log.Printf("brain: memory: %v", err)
		return errors.New("I cannot see how much memory is free, so I leave Ollama off.")
	}
	if used+max(need, 0) > total*percent/100 {
		return &BusyError{fmt.Sprintf("The server has not enough free memory for Ollama now (%.1f of %.1f GB in use, my limit is %.0f %%).", used, total, percent)}
	}
	return nil
}

func same(a, b string) bool {
	return strings.TrimSuffix(a, ":latest") == strings.TrimSuffix(b, ":latest")
}

// local is the only way to Ollama: one answer at a time, only when the
// server has room, and it stops when relay starts to work. wait: try again
// until there is room, for background_timeout_seconds at most.
func (b *Brain) local(ctx context.Context, r ai.Request, wait bool, onStart func(), onChunk func(string)) (string, error) {
	g, model := b.guard, b.ollama.ModelFor(r.Tier)
	long := time.Duration(b.cfg.BackgroundTimeoutSeconds()) * time.Second
	giveUp := time.Now().Add(long)
	for {
		text, err := b.localOnce(ctx, r, model, long, onStart, onChunk)
		var busy *BusyError
		if err == nil || !wait || !errors.As(err, &busy) || time.Now().Add(g.retry).After(giveUp) {
			return text, err
		}
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(g.retry):
		}
	}
}

// localOnce runs one question on Ollama: one at a time, only with enough memory, and it gives way to relay.
func (b *Brain) localOnce(ctx context.Context, r ai.Request, model string, long time.Duration, onStart func(), onChunk func(string)) (string, error) {
	g := b.guard
	if err := g.blocked(ctx, model); err != nil { // before the queue: a busy server is said at once
		return "", err
	}
	select {
	case g.one <- struct{}{}:
	case <-ctx.Done():
		return "", &BusyError{"Ollama still works on something else. Try again in a few minutes."}
	}
	defer func() { <-g.one }()
	if err := g.blocked(ctx, model); err != nil { // it may have waited for minutes
		return "", err
	}
	if onStart != nil {
		onStart()
	}

	run := g.runs.Add(1)
	ctx, cancelTime := context.WithTimeout(ctx, long)
	defer cancelTime()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	over := make(chan struct{})
	go func() {
		t := time.NewTicker(g.look)
		defer t.Stop()
		for {
			select {
			case <-over:
				return
			case <-t.C:
				if w := g.relayWork(); w != "" {
					cancel(&BusyError{fmt.Sprintf("The server began a %s, so I stopped Ollama. Try again when it is over.", w)})
					return
				}
			}
		}
	}()
	text, err := b.ollama.AskStream(ctx, r, onChunk)
	close(over)
	go g.freeForRelay(run, model)

	var busy *BusyError
	switch {
	case err == nil && strings.TrimSpace(text) == "":
		return "", errors.New("Ollama gave an empty answer.")
	case err == nil:
		return text, nil
	case errors.As(context.Cause(ctx), &busy):
		return "", busy
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", errors.New("Ollama was too slow, so I stopped it.")
	}
	log.Printf("brain: %v", err)
	return "", errors.New("Ollama could not answer.")
}

// freeForRelay takes the model out of memory when relay starts to work in the
// two minutes that Ollama keeps it.
func (g guard) freeForRelay(run int64, model string) {
	for end := time.Now().Add(g.cfg.OllamaKeepAlive()); ; time.Sleep(g.look) {
		if g.runs.Load() != run {
			return
		}
		if w := g.relayWork(); w != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := g.ollama.Unload(ctx, model); err != nil {
				log.Printf("brain: %v", err)
			}
			return
		}
		if time.Now().After(end) {
			return
		}
	}
}
