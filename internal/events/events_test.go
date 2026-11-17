package events

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/niharokz/omnimo/internal/config"
)

// testStore builds a Store whose data dir is the directory holding
// eventsPath (the data layout is fixed: <dir>/event.md, <dir>/pending.json),
// without going through Docker/env resolution.
func testStore(t *testing.T, eventsPath, pendingPath string) *Store {
	t.Helper()
	if filepath.Base(eventsPath) != "event.md" || filepath.Dir(eventsPath) != filepath.Dir(pendingPath) {
		t.Fatalf("testStore needs <dir>/event.md and <dir>/pending.json, got %s and %s", eventsPath, pendingPath)
	}
	t.Setenv("OMNIMO_DATA_DIR", filepath.Dir(eventsPath))
	cfg, err := config.Load(filepath.Join(t.TempDir(), "nimo.yml"), filepath.Join(t.TempDir(), "omnimo.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(cfg)
}

func TestSanitizeID(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"Dentist-Appointment", "dentist-appointment"},
		{"3k-run-jp-nagar", "3k-run-jp-nagar"},
		{"rm -rf /; drop table events;", "rm-rfdroptableevents"},
		{"title: {with} [yaml] chars!", "titlewithyamlchars"},
		{"", ""},
		{"emoji 🎯 stripped", "emojistripped"},
	}
	for _, c := range cases {
		if got := sanitizeID(c.in); got != c.want {
			t.Errorf("sanitizeID(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCleanStatus(t *testing.T) {
	cases := []struct {
		status, fallback, want string
	}{
		{"open", "open", "open"},
		{"pending", "open", "pending"},
		{"closed", "open", "closed"},
		{"bogus", "open", "open"},
		{"", "pending", "pending"},
	}
	for _, c := range cases {
		if got := cleanStatus(c.status, c.fallback); got != c.want {
			t.Errorf("cleanStatus(%q, %q) = %q, want %q", c.status, c.fallback, got, c.want)
		}
	}
}

func TestInvalidYAMLLeavesFileUnchanged(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "event.md")
	corrupt := "events: [this is not: valid: yaml"
	if err := os.WriteFile(eventsPath, []byte(corrupt), 0o644); err != nil {
		t.Fatal(err)
	}

	s := testStore(t, eventsPath, filepath.Join(dir, "pending.json"))

	if err := s.Append(Event{ID: "b", Title: "B", Date: "2026-01-02"}); err == nil {
		t.Fatal("Append over invalid YAML should return an error")
	}
	if err := s.Edit("b", "title", "X"); err == nil {
		t.Fatal("Edit over invalid YAML should return an error")
	}
	if _, err := s.Close("b"); err == nil {
		t.Fatal("Close over invalid YAML should return an error")
	}

	after, err := os.ReadFile(eventsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != corrupt {
		t.Errorf("file was modified despite the load error:\nwant %q\ngot  %q", corrupt, after)
	}
}

func TestUnknownFieldSurvivesAppend(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "event.md")
	initial := "updated: '2026-01-01 00:00:00'\n" +
		"events:\n" +
		"  - id: kronos-sub\n" +
		"    title: \"Subscription due: Music\"\n" +
		"    date: '2026-01-05'\n" +
		"    status: open\n" +
		"    frequency: none\n" +
		"    priority: medium\n" +
		"    owner: kronos\n"
	if err := os.WriteFile(eventsPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	s := testStore(t, eventsPath, filepath.Join(dir, "pending.json"))
	if err := s.Append(Event{ID: "new-event", Title: "New", Date: "2026-01-06"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	raw, err := os.ReadFile(eventsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "owner: kronos") {
		t.Errorf("unknown field %q did not survive the write:\n%s", "owner: kronos", raw)
	}
	if !strings.Contains(string(raw), "Subscription due: Music") {
		t.Errorf("title with a colon was mangled:\n%s", raw)
	}
}

func TestNormalizeOnceAndNormalOnWrite(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "event.md")
	s := testStore(t, eventsPath, filepath.Join(dir, "pending.json"))

	if err := s.Append(Event{ID: "e1", Title: "E1", Date: "2026-01-01", Frequency: "Once", Priority: "Normal"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	data, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Active) != 1 {
		t.Fatalf("want 1 active event, got %d", len(data.Active))
	}
	if data.Active[0].Frequency != "none" {
		t.Errorf("frequency = %q, want %q", data.Active[0].Frequency, "none")
	}
	if data.Active[0].Priority != "medium" {
		t.Errorf("priority = %q, want %q", data.Active[0].Priority, "medium")
	}
}

func TestLastDoneOmittedWhenEmpty(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "event.md")
	s := testStore(t, eventsPath, filepath.Join(dir, "pending.json"))

	if err := s.Append(Event{ID: "e1", Title: "E1", Date: "2026-01-01"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	raw, err := os.ReadFile(eventsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "last_done:") {
		t.Errorf("last_done should be omitted when empty:\n%s", raw)
	}
}

func TestTitleWithSpecialCharsPreserved(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "event.md")
	s := testStore(t, eventsPath, filepath.Join(dir, "pending.json"))

	title := "Mum's birthday: don't forget"
	if err := s.Append(Event{ID: "e1", Title: title, Date: "2026-01-01"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	data, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Active) != 1 || data.Active[0].Title != title {
		t.Errorf("title not preserved: got %q, want %q", data.Active[0].Title, title)
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	return testStore(t, filepath.Join(dir, "event.md"), filepath.Join(dir, "pending.json"))
}

// An empty query must never close anything (it used to match the first event).
func TestCloseEmptyQueryMatchesNothing(t *testing.T) {
	s := newTestStore(t)
	if err := s.Append(Event{ID: "a", Title: "Alpha", Date: "2026-01-01"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", "   "} {
		if id, err := s.Close(q); err != nil || id != "" {
			t.Errorf("Close(%q) = %q, %v; want no match", q, id, err)
		}
	}
	if id, _ := s.CloseExact("alph"); id != "" {
		t.Errorf("CloseExact must not fuzzy-match, closed %q", id)
	}
	if n := len(s.LoadOrEmpty().Active); n != 1 {
		t.Errorf("active events = %d, want 1", n)
	}
}

// New events always get a non-empty, unique id — even from a non-Latin title.
func TestAppendAssignsUsableUniqueID(t *testing.T) {
	s := newTestStore(t)
	for _, e := range []Event{{ID: "क्षण", Title: "क्षण"}, {ID: "", Title: "Morning Run"}, {ID: "morning-run", Title: "Again"}} {
		if err := s.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for _, e := range s.LoadOrEmpty().Active {
		if e.ID == "" || seen[e.ID] {
			t.Errorf("bad or duplicate id %q", e.ID)
		}
		seen[e.ID] = true
	}
	if !seen["morning-run"] || !seen["morning-run-2"] {
		t.Errorf("ids = %v", seen)
	}
}
