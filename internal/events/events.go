// Package events owns the events YAML file end-to-end: load/split into
// active+closed, safe writes, fuzzy close-by-id-or-title, AI-assisted
// natural-language parsing, and pending-confirmation persistence.
//
// Since the Kronos/Natlas-v2 cutover, this file is **shared**: Kronos (the
// Go rewrite of Taskmaster) and Natlas v2 read and write the same path
// (`<data>/event.md`), each under the same
// `<events file>.lock` flock convention (internal/filelock) so none of the
// three ever overwrite each other's concurrent write.
//
// File format (single flat list, status drives active/closed) — this is
// the canonical schema shared across all three writers:
//
//	updated: 2026-07-15 02:25:09
//	events:
//	  - id: kebab-case-slug
//	    title: Human Readable Title
//	    date: 'YYYY-MM-DD'
//	    status: open        # open | pending | closed (anything != closed is active)
//	    frequency: none      # none | daily | weekly | monthly | quarterly | yearly
//	    priority: medium     # high | medium | low
//	    tags: running
//	    last_done: null
//	    note: null
//
// Normalization on write: "once" → "none" (frequency), "normal" → "medium"
// (priority), case-insensitive and trimmed. Only `id` is sanitized (as a
// lowercase kebab slug) — title/tags/note are left as-is on write, since
// yaml.Marshal already makes arbitrary text safe and other writers
// (Kronos, Natlas) may use characters a stricter filter would mangle.
// Unknown fields from other writers round-trip unchanged via Event.Extra.
//
// All mutating access goes through Store.write(), itself only ever called
// from inside the cross-process flock taken by the exported mutating
// methods (Append/Close/Edit) — nothing else touches the file. A failed
// Load() (missing file is fine; unreadable/invalid YAML is not) is
// propagated as an error by every mutating method instead of silently
// writing empty data over a corrupt-but-recoverable file — see Load's doc
// comment.
package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/filelock"
)

var (
	validStatus = map[string]bool{"open": true, "pending": true, "closed": true}
	idSlugRe    = regexp.MustCompile(`[^a-z0-9-]`)
)

// sanitizeID slugifies an event id: lowercase, [a-z0-9-] only. This is the
// only field still sanitized on write — see the package doc comment for
// why title/tags/note no longer are.
func sanitizeID(s string) string {
	return idSlugRe.ReplaceAllString(strings.ToLower(s), "")
}

var slugSepRe = regexp.MustCompile(`[^a-z0-9]+`)

// SlugID returns a usable event id: the sanitized id, else a slug of the
// title, else a timestamped fallback (e.g. for a non-Latin title). Never "".
func SlugID(id, title string) string {
	if s := strings.Trim(sanitizeID(strings.TrimSpace(id)), "-"); s != "" {
		return s
	}
	if s := strings.Trim(slugSepRe.ReplaceAllString(strings.ToLower(title), "-"), "-"); s != "" {
		return s
	}
	return "event-" + time.Now().Format("20060102-150405")
}

func cleanStatus(status, fallback string) string {
	if validStatus[status] {
		return status
	}
	return fallback
}

// normalizeFrequency maps the old "once" value to the canonical "none".
func normalizeFrequency(f string) string {
	if strings.EqualFold(strings.TrimSpace(f), "once") {
		return "none"
	}
	return f
}

// normalizePriority maps the old "normal" value to the canonical "medium".
func normalizePriority(p string) string {
	if strings.EqualFold(strings.TrimSpace(p), "normal") {
		return "medium"
	}
	return p
}

// Event is one entry in the events file. Extra holds any fields Kronos or
// Natlas may add that this version of Omnimo doesn't know about yet — kept
// via a yaml inline map so they round-trip unchanged instead of being
// silently dropped on the next write.
type Event struct {
	ID        string `yaml:"id" json:"id"`
	Title     string `yaml:"title" json:"title"`
	Date      string `yaml:"date" json:"date"`
	Status    string `yaml:"status" json:"status"`
	Frequency string `yaml:"frequency" json:"frequency"`
	Priority  string `yaml:"priority" json:"priority"`
	Tags      string `yaml:"tags,omitempty" json:"tags,omitempty"`
	LastDone  string `yaml:"last_done,omitempty" json:"last_done,omitempty"`
	Note      string `yaml:"note,omitempty" json:"note,omitempty"`

	Extra map[string]any `yaml:",inline" json:"-"`
}

// Data is events split into active (status != closed) and closed.
type Data struct {
	Active []Event
	Closed []Event
}

