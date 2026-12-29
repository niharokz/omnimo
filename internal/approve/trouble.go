package approve

import (
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A message about a failure is of no use once it is put right. relay says in
// the end of a card what went wrong (about=test:kronos), and its file
// offers/.trouble names all that is still wrong. When none of a message's
// names is there any more, the message goes. One that Telegram does not
// delete (they are too old after 48 hours) says "Fixed" instead.

const (
	troubleFile = ".trouble"
	maxErrors   = 100 // the oldest are left as they are
)

var topicRe = regexp.MustCompile(`^(test|live|offer|act|place):[a-z0-9][a-z0-9-]{0,39}$`)

type failure struct {
	message string
	about   []string
}

func (f failure) line() string { return f.message + " " + strings.Join(f.about, " ") }

func topics(list []string) []string {
	var out []string
	for _, t := range list {
		if topicRe.MatchString(t) && !slices.Contains(out, t) && len(out) < 8 {
			out = append(out, t)
		}
	}
	return out
}

// failures reads answers/.trouble: which messages are about what.
func (c *Courier) failures() []failure {
	kv, err := readLines(filepath.Join(c.answers, troubleFile))
	if err != nil {
		return nil
	}
	var out []failure
	for _, l := range kv["bad"] {
		words := strings.Fields(l)
		if len(words) < 2 {
			continue
		}
		if _, err := strconv.Atoi(words[0]); err != nil {
			continue
		}
		if t := topics(words[1:]); t != nil {
			out = append(out, failure{words[0], t})
		}
	}
	return out
}

func (c *Courier) keepFailures(list []failure) {
	path := filepath.Join(c.answers, troubleFile)
	if len(list) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("approve: %v", err)
		}
		return
	}
	text := "v=1\n"
	for _, f := range list[max(len(list)-maxErrors, 0):] {
		text += "bad=" + f.line() + "\n"
	}
	if err := writeAnswer(path, text); err != nil {
		log.Printf("approve: the messages about failures could not be noted: %v", err)
	}
}

// failed notes that this message is about a failure.
func (c *Courier) failed(message string, about []string) {
	if len(about) > 0 && message != "" {
		c.keepFailures(append(c.failures(), failure{message, about}))
	}
}

// troublePass takes away what is put right. It runs before the cards are
// looked at: relay writes its list before a card that names something new.
func (c *Courier) troublePass(to string) {
	list := c.failures()
	if len(list) == 0 {
		return
	}
	kv, err := readLines(filepath.Join(c.offers, troubleFile))
	if err != nil {
		return // an older relay, or none: nothing is known
	}
	var rest []failure
	for _, f := range list {
		if slices.ContainsFunc(f.about, func(t string) bool { return slices.Contains(kv["open"], t) }) {
			rest = append(rest, f)
			continue
		}
		_, app, _ := strings.Cut(f.about[0], ":")
		if len(c.drop(to, []string{f.message}, eGood+" Fixed: "+strings.TrimSuffix(app, "-server"))) > 0 {
			rest = append(rest, f)
		}
	}
	if len(rest) != len(list) {
		c.keepFailures(rest)
	}
}
