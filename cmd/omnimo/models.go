package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"

	"gitlab.com/niharokz/omnimo/internal/ai/providers/ollama"
	"gitlab.com/niharokz/omnimo/internal/config"
)

// ── models ──
//
// `omnimo models list` is the one place to see every Ollama model: what is
// installed, which one is serving the fast/deep tier, what is configured
// but missing, and what would not fit the RAM cap. To change a tier, edit
// OLLAMA_MODEL_FAST / OLLAMA_MODEL_DEEP in .env and restart; with
// ai.ollama.auto_pull on, the new model is pulled on startup.

// cmdModels lists, pulls, removes or updates the models of Ollama.
func cmdModels(args []string) {
	const usage = "Usage: omnimo models <list|pull|rm|update> [name]"
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(1)
	}

	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}
	client := ollama.New(cfg)
	ctx := context.Background()

	switch args[0] {
	case "list":
		modelsList(ctx, cfg, client)

	case "pull":
		if len(args) < 2 {
			log.Fatalf("Usage: omnimo models pull <name>")
		}
		pullModel(ctx, client, args[1])

	case "update":
		names := args[1:]
		if len(names) == 0 {
			names = configuredModels(cfg)
		}
		if len(names) == 0 {
			log.Fatalf("omnimo: no models configured (set OLLAMA_MODEL_FAST / OLLAMA_MODEL_DEEP or ai.ollama.models.*)")
		}
		for _, n := range names {
			pullModel(ctx, client, n)
		}

	case "rm":
		if len(args) < 2 {
			log.Fatalf("Usage: omnimo models rm <name>")
		}
		if err := client.Delete(ctx, args[1]); err != nil {
			log.Fatalf("omnimo: %v", err)
		}
		fmt.Println("Removed " + args[1])

	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(1)
	}
}

// configuredModels returns the distinct, non-empty fast/deep model names.
func configuredModels(cfg *config.Config) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range []string{cfg.ModelFast(), cfg.ModelDeep()} {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func pullModel(ctx context.Context, client *ollama.Client, name string) {
	fmt.Printf("Pulling %s...\n", name)
	err := client.Pull(ctx, name, func(p ollama.PullProgress) {
		if p.Total > 0 {
			fmt.Printf("\r\033[K%s: %s (%.1f%%)", name, p.Status, 100*float64(p.Completed)/float64(p.Total))
		} else {
			fmt.Printf("\r\033[K%s: %s", name, p.Status)
		}
	})
	fmt.Println()
	if err != nil {
		log.Fatalf("omnimo: pull %s failed: %v", name, err)
	}
	fmt.Println("Done: " + name)
}

// modelsList prints the installed models, their size and their role.
func modelsList(ctx context.Context, cfg *config.Config, client *ollama.Client) {
	models, err := client.ListModels(ctx)
	if err != nil {
		log.Fatalf("omnimo: %v", err)
	}

	fast, deep := cfg.ModelFast(), cfg.ModelDeep()
	roleOf := func(name string) string {
		var roles []string
		if name == fast {
			roles = append(roles, "fast")
		}
		if name == deep {
			roles = append(roles, "deep")
		}
		return strings.Join(roles, "+")
	}

	sort.Slice(models, func(i, j int) bool { return models[i].Name < models[j].Name })
	limit := cfg.OllamaMemLimitGB()
	installed := map[string]bool{}

	fmt.Printf("%-42s %9s  %-16s %s\n", "MODEL", "SIZE", "MODIFIED", "IN USE AS")
	for _, m := range models {
		installed[m.Name] = true
		gb := float64(m.Size) / (1 << 30)
		note := roleOf(m.Name)
		if gb > limit-2 {
			note += "  (!) larger than the " + fmt.Sprintf("%.0f", limit) + " GB RAM cap"
		}
		fmt.Printf("%-42s %6.2f GB  %-16s %s\n", m.Name, gb, m.ModifiedAt.Format("2006-01-02 15:04"), strings.TrimSpace(note))
	}
	if len(models) == 0 {
		fmt.Println("(no models installed)")
	}

	fmt.Println()
	fmt.Printf("fast = %s\ndeep = %s\nRAM cap = %.0f GB (OLLAMA_MAX_GB)\n", orNone(fast), orNone(deep), limit)
	for _, n := range configuredModels(cfg) {
		if !installed[n] {
			fmt.Printf("\nMISSING: %s is configured but not installed -> omnimo models pull %s\n", n, n)
		}
	}
	fmt.Println("\nChange tiers: edit OLLAMA_MODEL_FAST / OLLAMA_MODEL_DEEP in .env, then restart omnimo.")
}

func orNone(s string) string {
	if s == "" {
		return "(not set)"
	}
	return s
}
