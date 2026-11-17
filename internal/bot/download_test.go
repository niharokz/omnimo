package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.com/niharokz/omnimo/internal/config"
	"gitlab.com/niharokz/omnimo/internal/persona"
	"gitlab.com/niharokz/omnimo/internal/platform"
	"gitlab.com/niharokz/omnimo/internal/trove"
)

// ── keyboard per status ─────────────────────────────────────────────────

func TestJobButtonsPerStatus(t *testing.T) {
	cases := []struct {
		status string
		want   []string // action names, in order
	}{
		{trove.StatusQueued, []string{"pause", "cancel", "delete"}},
		{trove.StatusPaused, []string{"resume", "cancel", "delete"}},
		{trove.StatusRetrying, []string{"resume", "cancel", "delete"}},
		{trove.StatusResolving, []string{"pause", "cancel"}},
		{trove.StatusDownloading, []string{"pause", "cancel"}},
		{trove.StatusSeeding, []string{"cancel"}},
		{trove.StatusPartial, []string{"retry", "delete"}},
		{trove.StatusFailed, []string{"retry", "delete"}},
		{trove.StatusCancelled, []string{"retry", "delete"}},
		{trove.StatusCompleted, []string{"delete"}},
		{"something-new", nil},
	}
	for _, tc := range cases {
		row := jobButtons(3, trove.Job{ID: "t-abc", Status: tc.status})
		var got []string
		for _, b := range row {
			parts := strings.SplitN(b.CallbackData, ":", 3)
			if len(parts) != 3 || parts[0] != "dl" || parts[2] != "t-abc" {
				t.Errorf("%s: callback data %q is not dl:<action>:<id>", tc.status, b.CallbackData)
				continue
			}
			got = append(got, parts[1])
			if !strings.HasSuffix(b.Label, " 3") {
				t.Errorf("%s: label %q should end with the job number", tc.status, b.Label)
			}
			if len(b.CallbackData) > 64 {
				t.Errorf("%s: callback data %q exceeds Telegram's 64 bytes", tc.status, b.CallbackData)
			}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: actions = %v, want %v", tc.status, got, tc.want)
		}
	}
}

func TestNoButtonOffersRestartOrDeleteOnActiveJobs(t *testing.T) {
	for _, st := range []string{trove.StatusResolving, trove.StatusDownloading, trove.StatusSeeding} {
		for _, b := range jobButtons(1, trove.Job{ID: "t-1", Status: st}) {
			if strings.Contains(b.CallbackData, ":delete:") || strings.Contains(b.CallbackData, ":restart:") {
				t.Errorf("%s offers %s", st, b.CallbackData)
			}
		}
	}
}

// ── status lines ────────────────────────────────────────────────────────