type Store struct {
	cfg       *config.Config
	pendingMu sync.Mutex // guards pending.json (handlers run in parallel)
}

func NewStore(cfg *config.Config) *Store { return &Store{cfg: cfg} }

type fileFormat struct {
	Updated string  `yaml:"updated"`
	Events  []Event `yaml:"events"`
}

// lockTimeout is how long a mutating call waits for the cross-process flock
// before giving up — matches the shared Kronos/Natlas convention.
const lockTimeout = 10 * time.Second

// BusyError is returned when the shared lock on the events file can't be
// acquired within lockTimeout — distinguished from a corrupt-file error
// (via errors.As) so callers can phrase the two differently: "busy, try
// again" vs. "has a problem, go fix it".
type BusyError struct{ File string }

func (e *BusyError) Error() string {
	return fmt.Sprintf("%s is busy — try again in a moment", e.File)
}

func (s *Store) busyError() error {
	return &BusyError{File: filepath.Base(s.cfg.EventsFile())}
}

// withLock takes the exclusive flock on "<events file>.lock" for the
// duration of fn — a whole read-modify-write cycle of a mutating method —
// so Omnimo, Kronos and Natlas v2 never interleave writes.
func (s *Store) withLock(fn func() error) error {
	unlock, err := filelock.Lock(s.cfg.EventsFile()+".lock", lockTimeout)
	if err != nil {
		if errors.Is(err, filelock.ErrTimeout) {
			return s.busyError()
		}
		return fmt.Errorf("%s lock has a problem: %w", filepath.Base(s.cfg.EventsFile()), err)
	}
	defer unlock()
	return fn()
}

// Load reads and splits the events file.
//
//   - Missing file: empty Data, nil error — first run is fine, nothing to
//     show yet.
//   - Unreadable or invalid YAML: empty Data, non-nil error. Callers that
//     only read (ListActiveText, persona's mood/streak) log it and treat
//     it as "no events", same as before. Callers that are about to WRITE
//     must propagate it and refuse to write — see the package doc comment
//     for why: a YAML typo made in Obsidian, or Natlas mid-edit, must never
//     turn into "the whole file got replaced with one event".
func (s *Store) Load() (Data, error) {
	name := filepath.Base(s.cfg.EventsFile())
	raw, err := os.ReadFile(s.cfg.EventsFile())
	if err != nil {
		if os.IsNotExist(err) {
			return Data{}, nil
		}
		return Data{}, fmt.Errorf("%s has a problem: %w", name, err)
	}
	var parsed fileFormat
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return Data{}, fmt.Errorf("%s has a problem: %w", name, err)
	}
	var active, closed []Event
	for _, e := range parsed.Events {
		if e.Status == "closed" {
			closed = append(closed, e)
		} else {
			active = append(active, e)
		}
	}
	return Data{Active: active, Closed: closed}, nil
}

// LoadOrEmpty is Load() for read-only callers that have always treated
// "can't read events" the same as "no events" — logged, not surfaced. Used
// by ListActiveText below, persona's mood/streak reading, and every other
// purely-display or purely-matching caller that must never block on, or
// surface, a corrupt file the way a write does.
func (s *Store) LoadOrEmpty() Data {
	data, err := s.Load()
	if err != nil {
		log.Printf("events: %v", err)
	}
	return data
}

