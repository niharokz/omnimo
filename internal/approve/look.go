package approve

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// How relay's texts look in the chat: one emoji at the start, always with the
// same meaning, and ⚠️ for each warning. relay 1.2.0 writes them like that by
// itself (the file `say`, the cards). What an older relay writes is changed
// here only in its first signs. relay-updater is installed by hand and speaks
// for a terminal: the end of an update gets its words here (updateEnd).
// What becomes of links and names in it: internal/platform/adapters/telegram/marks.go.

const (
	eTest, eBuild, eOffer = "🧪", "🔨", "🚀"
	eGood, eBad, eWait    = "✅", "❌", "⏳"
	eBack, eWarn, eClaude = "↩️", "⚠️", "🤖"
)

var (
	emojis   = []string{eTest, eBuild, eOffer, eGood, eBad, eWait, eBack, eWarn, eClaude}
	tookOut  = regexp.MustCompile(`^✗ (relay|omnimo) (\S+) was taken out again: (.+)\. ((?:relay|omnimo) \S+) runs\. To try again: /offer (?:relay|omnimo)\s*$`) // relay-updater
	stays    = regexp.MustCompile(`^✓ (relay|omnimo) (\S+) stays\.\s*$`)
	newState = regexp.MustCompile(`^[✓✗] (relay|omnimo) \S+ (?:stays|was taken out|could not)`) // … at the end of a trial
)

// look: other is the emoji for a text that says nothing about itself.
func look(text, other string) string {
	text = updateEnd(text)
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

var whyBack = map[string]string{
	"there was no tap in time":                           `nobody tapped "It works" in 15 minutes`,
	"it stopped answering, and there was no tap in time": `it stopped answering, and nobody tapped "It works"`,
	"you said so": "as you asked",
}

// updateEnd: how an update of relay or Omnimo ended, in friendlier words.
func updateEnd(text string) string {
	if m := stays.FindStringSubmatch(text); m != nil {
		return eGood + " " + m[1] + " " + m[2] + " is live"
	}
	m := tookOut.FindStringSubmatch(text)
	if m == nil {
		return text
	}
	why := m[3]
	if w := whyBack[why]; w != "" {
		why = w
	}
	return eBack + " " + m[1] + " " + m[2] + " went back: " + why + "\n" + m[4] + " runs, as before"
}

// takenOut is the app of an update that went back: it gets [ Try again ].
func (o offer) takenOut() string {
	if m := tookOut.FindStringSubmatch(o.text); m != nil && !o.hasButtons() {
		return m[1]
	}
	return ""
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

// bar is never full: that something is done is said by its end. The cell that
// is filled next blinks from frame to frame.
func bar(part float64, frame int) string {
	n := min(max(int(part*barCells+0.5), 0), barCells-1)
	next := "░"
	if frame%2 == 1 {
		next = "▒"
	}
	return strings.Repeat("▓", n) + next + strings.Repeat("░", barCells-n-1)
}