func TestStatusLineMatchesSpecExample(t *testing.T) {
	j := trove.Job{
		Title: "Some video", Status: trove.StatusDownloading,
		Percent: 62.4, DoneBytes: 432013312, TotalBytes: 692060160,
		SpeedBps: 8598323, EtaSeconds: 30,
	}
	want := "▶ 62.4% · 412 MB/660 MB · 8.2 MB/s · 30s — Some video"
	if got := statusLine(j); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestStatusLineVariants(t *testing.T) {
	cases := []struct {
		name string
		job  trove.Job
		want string
	}{
		{"unknown size", trove.Job{Title: "Live", Status: "downloading", DoneBytes: 3 << 20, SpeedBps: 512 << 10},
			"▶ 3.0 MB · 512 KB/s — Live"},
		{"no numbers yet", trove.Job{Title: "X", Status: "downloading"}, "▶ downloading — X"},
		{"playlist", trove.Job{Title: "Mix", Kind: "playlist", Status: "downloading", Percent: 25, DoneBytes: 1 << 30, TotalBytes: 4 << 30, ChildrenDone: 3, ChildrenTotal: 12},
			"▶ 3/12 items · 25.0% · 1.0 GB/4.0 GB — Mix"},
		{"long eta", trove.Job{Title: "Big", Status: "downloading", Percent: 1, TotalBytes: 100, DoneBytes: 1, EtaSeconds: 3725},
			"▶ 1.0% · 1 B/100 B · 1h02m — Big"},
		{"queued", trove.Job{Title: "Q", Status: "queued"}, "⏳ queued — Q"},
		{"paused", trove.Job{Title: "P", Status: "paused", Percent: 40}, "⏸ paused at 40.0% — P"},
		{"retrying", trove.Job{Title: "R", Status: "retrying", Attempts: 2, Error: "HTTP 503"}, "🔄 retrying (attempt 2) — R: HTTP 503"},
		{"completed", trove.Job{Title: "Done", Status: "completed"}, "✅ Done"},
		{"failed", trove.Job{Title: "F", Status: "failed", Error: "404 not found"}, "❌ failed — F: 404 not found"},
		{"partial", trove.Job{Title: "L", Status: "partial", ChildrenDone: 9, ChildrenTotal: 10}, "⚠️ partial (9/10) — L"},
		{"cancelled", trove.Job{Title: "C", Status: "cancelled"}, "⏹ cancelled — C"},
		{"title falls back to url", trove.Job{URL: "https://x.example/a.zip", Status: "queued"}, "⏳ queued — https://x.example/a.zip"},
		{"title falls back to id", trove.Job{ID: "t-9", Status: "queued"}, "⏳ queued — t-9"},
	}
	for _, tc := range cases {
		if got := statusLine(tc.job); got != tc.want {
			t.Errorf("%s:\n got  %q\n want %q", tc.name, got, tc.want)
		}
	}
}

func TestDuplicateLine(t *testing.T) {
	if got := duplicateLine(trove.Job{Title: "Clip", Status: "completed"}); got != "already downloaded: Clip" {
		t.Errorf("completed: %q", got)
	}
	if got := duplicateLine(trove.Job{Title: "Clip", Status: "downloading"}); got != "already in Trove (downloading): Clip" {
		t.Errorf("in flight: %q", got)
	}
}

// ── handler flows against a stub Trove ──────────────────────────────────

type sent struct {
	chatID, text string
	kb           *platform.Keyboard
}
type edited struct {
	chatID, msgID, text string
	kb                  *platform.Keyboard
}
type reacted struct{ chatID, msgID, emoji string }

// fakeAdapter records everything the bot does to the chat.
type fakeAdapter struct {
	mu        sync.Mutex
	sends     []sent
	edits     []edited
	reactions []reacted
}

func (f *fakeAdapter) Name() string                                          { return "fake" }
func (f *fakeAdapter) Start(context.Context, platform.CommandHandlers) error { return nil }
func (f *fakeAdapter) SendMessage(chatID, text string, kb *platform.Keyboard) (platform.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, sent{chatID, text, kb})
	return platform.Message{ChatID: chatID, MessageID: "m1"}, nil
}
func (f *fakeAdapter) EditMessage(chatID, messageID, text string, kb *platform.Keyboard) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, edited{chatID, messageID, text, kb})
	return nil
}
func (f *fakeAdapter) SetReaction(chatID, messageID, emoji string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = append(f.reactions, reacted{chatID, messageID, emoji})
	return nil
}
func (f *fakeAdapter) AnswerCallback(string, string) error { return nil }

// stubTrove is a scriptable Trove: per "METHOD /path?state" responses plus a
// log of what it was asked.
type stubTrove struct {
	mu       sync.Mutex
	requests []string
	bodies   []string
	respond  map[string]func(w http.ResponseWriter)
}

