package main

import (
	"fmt"
	"log"
	"os"
	"strings"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/persona"
)

// ── persona ──
//
// Personality = two plain markdown files in <data>/persona/ on the host:
//   nimo.md    the AI persona (system prompt)
//   omnimo.md  the bot's fixed messages (start/help/denied/error/slowdown)
// Edit them with any editor; they are re-read on every message.

// cmdPersona shows a persona file, says where it is, or puts the default back.
func cmdPersona(args []string) {
	const usage = "Usage: omnimo persona <show [nimo|omnimo]|path|reset <nimo|omnimo>>"
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(1)
	}
	cfg, err := config.Load(config.ResolveConfigPaths())
	if err != nil {
		log.Fatalf("omnimo: loading config: %v", err)
	}

	switch args[0] {
	case "path":
		for _, name := range persona.Names {
			p, _ := persona.Path(cfg, name)
			state := "ok"
			if _, err := os.Stat(p); err != nil {
				state = "not created yet — created on first `omnimo serve`, or run: omnimo persona reset " + name
			}
			fmt.Printf("%-7s %s  (%s)\n", name, p, state)
		}

	case "show":
		names := persona.Names
		if len(args) > 1 {
			names = args[1:]
		}
		for _, name := range names {
			p, err := persona.Path(cfg, name)
			if err != nil {
				log.Fatalf("omnimo: %v", err)
			}
			data, err := os.ReadFile(p)
			if err != nil {
				def, _ := persona.Default(name)
				data = []byte(def)
				fmt.Printf("--- %s (file missing, showing shipped default) ---\n", name)
			} else {
				fmt.Printf("--- %s (%s) ---\n", name, p)
			}
			fmt.Println(strings.TrimSpace(string(data)))
			fmt.Println()
		}

	case "reset":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(1)
		}
		path, backup, err := persona.Reset(cfg, args[1])
		if err != nil {
			log.Fatalf("omnimo: %v", err)
		}
		fmt.Println("Restored default: " + path)
		if backup != "" {
			fmt.Println("Previous version kept: " + backup)
		}

	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(1)
	}
}
