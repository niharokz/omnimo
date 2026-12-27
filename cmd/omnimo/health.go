package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"log"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/events"
	"gitlab.com/niharokz/omnimo/internal/trove"
	"gitlab.com/niharokz/omnimo/internal/version"
)

// ── health ─────────────────────────────────────────────────────────────
//
// Dependency-light on purpose — it's meant to be polled by the user's own
// dashboard/monitoring script, so it avoids pulling in anything beyond
// net/http. Checks Ollama and Trove reachability (plus that Trove accepts
// Omnimo's token), the outbox and the events file; prints a short PASS/FAIL
// report and exits non-zero if anything fails.

// cmdHealth prints PASS or FAIL for each part Omnimo needs. Exit 1 when one fails.
func cmdHealth(args []string) {
	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}

	ok := true

	// Print the resolved layout first: the most common "it's not working"
	// report is a data dir that isn't mounted where Omnimo expects it.
	fmt.Printf("omnimo %s\n", version.Version)
	fmt.Printf("  data dir:  %s\n", cfg.DataDir())
	fmt.Printf("  persona:   %s\n", cfg.PersonaDir())
	fmt.Printf("  trove:     %s\n", cfg.TroveURL())
	if _, err := os.Stat(cfg.DataDir()); err != nil {
		fmt.Printf("  (note: %s does not exist — check the /data volume in docker-compose.yml)\n", cfg.DataDir())
	}
	fmt.Println()

	if err := checkOllama(cfg.OllamaHost()); err != nil {
		fmt.Printf("FAIL  ollama: %v\n", err)
		ok = false
	} else {
		fmt.Println("PASS  ollama: reachable")
	}

	if msg, err := checkTrove(cfg); err != nil {
		fmt.Printf("FAIL  trove: %v\n", err)
		ok = false
	} else {
		fmt.Printf("PASS  trove: %s\n", msg)
	}

	if outboxOK, msg := checkOutbox(cfg); !outboxOK {
		fmt.Printf("FAIL  outbox: %s\n", msg)
		ok = false
	} else {
		fmt.Printf("PASS  outbox: %s\n", msg)
	}

	if eventsOK, msg := checkEvents(cfg); !eventsOK {
		fmt.Printf("FAIL  events: %s\n", msg)
		ok = false
	} else {
		fmt.Printf("PASS  events: %s\n", msg)
	}

	if !ok {
		os.Exit(1)
	}
}

// checkOutbox fails if any *.json in outbox.dir is older than 1 hour (a
// stuck delivery — the poll loop should have picked it up long since) or
// if outbox.dir/failed has anything newer than 24h (a recent delivery
// failure worth looking at).
func checkOutbox(cfg *config.Config) (ok bool, msg string) {
	dir := cfg.OutboxDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return true, "not created yet"
		}
		return false, err.Error()
	}

	now := time.Now()
	var stuck []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > time.Hour {
			stuck = append(stuck, e.Name())
		}
	}
	sort.Strings(stuck)

	var recentFailed int
	if failedEntries, err := os.ReadDir(filepath.Join(dir, "failed")); err == nil {
		for _, e := range failedEntries {
			if e.IsDir() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			if now.Sub(info.ModTime()) < 24*time.Hour {
				recentFailed++
			}
		}
	}

	if len(stuck) == 0 && recentFailed == 0 {
		return true, "no stuck or recently failed deliveries"
	}
	var parts []string
	if len(stuck) > 0 {
		parts = append(parts, fmt.Sprintf("%d stuck >1h (oldest: %s)", len(stuck), stuck[0]))
	}
	if recentFailed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed in the last 24h", recentFailed))
	}
	return false, strings.Join(parts, "; ")
}

// checkEvents fails only if paths.events exists but doesn't parse — a
// missing file is fine (first run / nothing written yet).
func checkEvents(cfg *config.Config) (ok bool, msg string) {
	path := cfg.EventsFile()
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return true, "not created yet"
		}
		return false, err.Error()
	}
	if _, err := events.NewStore(cfg).Load(); err != nil {
		return false, err.Error()
	}
	return true, "parses OK"
}

func checkOllama(host string) error {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(strings.TrimRight(host, "/") + "/api/tags")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// checkTrove calls Trove's unauthenticated GET /api/v1/health, then makes
// one cheap authenticated call so a wrong or missing TROVE_TOKEN_OMNIMO
// shows up here instead of on the first /download.
func checkTrove(cfg *config.Config) (string, error) {
	timeout := time.Duration(cfg.TroveTimeoutSeconds()) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	c := trove.New(cfg.TroveURL(), cfg.TroveToken(), timeout)
	if err := c.Health(ctx); err != nil {
		return "", err
	}
	if _, err := c.List(ctx, "open", 1); err != nil {
		return "", err
	}
	return "reachable, token accepted", nil
}
