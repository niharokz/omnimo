package approve

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// How relay's texts look in the chat: one emoji at the start, always with the
// same meaning, and ⚠️ for each warning. relay 1.2.0 writes them like that by
// itself (the file `say`, the cards). What an older relay and relay-updater
// write is changed here, only in its first signs, never in its words.
// What becomes of links and names in it: internal/platform/adapters/telegram/marks.go.

const (
	eTest, eBuild, eOffer = "🧪", "🔨", "🚀"
	eGood, eBad, eWait    = "✅", "❌", "⏳"
	eBack, eWarn, eClaude = "↩️", "⚠️", "🤖"
)

var (
	emojis   = []string{eTest, eBuild, eOffer, eGood, eBad, eWait, eBack, eWarn, eClaude}
	tookOut  = regexp.MustCompile(`^✗ ((?:relay|omnimo) \S+) was taken out again: `)            // relay-updater
	newState = regexp.MustCompile(`^[✓✗] (relay|omnimo) \S+ (?:stays|was taken out|could not)`) // … at the end of a trial
)

// look: other is the emoji for a text that says nothing about itself.
func look(text, other string) string {
	text = tookOut.ReplaceAllString(text, eBack+" $1 went back: ")
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		for _, m := range []string{"!! ", "! "} {
			if rest, ok := strings.CutPrefix(l, m); ok {
				lines[i] = eWarn + " " + rest
				break
			}
		}
	}
	first := lines[0]
	for _, e := range emojis {
		if strings.HasPrefix(first, e) {
			return strings.Join(lines, "\n")
		}
	}
	switch {
	case strings.HasPrefix(first, "✓ "):
		lines[0] = eGood + strings.TrimPrefix(first, "✓")
	case strings.HasPrefix(first, "✗ "):
		lines[0] = eBad + strings.TrimPrefix(first, "✗")
	case strings.HasPrefix(first, "Not now"):
		lines[0] = eWait + " " + first
	default:
		lines[0] = other + " " + first
	}
	return strings.Join(lines, "\n")
}

// isTrouble: a failure or a warning, which is never removed by itself.
func isTrouble(text string) bool {
	return strings.HasPrefix(text, eBad) || strings.HasPrefix(text, eBack) || strings.Contains(text, eWarn)
}

func headline(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	return first
}

// minutes is a duration for a card: it changes once a minute, so the card does too.
func minutes(d time.Duration) string {
	m := max(int(d.Minutes()), 0)
	switch {
	case m == 0:
		return "less than a minute"
	case m < 60:
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %02d min", m/60, m%60)
}

// left counts up: with 14 minutes and 10 seconds to go it says 15.
func left(d time.Duration) string {
	return fmt.Sprintf("%s %d min left", eWait, max(int((d+time.Minute-1)/time.Minute), 0))
}

const barCells = 8

// bar is never full: that something is done is said by its end.
func bar(part float64) string {
	n := min(max(int(part*barCells+0.5), 0), barCells-1)
	return strings.Repeat("▓", n) + strings.Repeat("░", barCells-n)
}
