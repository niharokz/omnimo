// Package deepseek implements ai.Provider against any OpenAI-compatible
// chat-completions API (DeepSeek by default, per config.yml's
// ai.online.base_url). Not actually DeepSeek-specific beyond the name and
// default base URL — a future online provider is a sibling package plus a
// registry entry in internal/brain, never a change here.
package deepseek

import (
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

type Client struct {
	cfg  *config.Config
	http *http.Client
}

func New(cfg *config.Config) *Client {
	return &Client{cfg: cfg, http: &http.Client{Timeout: 60 * time.Second}}
}

func (c *Client) Name() string { return c.cfg.OnlineProvider() }

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (c *Client) Ask(ctx context.Context, prompt, system string, tier ai.Tier) (string, error) {
	model := c.cfg.OnlineModelFast()
	if tier == ai.TierDeep {
		model = c.cfg.OnlineModelDeep()
	}
	if model == "" {
		return "", fmt.Errorf("deepseek: no online model configured for tier %q", tier)
	}

	var messages []chatMessage
	if system != "" {
		messages = append(messages, chatMessage{Role: "system", Content: system})
	}
	messages = append(messages, chatMessage{Role: "user", Content: prompt})

	payload := map[string]any{
		"model":       model,
		"messages":    messages,
		"stream":      false,
		"temperature": c.cfg.OnlineTemperature(),
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		text, retryable, err := c.doRequest(ctx, payload)
		if err == nil {
			return text, nil
		}
		lastErr = err
		if !retryable {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(5*(attempt+1)) * time.Second):
		}
	}
	return "", fmt.Errorf("deepseek: failed after retries: %w", lastErr)
}

func (c *Client) doRequest(ctx context.Context, payload map[string]any) (text string, retryable bool, err error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", false, err
	}
	url := c.cfg.OnlineBaseURL() + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.OnlineAPIKey())

	resp, err := c.http.Do(req)
	if err != nil {
		return "", true, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		return "", true, fmt.Errorf("rate limited (429)")
	}
	if resp.StatusCode >= 500 {
		return "", true, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", false, fmt.Errorf("decoding response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return "", false, fmt.Errorf("empty choices in response")
	}
	return parsed.Choices[0].Message.Content, false, nil
}

// Balance is DeepSeek's account balance, as reported for /stats — this is
// what "usage" means here: DeepSeek's API has no token-usage history
// endpoint, only a live account balance, so that's what we surface.
type BalanceInfo struct {
	Currency        string `json:"currency"`
	TotalBalance    string `json:"total_balance"`
	GrantedBalance  string `json:"granted_balance"`
	ToppedUpBalance string `json:"topped_up_balance"`
}

type Balance struct {
	IsAvailable  bool          `json:"is_available"`
	BalanceInfos []BalanceInfo `json:"balance_infos"`
}

// GetBalance hits DeepSeek's account-balance endpoint, which lives at
// /user/balance on the bare API host — not under /v1 like chat completions
// — so this strips any "/v1" suffix from ai.online.base_url rather than
// reusing it as-is. DeepSeek-specific (the generic OpenAI-compatible
// Provider interface has nothing like this), so callers (bot/stats.go)
// only call it when ai.online.provider is actually "deepseek".
func (c *Client) GetBalance(ctx context.Context) (Balance, error) {
	host := strings.TrimSuffix(strings.TrimRight(c.cfg.OnlineBaseURL(), "/"), "/v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host+"/user/balance", nil)
	if err != nil {
		return Balance{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.OnlineAPIKey())

	resp, err := c.http.Do(req)
	if err != nil {
		return Balance{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Balance{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var bal Balance
	if err := json.NewDecoder(resp.Body).Decode(&bal); err != nil {
		return Balance{}, fmt.Errorf("decoding balance response: %w", err)
	}
	return bal, nil
}
