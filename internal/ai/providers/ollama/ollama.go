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

// Client is an ai.Provider and ai.StreamingProvider backed by a local Ollama
// instance. It re-reads model names from config on every call, so a config
// reload (e.g. after an auto-pull) takes effect on the next request without
// a restart.
type Client struct {
	cfg  *config.Config
	http *http.Client
}

func New(cfg *config.Config) *Client {
	return &Client{cfg: cfg, http: &http.Client{}}
}

func (c *Client) Name() string { return "ollama" }

func (c *Client) modelFor(tier ai.Tier) string {
	if tier == ai.TierDeep {
		return c.cfg.ModelDeep()
	}
	return c.cfg.ModelFast()
}

func (c *Client) Ask(ctx context.Context, prompt, system string, tier ai.Tier) (string, error) {
	return c.chat(ctx, c.modelFor(tier), system, prompt, nil)
}

func (c *Client) AskStream(ctx context.Context, prompt, system string, tier ai.Tier, onChunk func(string)) (string, error) {
	return c.chat(ctx, c.modelFor(tier), system, prompt, onChunk)
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
}

type chatStreamChunk struct {
	Message struct {
		Content string `json:"content"`
	} `json:"message"`
	Done  bool   `json:"done"`
	Error string `json:"error"`
}

// chat always asks Ollama to stream (simplest single code path); when
// onChunk is nil the caller just gets the final accumulated text, same as a
// non-streaming call. The timeout/patience window is entirely the caller's
// responsibility via ctx — this function never imposes its own.
func (c *Client) chat(ctx context.Context, model, system, prompt string, onChunk func(string)) (string, error) {
	if model == "" {
		return "", fmt.Errorf("ollama: no model configured for this tier")
	}
	var messages []chatMessage
	if system != "" {
		messages = append(messages, chatMessage{Role: "system", Content: system})
	}
	messages = append(messages, chatMessage{Role: "user", Content: prompt})

	body, err := json.Marshal(chatRequest{Model: model, Messages: messages, Stream: true})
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
			break
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return full.String(), ctx.Err()
		}
		return full.String(), fmt.Errorf("ollama: reading stream: %w", err)
	}
	return full.String(), nil
}

// ── Model management ───────────────────────────────────────────────────

type ModelInfo struct {
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

func (c *Client) ListModels(ctx context.Context) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.OllamaHost()+"/api/tags", nil)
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
