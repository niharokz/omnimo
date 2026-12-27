package bot

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"gitlab.com/niharokz/omnimo/internal/events"
	"gitlab.com/niharokz/omnimo/internal/persona"
	"gitlab.com/niharokz/omnimo/internal/when"
)

// What Nimo knows of your things. Plain code finds the lines; the AI only
// words the answer. Events may go to the online AI (their title, date,
// repetition and priority, never their note). Notes, facts and the files of
// context.files stay on the server.

type known struct {
	events    []string // one line each
	askEvents bool     // the question is about events
	notes     []string
	askNotes  bool   // the question names notes
	about     string // the words that the notes were searched for
	facts     []persona.Fact
	files     string // context.files
}

func (k known) private() bool {
	return len(k.notes) > 0 || len(k.facts) > 0 || k.files != ""
}

const (
	maxEventLines = 30
	maxNoteLines  = 5
	noteFileBytes = 2 << 20 // of notes.md, its end
	noteFiles     = 300     // of the notes folder, the newest
)

var (
	eventWordRe = regexp.MustCompile(`(?i)\b(?:due|overdue|events?|appointments?|calendar|schedule|agenda|deadlines?|birthdays?|reminders?|tasks?|to-?dos?|upcoming|plans?|planned)\b`)
	mineRe      = regexp.MustCompile(`(?i)\b(?:i|my|me|we|our|what'?s on|what is on|anything)\b`)
	noteWordRe  = regexp.MustCompile(`(?i)\b(?:my|last|latest|recent|newest)\s+(?:\w+\s+)?notes?\b|\bnotes? (?:about|on|from|of|say)\b|\bin (?:the )?notes\b|\bi (?:\w+ )?(?:noted?|wr[oi]te|written|jot(?:ted)?)\b`)
	didIRe      = regexp.MustCompile(`(?i)\b(?:did|have|had) i\b`)
	rememberRe  = regexp.MustCompile(`(?i)\b(?:do you (?:still )?(?:remember|know)|you know about me|about me)\b`)
	myThingRe   = regexp.MustCompile(`(?i)\b(?:what|when|who|where|which|whose)(?:'s| is| are| was| were)? my\b`)
)

func (b *Bot) know(question string, now time.Time) known {
	var k known
	words := contentWords(question)

	from, to, span := when.Span(question, now)
	k.askEvents = eventWordRe.MatchString(question) || span && mineRe.MatchString(question)
	k.askNotes = noteWordRe.MatchString(question)
	if !k.askNotes || k.askEvents {
		k.events = eventLines(b.events.LoadOrEmpty(), words, k.askEvents, from, to, span, now)
	}
	switch {
	case k.askNotes:
		k.about = strings.Join(words, " ")
		k.notes = b.noteLines(words, from, to, span)
	case didIRe.MatchString(question) && len(words) > 0 && len(k.events) == 0:
		k.notes = b.noteLines(words, from, to, false)
	}
	if rememberRe.MatchString(question) {
		k.facts = b.persona.LoadFacts(10)
	} else if myThingRe.MatchString(question) && len(k.events) == 0 {
		for _, f := range b.persona.LoadFacts(200) {
			if hits(words, contentWords(f.Key+" "+f.Value)) > 0 && len(k.facts) < 5 {
				k.facts = append(k.facts, f)
			}
		}
	}
	k.files = b.gatherContext(question)
	return k
}

// public is the context for the online AI: events only.
func (k known) public() string {
	if len(k.events) > 0 {
		return "The user's events:\n" + strings.Join(k.events, "\n")
	}
	if k.askEvents {
		return "The user's events: none in these days."
	}
	return ""
}

// all is the context for Ollama.
func (k known) all() string {
	parts := []string{k.public()}
	if len(k.notes) > 0 {
		parts = append(parts, "The user's own notes that match:\n"+strings.Join(k.notes, "\n"))
	}
	parts = append(parts, k.files)
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

// found is what was found, for the user's eyes. Empty: nothing.
func (k known) found() string {
	var parts []string
	if len(k.notes) > 0 {
		parts = append(parts, "📝 In your notes:\n• "+strings.Join(k.notes, "\n• "))
	}
	if k.askEvents && len(k.events) > 0 {
		parts = append(parts, "📅 Your events:\n• "+strings.Join(k.events, "\n• "))
	}
	return strings.Join(parts, "\n\n")
}

// ── events ──────────────────────────────────────────────────────────────

// eventLines picks the events a question is about, as short lines for the AI.
func eventLines(data events.Data, words []string, asked bool, from, to time.Time, span bool, now time.Time) []string {
	today := when.Day(now)
	if !span { // "my events": what is overdue, and two weeks
		from, to = time.Time{}, today.AddDate(0, 0, 14)
	}
	type hit struct {
		day  string
		line string
	}
	var named, dated []hit
	add := func(e events.Event, closed bool) {
		d, err := time.ParseInLocation("2006-01-02", e.Date, now.Location())
		if err != nil {
			return
		}
		h := hit{e.Date, eventLine(e, d, now)}
		inSpan := !d.Before(from) && !d.After(to)
		switch {
		case hits(words, contentWords(e.Title+" "+e.Tags)) > 0:
			named = append(named, h)
		case closed || !asked:
		case inSpan, span && !from.After(today) && !to.Before(today) && d.Before(today): // overdue belongs to today
			dated = append(dated, h)
		}
	}
	for _, e := range data.Active {
		add(e, false)
	}
	// Closed ones only by their name, and only the last few.
	was := len(named)
	for _, e := range data.Closed {
		add(e, true)
	}
	old := named[was:]
	sort.SliceStable(old, func(i, j int) bool { return old[i].day > old[j].day })
	named = named[:was+min(len(old), 3)]

	var out []string
	all := append(named, dated...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].day < all[j].day })
	for _, h := range all[:min(len(all), maxEventLines)] {
		out = append(out, h.line)
	}
	if len(all) > maxEventLines {
		out = append(out, fmt.Sprintf("and %d more", len(all)-maxEventLines))
	}
	return out
}

