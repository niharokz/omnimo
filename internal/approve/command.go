package approve

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/platform"
)

// The commands that go to relay: /apps /link /back /offer /restart /logs
// /clean. Omnimo writes one small file and nothing else; relay looks at it
// again, does what the word stands for, and answers with a message or a
// question like its others. There is no free text in it: a word of this list
// and, for most, the name of an app. The buttons under a result (Download, Go
// back, Logs, Try again) are the same commands.

const (
	commandPrefix = "ra:"            // callback data of such a button: ra:<word>:<app>
	cleanAfter    = 10 * time.Minute // a command that is done goes after this
	askedFor      = 26 * time.Hour   // longer than an approval can wait
)

var (
	commandRe = regexp.MustCompile(`^ra:(` + buttonWords + `):([a-z0-9][a-z0-9-]{0,39})$`)

	alone   = map[string]bool{"apps": true, "clean": true}
	withApp = map[string]bool{"link": true, "back": true, "offer": true, "restart": true, "logs": true}
	nameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`) // relay's own rule
)

// Command passes a command on, in plain code, without the AI. false: this
// person, or this chat, may not use it.
func (c *Courier) Command(u platform.Update) bool {
	if c == nil || !c.mine(u.UserID, u.ChatID, u.Private) {
		return false
	}
	c.react(u.MessageID, "👀")
	if text := c.command(u.Command, u.Args, time.Now(), u.MessageID); text != "" {
		if _, err := c.chat.SendText(u.ChatID, look(text, eWarn), nil, true); err != nil {
			log.Printf("approve: %v", err)
		}
		c.react(u.MessageID, "👎")
	}
	return true
}

// react is only for the eye: when it does not go, nothing else changes.
func (c *Courier) react(message, emoji string) {
	if message == "" {
		return
	}
	if err := c.chat.SetReaction(c.owner(), message, emoji); err != nil {
		log.Printf("approve: %v", err)
	}
}

// command returns what to say instead of relay; "" = relay answers. message
// is yours with the command in it, "" when it was a button.
func (c *Courier) command(word string, args []string, now time.Time, message string) string {
	ask := "ask=" + word + "\n"
	switch {
	case alone[word] && len(args) == 0:
	case alone[word]:
		return "/" + word + " stands alone. Nothing was done."
	case !withApp[word]:
		return "No such command."
	case len(args) != 1:
		return "Which app? /" + word + " <app>. The names: /apps"
	default:
		app := strings.ToLower(args[0])
		if !nameRe.MatchString(app) {
			return "That is no name of an app. The names: /apps"
		}
		ask += "app=" + app + "\n"
	}
	s, err := c.readStatus()
	switch {
	case err != nil:
		return "Relay does not answer. Nothing was done."
	case s.isStale(now):
		return s.silentSince(now) + ". Nothing was done."
	case last(s.lines, "relay") == "":
		return "This needs a newer Relay. Nothing was done."
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	n := max(now.UnixNano(), c.lastAsk+1) // the time is in the name: relay takes no old command
	c.lastAsk = n
	id := fmt.Sprintf("%019d", n)
	c.asked[id] = &asked{message: message, at: now}
	c.keepAsked(id)
	if err := writeAnswer(filepath.Join(c.answers, id+".ask"), ask); err != nil {
		log.Printf("approve: /%s could not be written: %v", word, err)
		c.forget(id)
		return "Could not pass it on. Nothing was done. See Omnimo's log."
	}
	log.Printf("approve: command %s", strings.ReplaceAll(strings.TrimSpace(ask), "\n", " "))
	return ""
}

// ── what becomes of a command ────────────────────────────────────────────

// asked is a command that is not over yet, or whose messages are still there.
// Its note answers/<id>.cmd outlives a restart.
type asked struct {
	message string    // yours; "" = a button
	answers []string  // what may go with it: no result, no failure, no warning, no file
	at      time.Time // when you sent it
	due     time.Time // when it all goes; zero = it is not done
}

func (c *Courier) cmdFile(id string) string { return filepath.Join(c.answers, id+".cmd") }

func (c *Courier) loadAsked(id string) {
	kv, err := readLines(c.cmdFile(id))
	if err != nil {
		_ = os.Remove(c.cmdFile(id))
		return
	}
	c.asked[id] = &asked{message: last(kv, "message"), answers: kv["answer"], at: unix(last(kv, "at")), due: unix(last(kv, "due"))}
}

func (c *Courier) keepAsked(id string) {
	a := c.asked[id]
	text := fmt.Sprintf("v=1\nmessage=%s\nat=%d\n", a.message, a.at.Unix())
	if !a.due.IsZero() {
		text += fmt.Sprintf("due=%d\n", a.due.Unix())
	}
	for _, m := range a.answers {
		text += "answer=" + m + "\n"
	}
	if err := writeAnswer(c.cmdFile(id), text); err != nil {
		log.Printf("approve: command %s could not be noted: %v", id, err)
	}
}

func (c *Courier) forget(id string) {
	delete(c.asked, id)
	_ = os.Remove(c.cmdFile(id))
}

// reply notes a message as an answer to the command id.
func (c *Courier) reply(id, message string) {
	if a := c.asked[id]; a != nil && message != "" {
		a.answers = append(a.answers, message)
		c.keepAsked(id)
	}
}

// answerNow is for a command that Omnimo answers by itself: /status.
func (c *Courier) answerNow(u platform.Update, text string, now time.Time) {
	c.react(u.MessageID, "👀")
	msg, err := c.chat.SendText(u.ChatID, text, nil, true)
	if err != nil {
		log.Printf("approve: %v", err)
		c.react(u.MessageID, "👎")
		return
	}
	c.react(u.MessageID, "👍")
	c.mu.Lock()
	defer c.mu.Unlock()
	n := max(now.UnixNano(), c.lastAsk+1)
	c.lastAsk = n
	id := fmt.Sprintf("%019d", n)
	a := &asked{message: u.MessageID, at: now, due: now.Add(cleanAfter)}
	if !isTrouble(text) {
		a.answers = []string{msg.MessageID}
	}
	c.asked[id] = a
	c.keepAsked(id)
}

// commandPass: 👍 or 👎 when relay is done with it, and ten minutes after
// that it goes, with what was only an answer to it.
func (c *Courier) commandPass(to string, now time.Time) {
	c.readNotes()
	for id, a := range c.asked {
		switch {
		case !a.due.IsZero():
			if now.Before(a.due) {
				continue
			}
			for _, m := range append(a.answers, a.message) {
				if m == "" {
					continue
				}
				if err := c.chat.DeleteMessage(to, m); err != nil && !platform.Refused(err) {
					log.Printf("approve: %v", err)
					c.hush(err, now)
					return // all of it again later; one that is gone is no error
				}
			}
			c.forget(id)
		case now.Sub(a.at) > askedFor:
			c.forget(id)
		default:
			ok, over := c.isDone(id, a, now)
			if !over {
				continue
			}
			if !ok {
				c.react(a.message, "👎")
				c.forget(id) // a failure stays, and the command that it is about
				continue
			}
			c.react(a.message, "👍")
			a.due = now.Add(cleanAfter)
			c.keepAsked(id)
		}
	}
}

// isDone: relay 1.2.0 writes <id>.did. An older one only takes the command.
func (c *Courier) isDone(id string, a *asked, now time.Time) (ok, over bool) {
	if kv, err := readLines(filepath.Join(c.offers, id+".did")); err == nil {
		return last(kv, "ok") == "1", true
	}
	_, err := os.Lstat(filepath.Join(c.answers, id+".ask"))
	if err == nil {
		return false, now.Sub(a.at) > cleanAfter // nobody took it
	}
	return true, !c.hasCards()
}
