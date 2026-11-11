package trove

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testToken = "test-token-0123456789-abcdefghijklmnop"

// newTestClient starts an httptest server running h and returns a client
// pointed at it.
func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(srv.URL, testToken, 5*time.Second), srv
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestAddQueuedSendsTextPresetAndBearer(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/jobs" {
			t.Errorf("got %s %s, want POST /api/v1/jobs", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
			t.Errorf("Authorization = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("body not JSON: %v", err)
		}
		if got["text"] != "grab this https://youtu.be/x" || got["preset"] != "audio" {
			t.Errorf("body = %s", body)
		}
		if _, has := got["url"]; has {
			t.Errorf("body should only carry text/preset: %s", body)
		}
		writeJSON(w, http.StatusCreated, map[string]any{"results": []map[string]any{
			{"url": "https://youtu.be/x", "duplicate": false, "job": map[string]any{
				"id": "t-1", "title": "A video", "status": "queued", "preset": "audio",
			}},
		}})
	})

	res, err := c.Add(context.Background(), AddRequest{Text: "grab this https://youtu.be/x", Preset: "audio"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if len(res) != 1 || res[0].Duplicate || res[0].Job == nil || res[0].Job.ID != "t-1" || res[0].Job.Status != StatusQueued {
		t.Fatalf("results = %+v", res)
	}
}

func TestAddOmitsEmptyPreset(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "preset") {
			t.Errorf("empty preset must not be sent: %s", body)
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": []any{}})
	})
	if _, err := c.Add(context.Background(), AddRequest{Text: "https://x.example/a.zip"}); err != nil {
		t.Fatal(err)
	}
}

func TestAddDuplicateAndPerLinkError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"results": []map[string]any{
			{"url": "https://a.example/v", "duplicate": true, "job": map[string]any{
				"id": "t-9", "title": "Seen before", "status": "completed",
			}},
			{"url": "ftp://b.example/f", "duplicate": false, "error": "only http, https and magnet links are accepted"},
		}})
	})
	res, err := c.Add(context.Background(), AddRequest{Text: "x"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("len = %d", len(res))
	}
	if !res[0].Duplicate || res[0].Job == nil || res[0].Job.Title != "Seen before" {
		t.Errorf("duplicate result = %+v", res[0])
	}
	if res[1].Job != nil || !strings.Contains(res[1].Error, "only http") {
		t.Errorf("error result = %+v", res[1])
	}
}

func TestUnauthorizedIsActionableAndNeverLeaksToken(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or wrong token", "code": "unauthorized"})
	})
	_, err := c.List(context.Background(), "open", 0)
	if err == nil || !IsUnauthorized(err) {
		t.Fatalf("err = %v, want 401", err)
	}
	if !strings.Contains(err.Error(), "token rejected") {
		t.Errorf("message = %q, want it to say the token was rejected", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("error leaks the token: %q", err)
	}
	if strings.Contains(c.String(), testToken) {
		t.Errorf("String() leaks the token: %q", c.String())
	}
}

func TestForbiddenAndLockout(t *testing.T) {
	var status int32 = http.StatusForbidden
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if s := int(atomic.LoadInt32(&status)); s == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "1800")
		}
		writeJSON(w, int(atomic.LoadInt32(&status)), map[string]string{"error": "x", "code": "y"})
	})
	_, err := c.Add(context.Background(), AddRequest{Text: "x"})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("403 message = %v", err)
	}
	atomic.StoreInt32(&status, http.StatusTooManyRequests)
	_, err = c.Add(context.Background(), AddRequest{Text: "x"})
	if err == nil || !strings.Contains(err.Error(), "locked") || !strings.Contains(err.Error(), "1800") {
		t.Errorf("429 message = %v", err)
	}
}

func TestListQueryAndJobFields(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/jobs" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if q := r.URL.Query(); q.Get("state") != "closed" || q.Get("limit") != "15" {
			t.Errorf("query = %v", q)
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []map[string]any{{
			"id": "t-3f9a1c0b2e", "url": "https://youtu.be/x", "title": "Some video",
			"status": "downloading", "kind": "", "engine": "ytdlp", "preset": "best",
			"attempts": 0, "error": "", "files": []string{"videos/a.mp4"},
			"added": "2026-10-20T09:30:00+05:30", "started": "", "finished": "",
			"percent": 62.4, "done_bytes": 432013312, "total_bytes": 692060160,
			"speed_bps": 8598323, "eta_seconds": 30, "parts": 16,
			"children_done": 3, "children_total": 12, "skipped": 1,
		}}})
	})
	jobs, err := c.List(context.Background(), "closed", 15)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("len = %d", len(jobs))
	}
	j := jobs[0]
	if j.ID != "t-3f9a1c0b2e" || j.Status != StatusDownloading || j.Percent != 62.4 ||
		j.DoneBytes != 432013312 || j.TotalBytes != 692060160 || j.SpeedBps != 8598323 ||
		j.EtaSeconds != 30 || j.ChildrenDone != 3 || j.ChildrenTotal != 12 || len(j.Files) != 1 {
		t.Errorf("job = %+v", j)
	}
}

