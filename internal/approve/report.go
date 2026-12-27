package approve

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// What relay is doing, as it writes it into the offers folder: one file per
// deploy (<id>.progress) and .status. Both are read here and shown; nothing
// goes back. Lines this version does not know are skipped.

const (
	staleAfter  = 60 * time.Second // relay writes a time stamp every few seconds
	editGap     = 3 * time.Second  // between two edits, whatever changes
	timeRefresh = 15 * time.Second // when only the time in the message changes
	maxReport   = 16 << 10
)

var (
	appRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	versionRe = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,40}$`)
	stepRe    = regexp.MustCompile(`^[a-z][a-z ]{0,30}$`)
	untilRe   = regexp.MustCompile(`^until-([0-2][0-9]:[0-5][0-9])$`)
)

// readLines reads a key=value file; a key may come more than once.
func readLines(path string) (map[string][]string, error) {
	data, err := readSmall(path, maxReport)
	if err != nil {
		return nil, err
	}
	kv := map[string][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			kv[k] = append(kv[k], v)
		}
	}
	if last(kv, "v") != "1" {
		return nil, errors.New("not version 1")
	}
	return kv, nil
}

func last(kv map[string][]string, key string) string {
	if v := kv[key]; len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

func unix(s string) time.Time {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0)
	}
	return time.Time{}
}

// took is a duration as relay prints it: 52s, 1m 40s, 1h 05m.
func took(d time.Duration) string {
	s := max(int(d.Seconds()), 0)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %02dm", s/3600, s/60%60)
}

// ── .status ──────────────────────────────────────────────────────────────

type status struct {
	at    time.Time
	zone  *time.Location // the host's: Omnimo's image has no time zone data
	lines map[string][]string
}

func (c *Courier) readStatus() (status, error) {
	kv, err := readLines(filepath.Join(c.offers, ".status"))
	if err != nil {
		return status{}, err
	}
	s := status{at: unix(last(kv, "time")), zone: time.Local, lines: kv}
	if t, err := time.Parse("-0700", last(kv, "zone")); err == nil {
		_, off := t.Zone()
		s.zone = time.FixedZone("", off)
	}
	return s, nil
}

func (s status) isStale(now time.Time) bool {
	age := now.Sub(s.at)
	return age > staleAfter || age < -staleAfter
}

// day is "today 08:31", "yesterday 08:31" or "26 Dec 08:31", on the host's clock.
func (s status) day(t, now time.Time) string {
	t, now = t.In(s.zone), now.In(s.zone)
	switch t.Format(time.DateOnly) {
	case now.Format(time.DateOnly):
		return t.Format("today 15:04")
	case now.AddDate(0, 0, -1).Format(time.DateOnly):
		return t.Format("yesterday 15:04")
	}
	return t.Format("2 Jan 15:04")
}

func (s status) silentSince(now time.Time) string {
	return "Relay does not answer since " + strings.TrimPrefix(s.day(s.at, now), "today ")
}

// deploys reports whether a deploy changes something on the host right now.
func (s status) deploys(now time.Time) bool {
	for _, l := range s.lines["now"] {
		if strings.HasPrefix(l, "deploy ") && !s.isStale(now) {
			return true
		}
	}
	return false
}

// words splits a line into n words (the last one may have spaces) and checks
// the app and version in it, which are at i and i+1.
func words(line string, n, i int) []string {
	w := strings.SplitN(line, " ", n)
	if len(w) != n || !appRe.MatchString(w[i]) || !versionRe.MatchString(w[i+1]) {
		return nil
	}
	return w
}

func (s status) text(now time.Time) string {
	var out []string
	if s.isStale(now) {
		out = append(out, eWarn+" "+s.silentSince(now))
		for _, l := range s.lastLines(now) {
			out = append(out, strings.Replace(l, "Last", "Last known", 1))
		}
		return strings.Join(out, "\n")
	}
	for _, l := range s.lines["now"] {
		if t := s.nowLine(l, now); t != "" {
			if out = append(out, "Now: "+t); len(out) == 1 {
				out[0] = eBuild + " " + out[0]
				if strings.HasPrefix(l, "test ") {
					out[0] = eTest + " Now: " + t
				}
			}
		}
	}
	if len(out) == 0 {
		out = append(out, eGood+" Now: nothing is running")
	}
	var waits []string
	for _, l := range s.lines["wait"] {
		if w := words(l, 3, 1); w != nil {
			waits = append(waits, w[1]+" "+w[2]+" ("+waitWord(w[0])+")")
		}
	}
	if len(waits) == 0 {
		waits = []string{"nothing"}
	}
	out = append(out, "Waiting: "+strings.Join(waits, ", "))
	return strings.Join(append(out, s.lastLines(now)...), "\n")
}

func (s status) nowLine(l string, now time.Time) string {
	if w := words(l, 5, 1); w != nil && w[0] == "deploy" && stepRe.MatchString(w[4]) {
		return fmt.Sprintf("deploying %s %s (%s, %s)", w[1], w[2], w[4], took(now.Sub(unix(w[3]))))
	}
	w := words(l, 4, 1)
	if w == nil {
		return ""
	}
	verb := map[string]string{"test": "testing", "build": "building", "image": "building the image of"}[w[0]]
	if verb == "" {
		return ""
	}
	what := strings.TrimSuffix(w[1]+" "+w[2], " -") // "-": relay does not know the version
	return fmt.Sprintf("%s %s (%s)", verb, what, took(now.Sub(unix(w[3]))))
}

func (s status) lastLines(now time.Time) []string {
	var out []string
	if w := words(last(s.lines, "last"), 4, 0); w != nil {
		if r := map[string]string{"live": "live", "back": "went back", "stopped": "not deployed", "cut": "cut off"}[w[2]]; r != "" {
			out = append(out, fmt.Sprintf("Last: %s %s, %s, %s", w[0], w[1], r, s.day(unix(w[3]), now)))
		}
	}
	if w := words(last(s.lines, "test"), 4, 0); w != nil && stepRe.MatchString(w[2]) {
		r := w[2]
		if v := map[string]string{"success": "passed", "timeout": "out of time", "oom": "out of memory"}[r]; v != "" {
			r = v
		}
		out = append(out, fmt.Sprintf("Last test: %s %s, %s, %s", w[0], w[1], r, s.day(unix(w[3]), now)))
	}
	return out
}

// waitWord says what an approved deploy, an offer or a tap waits for.
func waitWord(w string) string {
	if m := untilRe.FindStringSubmatch(w); m != nil {
		return "waiting until " + m[1]
	}
	if s := map[string]string{
		"offer": "your answer", "tap": "your tap, after what runs now", "start": "starting",
		"test": "waiting for a test", "build": "waiting for a build", "deploy": "waiting for another deploy",
	}[w]; s != "" {
		return s
	}
	return "waiting"
}

// Status answers /status in plain code, without the AI. false: this person,
// or this chat, may not see it.
func (c *Courier) Status(u platform.Update) bool {
	if c == nil || !c.mine(u.UserID, u.ChatID, u.Private) {
		return false
	}
	text := eWarn + " Relay does not say what it does. Is relay-approve on, and new enough?"
	if s, err := c.readStatus(); err == nil {
		text = s.text(time.Now())
	} else if !os.IsNotExist(err) {
		log.Printf("approve: .status: %v", err)
	}
	c.answerNow(u, text, time.Now())
	return true
}

// ── <id>.progress ────────────────────────────────────────────────────────

type progress struct {
	app, version, wait, result string
	undo                       bool
	steps                      []string
	step                       int
	started, ended             time.Time
}

func loadProgress(path string) (progress, error) {
	kv, err := readLines(path)
	if err != nil {
		return progress{}, err
	}
	p := progress{
		app: last(kv, "app"), version: last(kv, "version"), wait: last(kv, "wait"), result: last(kv, "result"),
		undo: last(kv, "doing") == "undo", started: unix(last(kv, "started")), ended: unix(last(kv, "ended")),
	}
	if !appRe.MatchString(p.app) || !versionRe.MatchString(p.version) {
		return p, errors.New("no app or version")
	}
	if s := last(kv, "steps"); s != "" {
		p.steps = strings.Split(s, "|")
	}
	if len(p.steps) > 20 {
		return p, errors.New("too many steps")
	}
	for _, s := range p.steps {
		if !stepRe.MatchString(s) {
			return p, errors.New("not a step")
		}
	}
	p.step, _ = strconv.Atoi(last(kv, "step"))
	return p, nil
}

// text is the message; silent is what to say instead of the time when relay
// does not answer ("" = it does).
func (p progress) text(now time.Time, silent string) string {
	head := p.app + " " + p.version + " · "
	switch {
	case (p.app == "relay" || p.app == "omnimo") && p.result == "stopped" && p.started.IsZero():
		// a relay before 1.2.0 ends it when it hands the update to relay-updater
		return eBuild + " " + p.app + " " + p.version + " is handed over to be put in. What becomes of it comes as a message."
	case p.result != "":
		word := map[string]string{"live": "live", "back": "went back", "stopped": "not deployed", "cut": "cut off"}[p.result]
		e := map[string]string{"live": eGood, "back": eBack, "stopped": eBad, "cut": eBad}[p.result]
		if word == "" {
			word, e = "ended", eGood
		}
		head = e + " " + head + word
		if !p.started.IsZero() && !p.ended.IsZero() {
			head += " · " + took(p.ended.Sub(p.started))
		}
	case silent != "":
		return eWarn + " " + head + silent
	case p.started.IsZero():
		return eWait + " " + head + waitWord(p.wait)
	case p.undo:
		head = eBack + " " + head + "going back · " + took(now.Sub(p.started))
	default:
		head = eBuild + " " + head + "deploying · " + took(now.Sub(p.started))
	}
	if p.started.IsZero() {
		return head
	}
	out := []string{head}
	for i, s := range p.steps {
		mark := "·"
		switch n := i + 1; {
		case p.result == "live" || n < p.step:
			mark = "✓"
		case n == p.step && (p.undo || p.result != ""):
			mark = "✗"
		case n == p.step:
			mark = "▸"
		}
		out = append(out, mark+" "+s)
	}
	return strings.Join(out, "\n")
}

// state is what is worth an edit of its own: everything but the time.
func (p progress) state(silent string) string { return p.text(p.started, silent) }

// live is what this process knows about one progress message.
type live struct {
	message     string // its id in the chat
	text, state string // as last shown; empty after a restart
	at          time.Time
	gone        bool // you deleted it
}

func (c *Courier) progressFile(id string) string { return filepath.Join(c.answers, id+".progress") }

// progressPass sends or edits at most one message. It runs on a goroutine of
// its own and shares nothing with offers and taps: neither waits for the
// other, and relay waits for none of this.
func (c *Courier) progressPass(now time.Time) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("approve: panic: %v\n%s", r, debug.Stack())
		}
	}()
	to := c.owner()
	entries, err := os.ReadDir(c.offers)
	if err != nil || to == "" {
		return
	}
	if s, err := c.readStatus(); err == nil && last(s.lines, "cards") == "1" {
		return // its jobs are cards (card.go)
	}
	silent := ""
	if s, err := c.readStatus(); err == nil && s.isStale(now) {
		silent = s.silentSince(now)
		silent = strings.ToLower(silent[:1]) + silent[1:]
	}
	there := map[string]bool{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".progress")
		if !ok || !idRe.MatchString(id) {
			continue
		}
		there[id] = true
		if now.Before(c.editWait) || now.Sub(c.lastEdit) < editGap {
			continue
		}
		p, err := loadProgress(filepath.Join(c.offers, e.Name()))
		if err != nil {
			if !c.badProgress[id] && !os.IsNotExist(err) {
				c.badProgress[id] = true
				log.Printf("approve: %s is not shown: %v", e.Name(), err)
			}
			continue
		}
		sent, err := c.showProgress(to, id, p, now, silent)
		if sent {
			c.lastEdit = now
		}
		if err != nil {
			log.Printf("approve: progress of %s: %v", id, err)
			c.editWait = now.Add(retryAfter)
		}
	}
	c.tidyProgress(there)
}

// showProgress sends the progress message, or edits the one that is there.
func (c *Courier) showProgress(to, id string, p progress, now time.Time, silent string) (sent bool, err error) {
	l := c.live[id]
	if l == nil {
		l = &live{}
		if data, err := readSmall(c.progressFile(id), 32); err == nil {
			if _, err := strconv.Atoi(string(data)); err == nil {
				l.message = string(data)
			}
		}
		c.live[id] = l
	}
	text, state := p.text(now, silent), p.state(silent)
	switch {
	case l.gone || text == l.text:
		return false, nil
	case l.message == "" && p.result != "":
		return false, nil // over before it was ever shown: the result has its own message
	case l.message == "":
		note, err := os.CreateTemp(c.answers, ".progress-*") // not remembered: a second message after a restart
		if err != nil {
			return false, err
		}
		defer os.Remove(note.Name())
		defer note.Close()
		msg, err := c.chat.SendText(to, text, nil, true)
		if err != nil {
			return true, err
		}
		l.message = msg.MessageID
		if _, err = note.WriteString(msg.MessageID); err == nil {
			err = os.Rename(note.Name(), c.progressFile(id))
		}
		if err != nil {
			log.Printf("approve: the message of %s could not be noted: %v", id, err)
		}
	case state == l.state && now.Sub(l.at) < timeRefresh:
		return false, nil
	default:
		if err := c.chat.EditText(to, l.message, text, nil); err != nil {
			if isGone(err) {
				l.gone = true
				return true, nil
			}
			return true, err
		}
	}
	l.text, l.state, l.at = text, state, now
	return true, nil
}

func (c *Courier) tidyProgress(there map[string]bool) {
	entries, _ := os.ReadDir(c.answers)
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".progress"); ok && idRe.MatchString(id) && !there[id] {
			_ = os.Remove(c.progressFile(id))
		}
	}
	for id := range c.live {
		if !there[id] {
			delete(c.live, id)
		}
	}
	for id := range c.badProgress {
		if !there[id] {
			delete(c.badProgress, id)
		}
	}
}
