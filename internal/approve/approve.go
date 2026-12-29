// Package approve shows relay's deploy offers in Telegram and passes the
// owner's tap back to relay. relay (a separate program on the host) decides
// and deploys; this package only shows relay's words (look.go says how), and
// writes one small answer file per tap. A job is one message: card.go.
//
// It is plain code on purpose: it imports no AI package, and the AI has no
// way in. An approval is a button tap, checked here, before any other
// callback is looked at (bot.handleCallback). See ARCHITECTURE.md,
// "Deploy approvals", for the folder contract; relay is coded against it.
package approve

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/platform"
)

const (
	sinceFile  = ".cards"
	prefix     = "rl:" // callback data: rl:<id>:<d|c|i>:<code>, 57 of Telegram's 64 bytes
	oneMessage = 4000  // bytes; longer Details come as a file
	maxText    = 64 << 10
	maxChanges = 20 << 20
	retryAfter = 30 * time.Second // after Telegram did not take a message
)

var (
	idRe   = regexp.MustCompile(`^[0-9]{19}$`)
	codeRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	dataRe = regexp.MustCompile(`^rl:([0-9]{19}):([dci]):([0-9a-f]{32})$`)

	labelRe = regexp.MustCompile(`^[A-Za-z][A-Za-z ,]{0,30}$`)         // words that relay may put on a button
	fileRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,120}$`) // the name of a file from relay
)

// Chat is what this package needs of a platform; only Telegram has it.
type Chat interface {
	SendText(chatID, text string, kb *platform.Keyboard, silent bool) (platform.Message, error)
	EditText(chatID, messageID, text string, kb *platform.Keyboard) error
	DeleteMessage(chatID, messageID string) error
	SetReaction(chatID, messageID, emoji string) error
	SendDocument(chatID, name string, data []byte) (platform.Message, error)
	RemoveKeyboard(chatID, messageID string) error
	AnswerCallback(callbackID, text string) error
}

// Courier carries offers to the chat and taps back.
type Courier struct {
	cfg             *config.Config
	chat            Chat
	offers, answers string

	mu         sync.Mutex        // one tap or one pass at a time
	known      map[string]bool   // looked at since the start
	shown      map[string]bool   // sent by this process, even if the note of it could not be kept
	fileSent   map[string]string // its file went out, the text did not yet: the message with the file
	answered   map[string]bool
	complain   map[string]bool // broken offers, logged once
	waitUntil  time.Time
	stillUntil time.Time // no moving pictures until then
	lastAsk    int64     // the id of the last command (command.go)

	// The cards (card.go) and your commands (command.go), under mu like the offers.
	cards    map[string]*held
	asked    map[string]*asked
	trials   map[string]*trial
	since    time.Time // from when on cards are shown: what ended before is known
	noted    bool      // the notes of the process before were read
	newRelay bool

	// The progress messages of a relay before 1.2.0 (report.go): only the goroutine of progressPass uses these.
	live        map[string]*live
	badProgress map[string]bool
	lastEdit    time.Time
	editWait    time.Time // after Telegram did not take one
}

// New returns nil when the platform cannot show approvals.
func New(cfg *config.Config, adapter platform.Adapter) *Courier {
	chat, ok := adapter.(Chat)
	if !ok {
		return nil
	}
	return newCourier(cfg, chat)
}

func newCourier(cfg *config.Config, chat Chat) *Courier {
	dir := cfg.ApproveDir()
	return &Courier{
		cfg: cfg, chat: chat,
		offers: filepath.Join(dir, "offers"), answers: filepath.Join(dir, "answers"),
		known: map[string]bool{}, shown: map[string]bool{}, fileSent: map[string]string{}, answered: map[string]bool{}, complain: map[string]bool{},
		cards: map[string]*held{}, asked: map[string]*asked{}, trials: map[string]*trial{},
		live: map[string]*live{}, badProgress: map[string]bool{},
	}
}

// Start polls the offers folder until ctx ends. Without the folder, or
// without a private chat to send to, it does nothing.
func (c *Courier) Start(ctx context.Context) {
	if c == nil {
		return
	}
	if _, err := os.ReadDir(c.offers); err != nil {
		log.Printf("approve: off, no folder %s", c.offers)
		return
	}
	if c.owner() == "" {
		log.Printf("approve: off, NOTIFY_CHAT_ID must be your own user id (a private chat) and in ALLOWED_USERS")
		return
	}
	log.Printf("approve: on, deploy offers from %s", c.offers)
	go every(ctx, time.Duration(max(c.cfg.OutboxPollSeconds(), 1))*time.Second, func(time.Time) { c.pass() })
	go every(ctx, time.Second, func(now time.Time) {
		c.cardPass(now)
		c.progressPass(now)
	})
}

func every(ctx context.Context, d time.Duration, do func(time.Time)) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			do(now)
		}
	}
}

// owner is the one person who may see and answer offers: NOTIFY_CHAT_ID when
// it is a user id (a group's id is negative) that may use the bot at all.
func (c *Courier) owner() string {
	id := strings.TrimSpace(c.cfg.NotifyChatID())
	if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 || !c.cfg.AllowedUsers()[id] {
		return ""
	}
	return id
}

// mine: is it the owner, in the private chat with them.
func (c *Courier) mine(userID, chatID string, private bool) bool {
	me := c.owner()
	return me != "" && userID == me && chatID == me && private
}

// ── relay → chat ─────────────────────────────────────────────────────────

type offer struct {
	kind    string // notice (no buttons) | offer | confirm
	code    string
	expires time.Time
	text    string
	say     string // the short form of text, from relay 1.2.0 on
	card    string // the job it belongs to
	re      string // the command that it answers
	slot    string // what it is the last word about: results.go
	old     bool   // only for an Omnimo that has no cards: its news is in a card
	changes bool   // there is a changes.txt: Details sends it too
	silent  bool   // no sound
	details bool   // there is something for the button Details

	yes, no  string // the words on the two buttons
	file     []byte // a document that belongs to a notice, or nil
	fileName string
}

// hasButtons: Deploy and Cancel. A notice can have Details alone.
func (o offer) hasButtons() bool { return o.kind != "notice" }

// followsATap: the second question comes while you still look at the first.
func (o offer) followsATap() bool { return o.kind == "confirm" && !o.isTrial() }
func (o offer) isLate() bool      { return !time.Now().Before(o.expires) }

// words is the message: relay's short form when there is one.
func (o offer) words(now time.Time) string {
	text := o.text
	if o.say != "" {
		text = o.say
	}
	switch {
	case o.isTrial():
		return look(strings.TrimRight(text, "\n"), eWait) + "\n" + left(o.expires.Sub(now))
	case o.kind == "offer":
		return look(text, eOffer)
	case o.kind == "confirm":
		return look(text, eWarn)
	case o.fileName != "" && strings.HasPrefix(text, "From Claude: "):
		return eClaude + strings.TrimPrefix(text, "From")
	case o.re != "" || o.fileName != "":
		return look(text, eGood)
	}
	return look(text, eWarn)
}

func (o offer) keyboard(id string) *platform.Keyboard {
	var row []platform.Button
	if app := o.takenOut(); app != "" {
		return commandButtons([]string{"offer " + app})
	}
	if o.hasButtons() {
		row = append(row, platform.Button{Label: o.yes, CallbackData: prefix + id + ":d:" + o.code, Style: platform.Green})
		if o.details { // between the two, so the thumb does not slip from one to the other
			row = append(row, platform.Button{Label: "Details", CallbackData: prefix + id + ":i:" + o.code})
		}
		row = append(row, platform.Button{Label: o.no, CallbackData: prefix + id + ":c:" + o.code})
	} else if o.details {
		row = append(row, platform.Button{Label: "Details", CallbackData: prefix + id + ":i:" + o.code})
	}
	if row == nil {
		return nil
	}
	return &platform.Keyboard{Rows: [][]platform.Button{row}}
}

// trial is the open question of relay-updater, with the minutes in it.
type trial struct {
	message, text string
	at            time.Time
	again         bool // it came a second time
}

// load reads and checks one offer of relay. Anything unexpected in it is an error.
func (c *Courier) load(id string) (offer, error) {
	var o offer
	dir := filepath.Join(c.offers, id)
	head, err := readSmall(filepath.Join(dir, "offer"), 1024)
	if err != nil {
		return o, err
	}
	kv := map[string]string{}
	for _, line := range strings.Split(string(head), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			kv[k] = v
		}
	}
	sec, err := strconv.ParseInt(kv["expires"], 10, 64)
	o.kind, o.code, o.expires, o.silent = kv["kind"], kv["code"], time.Unix(sec, 0), kv["silent"] == "1"
	switch {
	case kv["v"] != "1" || err != nil:
		return o, errors.New("not an offer of version 1")
	case o.kind != "notice" && o.kind != "offer" && o.kind != "confirm":
		return o, fmt.Errorf("unknown kind %q", o.kind)
	case o.hasButtons() && !codeRe.MatchString(o.code):
		return o, errors.New("no code")
	}
	o.yes, o.no = "Deploy", "Cancel"
	if o.kind == "confirm" {
		o.yes = "Yes, deploy"
	}
	if labelRe.MatchString(kv["yes"]) {
		o.yes = kv["yes"]
	}
	if labelRe.MatchString(kv["no"]) {
		o.no = kv["no"]
	}
	text, err := readSmall(filepath.Join(dir, "text"), maxText)
	if err != nil {
		return o, err
	}
	if o.text = string(text); strings.TrimSpace(o.text) == "" {
		return o, errors.New("no text")
	}
	if say, err := readSmall(filepath.Join(dir, "say"), maxText); err == nil && strings.TrimSpace(string(say)) != "" && units(string(say)) <= maxSay {
		o.say = strings.TrimSpace(string(say))
	}
	o.old = kv["old"] == "1"
	if idRe.MatchString(kv["card"]) {
		o.card = kv["card"]
	}
	if idRe.MatchString(kv["re"]) {
		o.re = kv["re"]
	}
	if t := topics([]string{kv["slot"]}); t != nil && !o.hasButtons() {
		o.slot = t[0]
	}
	if m := newState.FindStringSubmatch(o.text); m != nil && !o.hasButtons() {
		o.slot = "live:" + m[1]
	}
	_, err = readSmall(filepath.Join(dir, "changes.txt"), maxChanges)
	if err != nil && !os.IsNotExist(err) {
		return o, err // never show buttons when the changes cannot be read
	}
	o.changes = err == nil
	st, err := os.Lstat(filepath.Join(dir, "details.txt"))
	o.details = (o.changes || err == nil && st.Mode().IsRegular()) && codeRe.MatchString(o.code)
	if name := kv["file"]; name != "" {
		if o.hasButtons() || o.changes || !fileRe.MatchString(name) {
			return o, errors.New("a file where none may be")
		}
		o.fileName = name
		if o.file, err = readSmall(filepath.Join(dir, "file"), maxChanges); err != nil {
			return o, err
		}
	}
	return o, nil
}

func units(s string) int { return len(utf16.Encode([]rune(s))) } // as Telegram counts

func readSmall(path string, limit int64) ([]byte, error) {
	if st, err := os.Lstat(path); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no plain file", filepath.Base(path))
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = fmt.Errorf("%s is too large", filepath.Base(path))
	}
	return data, err
}

// pass sends what is new, oldest first, and takes the buttons off messages
// whose offer is gone.
func (c *Courier) pass() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("approve: panic: %v\n%s", r, debug.Stack())
		}
	}()
	c.mu.Lock()
	defer c.mu.Unlock()
	to := c.owner()
	entries, err := os.ReadDir(c.offers) // sorted by name, so by time
	if err != nil || to == "" || time.Now().Before(c.waitUntil) {
		return
	}
	c.readNotes()
	there := map[string]bool{}
	for _, e := range entries {
		id := e.Name()
		if !idRe.MatchString(id) {
			continue
		}
		there[id] = true
		sent, sentErr := readSmall(c.sentFile(id), 32)
		isSent := sentErr == nil || c.shown[id]
		if isSent && (len(sent) == 0 || c.known[id]) {
			continue
		}
		o, err := c.load(id)
		if err != nil {
			if !c.complain[id] && !os.IsNotExist(err) { // gone in the meantime: fine
				c.complain[id] = true
				log.Printf("approve: %s is not shown: %v", id, err)
			}
			continue
		}
		if isSent { // by the process before this one
			c.known[id] = true
			if o.isTrial() {
				c.trials[id] = &trial{message: string(sent)}
			}
			continue
		}
		if o.isLate() {
			continue
		}
		if err := c.show(to, id, o); err != nil {
			log.Printf("approve: %s was not sent, trying again later: %v", id, err)
			c.hush(err, time.Now())
			return
		}
		c.known[id] = true
	}
	c.tidy(to, there)
}

func (c *Courier) sentFile(id string) string { return filepath.Join(c.answers, id+".sent") }

// show sends one offer. A file that relay sends comes before its text.
func (c *Courier) show(to, id string, o offer) error {
	// If nothing can be written there, a tap could not be passed on either.
	note, err := os.CreateTemp(c.answers, ".sent-*")
	if err != nil {
		return err
	}
	defer os.Remove(note.Name()) // after the rename there is nothing left to remove
	defer note.Close()

	if o.old && c.hasCards() {
		c.shown[id] = true
		return os.Rename(note.Name(), c.sentFile(id))
	}
	if _, sent := c.fileSent[id]; o.file != nil && !sent {
		msg, err := c.chat.SendDocument(to, o.fileName, o.file)
		if err != nil {
			return err
		}
		c.fileSent[id] = msg.MessageID
	}
	now := time.Now()
	kb, text := o.keyboard(id), o.words(now)
	message, cid, err := c.place(to, id, o, text, kb)
	if err != nil {
		return err
	}
	c.shown[id] = true
	delete(c.fileSent, id)
	log.Printf("approve: sent %s (%s)", id, o.kind)
	if o.isTrial() {
		c.trials[id] = &trial{message: message, text: text, at: now}
	}
	if o.hasButtons() || o.details {
		_, err = note.WriteString(message)
	} else if o.file == nil && !isTrouble(text) {
		c.reply(o.re, message)
	}
	if o.slot != "" {
		if isTrouble(text) && !strings.HasPrefix(o.slot, "live:") { // relay lists it in offers/.trouble until it is right
			c.failed(message, []string{o.slot})
		}
		c.result(to, message, o.slot)
	}
	if err == nil {
		err = os.Rename(note.Name(), c.sentFile(id))
	}
	if err != nil {
		log.Printf("approve: %s was sent, but that could not be noted: %v", id, err)
	}
	if h := c.cards[cid]; h != nil && !o.hasButtons() { // the updater's last word: its card can go
		c.over(to, cid, h, h.message, text)
	}
	return nil
}

// place puts a message into the chat. An offer or a question of a job becomes
// the job's card. An edit makes no sound, so only the second question, which
// follows your own tap, is one; the others are a new message, and the card goes.
// It returns the message and the card.
func (c *Courier) place(to, id string, o offer, text string, kb *platform.Keyboard) (message, cid string, err error) {
	cid = o.card
	if m := newState.FindStringSubmatch(o.text); m != nil && !o.hasButtons() {
		cid = c.updateCard(m[1])
	} else if o.isTrial() {
		cid = c.updateCard(firstWord(o.text))
	}
	var h *held
	old := ""
	if cid != "" && o.hasButtons() {
		h = c.hold(cid)
		old = h.message
	}
	if old != "" && o.followsATap() && units(text) <= maxSay {
		if err = c.chat.EditText(to, old, text, kb); err == nil {
			message, old = old, ""
		} else if platform.WaitFor(err) > 0 {
			return "", cid, err
		} else {
			log.Printf("approve: %s comes as a new message: %v", id, err)
		}
	}
	if message == "" {
		msg, err := c.chat.SendText(to, text, kb, o.silent)
		if err != nil {
			return "", cid, err
		}
		message = msg.MessageID
	}
	if h != nil {
		h.message, h.as, h.text, h.at, h.gone = message, id, text, time.Now(), false
		if old != "" {
			h.extra = append(h.extra, c.drop(to, []string{old}, text)...)
		}
		c.keep(cid, h)
	}
	return message, cid, nil
}

// readNotes: what the process before this one knew about cards and commands.
func (c *Courier) readNotes() {
	if c.noted {
		return
	}
	c.noted, c.since = true, time.Now()
	if data, err := readSmall(filepath.Join(c.answers, sinceFile), 32); err == nil && !unix(string(data)).IsZero() {
		c.since = unix(string(data))
	}
	entries, _ := os.ReadDir(c.answers)
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".card"); ok && idRe.MatchString(id) {
			c.hold(id)
		} else if id, ok := strings.CutSuffix(e.Name(), ".cmd"); ok && idRe.MatchString(id) {
			c.loadAsked(id)
		}
	}
}

// reused: is that message something else by now, another question or the live card.
func (c *Courier) reused(id, message string) bool {
	for _, h := range c.cards {
		if h.message == message {
			return h.as != id
		}
	}
	return false
}

func (c *Courier) tidy(to string, there map[string]bool) {
	entries, _ := os.ReadDir(c.answers)
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".sent")
		if !ok || !idRe.MatchString(id) || there[id] {
			continue
		}
		if data, err := readSmall(c.sentFile(id), 32); err == nil && len(data) > 0 && !c.answered[id] && !c.reused(id, string(data)) {
			if err := c.chat.RemoveKeyboard(to, string(data)); err != nil {
				log.Printf("approve: the buttons of %s stay, they do nothing: %v", id, err)
			}
		}
		_ = os.Remove(c.sentFile(id))
	}
	gone := func(id string, _ bool) bool { return !there[id] }
	for _, m := range []map[string]bool{c.known, c.shown, c.answered, c.complain} {
		maps.DeleteFunc(m, gone)
	}
	maps.DeleteFunc(c.fileSent, func(id, _ string) bool { return !there[id] })
}

// ── chat → relay ─────────────────────────────────────────────────────────

// Owns reports whether a tap is on one of these buttons.
func Owns(data string) bool {
	return strings.HasPrefix(data, prefix) || strings.HasPrefix(data, commandPrefix)
}

// Tap handles a tap on a button that Owns said yes to.
func (c *Courier) Tap(cb platform.Callback) {
	if c == nil {
		return
	}
	if err := c.chat.AnswerCallback(cb.CallbackID, c.tap(cb)); err != nil {
		log.Printf("approve: %v", err)
	}
}

// tap returns the short text to show. relay checks all of this again.
func (c *Courier) tap(cb platform.Callback) string {
	if !c.mine(cb.UserID, cb.ChatID, cb.Private) {
		log.Printf("approve: refused a tap of user id=%s in chat %s", cb.UserID, cb.ChatID)
		return "Not allowed."
	}
	if m := commandRe.FindStringSubmatch(cb.Data); m != nil { // [ Download ] is /link
		if text := c.command(m[1], []string{m[2]}, time.Now(), ""); text != "" {
			return text
		}
		return "/" + m[1] + " " + m[2]
	}
	m := dataRe.FindStringSubmatch(cb.Data)
	if m == nil {
		return "Not a valid button."
	}
	id, answer := m[1], "deploy"
	if m[2] == "c" {
		answer = "cancel"
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	file := filepath.Join(c.answers, id+".answer")
	if _, err := os.Lstat(file); err == nil || c.answered[id] {
		return "Already answered."
	}
	o, err := c.load(id)
	fits := o.hasButtons() || (m[2] == "i" && o.details)
	if err != nil || !fits || o.isLate() || subtle.ConstantTimeCompare([]byte(o.code), []byte(m[3])) != 1 {
		_ = c.chat.RemoveKeyboard(cb.ChatID, cb.MessageID)
		return "This offer is no longer valid."
	}
	if m[2] == "i" {
		return c.sendDetails(cb.ChatID, id, o)
	}
	if err := writeAnswer(file, fmt.Sprintf("id=%s\ncode=%s\nanswer=%s\n", id, o.code, answer)); err != nil {
		log.Printf("approve: the answer to %s could not be written: %v", id, err)
		return "Could not pass it on. Nothing was done. See Omnimo's log."
	}
	c.answered[id] = true
	log.Printf("approve: %s: %s", id, answer)
	s, serr := c.readStatus()
	busy := serr == nil && s.deploys(time.Now())
	if c.hasCards() {
		c.tapped(cb, id, o, answer, busy)
		return ""
	}
	if err := c.chat.RemoveKeyboard(cb.ChatID, cb.MessageID); err != nil {
		log.Printf("approve: %v", err)
	}
	if busy {
		return "Waiting: another deploy is running"
	}
	if answer == "cancel" {
		return "Passed on to relay: " + o.no
	}
	return "Passed on to relay: " + o.yes
}

// tapped says in the message itself that your tap arrived. relay changes it
// again when it has read it.
func (c *Courier) tapped(cb platform.Callback, id string, o offer, answer string, busy bool) {
	word, tail := o.yes, ": passed on to Relay"
	if answer == "cancel" {
		word = o.no
	}
	if busy {
		tail = ": waits for the deploy that runs now"
	}
	text := headline(o.words(time.Now())) + "\n" + eWait + " " + word + tail
	if err := c.chat.EditText(cb.ChatID, cb.MessageID, text, nil); err != nil {
		log.Printf("approve: %v", err)
		if err := c.chat.RemoveKeyboard(cb.ChatID, cb.MessageID); err != nil {
			log.Printf("approve: %v", err)
		}
		return
	}
	if _, h := c.byOffer(id); h != nil {
		h.text = text
	}
}

// sendDetails shows details.txt as relay wrote it, then changes.txt, the exact
// lines, when there is one. Nothing is written: the offer stays as it is, and
// relay does not hear of it.
func (c *Courier) sendDetails(to, id string, o offer) string {
	sent := false
	for _, name := range []string{"details.txt", "changes.txt"} {
		text, err := readSmall(filepath.Join(c.offers, id, name), maxChanges)
		if os.IsNotExist(err) || err == nil && strings.TrimSpace(string(text)) == "" {
			continue
		}
		var msg platform.Message
		if err == nil && name == "details.txt" && len(text) <= oneMessage {
			msg, err = c.chat.SendText(to, string(text), nil, true)
		} else if err == nil {
			msg, err = c.chat.SendDocument(to, name, text)
		}
		if err != nil {
			log.Printf("approve: %s of %s was not sent: %v", name, id, err)
			return "The details could not be sent. Try again."
		}
		c.goesWith(o.card, msg.MessageID)
		sent = true
	}
	if !sent {
		return "There are no details."
	}
	return ""
}

// goesWith: this message is deleted together with the card.
func (c *Courier) goesWith(card, message string) {
	if card == "" || message == "" {
		return
	}
	h := c.hold(card)
	h.extra = append(h.extra, message)
	c.keep(card, h)
}

// writeAnswer makes the file complete at once, by rename.
func writeAnswer(path, text string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".answer-*") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
