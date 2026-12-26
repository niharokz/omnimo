// Package config loads nimo.yml + omnimo.yml and exposes typed accessors,
// grouped by subsystem. Nothing outside this package touches the YAML map
// or os.Getenv.
//
// Rule of thumb: YAML holds behaviour (timeouts, reactions, routing); the
// environment (.env) holds everything secret or machine/person specific.
// Environment variables read here (full list with comments: .env.example):
//
//	Secrets:   TELEGRAM_BOT_TOKEN, NIMO_ONLINE_API_KEY, TROVE_TOKEN_OMNIMO
//	Identity:  ALLOWED_USERS (numeric ids only), NOTIFY_CHAT_ID, OMNIMO_USER_NAME, OMNIMO_USER_NICKNAMES
//	Models:    OLLAMA_MODEL_FAST, OLLAMA_MODEL_DEEP, OLLAMA_MAX_GB (override YAML)
//	Layout:    OMNIMO_DATA_DIR (container-internal data dir, default /data),
//	           OMNIMO_APPROVE_DIR (deploy approvals, default /approve),
//	           NIMO_CONFIG, OMNIMO_CONFIG (config file locations)
//
// Every data file lives under DataDir(); there are no per-file path keys.
package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is a loaded set of config files plus the secrets pulled from the
// environment. Safe for concurrent use; Reload() swaps the underlying map
// atomically.
//
// Since omnimo 0.2, config is split across two files — nimo.yml (AI/persona/
// memory/context, the "brain") and omnimo.yml (platform/paths/events/
// trove/reactions/stats/routing, the "chassis") — merged into one flat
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

// getAnySlice returns a YAML list as-is (items may be strings or numbers).
func (c *Config) getAnySlice(key string) []any {
	list, _ := c.Get(key, nil).([]any)
	return list
}

// envString returns the trimmed environment variable, or def when unset/blank.
func envString(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

// splitList splits a comma-separated env value, dropping blanks.
func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ── Secrets (env only) ───────────────────────────────────────────────────

func (c *Config) TelegramBotToken() string { return os.Getenv("TELEGRAM_BOT_TOKEN") }
func (c *Config) OnlineAPIKey() string     { return os.Getenv("NIMO_ONLINE_API_KEY") }

// allowedEntries is every raw entry from omnimo.yml's
// platform.telegram.allowed_users plus the ALLOWED_USERS env var.
func (c *Config) allowedEntries() []string {
	var out []string
	for _, v := range c.getAnySlice("platform.telegram.allowed_users") {
		out = append(out, strings.TrimSpace(fmt.Sprint(v)))
	}
	return append(out, splitList(os.Getenv("ALLOWED_USERS"))...)
}

// isNumericID reports whether s is a plain positive Telegram user id.
func isNumericID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// AllowedUsers is the set of numeric Telegram user ids allowed to use the
// bot. Usernames are ignored on purpose: a @handle can be changed and then
// claimed by someone else, a numeric id cannot.
func (c *Config) AllowedUsers() map[string]bool {
	out := map[string]bool{}
	for _, u := range c.allowedEntries() {
		if isNumericID(u) {
			out[u] = true
		}
	}
	return out
}

// IgnoredAllowedEntries lists configured entries that are not numeric ids.
func (c *Config) IgnoredAllowedEntries() []string {
	var out []string
	for _, u := range c.allowedEntries() {
		if u != "" && !isNumericID(u) {
			out = append(out, u)
		}
	}
	return out
}

// Validate fails loud (but not fatal) on obviously broken config. Call once at startup.
func (c *Config) Validate() {
	for _, u := range c.IgnoredAllowedEntries() {
		log.Printf("config: WARNING — allowed user %q ignored: only numeric Telegram user ids are accepted "+
			"(send the bot any message and read the id from the log)", u)
	}
	if len(c.AllowedUsers()) == 0 {
		log.Printf("config: WARNING — no allowed users configured; the bot will reject every user")
	}
	if c.OnlineEnabled() && c.OnlineAPIKey() == "" {
		log.Printf("config: WARNING — NIMO_ONLINE_API_KEY is not set, so the online AI is off: " +
			"every answer comes from Ollama")
	}
	if c.TroveToken() == "" {
		log.Printf("config: WARNING — TROVE_TOKEN_OMNIMO is not set — /download will answer " +
			"with an error until it is")
	}
}

// ── Platform (omnimo.yml: platform.*) ───────────────────────────────────────

func (c *Config) PlatformActive() string { return c.getString("platform.active", "telegram") }

// ── AI: Ollama (nimo.yml: ai.ollama.*) ──────────────────────────────────────

func (c *Config) OllamaHost() string { return c.getString("ai.ollama.host", "http://ollama:11434") }

// ModelFast / ModelDeep: OLLAMA_MODEL_FAST / OLLAMA_MODEL_DEEP in .env win
// over ai.ollama.models.* in nimo.yml, so switching a model is a one-line
// .env edit plus a restart (`omnimo models list` shows what is installed).
func (c *Config) ModelFast() string {
	return envString("OLLAMA_MODEL_FAST", c.getString("ai.ollama.models.fast", ""))
}
func (c *Config) ModelDeep() string {
	return envString("OLLAMA_MODEL_DEEP", c.getString("ai.ollama.models.deep", ""))
}
func (c *Config) InteractiveTimeoutSeconds() int {
	return c.getInt("ai.ollama.interactive_timeout_seconds", 300)
}
func (c *Config) BackgroundTimeoutSeconds() int {
	return c.getInt("ai.ollama.background_timeout_seconds", 900)
}
func (c *Config) OllamaEditIntervalSeconds() int {
	return c.getInt("ai.ollama.edit_interval_seconds", 3)
}
func (c *Config) OllamaAutoPull() bool { return c.getBool("ai.ollama.auto_pull", true) }

// OllamaMemLimitGB is the RAM cap of the ollama container. OLLAMA_MAX_GB in
// .env (the same value docker-compose uses for its mem_limit) wins over
// ai.ollama.mem_limit_gb. A model that needs more is neither pulled nor used.
func (c *Config) OllamaMemLimitGB() float64 {
	if v := envString("OLLAMA_MAX_GB", ""); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return f
		}
	}
	return c.getFloat("ai.ollama.mem_limit_gb", 6)
}

