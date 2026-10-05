// Package config loads config.yml and exposes typed accessors, grouped by
// subsystem to match the YAML's structure. Nothing outside this package
// touches the YAML map or os.Getenv directly for non-secret values.
//
// Secrets — the ONLY values read from the environment, never from YAML:
//
//	TELEGRAM_BOT_TOKEN   — required when platform.active is "telegram"
//	ALLOWED_USERS        — comma-separated usernames / numeric chat IDs, merged with YAML
//	NIMO_ONLINE_API_KEY  — required if the online AI provider is ever reached
package config

import (
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// Config is a loaded set of config files plus the secrets pulled from the
// environment. Safe for concurrent use; Reload() swaps the underlying map
// atomically.
//
// Since omnimo 0.2, config is split across two files — nimo.yml (AI/persona/
// memory/context, the "brain") and omnimo.yml (platform/paths/events/
// download/reactions/stats/routing, the "chassis") — merged into one flat
// map at load time so every dot-notation accessor below keeps working
// unchanged regardless of which file a key actually lives in. See
// ResolveConfigPaths for how the two file paths are chosen.
type Config struct {
	mu         sync.RWMutex
	raw        map[string]any
	nimoPath   string
	omnimoPath string
}

// Load reads and parses the YAML files at nimoPath and omnimoPath and merges
// them into one config (omnimoPath's top-level keys win on overlap, though
// in practice the two files own disjoint top-level sections). Passing the
// same path for both (the OMNIMO_CONFIG back-compat case) just loads it
// once. A missing file is not fatal — it logs loudly and proceeds with an
// empty section so every accessor's default still applies.
func Load(nimoPath, omnimoPath string) (*Config, error) {
	c := &Config{nimoPath: nimoPath, omnimoPath: omnimoPath, raw: map[string]any{}}
	if err := c.Reload(); err != nil {
		return nil, err
	}
	return c, nil
}

// ResolveConfigPaths picks the nimo/omnimo config file paths from the
// environment, matching cmd/omnimo/main.go's documented resolution order:
//
//  1. OMNIMO_CONFIG set, NIMO_CONFIG unset — back-compat: that one file is
//     loaded for both (the pre-split single-config.yml behavior).
//  2. Either/both of NIMO_CONFIG / OMNIMO_CONFIG set — used verbatim as the
//     two separate paths, defaulting the unset one.
//  3. Neither set — /app/nimo.yml and /app/omnimo.yml.
func ResolveConfigPaths() (nimoPath, omnimoPath string) {
	envNimo := os.Getenv("NIMO_CONFIG")
	envOmnimo := os.Getenv("OMNIMO_CONFIG")
	switch {
	case envNimo == "" && envOmnimo != "":
		return envOmnimo, envOmnimo
	case envNimo != "" && envOmnimo == "":
		return envNimo, "/app/omnimo.yml"
	case envNimo != "" && envOmnimo != "":
		return envNimo, envOmnimo
	default:
		return "/app/nimo.yml", "/app/omnimo.yml"
	}
}

// Reload re-reads both config files from disk. Call it after an external
// edit if you want running-process config changes without a restart.
func (c *Config) Reload() error {
	merged := map[string]any{}
	if err := loadInto(c.nimoPath, merged); err != nil {
		return err
	}
	if c.omnimoPath != c.nimoPath {
		if err := loadInto(c.omnimoPath, merged); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.raw = merged
	c.mu.Unlock()
	return nil
}

// loadInto reads one YAML file and merges its top-level keys into dest. A
// missing file logs loudly and leaves dest untouched rather than failing —
// every accessor's default still applies.
func loadInto(path string, dest map[string]any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			log.Printf("config: %s not found — using empty config for this section", path)
			return nil
		}
		return fmt.Errorf("config: reading %s: %w", path, err)
	}
	var parsed map[string]any
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		return fmt.Errorf("config: parsing %s: %w", path, err)
	}
	for k, v := range parsed {
		dest[k] = v
	}
	log.Printf("config: loaded from %s", path)
	return nil
}

// Get does a dot-notation lookup into the config map, e.g. Get("ai.ollama.host", "").
func (c *Config) Get(key string, def any) any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var node any = c.raw
	for _, part := range strings.Split(key, ".") {
		m, ok := node.(map[string]any)
		if !ok {
			return def
		}
		v, ok := m[part]
		if !ok {
			return def
		}
		node = v
	}
	if node == nil {
		return def
	}
	return node
}

