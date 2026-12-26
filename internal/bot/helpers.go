package bot

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// headBytes returns at most n bytes from the start of s, never cutting a
// multi-byte character in half.
func headBytes(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// tailBytes is headBytes for the end of s.
func tailBytes(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

var (
	codeFenceRe = regexp.MustCompile("```(?:json)?")
	jsonBlockRe = regexp.MustCompile(`(?s)\{.*?\}`)
	thinkTagRe  = regexp.MustCompile(`(?s)<think>.*?</think>`)
)

// stripThinking removes <think>...</think> reasoning blocks some models
// emit, leaving only the final answer.
func stripThinking(text string) string {
	cleaned := strings.TrimSpace(thinkTagRe.ReplaceAllString(text, ""))
	if cleaned == "" {
		return strings.TrimSpace(text)
	}
	return cleaned
}

// extractJSON pulls the first {...} block out of a model response that may
// be wrapped in markdown code fences or chatty prose around it.
func extractJSON(raw string) (map[string]any, bool) {
	cleaned := strings.TrimSpace(codeFenceRe.ReplaceAllString(raw, ""))
	cleaned = strings.TrimRight(cleaned, "`")
	m := jsonBlockRe.FindString(cleaned)
	if m == "" {
		return nil, false
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(m), &out); err != nil {
		return nil, false
	}
	return out, true
}

func parseFactJSON(raw string) (key, value string, hasFact bool) {
	obj, ok := extractJSON(raw)
	if !ok {
		return "", "", false
	}
	hasFact, _ = obj["has_fact"].(bool)
	key, _ = obj["key"].(string)
	value, _ = obj["value"].(string)
	return key, value, hasFact
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

var (
	boldRe    = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	headingRe = regexp.MustCompile(`(?m)^#{1,6}\s+`)
)

// plainText takes the marks out that a model writes although it was told not
// to: the messages have no markup, so they would show as stars.
func plainText(s string) string {
	return strings.TrimSpace(headingRe.ReplaceAllString(boldRe.ReplaceAllString(s, "$1"), ""))
}
