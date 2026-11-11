package persona

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/config"
)

// The two editable personality files. Both ship embedded in the binary as
// defaults and are copied into <data>/persona/ on first start, so the user
// edits plain markdown on the host (the data dir is a bind mount) and the
// change is live on the next message — no restart, no rebuild.
//
//	nimo.md    — the AI persona (system prompt)
//	omnimo.md  — the bot's own fixed messages (start/help/denied/error/slowdown)
const (
	FileNimo   = "nimo"
	FileOmnimo = "omnimo"
)

// Names lists the persona files in display order.
var Names = []string{FileNimo, FileOmnimo}

//go:embed defaults/*.md
var defaultsFS embed.FS

// Default returns the embedded default text for a persona file name.
func Default(name string) (string, error) {
	b, err := defaultsFS.ReadFile("defaults/" + name + ".md")
	if err != nil {
		return "", fmt.Errorf("persona: unknown file %q (want %s)", name, strings.Join(Names, " or "))
	}
	return string(b), nil
}

// Path returns where a persona file lives for this config.
func Path(cfg *config.Config, name string) (string, error) {
	switch name {
	case FileNimo:
		return cfg.NimoPersonaFile(), nil
	case FileOmnimo:
		return cfg.OmnimoVoiceFile(), nil
	}
	return "", fmt.Errorf("persona: unknown file %q (want %s)", name, strings.Join(Names, " or "))
}

// Seed writes any missing persona file from its embedded default. Existing
// files are never touched. Returns the paths it created.
func Seed(cfg *config.Config) ([]string, error) {
	var created []string
	for _, name := range Names {
		path, _ := Path(cfg, name)
		if _, err := os.Stat(path); err == nil {
			continue
		}
		text, _ := Default(name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return created, err
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			return created, err
		}
		created = append(created, path)
	}
	return created, nil
}

// Reset restores one persona file to its embedded default, first moving the
// current file to <name>.md.<timestamp>.bak so nothing is lost.
func Reset(cfg *config.Config, name string) (path, backup string, err error) {
	path, err = Path(cfg, name)
	if err != nil {
		return "", "", err
	}
	text, _ := Default(name)
	if _, statErr := os.Stat(path); statErr == nil {
		backup = path + "." + time.Now().Format("20060102-150405") + ".bak"
		if err := os.Rename(path, backup); err != nil {
			return path, "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, backup, err
	}
	return path, backup, os.WriteFile(path, []byte(text), 0o644)
}

var (
	htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	leadingH1   = regexp.MustCompile(`^\s*#[^#\n][^\n]*\n`)
)

// render turns a persona file's raw text into what is actually used:
// comments stripped, the title line dropped, {{user}} substituted.
func render(cfg *config.Config, raw string) string {
	s := htmlComment.ReplaceAllString(raw, "")
	s = leadingH1.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "{{user}}", cfg.UserName())
	return strings.TrimSpace(s)
}