// OllamaMemoryPercent: Ollama starts only if the whole machine stays below
// this share of its memory with the model loaded. 100 = no such check.
func (c *Config) OllamaMemoryPercent() float64 {
	return min(max(c.getFloat("ai.ollama.memory_percent", 75), 10), 100)
}

// OllamaThreads is how many CPU cores one answer may use.
func (c *Config) OllamaThreads() int { return max(c.getInt("ai.ollama.threads", 3), 1) }

// OllamaKeepAlive is how long a model stays in memory after its last answer.
func (c *Config) OllamaKeepAlive() time.Duration {
	return time.Duration(max(c.getInt("ai.ollama.keep_alive_seconds", 120), 0)) * time.Second
}

// OllamaContextTokens is the size of the model's window: more needs more memory.
func (c *Config) OllamaContextTokens() int {
	return max(c.getInt("ai.ollama.context_tokens", 4096), 1024)
}

// ── AI: Online provider (nimo.yml: ai.online.* / ai.backend_emoji.*) ────────

// OnlineEnabled: questions of a person go to the online provider first. Off
// unless the config says so: nothing leaves the machine by itself.
func (c *Config) OnlineEnabled() bool { return c.getBool("ai.online.enabled", false) }

// OnlineReady reports whether there is an online provider to ask at all.
func (c *Config) OnlineReady() bool { return c.OnlineEnabled() && c.OnlineAPIKey() != "" }

// OnlineTimeoutSeconds is how long a person waits for it, before Ollama tries.
func (c *Config) OnlineTimeoutSeconds() int { return max(c.getInt("ai.online.timeout_seconds", 45), 1) }

// OnlineMaxTokens is the longest online answer, in tokens.
func (c *Config) OnlineMaxTokens() int { return max(c.getInt("ai.online.max_tokens", 1500), 100) }

// OnlineBudgetUSD is the most that one calendar month may cost. 0 = nothing.
func (c *Config) OnlineBudgetUSD() float64 { return c.getFloat("ai.online.budget_usd_per_month", 2) }

// OnlinePrice is the price in USD of a million tokens: input, cached, output.
// The defaults are DeepSeek's highest (its peak hours cost double).
func (c *Config) OnlinePrice(kind string) float64 {
	defaults := map[string]float64{"input": 0.30, "cached": 0.006, "output": 1.20}
	return c.getFloat("ai.online.usd_per_million."+kind, defaults[kind])
}

