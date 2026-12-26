// Package ollama talks to a local Ollama server: single-shot and streaming
// chat completions, plus model management (list/pull/delete) used both by
// the `omnimo models` CLI and by the startup auto-pull routine.
package ollama

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/config"
)

// Client is an ai.Provider backed by a local Ollama instance. It re-reads
// model names and limits from config on every call.
type Client struct {
	cfg  *config.Config
	http *http.Client
}

func New(cfg *config.Config) *Client {
	return &Client{cfg: cfg, http: &http.Client{}}
}

func (c *Client) Name() string { return "ollama" }

// ModelFor is the configured model of a tier.
func (c *Client) ModelFor(tier ai.Tier) string {
	if tier == ai.TierDeep {
		return c.cfg.ModelDeep()
	}
	return c.cfg.ModelFast()
}

func (c *Client) Ask(ctx context.Context, r ai.Request) (string, ai.Usage, error) {
	text, err := c.AskStream(ctx, r, nil)
	return text, ai.Usage{}, err
}

// chatRequest carries the limits with every call: the server's own settings
// for threads are not honoured by every version of Ollama.
type chatRequest struct {
	Model     string         `json:"model"`
	Messages  []ai.Message   `json:"messages"`
	Stream    bool           `json:"stream"`
	Format    string         `json:"format,omitempty"`
	KeepAlive string         `json:"keep_alive"`
	Options   map[string]any `json:"options"`
}

type chatStreamChunk struct {
	Message struct {
		Content string `json:"content"`
	} `json:"message"`
	Done  bool   `json:"done"`
	Error string `json:"error"`
}

// AskStream always asks Ollama to stream (simplest single code path). onChunk
// gets the full text so far each time new tokens arrive; nil = only the final
// text. The patience window is entirely the caller's, via ctx.
func (c *Client) AskStream(ctx context.Context, r ai.Request, onChunk func(string)) (string, error) {
	model := c.ModelFor(r.Tier)
	if model == "" {
		return "", fmt.Errorf("ollama: no model configured for this tier")
	}
	cr := chatRequest{Model: model, Messages: r.Messages(), Stream: true,
		KeepAlive: fmt.Sprintf("%ds", int(c.cfg.OllamaKeepAlive().Seconds())),
		Options:   map[string]any{"num_thread": c.cfg.OllamaThreads(), "num_ctx": c.cfg.OllamaContextTokens()}}
	if r.JSON {
		cr.Format = "json"
		cr.Options["temperature"] = 0
	}
	if r.MaxTokens > 0 {
		cr.Options["num_predict"] = r.MaxTokens
	}
	body, err := json.Marshal(cr)
	if err != nil {
		return "", fmt.Errorf("ollama: encoding request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.OllamaHost()+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", ai.NewUnavailableError(fmt.Sprintf("ollama: request failed: %v", err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ollama: HTTP %d from %s", resp.StatusCode, model)
	}

	var full strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var chunk chatStreamChunk
		if err := json.Unmarshal(line, &chunk); err != nil {
			continue // skip malformed lines rather than aborting the whole stream
		}
		if chunk.Error != "" {
			return full.String(), fmt.Errorf("ollama: %s", chunk.Error)
		}
		if chunk.Message.Content != "" {
			full.WriteString(chunk.Message.Content)
			if onChunk != nil {
				onChunk(full.String())
			}
		}
		if chunk.Done {
			return full.String(), nil
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return full.String(), ctx.Err()
		}
		return full.String(), fmt.Errorf("ollama: reading stream: %w", err)
	}
	return full.String(), fmt.Errorf("ollama: the answer stopped in the middle")
}

// ── Model management ───────────────────────────────────────────────────

type ModelInfo struct {
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

// ListModels returns the models on the disk, Loaded those in memory now.
func (c *Client) ListModels(ctx context.Context) ([]ModelInfo, error) {
	return c.models(ctx, "/api/tags")
}

func (c *Client) Loaded(ctx context.Context) ([]ModelInfo, error) { return c.models(ctx, "/api/ps") }

// Unload takes a model out of memory at once.
func (c *Client) Unload(ctx context.Context, model string) error {
	body, _ := json.Marshal(map[string]any{"model": model, "keep_alive": 0})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.OllamaHost()+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return ai.NewUnavailableError(fmt.Sprintf("ollama: unload failed: %v", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama: unload HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) models(ctx context.Context, path string) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.OllamaHost()+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ai.NewUnavailableError(fmt.Sprintf("ollama: list failed: %v", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ollama: list HTTP %d", resp.StatusCode)
	}
	var out struct {
		Models []ModelInfo `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("ollama: decoding tags response: %w", err)
	}
	return out.Models, nil
}

// PullProgress is reported once per status line Ollama sends while pulling.
type PullProgress struct {
	Status    string
	Completed int64
	Total     int64
}

// Pull streams a model download, calling onProgress for each status update.
// Blocks until the pull finishes or ctx is cancelled.
func (c *Client) Pull(ctx context.Context, model string, onProgress func(PullProgress)) error {
	body, err := json.Marshal(map[string]any{"name": model, "stream": true})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.OllamaHost()+"/api/pull", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return ai.NewUnavailableError(fmt.Sprintf("ollama: pull request failed: %v", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama: pull HTTP %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var p struct {
			Status    string `json:"status"`
			Completed int64  `json:"completed"`
			Total     int64  `json:"total"`
			Error     string `json:"error"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &p); err != nil {
			continue
		}
		if p.Error != "" {
			return fmt.Errorf("ollama: pull error: %s", p.Error)
		}
		if onProgress != nil {
			onProgress(PullProgress{Status: p.Status, Completed: p.Completed, Total: p.Total})
		}
	}
	return scanner.Err()
}

func (c *Client) Delete(ctx context.Context, model string) error {
	body, _ := json.Marshal(map[string]string{"name": model})
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.cfg.OllamaHost()+"/api/delete", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return ai.NewUnavailableError(fmt.Sprintf("ollama: delete failed: %v", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("ollama: delete HTTP %d", resp.StatusCode)
	}
	return nil
}