func eventLine(e events.Event, d, now time.Time) string {
	s := fmt.Sprintf("%s (%s, %s): %s", d.Format("2 January 2006"), d.Format("Monday"), when.Away(d, now), oneLine(e.Title, 150))
	if e.Status == "closed" {
		return s + " [done]"
	}
	if d.Before(when.Day(now)) {
		s += " [overdue]"
	}
	if e.Frequency != "" && e.Frequency != "none" && e.Frequency != "once" {
		s += " [" + e.Frequency + "]"
	}
	if e.Priority == "high" {
		s += " [high priority]"
	}
	return s
}

// ── notes ───────────────────────────────────────────────────────────────

var noteStampRe = regexp.MustCompile(`^\S+ (\d{4}-\d{2}-\d{2}) \d{2}:\d{2}:\d{2}: `)

type note struct {
	day, text string
	score     int
}

// noteLines searches notes.md and the notes folder. Without a word to search
// for: the last ones, or those of the days that the question names.
func (b *Bot) noteLines(words []string, from, to time.Time, span bool) []string {
	var all []note
	take := func(text, day string) {
		for _, l := range strings.Split(text, "\n") {
			n := note{day: day, text: strings.TrimSpace(l)}
			if m := noteStampRe.FindStringSubmatch(l); m != nil {
				n.day, n.text = m[1], strings.TrimSpace(l[len(m[0]):])
			}
			if n.text == "" || strings.HasPrefix(n.text, "# Note — ") {
				continue
			}
			if len(words) > 0 {
				if n.score = hits(words, contentWords(n.text)); n.score == 0 {
					continue
				}
			} else if span && (n.day == "" || n.day < from.Format("2006-01-02") || n.day > to.Format("2006-01-02")) {
				continue
			}
			all = append(all, n)
		}
	}
	take(readTail(b.cfg.NoteFile(), noteFileBytes), "")
	files, _ := os.ReadDir(b.cfg.NotesDir())
	type file struct {
		path string
		at   time.Time
	}
	var list []file
	for _, f := range files {
		if i, err := f.Info(); err == nil && i.Mode().IsRegular() && strings.HasSuffix(f.Name(), ".md") {
			list = append(list, file{filepath.Join(b.cfg.NotesDir(), f.Name()), i.ModTime()})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].at.After(list[j].at) })
	for _, f := range list[:min(len(list), noteFiles)] {
		take(readTail(f.path, 64<<10), f.at.Format("2006-01-02"))
	}

	// The best match first, then the newest. A line with half the words of
	// the best one is only noise.
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].day > all[j].day
	})
	var out []string
	for _, n := range all {
		if len(out) == maxNoteLines || n.score*2 <= all[0].score && all[0].score > 1 {
			break
		}
		day := ""
		if d, err := time.Parse("2006-01-02", n.day); err == nil {
			day = d.Format("2 January 2006") + ": "
		}
		out = append(out, day+oneLine(n.text, 300))
	}
	return out
}

func readTail(path string, limit int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if i, err := f.Stat(); err == nil && i.Size() > limit {
		_, _ = f.Seek(-limit, io.SeekEnd)
	}
	data, _ := io.ReadAll(io.LimitReader(f, limit))
	return strings.ToValidUTF8(string(data), "")
}

func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > limit {
		return headBytes(s, limit) + "…"
	}
	return s
}

// ── words ───────────────────────────────────────────────────────────────

// noise is what a question is made of and says nothing about its subject.
var noise = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a about again all also am an and any anything are as ask at be been before
		but by can could date day days did do does due event events everything find for from get give had has have
		he her him his how i if in into is it its just know last list many me month more most my next no not note
		noted notes now of on one or our out over overdue please regarding remember reminder reminders say said
		say schedule search see she should show so some something soon task tasks tell than that the their them
		then there they thing things this those time to today todo tomorrow up upcoming us was we week weekend
		were what when where which who why will with would write written wrote year yesterday you your
		monday tuesday wednesday thursday friday saturday sunday appointment appointments calendar agenda
		deadline deadlines plan plans planned jotted down go going got make made need want`) {
		m[w] = true
	}
	return m
}()

// contentWords are the words that a text is about, in small letters.
func contentWords(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}) {
		if len(w) < 2 || noise[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

// hits counts the words of a question that a text has too.
func hits(question, text []string) int {
	n := 0
	for _, q := range question {
		for _, t := range text {
			if alike(q, t) {
				n++
				break
			}
		}
	}
	return n
}

// alike: the same word, or one is the other with a usual ending: bike and
// bikes, pay and paid is not.
func alike(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if a == b {
		return true
	}
	end, ok := strings.CutPrefix(b, a)
	if !ok || len(a) < 3 {
		return false
	}
	switch end {
	case "s", "es", "ing", "ed", "d", "er":
		return true
	}
	return false
}
