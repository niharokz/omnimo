package approve

import (
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// One app has one result in the chat. relay names what a result is about
// (slot=live:kronos); when a newer one comes, the old one goes. A version that
// is live also puts an end to what was said about its test and its offer.

const resultsFile = ".results"

// replaces: is a message about old out of date once there is one about new.
func replaces(new, old string) bool {
	kind, app, _ := strings.Cut(new, ":")
	oldKind, oldApp, _ := strings.Cut(old, ":")
	if app != oldApp {
		return false
	}
	switch kind {
	case "live":
		return oldKind != "act"
	case "test":
		return oldKind == "test" || oldKind == "offer"
	}
	return kind == oldKind
}

// results reads answers/.results: which message is the last word about what.
func (c *Courier) results() []failure {
	kv, err := readLines(filepath.Join(c.answers, resultsFile))
	if err != nil {
		return nil
	}
	var out []failure
	for _, l := range kv["last"] {
		words := strings.Fields(l)
		if len(words) != 2 || !topicRe.MatchString(words[1]) {
			continue
		}
		if _, err := strconv.Atoi(words[0]); err == nil {
			out = append(out, failure{words[0], words[1:]})
		}
	}
	return out
}

// result notes a new result, and takes away those that it replaces.
func (c *Courier) result(to, message, slot string) {
	if slot == "" || message == "" {
		return
	}
	list := c.results()
	var rest []failure
	for _, f := range list {
		if f.message != message && replaces(slot, f.about[0]) && c.takeAway(to, f.message) {
			continue
		}
		if f.message != message {
			rest = append(rest, f)
		}
	}
	rest = append(rest, failure{message, []string{slot}})
	text := "v=1\n"
	for _, f := range rest[max(len(rest)-maxErrors, 0):] {
		text += "last=" + f.line() + "\n"
	}
	if err := writeAnswer(filepath.Join(c.answers, resultsFile), text); err != nil {
		log.Printf("approve: the last results could not be noted: %v", err)
	}
	// What is gone here is no open failure any more either.
	if bad := c.failures(); len(bad) > 0 {
		kept := slices.DeleteFunc(slices.Clone(bad), func(f failure) bool {
			return f.message != message && slices.ContainsFunc(list, func(o failure) bool { return o.message == f.message }) &&
				!slices.ContainsFunc(rest, func(o failure) bool { return o.message == f.message })
		})
		if len(kept) != len(bad) {
			c.keepFailures(kept)
		}
	}
}

// takeAway deletes one message. false: Telegram did not answer, so it is to be
// tried again with the next result. One that is too old only loses its buttons.
func (c *Courier) takeAway(to, message string) bool {
	err := c.chat.DeleteMessage(to, message)
	if err == nil {
		return true
	}
	log.Printf("approve: %v", err)
	if !isGone(err) {
		return false
	}
	if err := c.chat.RemoveKeyboard(to, message); err != nil {
		log.Printf("approve: %v", err)
	}
	return true
}
