package telegram

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// Telegram turns parts of a plain text into links, mentions, commands and
// phone numbers by itself. In a text of another program that must not happen:
// a changelog, a file name or a word of Claude's would become something to
// tap. So this is the other way round: a word stays normal text only when
// there is nothing in it that Telegram could look at (letters, small numbers,
// a version, common punctuation). Every other word is shown as inline code,
// in which Telegram looks for nothing.

var (
	linkRe    = regexp.MustCompile(`^https://[A-Za-z0-9./:_~%?=&-]+$`)
	commandRe = regexp.MustCompile(`(^|[ "(])(/(?:(?:link|back|offer|restart|logs) [a-z0-9][a-z0-9-]*|[a-z]+))`)
	numberRe  = regexp.MustCompile(`\+?[0-9][0-9 ()-]{5,}[0-9]`) // what may be a phone or a card number
	versionRe = regexp.MustCompile(`^v?[0-9]{1,4}(\.[0-9]{1,4}){1,2}$`)
	clockRe   = regexp.MustCompile(`^[0-9]{1,2}:[0-9]{2}$`)
	digitsRe  = regexp.MustCompile(`[0-9]{5}`)
)

// Telegram looks at 100 entities of a message and leaves out the rest: a text
// with more is all code.
const maxMarks = 90

const (
	plainASCII = `"'()*+,-;<=>[]^_{|}~!?%&`
	plainOther = "·…–—“”‘’•"
	edges      = `.,;:!?"'()`
)

// marks returns the inline code of a text. links: a line that is Trove's own
// link, with "Open for …" in the next one, stays a link; it is what you asked for.
func marks(text string, links bool) []tgbotapi.MessageEntity {
	var out []tgbotapi.MessageEntity
	at := 0 // in UTF-16 units, as Telegram counts
	lines := strings.SplitAfter(text, "\n")
	for i, line := range lines {
		bare := strings.TrimSuffix(line, "\n")
		if !links || !linkRe.MatchString(bare) || i+1 == len(lines) || !strings.HasPrefix(lines[i+1], "Open for ") {
			for _, s := range codeSpans(bare) {
				out = append(out, tgbotapi.MessageEntity{Type: "code", Offset: at + units(bare[:s[0]]), Length: units(bare[s[0]:s[1]])})
			}
		}
		at += units(line)
	}
	if len(out) > maxMarks {
		return []tgbotapi.MessageEntity{{Type: "code", Length: units(text)}}
	}
	return out
}

var headRe = regexp.MustCompile(`^[^\sA-Za-z0-9]+ ([a-z0-9][a-z0-9-]* v?[0-9][0-9.]*(?: → [0-9][0-9.]*)?|Claude)(?:[:\s]|$)`)

// head makes the name and the version at the start of a message bold, so that
// the eye finds it in a chat with many of them.
func head(text string, code []tgbotapi.MessageEntity) []tgbotapi.MessageEntity {
	m := headRe.FindStringSubmatchIndex(text)
	if m == nil {
		return code
	}
	bold := tgbotapi.MessageEntity{Type: "bold", Offset: units(text[:m[2]]), Length: units(text[m[2]:m[3]])}
	if len(code) > 0 && code[0].Offset < bold.Offset+bold.Length {
		return code
	}
	return append([]tgbotapi.MessageEntity{bold}, code...)
}

func units(s string) int { return len(utf16.Encode([]rune(s))) }

// codeSpans: from and to of each part of a line that is code. Two of them
// with one space between are one.
func codeSpans(line string) [][2]int {
	code := make([]bool, len(line)+1)
	mark := func(from, to int) {
		for ; from < to; from++ {
			code[from] = true
		}
	}
	for from := 0; from < len(line); {
		n := strings.IndexAny(line[from:], " \t")
		if n < 0 {
			n = len(line) - from
		}
		if word := line[from : from+n]; !isPlain(word) {
			left := len(word) - len(strings.TrimLeft(word, edges))
			mark(from+left, from+len(strings.TrimRight(word, edges)))
		}
		from += n + 1
	}
	for _, m := range commandRe.FindAllStringSubmatchIndex(line, -1) {
		mark(m[4], m[5])
	}
	for _, m := range numberRe.FindAllStringIndex(line, -1) {
		mark(m[0], m[1])
	}
	var out [][2]int
	for i := 0; i < len(line); i++ {
		if !code[i] {
			continue
		}
		from := i
		for code[i] || (i < len(line) && line[i] == ' ' && code[i+1]) {
			i++
		}
		out = append(out, [2]int{from, i})
	}
	return out
}

func isPlain(word string) bool {
	word = strings.Trim(word, edges)
	if versionRe.MatchString(word) || clockRe.MatchString(word) {
		return true
	}
	if digitsRe.MatchString(word) {
		return false
	}
	for _, r := range word {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(plainASCII, r)):
		case r > unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsMark(r) || unicode.In(r, unicode.So, unicode.Sm) || strings.ContainsRune(plainOther, r)):
		default:
			return false
		}
	}
	return true
}