// write rewrites the events file atomically via a temp file + fsync +
// rename, using yaml.Marshal (never hand-built strings — that's how the
// Python version's YAML-corruption bug happened). Callers must already
// hold the cross-process lock (see withLock) — write() itself does not
// lock.
func (s *Store) write(data Data) error {
	path := s.cfg.EventsFile()

	all := append(append([]Event{}, data.Active...), data.Closed...)

	// Defence in depth: never let a write replace a non-empty file with
	// zero events — the same rule Taskmaster has. A genuinely empty events
	// file is fine (e.g. after deleting the last event via Close/Delete),
	// but that path always has at least the closed one; this only catches
	// the case where something upstream handed write() a completely blank
	// Data by mistake.
	if len(all) == 0 {
		if existing, err := s.Load(); err == nil && (len(existing.Active)+len(existing.Closed) > 0) {
			return fmt.Errorf("events: refusing to write zero events over non-empty %s", path)
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	for i := range all {
		all[i].ID = sanitizeID(all[i].ID)
		all[i].Status = cleanStatus(all[i].Status, s.cfg.EventDefault("status"))
		all[i].Frequency = normalizeFrequency(all[i].Frequency)
		all[i].Priority = normalizePriority(all[i].Priority)
		if all[i].Priority == "" {
			all[i].Priority = s.cfg.EventDefault("priority")
		}
		if all[i].Frequency == "" {
			all[i].Frequency = s.cfg.EventDefault("frequency")
		}
	}

	out := fileFormat{Updated: time.Now().Format("2006-01-02 15:04:05"), Events: all}
	body, err := yaml.Marshal(out)
	if err != nil {
		return fmt.Errorf("events: marshaling: %w", err)
	}

	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("events: writing temp file: %w", err)
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		return fmt.Errorf("events: writing temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("events: fsyncing temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("events: closing temp file: %w", err)
	}
	return os.Rename(tmp, path)
}

// ListActiveText formats active events sorted by date, for /event --list.
// Read-only: a load error is logged and treated as no events.
func (s *Store) ListActiveText() string {
	data := s.LoadOrEmpty()
	if len(data.Active) == 0 {
		return "No active events."
	}
	sort.Slice(data.Active, func(i, j int) bool { return data.Active[i].Date < data.Active[j].Date })

	today := time.Now().Format("2006-01-02")
	var b strings.Builder
	for _, e := range data.Active {
		tag := ""
		if e.Tags != "" {
			tag = fmt.Sprintf(" [%s]", e.Tags)
		}
		flag := ""
		if e.Priority == "high" {
			flag = " ⚡"
		}
		past := ""
		if e.Date < today {
			past = " ✓"
		}
		fmt.Fprintf(&b, "%s  %s%s%s%s\n   └─ id: %s\n", e.Date, e.Title, tag, flag, past, e.ID)
	}
	return strings.TrimRight(b.String(), "\n")
}

// Append adds a new event. Fails without writing if the file can't be
// loaded (see Load), or if the shared lock can't be acquired.
func (s *Store) Append(e Event) error {
	return s.withLock(func() error {
		data, err := s.Load()
		if err != nil {
			return err
		}
		// Every event gets a non-empty id that no other event has.
		taken := map[string]bool{}
		for _, x := range append(append([]Event{}, data.Active...), data.Closed...) {
			taken[x.ID] = true
		}
		base := SlugID(e.ID, e.Title)
		e.ID = base
		for n := 2; taken[e.ID]; n++ {
			e.ID = fmt.Sprintf("%s-%d", base, n)
		}
		data.Active = append(data.Active, e)
		return s.write(data)
	})
}

// HasActive reports whether an active event has exactly this id.
func (s *Store) HasActive(id string) bool {
	if id == "" {
		return false
	}
	for _, e := range s.LoadOrEmpty().Active {
		if e.ID == id {
			return true
		}
	}
	return false
}

// Close moves an event from active to closed by exact id, or a
// case-insensitive substring match against id/title. closedID == "" with a
// nil error means "not found" (not a failure); a non-nil error means the
// load or write itself failed and nothing was changed. An empty query
// never matches.
func (s *Store) Close(idOrTitle string) (closedID string, err error) {
	return s.closeMatch(idOrTitle, true)
}

// CloseExact closes only the event whose id is exactly id — used for
// button taps and AI-staged deletes, where a loose match could hit the
// wrong event.
func (s *Store) CloseExact(id string) (closedID string, err error) {
	return s.closeMatch(id, false)
}

// closeMatch closes the open event with this id or title and returns its id.
func (s *Store) closeMatch(idOrTitle string, fuzzy bool) (closedID string, err error) {
	if strings.TrimSpace(idOrTitle) == "" {
		return "", nil
	}
	err = s.withLock(func() error {
		data, loadErr := s.Load()
		if loadErr != nil {
			return loadErr
		}
		idx := -1
		for i, e := range data.Active {
			if e.ID == idOrTitle {
				idx = i
				break
			}
		}
		if idx == -1 && fuzzy {
			needle := strings.ToLower(strings.TrimSpace(idOrTitle))
			for i, e := range data.Active {
				if strings.Contains(strings.ToLower(e.ID), needle) || strings.Contains(strings.ToLower(e.Title), needle) {
					idx = i
					break
				}
			}
		}
		if idx == -1 {
			return nil // not found — not an error, closedID stays ""
		}

		target := data.Active[idx]
		target.Status = "closed"
		data.Active = append(data.Active[:idx], data.Active[idx+1:]...)
		data.Closed = append(data.Closed, target)
		if writeErr := s.write(data); writeErr != nil {
			return writeErr
		}
		closedID = target.ID
		return nil
	})
	return closedID, err
}

// In this schema "delete" means "move to closed" (there is no hard
// delete), so deletes go through Close / CloseExact.

// Edit changes one field of an event.
func (s *Store) Edit(id, field, value string) error {
	if field == "status" && !validStatus[value] {
		return fmt.Errorf("events: invalid status %q", value)
	}
	if id == "" {
		return fmt.Errorf("events: no event id given")
	}
	return s.withLock(func() error {
		data, err := s.Load()
		if err != nil {
			return err
		}
		for i := range data.Active {
			if data.Active[i].ID != id {
				continue
			}
			switch field {
			case "title":
				data.Active[i].Title = value
			case "date":
				data.Active[i].Date = value
			case "status":
				data.Active[i].Status = value
			case "frequency":
				data.Active[i].Frequency = value
			case "priority":
				data.Active[i].Priority = value
			case "tags":
				data.Active[i].Tags = value
			case "note":
				data.Active[i].Note = value
			case "last_done":
				data.Active[i].LastDone = value
			default:
				return fmt.Errorf("events: unknown field %q", field)
			}
			return s.write(data)
		}
		return fmt.Errorf("events: id %q not found", id)
	})
}

// FormatPreview shows an event to a person, before it is saved.
func (s *Store) FormatPreview(e Event) string {
	var b strings.Builder
	b.WriteString("📅 " + e.Title)
	if d, err := time.Parse("2006-01-02", e.Date); err == nil {
		b.WriteString("\n" + d.Format("Monday, 2 January 2006"))
	} else {
		b.WriteString("\n" + e.Date)
	}
	if f := normalizeFrequency(e.Frequency); f != "" && f != "none" {
		b.WriteString("\nRepeats: " + f)
	}
	if p := normalizePriority(e.Priority); p != "" && p != "medium" {
		b.WriteString("\nPriority: " + p)
	}
	if e.Tags != "" {
		b.WriteString("\nTags: " + e.Tags)
	}
	if e.Note != "" {
		b.WriteString("\nNote: " + e.Note)
	}
	return b.String()
}

// ── Pending confirmations (add/edit/delete staged by a message, saved or
// discarded with the buttons, /event --confirm or --cancel) ─────────────

// PendingIntent is a staged event mutation awaiting confirmation.
type PendingIntent struct {
	Action    string `json:"action"` // add | edit | delete
	ID        string `json:"id,omitempty"`
	Field     string `json:"field,omitempty"`
	Value     string `json:"value,omitempty"`
	Event     Event  `json:"event,omitempty"`
	CreatedAt int64  `json:"created_at"`
	Token     string `json:"token,omitempty"` // of the buttons under its preview
	Said      string `json:"said,omitempty"`  // the plain message it was read from; empty for a command
}

// LoadPending reads pending.json; callers hold pendingMu.
func (s *Store) LoadPending() map[string]PendingIntent {
	raw, err := os.ReadFile(s.cfg.PendingFile())
	if err != nil {
		return map[string]PendingIntent{}
	}
	var out map[string]PendingIntent
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]PendingIntent{}
	}
	return out
}

