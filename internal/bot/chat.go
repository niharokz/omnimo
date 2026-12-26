package bot

import (
	"regexp"
	"strings"
	"sync"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/config"
)

// chats is what Nimo still knows of a conversation, so that "and next week?"
// works. In memory only: a restart forgets it. Only questions to Nimo and
// their answers get in, never a message of relay.
type chats struct {
	cfg *config.Config
	mu  sync.Mutex
	all map[string][]turn
}

type turn struct {
	question, answer string
	private          bool // for Ollama only: the online AI never sees it
	at               time.Time
}

const turnBytes = 1500 // of a question or an answer

func newChats(cfg *config.Config) *chats { return &chats{cfg: cfg, all: map[string][]turn{}} }

func (c *chats) add(who, question, answer string, private bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := append(c.all[who], turn{headBytes(question, turnBytes), headBytes(answer, turnBytes), private, time.Now()})
	c.all[who] = append([]turn(nil), t[max(0, len(t)-c.cfg.ChatTurns()):]...)
}

// recent returns the turns that are not too old, the oldest first.
func (c *chats) recent(who string) []turn {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []turn
	for _, t := range c.all[who] {
		if time.Since(t.at) < time.Duration(c.cfg.ChatMinutes())*time.Minute {
			out = append(out, t)
		}
	}
	return out
}

// public leaves out every private turn.
func public(turns []turn) []ai.Message {
	var open []turn
	for _, t := range turns {
		if !t.private {
			open = append(open, t)
		}
	}
	return messages(open, turnBytes)
}

// local is for Ollama: only the last two and shorter, because this server
// needs about a second for each 15 words that it reads.
func local(turns []turn) []ai.Message { return messages(turns[max(0, len(turns)-2):], 500) }

func messages(turns []turn, limit int) []ai.Message {
	var out []ai.Message
	for _, t := range turns {
		out = append(out, ai.Message{Role: "user", Content: headBytes(t.question, limit)},
			ai.Message{Role: "assistant", Content: headBytes(t.answer, limit)})
	}
	return out
}

var followUpRe = regexp.MustCompile(`(?i)^\s*(?:and|so|then|also|more|what about|what else)\b|^\s*(?:why|when|where|who|which|how)(?:\s+\S+)?\W*$|\b(?:it|its|that|this|these|those|they|them|then|there|he|she|him|her|his)\b`)

// followsPrivate: a short question right after a private answer belongs to
// it, so it stays on the server too.
func followsPrivate(turns []turn, question string) bool {
	if len(turns) == 0 {
		return false
	}
	last := turns[len(turns)-1]
	return last.private && time.Since(last.at) < 10*time.Minute &&
		len(strings.Fields(question)) <= 10 && followUpRe.MatchString(question)
}
