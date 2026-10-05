package bot

import (
	"encoding/json"
	"regexp"
	"strings"
)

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
