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

// One job is one message. relay writes a file <id>.card for each job and
// changes it while the job goes on; an offer or a question that belongs to the
// job names the card (card=<id>). Here is what the chat has of it: the message
// is edited in place, without a sound, and at the end it goes and one short
// new message comes. ARCHITECTURE.md, "Cards".
//
// Everything in here is only shown. When Telegram takes no edit, no delete or
// no reaction, relay does not notice, and the result still comes.

const (
	cardGap     = 5 * time.Second  // between two edits of one card, and two pictures
	stillAfter  = 10 * time.Minute // no moving pictures after Telegram said "too many requests"
	lastCall    = 5 * time.Minute  // before the end of a trial the question comes once more
	maxSay      = 4000             // UTF-16 units: longer is no card, it is sent like before
	buttonWords = "link|back|logs|offer"
)

var (
	whatRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z ,-]{0,60}$`)
	buttonRe = regexp.MustCompile(`^(` + buttonWords + `) ([a-z0-9][a-z0-9-]{0,39})$`)
	labels   = map[string]string{"link": "Download", "back": "Go back", "logs": "Logs", "offer": "Try again"}

	// The pictures of a card that works, one after the other: Telegram has no
	// moving emoji for a bot whose owner has no Premium, but an edit makes no sound.
	frames = map[string][]string{"test": {eTest, "🔬"}, "wait": {eWait, "⌛"}, "back": {eBack}}
	work   = []string{eBuild, "⚒️", "🛠️", "⚙️"}
)

type card struct {
	do, app, version, what, claude string
	step, steps                    int
	started                        time.Time
	usual                          time.Duration
	next                           []string

	end     string // "" = it goes on; good bad back warn = a new message; edit = this one changes; gone = nothing is left to say
	say, re string
	ended   time.Time
	about   []string // what went wrong: trouble.go
	slot    string   // what it is the last word about: results.go
	kb      *platform.Keyboard
}

// loadCard reads what relay says about one deploy: what runs, how it ended.
func loadCard(path string) (card, error) {
	kv, err := readLines(path)
	if err != nil {
		return card{}, err
	}
	k := card{do: last(kv, "do"), app: last(kv, "app"), version: last(kv, "version"), what: last(kv, "what"), started: unix(last(kv, "started")),
		end: last(kv, "end"), say: strings.Join(kv["say"], "\n"), re: last(kv, "re"), ended: unix(last(kv, "ended"))}
	if k.end != "" {
		if k.end != "gone" && strings.TrimSpace(k.say) == "" {
			return k, errors.New("an end without words")
		}
		k.kb = commandButtons(kv["button"])
		k.about = topics(kv["about"])
		if t := topics(kv["slot"]); t != nil {
			k.slot = t[0]
		}
		return k, nil
	}
	if k.do == "claude" {
		if k.claude = strings.TrimSpace(last(kv, "text")); k.claude == "" {
			return k, errors.New("no text")
		}
		return k, nil
	}
	if k.do == "offer" {
		return k, nil
	}
	if !appRe.MatchString(k.app) || (k.version != "" && !versionRe.MatchString(k.version)) || (k.what != "" && !whatRe.MatchString(k.what)) {
		return k, errors.New("not a card")
	}
	if w := last(kv, "wait"); w != "" {
		k.do, k.what = "wait", waitWord(w)
	}
	k.step, _ = strconv.Atoi(last(kv, "step"))
	k.steps, _ = strconv.Atoi(last(kv, "steps"))
	if s, err := strconv.Atoi(last(kv, "usual")); err == nil && s > 0 {
		k.usual = time.Duration(s) * time.Second
	}
	for _, n := range kv["next"] {
		if appRe.MatchString(n) && len(k.next) < 10 {
			k.next = append(k.next, n)
		}
	}
	return k, nil
}

// commandButtons: "link trove" → [ Download ]. A tap on it is the command
// /link trove, with all its checks; so it needs no code of its own.
func commandButtons(list []string) *platform.Keyboard {
	var row []platform.Button
	for _, b := range list {
		if m := buttonRe.FindStringSubmatch(b); m != nil && len(row) < 4 {
			b := platform.Button{Label: labels[m[1]], CallbackData: commandPrefix + m[1] + ":" + m[2]}
			if m[1] == "offer" || m[1] == "link" {
				b.Style = platform.Blue
			}
			row = append(row, b)
		}
	}
	if row == nil {
		return nil
	}
	return &platform.Keyboard{Rows: [][]platform.Button{row}}
}

// moves: something is being done, so its picture changes.
func (k card) moves() bool { return k.do != "claude" && k.do != "offer" && !k.started.IsZero() }

// text is the live card; silent says since when relay does not answer. frame
// is the number of the picture, 0 for a card that stands still.
func (k card) text(now time.Time, silent string, frame int) string {
	if k.do == "claude" {
		return eClaude + " Claude: " + k.claude
	}
	pictures := frames[k.do]
	if pictures == nil {
		pictures = work
	}
	out := []string{strings.TrimSpace(pictures[frame%len(pictures)] + " " + k.app + " " + k.version)}
	ran := now.Sub(k.started)
	line := k.what
	if k.steps > 0 && k.step > 0 && !k.started.IsZero() {
		part := float64(k.step-1) / float64(k.steps)
		if k.usual > 0 {
			part = ran.Seconds() / k.usual.Seconds()
		}
		line = fmt.Sprintf("%s %s · %d of %d", bar(part, frame), k.what, k.step, k.steps)
	}
	if line != "" {
		out = append(out, line)
	}
	switch {
	case silent != "" && k.do != "update": // an update stops relay for a moment
		out = append(out, eWarn+" "+silent)
	case !k.started.IsZero() && k.do != "wait":
		t := minutes(ran)
		if k.usual >= time.Minute {
			t += fmt.Sprintf(", usually about %d", int(k.usual.Minutes()+0.5))
			if ran < time.Minute {
				t += " min"
			}
		}
		out = append(out, t)
	}
	if len(k.next) > 0 {
		out = append(out, eWait+" next: "+strings.Join(k.next, ", "))
	}
	return strings.Join(out, "\n")
}

// held is what the chat has of one card. Its note answers/<id>.card outlives
// a restart: message=, as=, extra=.
type held struct {
	message string   // "" = none there
	as      string   // what it shows: "" the live card · the id of an offer · "end" the job is over
	extra   []string // messages that go with it: Details
	gone    bool     // you deleted it: a live card does not come back, an offer does
	text    string   // as last shown; empty after a restart
	at      time.Time
	frame   int  // which picture it shows
	newest  bool // of all jobs that run: only this one moves
	bad     bool // its file was no card, logged once
}

func (c *Courier) cardFile(id string) string { return filepath.Join(c.answers, id+".card") }

// held returns the card's place in the chat, after a restart from its note.
func (c *Courier) hold(id string) *held {
	h := c.cards[id]
	if h == nil {
		h = &held{}
		if kv, err := readLines(c.cardFile(id)); err == nil {
			h.as, h.gone = last(kv, "as"), last(kv, "gone") == "1"
			for _, m := range append(kv["message"], kv["extra"]...) {
				if _, err := strconv.Atoi(m); err != nil {
					continue
				}
				if h.message == "" && m == last(kv, "message") {
					h.message = m
				} else {
					h.extra = append(h.extra, m)
				}
			}
		}
		c.cards[id] = h
	}
	return h
}

func (c *Courier) keep(id string, h *held) {
	text := "v=1\nmessage=" + h.message + "\nas=" + h.as + "\n"
	if h.gone {
		text += "gone=1\n"
	}
	for _, m := range h.extra {
		text += "extra=" + m + "\n"
	}
	if err := writeAnswer(c.cardFile(id), text); err != nil {
		log.Printf("approve: the message of card %s could not be noted: %v", id, err)
	}
}

// byOffer finds the card that shows this offer now.
func (c *Courier) byOffer(id string) (string, *held) {
	for cid, h := range c.cards {
		if h.as == id {
			return cid, h
		}
	}
	return "", nil
}

// hasCards: is it a relay that writes cards. Without its word for it, the
// last answer counts.
func (c *Courier) hasCards() bool {
	if s, err := c.readStatus(); err == nil {
		c.newRelay = last(s.lines, "cards") == "1"
	}
	return c.newRelay
}

// hush: Telegram said "too many requests", or did not answer. Nothing is sent
// until then, and nothing is lost: each pass looks at what is there anew.
func (c *Courier) hush(err error, now time.Time) {
	d := platform.WaitFor(err)
	if d == 0 {
		d = retryAfter
	}
	c.stillUntil = now.Add(stillAfter)
	c.waitUntil = now.Add(d)
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func isGone(err error) bool {
	return platform.Refused(err) || strings.Contains(err.Error(), "message to edit not found") || strings.Contains(err.Error(), "message can't be edited")
}

// cardPass shows what changed in the cards, and does what is left to do for
// your commands. It runs each second.
func (c *Courier) cardPass(now time.Time) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("approve: panic: %v\n%s", r, debug.Stack())
		}
	}()
	c.mu.Lock()
	defer c.mu.Unlock()
	to := c.owner()
	if to == "" || now.Before(c.waitUntil) {
		return
	}
	c.commandPass(to, now)
	c.trialPass(to, now)
	s, err := c.readStatus()
	if err != nil || now.Before(c.waitUntil) {
		return
	}
	if c.troublePass(to); now.Before(c.waitUntil) {
		return
	}
	there := map[string]bool{}
	if c.hasCards() {
		if f := filepath.Join(c.answers, sinceFile); !exists(f) {
			_ = writeAnswer(f, strconv.FormatInt(c.since.Unix(), 10))
		}
		silent := ""
		if s.isStale(now) {
			silent = s.silentSince(now)
		}
		entries, err := os.ReadDir(c.offers)
		if err != nil {
			return
		}
		newest := c.newestCard(entries)
		for _, e := range entries {
			id, ok := strings.CutSuffix(e.Name(), ".card")
			if !ok || !idRe.MatchString(id) {
				continue
			}
			there[id] = true
			h := c.hold(id)
			h.newest = id == newest
			k, err := loadCard(filepath.Join(c.offers, e.Name()))
			if err != nil {
				if !h.bad && !os.IsNotExist(err) {
					h.bad = true
					log.Printf("approve: %s is not shown: %v", e.Name(), err)
				}
				continue
			}
			if err := c.showCard(to, id, k, h, now, silent); err != nil {
				log.Printf("approve: card %s: %v", id, err)
				c.hush(err, now)
				return
			}
		}
	} else if s.isStale(now) {
		return
	}
	c.dropCards(to, there)
}

// newestCard: the last job that runs. With several, only one moves, so that
// the edits stay far below Telegram's limit.
func (c *Courier) newestCard(entries []os.DirEntry) string {
	for i := len(entries) - 1; i >= 0; i-- {
		id, ok := strings.CutSuffix(entries[i].Name(), ".card")
		if !ok || !idRe.MatchString(id) || c.hold(id).gone {
			continue
		}
		if k, err := loadCard(filepath.Join(c.offers, entries[i].Name())); err == nil && k.end == "" && k.moves() {
			return id
		}
	}
	return ""
}

func (c *Courier) showCard(to, id string, k card, h *held, now time.Time, silent string) error {
	switch {
	case h.as == "end":
		c.empty(to, id, h, k.say)
		return nil
	case k.end != "":
		return c.endCard(to, id, k, h)
	case k.do == "offer" || h.gone:
		return nil // the offer itself is shown by pass
	case idRe.MatchString(h.as):
		if _, err := os.Lstat(filepath.Join(c.offers, h.as)); err == nil {
			return nil // relay has not taken the answer yet, or the question is open
		}
	case now.Sub(h.at) < cardGap:
		return nil
	}
	switch {
	case h.message == "" || h.as != "": // a new job begins with the first picture
		h.frame = 0
	case h.newest && silent == "" && now.After(c.stillUntil):
		h.frame++
	}
	text := k.text(now, silent, h.frame)
	if text == h.text && h.as == "" {
		return nil
	}
	if h.message == "" {
		msg, err := c.chat.SendText(to, text, nil, true)
		if err != nil {
			return err
		}
		h.message = msg.MessageID
	} else if err := c.chat.EditText(to, h.message, text, nil); err != nil {
		if !isGone(err) {
			return err
		}
		h.message, h.gone = "", true
	}
	h.as, h.text, h.at = "", text, now
	c.keep(id, h)
	return nil
}

// endCard: the result comes first and the card goes after it, so there is
// never a moment without either.
func (c *Courier) endCard(to, id string, k card, h *held) error {
	old := h.message
	if h.message == "" && !k.ended.IsZero() && k.ended.Before(c.since) {
		k.end = "gone" // from before this Omnimo knew cards: you got it as a message then
	}
	switch k.end {
	case "gone":
	case "edit": // a cancelled or expired question: no new message, no sound
		if h.message == "" {
			break
		}
		if err := c.chat.EditText(to, h.message, look(k.say, eBack), k.kb); err == nil {
			c.reply(k.re, h.message)
			c.result(to, h.message, k.slot)
			old = ""
		} else if !isGone(err) {
			return err
		}
	default:
		text := look(k.say, map[string]string{"good": eGood, "back": eBack, "warn": eWarn}[k.end])
		if k.end == "bad" {
			text = look(k.say, eBad)
		}
		msg, err := c.chat.SendText(to, text, k.kb, false)
		if err != nil {
			return err
		}
		log.Printf("approve: result %s (%s) is message %s", id, k.end, msg.MessageID)
		if k.end == "bad" || k.end == "back" {
			c.failed(msg.MessageID, k.about)
		}
		c.result(to, msg.MessageID, k.slot)
	}
	c.over(to, id, h, old, k.say)
	return nil
}

// over notes that the job has ended, and then takes its messages away. In
// this order: after a crash no result comes twice, and none of them is forgotten.
func (c *Courier) over(to, id string, h *held, old, say string) {
	h.as, h.message = "end", ""
	if old != "" {
		h.extra = append(h.extra, old)
	}
	c.keep(id, h)
	c.empty(to, id, h, say)
}

func (c *Courier) empty(to, id string, h *held, say string) {
	if len(h.extra) > 0 {
		h.extra = c.drop(to, h.extra, say)
		c.keep(id, h)
	}
}

// drop deletes messages. One that cannot be deleted at least does not say any
// longer that something runs. It returns those that are to be tried again.
func (c *Courier) drop(to string, messages []string, say string) (rest []string) {
	for _, m := range messages {
		if m == "" {
			continue
		}
		err := c.chat.DeleteMessage(to, m)
		if err == nil {
			continue
		}
		log.Printf("approve: %v", err)
		if !platform.Refused(err) {
			c.hush(err, time.Now())
			rest = append(rest, m)
			continue
		}
		if say == "" {
			say = eGood + " This is over."
		}
		if err := c.chat.EditText(to, m, headline(look(say, eGood)), nil); err != nil {
			log.Printf("approve: message %s stays as it is: %v", m, err)
		}
	}
	return rest
}

// dropCards: relay took a card away, or relay itself is an older one again.
func (c *Courier) dropCards(to string, there map[string]bool) {
	entries, _ := os.ReadDir(c.answers)
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".card"); ok && idRe.MatchString(id) && !there[id] {
			h := c.hold(id)
			if idRe.MatchString(h.as) { // a question of relay-updater outlives the card
				if _, err := os.Lstat(filepath.Join(c.offers, h.as)); err == nil {
					continue
				}
			}
			if h.message != "" {
				h.extra, h.message = append(h.extra, h.message), ""
			}
			if c.empty(to, id, h, ""); len(h.extra) > 0 {
				continue
			}
			_ = os.Remove(c.cardFile(id))
			delete(c.cards, id)
		}
	}
	for id := range c.cards {
		if !there[id] {
			if _, err := os.Lstat(c.cardFile(id)); os.IsNotExist(err) {
				delete(c.cards, id)
			}
		}
	}
}

// ── updates of relay and Omnimo ──────────────────────────────────────────

// isTrial: the question of relay-updater, an own program that knows no cards.
func (o offer) isTrial() bool { return o.kind == "confirm" && o.yes == "It works" }

// updateCard finds the live card of the update that such a question, or the
// message about its end, is about.
func (c *Courier) updateCard(app string) string {
	if !c.hasCards() {
		return ""
	}
	entries, _ := os.ReadDir(c.offers)
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".card")
		if !ok || !idRe.MatchString(id) {
			continue
		}
		if k, err := loadCard(filepath.Join(c.offers, e.Name())); err == nil && k.do == "update" && k.app == app && c.hold(id).as != "end" {
			return id
		}
	}
	return ""
}

func firstWord(s string) string { w, _, _ := strings.Cut(s, " "); return w }

// trialPass keeps the minutes in that question right.
func (c *Courier) trialPass(to string, now time.Time) {
	for id, t := range c.trials {
		o, err := c.load(id)
		if err != nil || c.answered[id] || o.isLate() {
			delete(c.trials, id)
			continue
		}
		text := o.words(now)
		if !t.again && o.expires.Sub(now) <= lastCall {
			if !c.askAgain(to, id, o, t, text, now) {
				return
			}
			continue
		}
		if text == t.text || now.Sub(t.at) < cardGap {
			continue
		}
		if err := c.chat.EditText(to, t.message, text, o.keyboard(id)); err != nil {
			if !isGone(err) {
				c.hush(err, now)
				return
			}
			delete(c.trials, id) // the buttons under the old one still work …
			if strings.Contains(err.Error(), "message to edit not found") {
				delete(c.shown, id) // … or you deleted it. It is still open, so it comes again
				_ = os.Remove(c.sentFile(id))
				if cid, h := c.byOffer(id); h != nil {
					h.message = ""
					c.keep(cid, h)
				}
			}
			continue
		}
		t.text, t.at = text, now
	}
}

// askAgain: a few minutes are left and there is no tap yet. The question comes
// once more, with a sound, and the first one goes. false: not now.
func (c *Courier) askAgain(to, id string, o offer, t *trial, text string, now time.Time) bool {
	msg, err := c.chat.SendText(to, text, o.keyboard(id), false)
	if err != nil {
		c.hush(err, now)
		return false
	}
	old := t.message
	t.message, t.text, t.at, t.again = msg.MessageID, text, now, true
	if err := writeAnswer(c.sentFile(id), msg.MessageID); err != nil {
		log.Printf("approve: %s was asked again, but that could not be noted: %v", id, err)
	}
	if cid, h := c.byOffer(id); h != nil {
		h.message, h.text, h.at = msg.MessageID, text, now
		h.extra = append(h.extra, c.drop(to, []string{old}, text)...)
		c.keep(cid, h)
	} else {
		c.drop(to, []string{old}, text)
	}
	return true
}
