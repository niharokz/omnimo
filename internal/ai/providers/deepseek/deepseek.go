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
	return &Client{cfg: cfg, http: &http.Client{}}
}

func (c *Client) Name() string { return c.cfg.OnlineProvider() }

// Ask sends one request. It tries once more only when the provider was too
// busy to start: a call that may have been charged is never repeated.
func (c *Client) Ask(ctx context.Context, r ai.Request) (string, ai.Usage, error) {
	model := c.cfg.OnlineModelFast()
	if r.Tier == ai.TierDeep {
		model = c.cfg.OnlineModelDeep()
	}
	if model == "" {
		return "", ai.Usage{}, &ai.RefusedError{Msg: fmt.Sprintf("no online model configured for tier %q", r.Tier)}
	}

	payload := map[string]any{
		"model":       model,
		"messages":    r.Messages(),
		"stream":      false,
		"temperature": c.cfg.OnlineTemperature(),
	}
	if r.MaxTokens > 0 {
		payload["max_tokens"] = r.MaxTokens
	}
	if r.JSON {
		payload["response_format"] = map[string]string{"type": "json_object"}
		payload["temperature"] = 0
	}
	if c.cfg.OnlineProvider() == "deepseek" { // on by default there: slower, and its thoughts are charged
		payload["thinking"] = map[string]string{"type": "disabled"}
	}

	text, usage, again, err := c.doRequest(ctx, payload)
	if again {
		select {
		case <-ctx.Done():
			return "", ai.Usage{}, err
		case <-time.After(retryWait):
		}
		text, usage, _, err = c.doRequest(ctx, payload)
	}
	return text, usage, err
}

// retryWait is the pause before the second try. A variable for the tests.
var retryWait = 2 * time.Second

// doRequest makes one call to the provider. again = it never started, so it may be tried once more.
func (c *Client) doRequest(ctx context.Context, payload map[string]any) (text string, usage ai.Usage, again bool, err error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", usage, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.OnlineBaseURL()+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", usage, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.OnlineAPIKey())

	resp, err := c.http.Do(req)
	if err != nil {
		return "", usage, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		busy := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return "", usage, busy, &ai.RefusedError{Msg: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Prompt     int64 `json:"prompt_tokens"`
			Cached     int64 `json:"prompt_cache_hit_tokens"`
			Completion int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", usage, false, fmt.Errorf("decoding response: %w", err)
	}
	usage = ai.Usage{Input: parsed.Usage.Prompt - parsed.Usage.Cached, Cached: parsed.Usage.Cached, Output: parsed.Usage.Completion}
	if len(parsed.Choices) == 0 || strings.TrimSpace(parsed.Choices[0].Message.Content) == "" {
		return "", usage, false, fmt.Errorf("the answer was empty")
	}
	text = strings.TrimSpace(parsed.Choices[0].Message.Content)
	if parsed.Choices[0].FinishReason == "length" {
		text += " …"
	}
	return text, usage, false, nil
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