// PrivateWords: a question with one of them is answered by Ollama only.
func (c *Config) PrivateWords() []string {
	var out []string
	for _, v := range c.getAnySlice("ai.private_words") {
		if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c *Config) OnlineProvider() string { return c.getString("ai.online.provider", "deepseek") }
func (c *Config) OnlineBaseURL() string {
	return strings.TrimRight(c.getString("ai.online.base_url", "https://api.deepseek.com"), "/")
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

// ChatTurns and ChatMinutes: how many questions with their answers Nimo still
// knows, and for how long. In memory only; 0 turns = none.
func (c *Config) ChatTurns() int   { return max(c.getInt("nimo.chat_turns", 6), 0) }
func (c *Config) ChatMinutes() int { return max(c.getInt("nimo.chat_minutes", 60), 1) }

// ── Identity (env: who the bot talks to) ─────────────────────────────────

// UserName is how the persona files refer to the owner ({{user}}).
func (c *Config) UserName() string { return envString("OMNIMO_USER_NAME", "friend") }

// PersonaNicknames are the names Nimo may address the user by; one is picked
// per prompt. OMNIMO_USER_NICKNAMES (comma-separated) defaults to the user name.
func (c *Config) PersonaNicknames() []string {
	if n := splitList(os.Getenv("OMNIMO_USER_NICKNAMES")); len(n) > 0 {
		return n
	}
	return []string{c.UserName()}
}

// ── Data layout (env: OMNIMO_DATA_DIR) ───────────────────────────────────────
//
// One read-write directory holds everything Omnimo writes or shares with
// Kronos/Trove. Inside the container it is /data (docker-compose.yml mounts
// ${NOTE_PATH}/data there); file names are fixed, not configurable.

// DataDir is the container-internal data directory.
func (c *Config) DataDir() string { return envString("OMNIMO_DATA_DIR", "/data") }

// ApproveDir is the container-internal folder shared with relay (see
// internal/approve). Outside the data directory, which is synced.
func (c *Config) ApproveDir() string { return envString("OMNIMO_APPROVE_DIR", "/approve") }

func (c *Config) dataPath(parts ...string) string {
	return filepath.Join(append([]string{c.DataDir()}, parts...)...)
}

func (c *Config) EventsFile() string  { return c.dataPath("event.md") }      // shared with Kronos
func (c *Config) PendingFile() string { return c.dataPath("pending.json") }  // /event confirmations
func (c *Config) NoteFile() string    { return c.dataPath("notes.md") }      // /note appends here
func (c *Config) NotesDir() string    { return c.dataPath("notes") }         // /note --new files
func (c *Config) LTMFile() string     { return c.dataPath("memory.jsonl") }  // long-term facts
func (c *Config) SpendFile() string   { return c.dataPath("ai-usage.json") } // what the online AI cost this month
func (c *Config) OutboxDir() string   { return c.dataPath("outbox") }        // Kronos/Trove/CLI -> Omnimo

// PersonaDir holds the editable personality files (see internal/persona).
func (c *Config) PersonaDir() string { return c.dataPath("persona") }

// NimoPersonaFile is the AI persona: Nimo's system prompt.
func (c *Config) NimoPersonaFile() string { return filepath.Join(c.PersonaDir(), "nimo.md") }

// OmnimoVoiceFile is the bot voice: start/help/denied/error/slowdown texts.
func (c *Config) OmnimoVoiceFile() string { return filepath.Join(c.PersonaDir(), "omnimo.md") }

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

// ── Events (omnimo.yml: events.*) ────────────────────────────────────────────

func (c *Config) EventDefault(field string) string {
	defaults := map[string]string{"status": "open", "frequency": "none", "priority": "medium"}
	return c.getString("events.defaults."+field, defaults[field])
}

func (c *Config) PendingTTLSeconds() int { return c.getInt("events.pending_ttl_seconds", 1800) }

// ── Trove (omnimo.yml: trove.*) ─────────────────────────────────────────────
//
// /download is a thin front-end for Trove, the homelab downloader; Omnimo
// downloads nothing itself. See internal/trove.

// TroveURL is Trove's address on the shared Docker network (no Cloudflare hop).
func (c *Config) TroveURL() string { return c.getString("trove.url", "http://trove:8080") }

// TroveTimeoutSeconds bounds each request to Trove.
func (c *Config) TroveTimeoutSeconds() int { return c.getInt("trove.timeout_seconds", 20) }

// TroveToken is Omnimo's Bearer token for Trove. Secret: .env only, never
// YAML, and never logged.
func (c *Config) TroveToken() string { return strings.TrimSpace(os.Getenv("TROVE_TOKEN_OMNIMO")) }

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

func (c *Config) ReactionStatsAck() string { return c.getString("reactions.stats_ack", "📊") }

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

// ── Outbox (Kronos/omnimo-cli → Omnimo message folder, see internal/outbox
// and ARCHITECTURE.md's "Outbox contract" section) ──────────────────────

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
