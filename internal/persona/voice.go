package persona

import (
	"os"
	"strings"

	"gitlab.com/niharokz/omnimo/internal/config"
)

// Voice serves the bot's own fixed messages from <data>/persona/omnimo.md.
// The file is re-read on every call, so edits are live immediately; a
// missing file, missing section or empty section falls back to the embedded
// default for that key.
type Voice struct{ cfg *config.Config }

func NewVoice(cfg *config.Config) *Voice { return &Voice{cfg: cfg} }

// Text returns the message for key (start, help, denied, error, slowdown),
// substituting {{user}} and any extra vars (e.g. "seconds").
func (v *Voice) Text(key string, vars map[string]string) string {
	text := ""
	if data, err := os.ReadFile(v.cfg.OmnimoVoiceFile()); err == nil {
		text = sections(render(v.cfg, string(data)))[key]
	}
	if text == "" {
		def, _ := Default(FileOmnimo)
		text = sections(render(v.cfg, def))[key]
	}
	for k, val := range vars {
		text = strings.ReplaceAll(text, "{{"+k+"}}", val)
	}
	return text
}

// sections splits "## key\nbody" markdown into key -> trimmed body.
func sections(doc string) map[string]string {
	out := map[string]string{}
	key := ""
	var body []string
	flush := func() {
		if key != "" {
			out[key] = strings.TrimSpace(strings.Join(body, "\n"))
		}
	}
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "## ") {
			flush()
			key, body = strings.ToLower(strings.TrimSpace(line[3:])), nil
			continue
		}
		body = append(body, line)
	}
	flush()
	return out
}
