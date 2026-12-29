package telegram

import (
	"strings"
	"testing"
	"unicode/utf16"
)

// shown puts ‹ › around what is code.
func shown(text string, links bool) string {
	u, out, at := utf16.Encode([]rune(text)), "", 0
	for _, e := range marks(text, links) {
		out += string(utf16.Decode(u[at:e.Offset])) + "‹" + string(utf16.Decode(u[e.Offset:e.Offset+e.Length])) + "›"
		at = e.Offset + e.Length
	}
	return out + string(utf16.Decode(u[at:]))
}

func TestMarks(t *testing.T) {
	for text, want := range map[string]string{
		"🚀 trove 1.1.1 → 1.1.2":                     "🚀 trove 1.1.1 → 1.1.2",
		"▓▓▓▓▓░░░ testing the app · 2 of 5":         "▓▓▓▓▓░░░ testing the app · 2 of 5",
		"3 min, usually about 5":                    "3 min, usually about 5",
		"Server + app · 6 files":                    "Server + app · 6 files",
		"↩️ Cancelled. Again: /offer trove-server.": "↩️ Cancelled. Again: ‹/offer trove-server›.",
		"See README.md (and docs/a.md), ask @bob!":  "See ‹README.md› (and ‹docs/a.md›), ask ‹@bob›!",
		"evil.com":                        "‹evil.com›",
		"https://evil.com/x and t.me/you": "‹https://evil.com/x› and ‹t.me/you›",
		"tg://resolve?domain=x mailto:a@b.c #tag $BTC":   "‹tg://resolve?domain=x mailto:a@b.c #tag $BTC›",
		"call +1 (212) 555-0123 now, or 1.1.1.1":         "call ‹+1 (212) 555-0123› now, or ‹1.1.1.1›",
		"Everything is new. Really: at 08:31 it's fine.": "Everything is new. Really: at 08:31 it's fine.",
		"हिन्दी और ünïcode 😀":                            "हिन्दी और ünïcode 😀",
		"look\u200b.com ev\u2024il＠x":                    "‹look\u200b.com› ‹ev\u2024il＠x›"[:0] + "‹look\u200b.com ev\u2024il＠x›",
		"a `tick` and foo.sh":                            "a ‹`tick`› and ‹foo.sh›",
		"line one\nx.sh\nline three":                     "line one\n‹x.sh›\nline three",
	} {
		if got := shown(text, false); got != want {
			t.Errorf("%q\n got %q\nwant %q", text, got, want)
		}
	}
	link := "https://t.example.org/s/a?b=1"
	if got := shown("trove\n"+link+"\nOpen for 60 minutes.", true); strings.Contains(got, "‹") {
		t.Errorf("Trove's link is not a link: %q", got)
	}
	for _, text := range []string{link, "a\n" + link + "\nsomething else", "Open for 60 minutes.\n" + link} {
		if got := shown(text, true); !strings.Contains(got, "‹"+link+"›") {
			t.Errorf("a line of a project became a link: %q", got)
		}
	}
}

func TestHead(t *testing.T) {
	for text, want := range map[string]string{
		"🚀 trove 1.1.1 → 1.1.2\nNew.":        "trove 1.1.1 → 1.1.2",
		"❌ relay 1.2.9: the test failed":     "relay 1.2.9",
		"↩️ my-app 1.0.10 went back":         "my-app 1.0.10",
		"🤖 Claude: writing tests":            "Claude",
		"✅ On this server\nkronos 1.0.0":     "",
		"kronos 1.0.0 without a picture":     "",
		"❌ kronos (commit 1234567) failed":   "",
		"✅ Claudette is not him, 1.0 either": "",
	} {
		got := ""
		for _, e := range head(text, marks(text, false)) {
			if e.Type == "bold" {
				got = string(utf16.Decode(utf16.Encode([]rune(text))[e.Offset : e.Offset+e.Length]))
			}
		}
		if got != want {
			t.Errorf("%q: bold %q, want %q", text, got, want)
		}
	}
}