func (c *Config) getString(key, def string) string {
	v := c.Get(key, def)
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

func (c *Config) getBool(key string, def bool) bool {
	v := c.Get(key, def)
	switch b := v.(type) {
	case bool:
		return b
	}
	return def
}

func (c *Config) getInt(key string, def int) int {
	v := c.Get(key, def)
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		if i, err := strconv.Atoi(n); err == nil {
			return i
		}
	}
	return def
}

func (c *Config) getFloat(key string, def float64) float64 {
	v := c.Get(key, def)
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case string:
		if f, err := strconv.ParseFloat(n, 64); err == nil {
			return f
		}
	}
	return def
}

func (c *Config) getStringSlice(key string) []string {
	v := c.Get(key, nil)
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ── Secrets (env only) ───────────────────────────────────────────────────

func (c *Config) TelegramBotToken() string { return os.Getenv("TELEGRAM_BOT_TOKEN") }
func (c *Config) OnlineAPIKey() string     { return os.Getenv("NIMO_ONLINE_API_KEY") }

// AllowedUsers merges config.yml's platform.telegram.allowed_users with the
// ALLOWED_USERS env var (comma-separated usernames and/or numeric chat IDs).
func (c *Config) AllowedUsers() map[string]bool {
	out := map[string]bool{}
	for _, u := range c.getStringSlice("platform.telegram.allowed_users") {
		out[u] = true
	}
	for _, u := range strings.Split(os.Getenv("ALLOWED_USERS"), ",") {
		u = strings.TrimSpace(u)
		if u != "" {
			out[u] = true
		}
	}
	return out
}

// Validate fails loud (but not fatal) on obviously broken config. Call once at startup.
func (c *Config) Validate() {
	if len(c.AllowedUsers()) == 0 {
		log.Printf("config: WARNING — no allowed users configured; the bot will reject every user")
	}
	if (c.OnlineEnabled() || c.OnlineAutoFallback()) && c.OnlineAPIKey() == "" {
		log.Printf("config: WARNING — NIMO_ONLINE_API_KEY is not set, but the online AI provider " +
			"is enabled or configured as a fallback — /nimo will error out if it's ever reached")
	}
}

// ── Platform (omnimo.yml: platform.*) ───────────────────────────────────────

func (c *Config) PlatformActive() string { return c.getString("platform.active", "telegram") }

// ── AI: Ollama (nimo.yml: ai.ollama.*) ──────────────────────────────────────

func (c *Config) OllamaHost() string { return c.getString("ai.ollama.host", "http://ollama:11434") }
func (c *Config) ModelFast() string  { return c.getString("ai.ollama.models.fast", "") }
func (c *Config) ModelDeep() string  { return c.getString("ai.ollama.models.deep", "") }
func (c *Config) InteractiveTimeoutSeconds() int {
	return c.getInt("ai.ollama.interactive_timeout_seconds", 15)
}
func (c *Config) BackgroundTimeoutSeconds() int {
	return c.getInt("ai.ollama.background_timeout_seconds", 900)
}
func (c *Config) OllamaEditIntervalSeconds() int {
	return c.getInt("ai.ollama.edit_interval_seconds", 3)
}
func (c *Config) OllamaAutoPull() bool      { return c.getBool("ai.ollama.auto_pull", true) }
func (c *Config) OllamaMemLimitGB() float64 { return c.getFloat("ai.ollama.mem_limit_gb", 12) }

// ── AI: Online provider (nimo.yml: ai.online.* / ai.backend_emoji.*) ────────

func (c *Config) OnlineEnabled() bool      { return c.getBool("ai.online.enabled", false) }
func (c *Config) OnlineAutoFallback() bool { return c.getBool("ai.online.auto_fallback", true) }
func (c *Config) OnlineProvider() string   { return c.getString("ai.online.provider", "deepseek") }
func (c *Config) OnlineBaseURL() string {
	return c.getString("ai.online.base_url", "https://api.deepseek.com/v1")
}
func (c *Config) OnlineTemperature() float64 { return c.getFloat("ai.online.temperature", 0.0) }
func (c *Config) OnlineModelFast() string    { return c.getString("ai.online.models.fast", "") }
func (c *Config) OnlineModelDeep() string    { return c.getString("ai.online.models.deep", "") }

func (c *Config) BackendEmoji(backend string) string {
	return c.getString("ai.backend_emoji."+backend, "")
}

// NimoCooldownSeconds is the per-user minimum gap between /nimo (interactive)
// calls; a call inside the window gets a "slow down" reply instead of being
// processed.
func (c *Config) NimoCooldownSeconds() int { return c.getInt("nimo.cooldown_seconds", 5) }

// NimoOfflineCooldownSeconds is the same idea for /nimo --offline, which is
// far more expensive per call (up to background_timeout_seconds of Ollama
// time), so it defaults to a much longer window.
func (c *Config) NimoOfflineCooldownSeconds() int {
	return c.getInt("nimo.offline_cooldown_seconds", 60)
}

// ── Persona (nimo.yml: persona.*) ────────────────────────────────────────────

func (c *Config) PersonaNicknames() []string {
	if n := c.getStringSlice("persona.nicknames"); len(n) > 0 {
		return n
	}
	return []string{"Nihar"}
}

func (c *Config) PersonaFallback() string {
	return c.getString("persona.fallback", "You are Nimo, Nihar's warm AI companion. Plain text only.")
}

// ── Paths (omnimo.yml: paths.*) ──────────────────────────────────────────────

func (c *Config) NotesRoot() string { return c.getString("paths.notes_root", "/notes") }
func (c *Config) PersonaFile() string {
	return c.getString("paths.persona_file", "/notes/data/nimo.md")
}
func (c *Config) EventsFile() string { return c.getString("paths.events", "/notes/data/event.md") }
func (c *Config) PendingFile() string {
	return c.getString("paths.pending", "/notes/data/pending.json")
}
func (c *Config) NoteFile() string {
	return c.getString("paths.note_file", "/notes/data/notes.md")
}

// NotesDir is a directory (distinct from NoteFile's single running log)
// that /note --new / -n writes one fresh timestamped file per note into.
func (c *Config) NotesDir() string {
	return c.getString("paths.notes_dir", "/notes/data/notes")
}

// ── Context routing (nimo.yml: context.*) — for /nimo ──────────────────────

func (c *Config) ContextFiles() map[string]string {
	raw, _ := c.Get("context.files", nil).(map[string]any)
	out := map[string]string{}
	for k, v := range raw {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func (c *Config) ContextKeywords() map[string][]string {
	raw, _ := c.Get("context.keywords", nil).(map[string]any)
	out := map[string][]string{}
	for section, v := range raw {
		if list, ok := v.([]any); ok {
			kws := make([]string, 0, len(list))
			for _, item := range list {
				if s, ok := item.(string); ok {
					kws = append(kws, s)
				}
			}
			out[section] = kws
		}
	}
	return out
}

func (c *Config) ContextMaxChars() int { return c.getInt("context.max_chars", 1500) }

// ── Memory (nimo.yml: memory.*) ──────────────────────────────────────────────

func (c *Config) LTMFile() string {
	return c.getString("memory.ltm_file", "/notes/data/memory.jsonl")
}

// ── Events (omnimo.yml: events.*) ────────────────────────────────────────────

func (c *Config) EventDefault(field string) string {
	defaults := map[string]string{"status": "open", "frequency": "none", "priority": "medium"}
	return c.getString("events.defaults."+field, defaults[field])
}

func (c *Config) PendingTTLSeconds() int { return c.getInt("events.pending_ttl_seconds", 1800) }

// ── Downloads (omnimo.yml: download.*) ──────────────────────────────────────

func (c *Config) DownloadDir() string { return c.getString("download.dir", "/downloads") }
func (c *Config) DownloadJobsFile() string {
	return c.getString("download.jobs_file", "/notes/data/downloads.json")
}
func (c *Config) DownloadConcurrency() int { return c.getInt("download.concurrency", 2) }
func (c *Config) DownloadTimeoutSeconds() int {
	return c.getInt("download.timeout_seconds", 21600)
}
func (c *Config) DownloadProgressIntervalSeconds() int {
	return c.getInt("download.progress_interval_seconds", 30)
}

// DownloadRateLimitKBps caps bandwidth per job in KB/s; 0 means unlimited.
// Applied to wget/yt-dlp subprocess flags and the native downloader's own
// token-bucket throttle. transmission-cli has no reliable equivalent flag
// across versions, so torrent jobs are not rate-limited — see
// ARCHITECTURE.md.
func (c *Config) DownloadRateLimitKBps() int { return c.getInt("download.rate_limit_kbps", 0) }

// DownloadHistoryRetentionHours is how long a completed/failed/cancelled/
// interrupted job is kept around for /download --history before the
// periodic sweep prunes it. 0 disables pruning.
func (c *Config) DownloadHistoryRetentionHours() int {
	return c.getInt("download.history_retention_hours", 72)
}

// ── Reactions (omnimo.yml: reactions.*) ──────────────────────────────────────

func (c *Config) ReactionNimoAck() string { return c.getString("reactions.nimo_ack", "❤") }

func (c *Config) ReactionNote(kind string) string {
	defaults := map[string]string{"success": "👍", "failure": "👎"}
	return c.getString("reactions.note."+kind, defaults[kind])
}

func (c *Config) ReactionDownloadAck() string {
	return c.getString("reactions.download_ack", "👀")
}

func (c *Config) ReactionEvent(kind string) string {
	defaults := map[string]string{"success": "🎯", "failure": "🚫"}
	return c.getString("reactions.event."+kind, defaults[kind])
}

func (c *Config) ReactionOfflineAck() string { return c.getString("reactions.offline_ack", "🙈") }
func (c *Config) ReactionStatsAck() string   { return c.getString("reactions.stats_ack", "📊") }

// ── Message routing (omnimo.yml: message_routing) ───────────────────────────

// RoutingRule is one entry of message_routing in config.yml.
type RoutingRule struct {
	Pattern *regexp.Regexp
	Route   string
	Default bool
}

func (c *Config) MessageRouting() []RoutingRule {
	raw, _ := c.Get("message_routing", nil).([]any)
	rules := make([]RoutingRule, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if def, ok := m["default"].(string); ok {
			rules = append(rules, RoutingRule{Route: def, Default: true})
			continue
		}
		pat, _ := m["pattern"].(string)
		route, _ := m["route"].(string)
		flagsStr, _ := m["flags"].(string)
		reFlags := ""
		for _, f := range strings.Fields(strings.ReplaceAll(flagsStr, ",", " ")) {
			switch strings.ToUpper(f) {
			case "IGNORECASE", "I":
				reFlags += "i"
			case "MULTILINE", "M":
				reFlags += "m"
			case "DOTALL", "S":
				reFlags += "s"
			}
		}
		compiled := pat
		if reFlags != "" {
			compiled = "(?" + reFlags + ")" + pat
		}
		re, err := regexp.Compile(compiled)
		if err != nil {
			log.Printf("config: bad message_routing pattern %q: %v", pat, err)
			continue
		}
		rules = append(rules, RoutingRule{Pattern: re, Route: route})
	}
	return rules
}

// ── Help text (omnimo.yml: help_text) ───────────────────────────────────────

func (c *Config) HelpText() string {
	return strings.TrimSpace(c.getString("help_text", ""))
}

// ── Outbox (Kronos/omnimo-cli → Omnimo message folder, see internal/outbox
// and ARCHITECTURE.md's "Outbox contract" section) ──────────────────────

func (c *Config) OutboxDir() string { return c.getString("outbox.dir", "/notes/data/outbox") }

func (c *Config) OutboxPollSeconds() int { return c.getInt("outbox.poll_seconds", 5) }

// OutboxMaxAgeHours is how old an outbox message's `created` timestamp may
// be before it's considered stale and moved to outbox/failed/ instead of
// being delivered.
func (c *Config) OutboxMaxAgeHours() int { return c.getInt("outbox.max_age_hours", 24) }

// NotifyChatID is the numeric Telegram chat id that receives outbox
// messages (briefings, alerts, notices). It's env-driven like the other
// platform values in .env, even though it isn't a credential — it names a
// specific destination chat rather than a tunable default, so it doesn't
// belong in the version-controlled YAML.
func (c *Config) NotifyChatID() string { return os.Getenv("NOTIFY_CHAT_ID") }

// ── Briefing (nimo.yml — the AI-generated commentary on Kronos's morning
// agenda; see internal/outbox's briefing handling) ───────────────────────

func (c *Config) BriefingPrompt() string { return c.getString("briefing.prompt", "") }