func (s *Store) SavePending(pending map[string]PendingIntent) error {
	path := s.cfg.PendingFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// SetPending stages a change; one per user, a newer one takes its place.
func (s *Store) SetPending(userID string, intent PendingIntent) error {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	pending := s.LoadPending()
	intent.CreatedAt = time.Now().Unix()
	pending[userID] = intent
	return s.SavePending(pending)
}

// PopPending takes the staged change, whatever preview it had.
func (s *Store) PopPending(userID string) (PendingIntent, bool) {
	return s.popPending(userID, func(PendingIntent) bool { return true })
}

// PopPendingToken takes it only if token is of its own preview: the buttons
// of an older one do nothing.
func (s *Store) PopPendingToken(userID, token string) (PendingIntent, bool) {
	return s.popPending(userID, func(i PendingIntent) bool { return token != "" && i.Token == token })
}

func (s *Store) popPending(userID string, mine func(PendingIntent) bool) (PendingIntent, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	pending := s.LoadPending()
	intent, ok := pending[userID]
	if ok && !mine(intent) {
		return PendingIntent{}, false
	}
	if ok {
		delete(pending, userID)
		_ = s.SavePending(pending)
	}
	if ok && s.cfg.PendingTTLSeconds() > 0 {
		if time.Now().Unix()-intent.CreatedAt > int64(s.cfg.PendingTTLSeconds()) {
			return PendingIntent{}, false
		}
	}
	return intent, ok
}
