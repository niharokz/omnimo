package approve

import (
	"fmt"
	"log"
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
// and, for most, the name of an app.

var (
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
	if text := c.command(u.Command, u.Args, time.Now()); text != "" {
		if _, err := c.chat.SendText(u.ChatID, text, nil, true); err != nil {
			log.Printf("approve: %v", err)
		}
	}
	return true
}

// command returns what to say instead of relay; "" = relay answers.
func (c *Courier) command(word string, args []string, now time.Time) string {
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
	id := max(now.UnixNano(), c.lastAsk+1) // the time is in the name: relay takes no old command
	c.lastAsk = id
	c.mu.Unlock()
	if err := writeAnswer(filepath.Join(c.answers, fmt.Sprintf("%019d.ask", id)), ask); err != nil {
		log.Printf("approve: /%s could not be written: %v", word, err)
		return "Could not pass it on. Nothing was done. See Omnimo's log."
	}
	log.Printf("approve: command %s", strings.ReplaceAll(strings.TrimSpace(ask), "\n", " "))
	return ""
}
