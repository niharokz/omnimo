package ollama

import (
	"context"
	"regexp"
	"strconv"
	"strings"
)

// EnsureResult reports what EnsureModels did for one configured model name.
type EnsureResult struct {
	Model       string
	Action      string // "already-present" | "pulled" | "pull-failed" | "skipped-too-large" | "size-unknown-pulling"
	EstimatedGB float64
	Err         error
}

// EnsureModels checks the given wanted model names against what's already
// pulled, and for anything missing, estimates its size from the tag name
// and either pulls it (if it fits within memLimitGB with headroom) or skips
// it with a reason. This is a best-effort heuristic, not an exact size
// lookup — Ollama doesn't expose pre-download size over a simple REST call,
// so a model whose size can't be guessed from its name is pulled anyway
// with a note, rather than blocked.
//
// Runs with a 2GB reserved headroom below memLimitGB for container/runtime
// overhead, matching OLLAMA_MAX_LOADED_MODELS=1 (only one model resident at
// a time, so the constraint is per-model size, not the sum of fast+deep).
func EnsureModels(ctx context.Context, client *Client, wanted []string, memLimitGB float64, onPullProgress func(model string, p PullProgress)) []EnsureResult {
	const headroomGB = 2.0
	budget := memLimitGB - headroomGB
	if budget <= 0 {
		budget = memLimitGB // degenerate config; don't block everything
	}

	installed := map[string]bool{}
	if models, err := client.ListModels(ctx); err == nil {
		for _, m := range models {
			installed[m.Name] = true
		}
	}

	seen := map[string]bool{}
	var results []EnsureResult
	for _, name := range wanted {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true

		if installed[name] {
			results = append(results, EnsureResult{Model: name, Action: "already-present"})
			continue
		}

		estGB, known := estimateSizeGB(name)
		if known && estGB > budget {
			results = append(results, EnsureResult{Model: name, Action: "skipped-too-large", EstimatedGB: estGB})
			continue
		}

		action := "pulled"
		if !known {
			action = "size-unknown-pulling"
		}
		err := client.Pull(ctx, name, func(p PullProgress) {
			if onPullProgress != nil {
				onPullProgress(name, p)
			}
		})
		if err != nil {
			results = append(results, EnsureResult{Model: name, Action: "pull-failed", EstimatedGB: estGB, Err: err})
			continue
		}
		results = append(results, EnsureResult{Model: name, Action: action, EstimatedGB: estGB})
	}
	return results
}

var paramCountRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*b\b`)

// EstimateSizeGB is estimateSizeGB for a model that is not on the disk yet.
func EstimateSizeGB(tag string) (gb float64, known bool) { return estimateSizeGB(tag) }

// estimateSizeGB guesses a quantized model's on-disk/RAM footprint in GB
// from the parameter count in its tag (e.g. "qwen2.5:7b-instruct-q4_K_M" →
// 7B params). Assumes ~4-bit quantization (~0.6GB per billion params, the
// common case for *-q4_K_M tags) unless the tag says otherwise. Returns
// known=false when no parameter count can be parsed, so the caller treats
// it as "pull anyway, just let me know."
func estimateSizeGB(tag string) (gb float64, known bool) {
	m := paramCountRe.FindStringSubmatch(tag)
	if m == nil {
		return 0, false
	}
	params, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}

	bitsPerParam := 4.5 // default: assume q4-class quantization
	lower := strings.ToLower(tag)
	switch {
	case strings.Contains(lower, "q8"), strings.Contains(lower, "fp8"):
		bitsPerParam = 8.5
	case strings.Contains(lower, "q2"):
		bitsPerParam = 2.5
	case strings.Contains(lower, "fp16"), strings.Contains(lower, "f16"):
		bitsPerParam = 16.5
	}

	gb = params * bitsPerParam / 8.0
	return gb, true
}
