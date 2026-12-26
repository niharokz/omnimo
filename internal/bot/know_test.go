package bot

import (
	"strings"
	"testing"
	"time"

	"gitlab.com/niharokz/omnimo/internal/events"
)

func TestFollowsPrivate(t *testing.T) {
	last := []turn{{question: "q", answer: "a", private: true, at: time.Now()}}
	for q, want := range map[string]bool{
		"and when was that?": true, "why?": true, "when exactly": true, "is it done": true, "what about the car": true,
		"why is the sky blue": false, "how do I boil an egg": false,
		"this is a long new question about something that is quite different from before": false,
	} {
		if followsPrivate(last, q) != want {
			t.Errorf("%q = %v", q, !want)
		}
	}
	last[0].at = time.Now().Add(-11 * time.Minute)
	if followsPrivate(last, "why?") {
		t.Error("too old")
	}
	if last[0].private = false; followsPrivate(last, "why?") || followsPrivate(nil, "why?") {
		t.Error("nothing private before")
	}
}

func TestNoteWords(t *testing.T) {
	for q, want := range map[string]bool{
		"What did I note about the bike?": true, "show my last notes": true, "notes about japan": true, "what have I written about tax": true,
		"is it in my notes": true, "who wrote Hamlet": false, "how do musical notes work": false, "why is it noteworthy": false,
	} {
		if noteWordRe.MatchString(q) != want {
			t.Errorf("%q = %v", q, !want)
		}
	}
}

func TestEventLinesBySpan(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC) // Wednesday
	day := func(n int) time.Time { return time.Date(2026, 12, 23+n, 0, 0, 0, 0, time.UTC) }
	ev := func(title string, n int) events.Event {
		return events.Event{Title: title, Date: day(n).Format("2006-01-02"), Status: "open"}
	}
	data := events.Data{Active: []events.Event{ev("Late", -3), ev("Now", 0), ev("Soon", 3), ev("Later", 6), ev("Far", 60)},
		Closed: []events.Event{ev("Bike service", -90), ev("Bike service", -30), ev("Bike service", -60), ev("Bike service", -120)}}
	for i := range data.Closed {
		data.Closed[i].Status = "closed"
	}
	for _, c := range []struct {
		q        string
		from, to time.Time
		want     string
	}{
		{"today", day(0), day(0), "Late Now"},
		{"this week", day(0), day(4), "Late Now Soon"},
		{"next week", day(5), day(11), "Later"},
		{"overdue", time.Time{}, day(-1), "Late"},
	} {
		var got []string
		for _, l := range eventLines(data, nil, true, c.from, c.to, true, now) {
			_, title, _ := strings.Cut(l, "): ")
			got = append(got, strings.Fields(title)[0])
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: %v", c.q, got)
		}
	}
	if l := eventLines(data, nil, true, time.Time{}, time.Time{}, false, now); len(l) != 4 {
		t.Errorf("my events: %v", l)
	}
	l := eventLines(data, contentWords("when was the last bike service?"), false, time.Time{}, time.Time{}, false, now)
	if len(l) != 3 || !strings.Contains(l[2], "30 days ago") || !strings.HasSuffix(l[2], "[done]") {
		t.Errorf("done ones: %v", l)
	}
}

func TestPlainText(t *testing.T) {
	if got := plainText("## Title\n**bold** and 2 ** 3"); got != "Title\nbold and 2 ** 3" {
		t.Errorf("%q", got)
	}
}
