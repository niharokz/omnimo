// Package trove is Omnimo's client for Trove, the homelab downloader
// container (http://trove:8080 on the shared "homelab" Docker network).
// Omnimo no longer downloads anything itself: /download is a thin front-end
// over this client. The contract is Trove's API.md (v1); only the endpoints
// Omnimo actually uses are wrapped here, one method each.
//
// The bearer token is passed in once at New() and only ever placed in the
// Authorization header. It is never logged, never part of an error message,
// and not printed by String()/%v/%+v on the Client.
package trove

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Job statuses, as reported in Job.Status (see API.md's status table).
const (
	StatusQueued      = "queued"
	StatusPaused      = "paused"
	StatusRetrying    = "retrying"
	StatusResolving   = "resolving"
	StatusDownloading = "downloading"
	StatusSeeding     = "seeding"
	StatusCompleted   = "completed"
	StatusPartial     = "partial"
	StatusFailed      = "failed"
	StatusCancelled   = "cancelled"
)

// Job is Trove's job object. Timestamps stay strings on purpose: Trove omits
// or blanks the ones that don't apply yet, and Omnimo never does arithmetic
// on them, so there is nothing to gain from parsing them.
type Job struct {
	ID       string   `json:"id"`
	URL      string   `json:"url"`
	Title    string   `json:"title"`
	Status   string   `json:"status"`
	Kind     string   `json:"kind"` // "playlist" for a playlist/channel parent, else ""
	Engine   string   `json:"engine"`
	Preset   string   `json:"preset"`
	Category string   `json:"category"`
	Priority string   `json:"priority"`
	Parent   string   `json:"parent"`
	Source   string   `json:"source"`
	Attempts int      `json:"attempts"`
	Error    string   `json:"error"`
	Files    []string `json:"files"`

	Added     string `json:"added"`
	Started   string `json:"started"`
	Finished  string `json:"finished"`
	NextRetry string `json:"next_retry"`
	SeedUntil string `json:"seed_until"`

	Percent    float64 `json:"percent"`
	DoneBytes  int64   `json:"done_bytes"`
	TotalBytes int64   `json:"total_bytes"`
	SpeedBps   int64   `json:"speed_bps"`
	EtaSeconds int64   `json:"eta_seconds"`
	Parts      int     `json:"parts"`
	FilesDone  int     `json:"files_done"`

	ChildrenDone  int `json:"children_done"`
	ChildrenTotal int `json:"children_total"`
	Skipped       int `json:"skipped"`
}

// AddRequest is the body of POST /jobs. Omnimo only ever sends Text (the
// whole Telegram message — Trove extracts the links itself) and, for
// --audio, Preset.
type AddRequest struct {
	Text   string `json:"text,omitempty"`
	Preset string `json:"preset,omitempty"`
}

// AddResult is one entry of POST /jobs's per-link results. Exactly one of
// Job (queued or duplicate) and Error (this link was refused) is set.
type AddResult struct {
	URL       string `json:"url"`
	Job       *Job   `json:"job,omitempty"`
	Duplicate bool   `json:"duplicate"`
	Error     string `json:"error,omitempty"`
}

// ErrUnreachable means the request never got an HTTP answer (container
// down, wrong network, DNS, timeout).
var ErrUnreachable = errors.New("Trove is unreachable")

// ErrNoToken means TROVE_TOKEN_OMNIMO is empty; no request is sent.
var ErrNoToken = errors.New("TROVE_TOKEN_OMNIMO is not set — add it to .env")

// APIError is a non-2xx answer from Trove. Error() is written to be shown
// to the user as-is.
type APIError struct {
	Status     int    // HTTP status
	Code       string // Trove's machine code: bad_request, unauthorized, conflict, ...
	Message    string // Trove's own "error" text; may be empty (e.g. a proxy's HTML 502)
	RetryAfter string // Retry-After header on 429, if any
}

func (e *APIError) Error() string {
	switch e.Status {
	case http.StatusUnauthorized:
		return "token rejected by Trove — check TROVE_TOKEN_OMNIMO in .env matches a client in Trove's config"
	case http.StatusForbidden:
		return "Trove refused that — the omnimo token is read-only, it needs scope: write"
	case http.StatusTooManyRequests:
		msg := "Trove has locked this client out after too many bad tokens"
		if e.RetryAfter != "" {
			msg += " (retry in " + e.RetryAfter + "s)"
		}
		return msg
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("Trove answered HTTP %d", e.Status)
}

// IsUnauthorized reports whether err is Trove rejecting the token (401).
func IsUnauthorized(err error) bool { return hasStatus(err, http.StatusUnauthorized) }

// IsConflict reports whether err is Trove saying the action doesn't fit the
// job's current status (409).
func IsConflict(err error) bool { return hasStatus(err, http.StatusConflict) }

// IsNotFound reports whether err is Trove not knowing the job (404).
func IsNotFound(err error) bool { return hasStatus(err, http.StatusNotFound) }

func hasStatus(err error, status int) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == status
}

// Client talks to one Trove instance. Safe for concurrent use.
type Client struct {
	base  string
	token string
	hc    *http.Client
}

// New builds a client. baseURL is e.g. "http://trove:8080"; timeout bounds
// each request. Redirects are never followed, so the token can't be sent
// anywhere but the configured host.
func New(baseURL, token string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &Client{
		base:  strings.TrimRight(baseURL, "/"),
		token: token,
		hc: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// String keeps the token out of any accidental %v / %+v of a Client.
func (c *Client) String() string { return "trove.Client{" + c.base + "}" }

// BaseURL is the configured Trove address (no token).
func (c *Client) BaseURL() string { return c.base }

const (
	apiPrefix   = "/api/v1"
	maxRespBody = 8 << 20 // a 200-job listing is well under this
)

var (
	idRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	actionRe = regexp.MustCompile(`^(pause|resume|cancel|retry|restart)$`)
)

// Add queues every link found in req.Text (POST /jobs). One result per
// link, in order; a link Trove already has comes back with Duplicate set.
func (c *Client) Add(ctx context.Context, req AddRequest) ([]AddResult, error) {
	var out struct {
		Results []AddResult `json:"results"`
	}
	if err := c.do(ctx, http.MethodPost, "/jobs", true, req, &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

// List returns jobs in one state: "open", "pending", "closed" or "all"
// (GET /jobs). Playlist items are left hidden — their parent shows the
// aggregate. limit <= 0 uses Trove's default.
func (c *Client) List(ctx context.Context, state string, limit int) ([]Job, error) {
	q := url.Values{}
	q.Set("state", state)
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out struct {
		Jobs []Job `json:"jobs"`
	}
	if err := c.do(ctx, http.MethodGet, "/jobs?"+q.Encode(), true, nil, &out); err != nil {
		return nil, err
	}
	return out.Jobs, nil
}

// Action applies pause|resume|cancel|retry|restart to a job
// (POST /jobs/{id}/{action}) and returns the updated job. A 409 means the
// action doesn't fit the job's status — see IsConflict.
func (c *Client) Action(ctx context.Context, id, action string) (*Job, error) {
	if !idRe.MatchString(id) {
		return nil, fmt.Errorf("invalid Trove job id %q", id)
	}
	if !actionRe.MatchString(action) {
		return nil, fmt.Errorf("unknown Trove action %q", action)
	}
	var out struct {
		Job Job `json:"job"`
	}
	if err := c.do(ctx, http.MethodPost, "/jobs/"+url.PathEscape(id)+"/"+action, true, nil, &out); err != nil {
		return nil, err
	}
	return &out.Job, nil
}

// Delete forgets a job (DELETE /jobs/{id}). withFiles also deletes the
// downloaded files; Omnimo's buttons never ask for that.
func (c *Client) Delete(ctx context.Context, id string, withFiles bool) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("invalid Trove job id %q", id)
	}
	path := "/jobs/" + url.PathEscape(id)
	if withFiles {
		path += "?files=true"
	}
	return c.do(ctx, http.MethodDelete, path, true, nil, nil)
}

// Health calls GET /health, which needs no token.
func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/health", false, nil, nil)
}

// do runs one request. Non-2xx answers become *APIError, transport failures
// become ErrUnreachable, and a nil out discards the body.
func (c *Client) do(ctx context.Context, method, path string, auth bool, in, out any) error {
	if auth && c.token == "" {
		return ErrNoToken
	}

	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encoding request for Trove: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+apiPrefix+path, body)
	if err != nil {
		return fmt.Errorf("building Trove request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "omnimo")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Drop the *url.Error wrapper so the message doesn't repeat the URL.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBody))
	if err != nil {
		return fmt.Errorf("%w: reading answer: %v", ErrUnreachable, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		ae := &APIError{Status: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
		var eb struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.Unmarshal(raw, &eb) == nil {
			ae.Message, ae.Code = eb.Error, eb.Code
		}
		return ae
	}

	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("unexpected answer from Trove: %w", err)
	}
	return nil
}