func TestListOmitsLimitWhenZero(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("limit") {
			t.Errorf("limit should be omitted: %s", r.URL.RawQuery)
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []any{}})
	})
	if _, err := c.List(context.Background(), "open", 0); err != nil {
		t.Fatal(err)
	}
}

func TestActionSuccess(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/jobs/t-abc/pause" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, http.StatusOK, map[string]any{"job": map[string]any{"id": "t-abc", "status": "paused"}})
	})
	j, err := c.Action(context.Background(), "t-abc", "pause")
	if err != nil {
		t.Fatalf("Action: %v", err)
	}
	if j.ID != "t-abc" || j.Status != StatusPaused {
		t.Errorf("job = %+v", j)
	}
}

func TestActionConflictAndNotFound(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "t-gone") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such job", "code": "not_found"})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": "cannot pause a completed job", "code": "conflict"})
	})
	_, err := c.Action(context.Background(), "t-done", "pause")
	if !IsConflict(err) {
		t.Fatalf("err = %v, want 409", err)
	}
	if !strings.Contains(err.Error(), "cannot pause a completed job") {
		t.Errorf("409 should carry Trove's own message, got %q", err)
	}
	_, err = c.Action(context.Background(), "t-gone", "cancel")
	if !IsNotFound(err) {
		t.Errorf("err = %v, want 404", err)
	}
}

func TestActionRejectsBadInputWithoutARequest(t *testing.T) {
	var hits int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) })
	for _, tc := range []struct{ id, action string }{
		{"../etc/passwd", "pause"},
		{"t-1/cancel", "pause"},
		{"", "pause"},
		{"t-1", "explode"},
	} {
		if _, err := c.Action(context.Background(), tc.id, tc.action); err == nil {
			t.Errorf("Action(%q,%q) should fail", tc.id, tc.action)
		}
	}
	if err := c.Delete(context.Background(), "a/b", false); err == nil {
		t.Error("Delete with a slash in the id should fail")
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Errorf("%d request(s) reached the server", n)
	}
}

func TestDelete(t *testing.T) {
	var gotQuery string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/jobs/t-1" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.Delete(context.Background(), "t-1", false); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if gotQuery != "" {
		t.Errorf("query = %q, want none", gotQuery)
	}
	if err := c.Delete(context.Background(), "t-1", true); err != nil {
		t.Fatalf("Delete files: %v", err)
	}
	if gotQuery != "files=true" {
		t.Errorf("query = %q, want files=true", gotQuery)
	}
}

func TestHealthNeedsNoToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("health must not send the token")
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	defer srv.Close()
	if err := New(srv.URL, "", time.Second).Health(context.Background()); err != nil {
		t.Fatalf("Health: %v", err)
	}
}

func TestMissingTokenFailsBeforeAnyRequest(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) }))
	defer srv.Close()
	c := New(srv.URL, "", time.Second)
	if _, err := c.List(context.Background(), "open", 0); !errors.Is(err, ErrNoToken) {
		t.Errorf("err = %v, want ErrNoToken", err)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Error("request was sent without a token")
	}
}

func TestUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing listens there any more

	_, err := New(url, testToken, time.Second).List(context.Background(), "open", 0)
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
	if !strings.HasPrefix(err.Error(), "Trove is unreachable") {
		t.Errorf("message = %q", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("error leaks the token: %q", err)
	}
}

func TestNonJSONProxyErrorStillReadable(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html>bad gateway</html>"))
	})
	_, err := c.List(context.Background(), "open", 0)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusBadGateway {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "502") {
		t.Errorf("message = %q", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var elsewhere int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&elsewhere, 1)
		if r.Header.Get("Authorization") != "" {
			t.Error("token was forwarded across a redirect")
		}
	}))
	defer other.Close()
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	if _, err := c.List(context.Background(), "open", 0); err == nil {
		t.Error("a redirect should surface as an error")
	}
	if atomic.LoadInt32(&elsewhere) != 0 {
		t.Error("redirect was followed")
	}
}

func TestContextCancelIsNotReportedAsUnreachable(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.List(ctx, "open", 0)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnreachable) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
