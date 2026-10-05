package telegram

import (
	"strings"
	"testing"
)

func TestSplitMessageUnderLimit(t *testing.T) {
	text := "short message"
	got := splitMessage(text, 4000)
	if len(got) != 1 || got[0] != text {
		t.Errorf("splitMessage(short) = %v, want [%q]", got, text)
	}
}

func TestSplitMessageNineThousandChars(t *testing.T) {
	// Build ~9000 chars as 90 lines of 100 chars each, so there are
	// plenty of newlines to split at near each 4000-char boundary.
	line := strings.Repeat("a", 99) + "\n"
	text := strings.Repeat(line, 90) // 90*100 = 9000 chars
	text = strings.TrimSuffix(text, "\n")

	chunks := splitMessage(text, 4000)
	if len(chunks) != 3 {
		t.Fatalf("got %d chunks, want 3: lengths=%v", len(chunks), chunkLens(chunks))
	}

	var rejoined strings.Builder
	for i, c := range chunks {
		if len(c) > 4000 {
			t.Errorf("chunk %d is %d chars, over the 4000 limit", i, len(c))
		}
		rejoined.WriteString(c)
	}
	if rejoined.String() != text {
		t.Error("rejoined chunks don't reconstruct the original text")
	}

	// Every chunk but possibly the last should end in a newline (split at
	// a line boundary rather than mid-line), since the text is all
	// newline-delimited 100-char lines.
	for i, c := range chunks[:len(chunks)-1] {
		if !strings.HasSuffix(c, "\n") {
			t.Errorf("chunk %d did not split at a newline: tail=%q", i, c[len(c)-20:])
		}
	}
}

func TestSplitMessageNoNewlineHardCuts(t *testing.T) {
	text := strings.Repeat("x", 9000) // no newlines at all
	chunks := splitMessage(text, 4000)
	if len(chunks) != 3 {
		t.Fatalf("got %d chunks, want 3", len(chunks))
	}
	if len(chunks[0]) != 4000 || len(chunks[1]) != 4000 || len(chunks[2]) != 1000 {
		t.Errorf("chunk lengths = %v, want [4000 4000 1000]", chunkLens(chunks))
	}
}

func chunkLens(chunks []string) []int {
	lens := make([]int, len(chunks))
	for i, c := range chunks {
		lens[i] = len(c)
	}
	return lens
}
