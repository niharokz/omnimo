package bot

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// matchedSections scores each configured context section by keyword hit
// count against the query, returning sections with at least one hit,
// highest score first.
func (b *Bot) matchedSections(query string) []string {
	q := strings.ToLower(query)
	type scored struct {
		section string
		score   int
	}
	var results []scored
	for section, keywords := range b.cfg.ContextKeywords() {
		score := 0
		for _, kw := range keywords {
			if strings.Contains(q, strings.ToLower(kw)) {
				score++
			}
		}
		if score > 0 {
			results = append(results, scored{section, score})
		}
	}
	sort.Slice(results, func(i, j int) bool { return results[i].score > results[j].score })
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = r.section
	}
	return out
}

// gatherContext loads the content of every matched section's file, capped
// at context.max_chars each, for injection into the system prompt.
func (b *Bot) gatherContext(query string) string {
	files := b.cfg.ContextFiles()
	cap := b.cfg.ContextMaxChars()
	var parts []string
	for _, section := range b.matchedSections(query) {
		path, ok := files[section]
		if !ok {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		text := string(data)
		if len(text) > cap {
			text = text[:cap]
		}
		parts = append(parts, fmt.Sprintf("[%s]\n%s", section, text))
	}
	return strings.Join(parts, "\n\n")
}
