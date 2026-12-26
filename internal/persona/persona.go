// Package persona loads Nimo's persona text and builds the system prompt
// used for every AI call: persona + date/time + nickname + mood/streak
// reading + remembered long-term facts + optional routed context.
package persona

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/events"
)

type Persona struct {
	cfg    *config.Config
	events *events.Store
}

func New(cfg *config.Config, store *events.Store) *Persona {
	return &Persona{cfg: cfg, events: store}
}

// Load returns Nimo's persona text from <data>/persona/nimo.md (re-read on
// every call, so edits are live), falling back to the embedded default when
// the file is missing or empty.
func (p *Persona) Load() string {
	if data, err := os.ReadFile(p.cfg.NimoPersonaFile()); err == nil {
		if text := render(p.cfg, string(data)); text != "" {
			return text
		}
	}
	def, _ := Default(FileNimo)
	return render(p.cfg, def)
}

func timeOfDay(hour int) string {
	switch {
	case hour < 12:
		return "morning"
	case hour < 17:
		return "afternoon"
	case hour < 21:
		return "evening"
	default:
		return "night"
	}
}

func (p *Persona) randomNickname() string {
	names := p.cfg.PersonaNicknames()
	if len(names) == 0 {
		return p.cfg.UserName()
	}
	return names[rand.Intn(len(names))]
}

// Streak reports overdue active events and a consecutive-days-closed streak,
// used to color Nimo's mood.
type Streak struct {
	OverdueCount int
	StreakDays   int
}

func (p *Persona) computeStreak() Streak {
	data := p.events.LoadOrEmpty()
	today := time.Now()
	overdue := 0
	for _, e := range data.Active {
		if isOverdue(e, today) {
			overdue++
		}
	}

	closedDates := map[string]bool{}
	for _, e := range data.Closed {
		if e.Date != "" {
			closedDates[e.Date] = true
		}
	}
	streakDays := 0
	cursor := today
	for i := 0; i < 60; i++ {
		if !closedDates[cursor.Format("2006-01-02")] {
			break
		}
		streakDays++
		cursor = cursor.AddDate(0, 0, -1)
	}
	return Streak{OverdueCount: overdue, StreakDays: streakDays}
}

func isOverdue(e events.Event, today time.Time) bool {
	d, err := time.Parse("2006-01-02", e.Date)
	if err != nil {
		return false
	}
	return d.Before(stripTime(today)) && (e.Status == "open" || e.Status == "pending")
}

func stripTime(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

func (p *Persona) MoodLabel() string {
	s := p.computeStreak()
	switch {
	case s.OverdueCount >= 3:
		return "strict"
	case s.StreakDays >= 3:
		return "hyped"
	default:
		return "warm"
	}
}

// Fact is one long-term-memory entry: a durable preference/goal/struggle
// extracted from a past exchange.
type Fact struct {
	Timestamp string `json:"ts"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	Source    string `json:"source"`
}

func (p *Persona) AppendFact(key, value, source string) error {
	path := p.cfg.LTMFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("persona: creating dir for %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("persona: opening %s: %w", path, err)
	}
	defer f.Close()
	entry := Fact{Timestamp: time.Now().Format(time.RFC3339), Key: key, Value: value, Source: source}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	return err
}

// LoadFacts returns the most recent `limit` facts, newest first.
func (p *Persona) LoadFacts(limit int) []Fact {
	path := p.cfg.LTMFile()
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			lines = append(lines, line)
		}
	}

	var out []Fact
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		var fact Fact
		if err := json.Unmarshal([]byte(lines[i]), &fact); err == nil {
			out = append(out, fact)
		}
	}
	return out
}

// rules follow the persona in every prompt, whatever the persona file says:
// what the AI may claim. The code finds the user's things, the AI only words them.
const rules = `Rules:
- What you know about the user's own events and notes is only what stands under CONTEXT. If the answer is not there, say that you do not see it. Never invent an event, a date or a note.
- The dates under CONTEXT are already worked out. Use them as they are.
- You cannot save, change, delete, restart or deploy anything, and you never say that you did. For a new event the user writes for example "Dentist Friday 5pm", for a note "/note text".
`

// BuildSystemPrompt assembles the full system prompt for Ollama: persona,
// rules, date/time, nickname, mood reading, the last remembered facts, and
// optional extra context (events, notes).
func (p *Persona) BuildSystemPrompt(extraContext string) string {
	return p.prompt(extraContext, p.LoadFacts(3), true)
}

// BuildFactsPrompt is BuildSystemPrompt with more of the remembered facts.
func (p *Persona) BuildFactsPrompt(extraContext string, facts []Fact) string {
	return p.prompt(extraContext, facts, true)
}

// BuildOnlinePrompt is what the online AI is told: no remembered facts and no
// nickname. The caller gives it a context without notes.
func (p *Persona) BuildOnlinePrompt(extraContext string) string {
	return p.prompt(extraContext, nil, false)
}

func (p *Persona) prompt(extraContext string, facts []Fact, private bool) string {
	now := time.Now()
	streak := p.computeStreak()

	var b strings.Builder
	b.WriteString(p.Load())
	b.WriteString("\n\n" + rules + "\n")
	fmt.Fprintf(&b, "Current date: %s\n", now.Format("Monday, 02 January 2006"))
	fmt.Fprintf(&b, "Current time: %s (%s)\n", now.Format("15:04"), timeOfDay(now.Hour()))
	if private {
		fmt.Fprintf(&b, "Nickname to use today: %s\n", p.randomNickname())
	}
	fmt.Fprintf(&b, "Mood reading: %s (streak_days=%d, overdue=%d)\n",
		p.MoodLabel(), streak.StreakDays, streak.OverdueCount)

	if len(facts) > 0 {
		b.WriteString("--- REMEMBERED FACTS ---\n")
		for _, f := range facts {
			fmt.Fprintf(&b, "%s: %s\n", f.Key, f.Value)
		}
		b.WriteString("--- END FACTS ---\n")
	}

	if strings.TrimSpace(extraContext) != "" {
		b.WriteString("\n--- CONTEXT ---\n")
		b.WriteString(strings.TrimSpace(extraContext))
		b.WriteString("\n--- END CONTEXT ---\n")
	}

	return strings.TrimSpace(b.String())
}
