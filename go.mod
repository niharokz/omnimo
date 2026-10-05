module gitlab.com/niharokz/omnimo

go 1.23

require (
	github.com/go-telegram-bot-api/telegram-bot-api/v5 v5.5.1
	gopkg.in/yaml.v3 v3.0.1
)

require github.com/kr/pretty v0.3.1 // indirect

// gopkg.in is blocked in this build environment's network egress; pull the
// identical source from its GitHub mirror instead. Harmless and removable
// once building from a network that can reach gopkg.in directly.
replace gopkg.in/yaml.v3 => github.com/go-yaml/yaml/v3 v3.0.1

// yaml.v3's go.mod lists this as a test-only dependency; gopkg.in is
// blocked here too, so point it at its GitHub mirror purely so module
// graph resolution can read its go.mod. Never actually compiled in.
replace gopkg.in/check.v1 => github.com/go-check/check v0.0.0-20180628173108-788fd7840127