func (s *stubTrove) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	if st := r.URL.Query().Get("state"); st != "" {
		key += "?state=" + st
	}
	s.mu.Lock()
	s.requests = append(s.requests, key)
	s.bodies = append(s.bodies, string(body))
	fn := s.respond[key]
	s.mu.Unlock()
	if fn == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"stub has no answer for ` + key + `","code":"not_found"}`))
		return
	}
	fn(w)
}

func jsonReply(status int, v any) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
}

func newTestBot(t *testing.T, stub *stubTrove) (*Bot, *fakeAdapter, *httptest.Server) {
	t.Helper()
	t.Setenv("ALLOWED_USERS", "1")
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	cfg, err := config.Load("/nonexistent/nimo.yml", "/nonexistent/omnimo.yml")
	if err != nil {
		t.Fatal(err)
	}
	fa := &fakeAdapter{}
	b := &Bot{cfg: cfg, adapter: fa, voice: persona.NewVoice(cfg), trove: trove.New(srv.URL, "tok-0123456789", 5*time.Second)}
	return b, fa, srv
}

func update(text string, args ...string) platform.Update {
	return platform.Update{ChatID: "c1", MessageID: "42", UserID: "1", Username: "alice", Command: "download", Args: args, Text: text}
}

func TestAddQueuedIsSilentApartFromReaction(t *testing.T) {
	stub := &stubTrove{respond: map[string]func(http.ResponseWriter){
		"POST /api/v1/jobs": jsonReply(201, map[string]any{"results": []map[string]any{
			{"url": "https://youtu.be/a", "job": map[string]any{"id": "t-1", "status": "queued", "title": "A"}},
		}}),
	}}
	b, fa, _ := newTestBot(t, stub)

	b.handleDownload(context.Background(), update("/download https://youtu.be/a", "https://youtu.be/a"))

	if len(fa.sends) != 0 {
		t.Errorf("expected no reply on success, got %+v", fa.sends)
	}
	if !reflect.DeepEqual(fa.reactions, []reacted{{"c1", "42", "👀"}}) {
		t.Errorf("reactions = %+v", fa.reactions)
	}
	var body map[string]string
	_ = json.Unmarshal([]byte(stub.bodies[0]), &body)
	if body["text"] != "/download https://youtu.be/a" {
		t.Errorf("text = %q, want the whole message", body["text"])
	}
	if _, has := body["preset"]; has {
		t.Errorf("no preset expected: %s", stub.bodies[0])
	}
}

func TestAddAudioFlagSetsPreset(t *testing.T) {
	for _, flag := range []string{"--audio", "-a"} {
		stub := &stubTrove{respond: map[string]func(http.ResponseWriter){
			"POST /api/v1/jobs": jsonReply(201, map[string]any{"results": []map[string]any{
				{"url": "https://youtu.be/a", "job": map[string]any{"id": "t-1", "status": "queued"}},
			}}),
		}}
		b, fa, _ := newTestBot(t, stub)
		b.handleDownload(context.Background(),
			update("/download "+flag+" https://youtu.be/a", flag, "https://youtu.be/a"))
		var body map[string]string
		_ = json.Unmarshal([]byte(stub.bodies[0]), &body)
		if body["preset"] != "audio" {
			t.Errorf("%s: body = %s, want preset audio", flag, stub.bodies[0])
		}
		if len(fa.sends) != 0 {
			t.Errorf("%s: unexpected reply %+v", flag, fa.sends)
		}
	}
}

func TestAddDuplicateAndRefusedLinkAreReportedInOneMessage(t *testing.T) {
	stub := &stubTrove{respond: map[string]func(http.ResponseWriter){
		"POST /api/v1/jobs": jsonReply(200, map[string]any{"results": []map[string]any{
			{"url": "https://a.example/v", "duplicate": true, "job": map[string]any{"id": "t-2", "status": "completed", "title": "Seen before"}},
			{"url": "https://b.example/new", "job": map[string]any{"id": "t-3", "status": "queued"}},
			{"url": "ftp://c.example/f", "error": "only http, https and magnet links are accepted"},
		}}),
	}}
	b, fa, _ := newTestBot(t, stub)
	b.handleDownload(context.Background(), update("x", "x"))

	if len(fa.sends) != 1 {
		t.Fatalf("want exactly one reply, got %+v", fa.sends)
	}
	want := "already downloaded: Seen before\n❌ ftp://c.example/f: only http, https and magnet links are accepted"
	if fa.sends[0].text != want {
		t.Errorf("got  %q\nwant %q", fa.sends[0].text, want)
	}
}

func TestAddWhenTroveRejectsOrIsDown(t *testing.T) {
	stub := &stubTrove{respond: map[string]func(http.ResponseWriter){
		"POST /api/v1/jobs": jsonReply(401, map[string]string{"error": "missing or wrong token", "code": "unauthorized"}),
	}}
	b, fa, srv := newTestBot(t, stub)
	b.handleDownload(context.Background(), update("x", "x"))
	if len(fa.sends) != 1 || !strings.Contains(fa.sends[0].text, "token rejected") {
		t.Errorf("401 reply = %+v", fa.sends)
	}

	srv.Close()
	fa.sends = nil
	b.handleDownload(context.Background(), update("x", "x"))
	if len(fa.sends) != 1 || !strings.Contains(fa.sends[0].text, "Trove is unreachable") {
		t.Errorf("down reply = %+v", fa.sends)
	}
}

func TestNotAllowedUserNeverReachesTrove(t *testing.T) {
	stub := &stubTrove{}
	b, fa, _ := newTestBot(t, stub)
	u := update("x", "https://youtu.be/a")
	u.Username, u.UserID = "stranger", "999"
	b.handleDownload(context.Background(), u)
	if len(stub.requests) != 0 {
		t.Errorf("Trove was called for a denied user: %v", stub.requests)
	}
	if len(fa.sends) != 1 || !strings.Contains(fa.sends[0].text, "Not authorised") {
		t.Errorf("reply = %+v", fa.sends)
	}
}

func listReplies() map[string]func(http.ResponseWriter) {
	return map[string]func(http.ResponseWriter){
		"GET /api/v1/jobs?state=open": jsonReply(200, map[string]any{"jobs": []map[string]any{
			{"id": "t-1", "title": "Some video", "status": "downloading", "percent": 62.4,
				"done_bytes": 432013312, "total_bytes": 692060160, "speed_bps": 8598323, "eta_seconds": 30},
		}}),
		"GET /api/v1/jobs?state=pending": jsonReply(200, map[string]any{"jobs": []map[string]any{
			{"id": "t-2", "title": "Waiting", "status": "queued"},
		}}),
	}
}

func TestBareDownloadListsOpenThenPendingWithButtons(t *testing.T) {
	stub := &stubTrove{respond: listReplies()}
	b, fa, _ := newTestBot(t, stub)

	b.handleDownload(context.Background(), update("/download"))

	if !reflect.DeepEqual(stub.requests, []string{"GET /api/v1/jobs?state=open", "GET /api/v1/jobs?state=pending"}) {
		t.Errorf("requests = %v", stub.requests)
	}
	if len(fa.sends) != 1 {
		t.Fatalf("sends = %+v", fa.sends)
	}
	wantText := "1. ▶ 62.4% · 412 MB/660 MB · 8.2 MB/s · 30s — Some video\n2. ⏳ queued — Waiting"
	if fa.sends[0].text != wantText {
		t.Errorf("text:\n got  %q\n want %q", fa.sends[0].text, wantText)
	}
	kb := fa.sends[0].kb
	if kb == nil || len(kb.Rows) != 2 {
		t.Fatalf("keyboard = %+v", kb)
	}
	if kb.Rows[0][0].CallbackData != "dl:pause:t-1" || kb.Rows[1][0].CallbackData != "dl:pause:t-2" {
		t.Errorf("rows = %+v", kb.Rows)
	}
}

func TestAudioFlagAloneListsInsteadOfPosting(t *testing.T) {
	stub := &stubTrove{respond: listReplies()}
	b, fa, _ := newTestBot(t, stub)
	b.handleDownload(context.Background(), update("/download -a", "-a"))
	for _, r := range stub.requests {
		if strings.HasPrefix(r, "POST") {
			t.Errorf("unexpected %s", r)
		}
	}
	if len(fa.sends) != 1 || !strings.Contains(fa.sends[0].text, "Some video") {
		t.Errorf("sends = %+v", fa.sends)
	}
}

func TestEmptyListMessage(t *testing.T) {
	empty := jsonReply(200, map[string]any{"jobs": []any{}})
	stub := &stubTrove{respond: map[string]func(http.ResponseWriter){
		"GET /api/v1/jobs?state=open": empty, "GET /api/v1/jobs?state=pending": empty,
	}}
	b, fa, _ := newTestBot(t, stub)
	b.handleDownload(context.Background(), update("/download"))
	if len(fa.sends) != 1 || !strings.HasPrefix(fa.sends[0].text, "No unfinished downloads") || fa.sends[0].kb != nil {
		t.Errorf("sends = %+v", fa.sends)
	}
}

func TestHistoryAsksForFifteenClosed(t *testing.T) {
	stub := &stubTrove{respond: map[string]func(http.ResponseWriter){
		"GET /api/v1/jobs?state=closed": jsonReply(200, map[string]any{"jobs": []map[string]any{
			{"id": "t-1", "title": "Done one", "status": "completed"},
			{"id": "t-2", "title": "Broke", "status": "failed", "error": "HTTP 404"},
		}}),
	}}
	b, fa, srv := newTestBot(t, stub)
	_ = srv
	b.handleDownload(context.Background(), update("/download --history", "--history"))
	want := "Recent downloads:\n1. ✅ Done one\n2. ❌ failed — Broke: HTTP 404"
	if len(fa.sends) != 1 || fa.sends[0].text != want {
		t.Errorf("sends = %+v", fa.sends)
	}
}

func TestListCapsAtTwentyFiveWithMoreLine(t *testing.T) {
	var many []map[string]any
	for i := 0; i < 20; i++ {
		many = append(many, map[string]any{"id": "o" + string(rune('a'+i)), "title": "t", "status": "downloading"})
	}
	var more []map[string]any
	for i := 0; i < 10; i++ {
		more = append(more, map[string]any{"id": "p" + string(rune('a'+i)), "title": "t", "status": "queued"})
	}
	stub := &stubTrove{respond: map[string]func(http.ResponseWriter){
		"GET /api/v1/jobs?state=open":    jsonReply(200, map[string]any{"jobs": many}),
		"GET /api/v1/jobs?state=pending": jsonReply(200, map[string]any{"jobs": more}),
	}}
	b, fa, _ := newTestBot(t, stub)
	b.handleDownload(context.Background(), update("/download"))
	lines := strings.Split(fa.sends[0].text, "\n")
	if len(lines) != 26 || lines[25] != "…and 5 more" {
		t.Errorf("got %d lines, last %q", len(lines), lines[len(lines)-1])
	}
	if len(fa.sends[0].kb.Rows) != 25 {
		t.Errorf("rows = %d", len(fa.sends[0].kb.Rows))
	}
}

func TestCallbackAppliesActionThenRedrawsTheListInPlace(t *testing.T) {
	replies := listReplies()
	replies["POST /api/v1/jobs/t-1/pause"] = jsonReply(200, map[string]any{"job": map[string]any{"id": "t-1", "status": "paused"}})
	stub := &stubTrove{respond: replies}
	b, fa, _ := newTestBot(t, stub)

	b.handleDownloadCallback(context.Background(), platform.Callback{
		ChatID: "c1", MessageID: "m7", UserID: "1", Username: "alice", Data: "dl:pause:t-1",
	})

	if stub.requests[0] != "POST /api/v1/jobs/t-1/pause" {
		t.Errorf("first request = %q", stub.requests[0])
	}
	if len(fa.sends) != 0 {
		t.Errorf("success should not send a new message: %+v", fa.sends)
	}
	if len(fa.edits) != 1 || fa.edits[0].chatID != "c1" || fa.edits[0].msgID != "m7" ||
		!strings.Contains(fa.edits[0].text, "Some video") || fa.edits[0].kb == nil {
		t.Errorf("edits = %+v", fa.edits)
	}
}

func TestCallbackDeleteUsesDELETE(t *testing.T) {
	replies := listReplies()
	replies["DELETE /api/v1/jobs/t-2"] = func(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }
	stub := &stubTrove{respond: replies}
	b, fa, _ := newTestBot(t, stub)
	b.handleDownloadCallback(context.Background(), platform.Callback{ChatID: "c1", MessageID: "m7", Data: "dl:delete:t-2"})
	if stub.requests[0] != "DELETE /api/v1/jobs/t-2" {
		t.Errorf("first request = %q", stub.requests[0])
	}
	if len(fa.sends) != 0 || len(fa.edits) != 1 {
		t.Errorf("sends=%+v edits=%+v", fa.sends, fa.edits)
	}
}

func TestCallbackConflictSaysSoAndStillRedraws(t *testing.T) {
	replies := listReplies()
	replies["POST /api/v1/jobs/t-1/pause"] = jsonReply(409, map[string]string{"error": "cannot pause a completed job", "code": "conflict"})
	stub := &stubTrove{respond: replies}
	b, fa, _ := newTestBot(t, stub)
	b.handleDownloadCallback(context.Background(), platform.Callback{ChatID: "c1", MessageID: "m7", Data: "dl:pause:t-1"})
	if len(fa.sends) != 1 || !strings.Contains(fa.sends[0].text, "no longer applies") {
		t.Errorf("sends = %+v", fa.sends)
	}
	if len(fa.edits) != 1 {
		t.Errorf("list should still be redrawn: %+v", fa.edits)
	}
}

func TestCallbackIgnoresMalformedOrUnknownData(t *testing.T) {
	stub := &stubTrove{}
	b, fa, _ := newTestBot(t, stub)
	for _, data := range []string{"dl:", "dl:pause", "dl:explode:t-1", "dl:restart:t-1"} {
		b.handleDownloadCallback(context.Background(), platform.Callback{ChatID: "c1", MessageID: "m", Data: data})
	}
	if len(stub.requests) != 0 || len(fa.sends) != 0 || len(fa.edits) != 0 {
		t.Errorf("requests=%v sends=%+v edits=%+v", stub.requests, fa.sends, fa.edits)
	}
}
