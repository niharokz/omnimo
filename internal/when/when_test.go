package when

import (
	"testing"
	"time"
)

// Saturday, 26 December 2026, late in the evening.
var now = time.Date(2026, 12, 26, 23, 30, 0, 0, time.FixedZone("x", 5*3600+1800))

func TestParse(t *testing.T) {
	for _, c := range []struct{ in, day, clock, every, rest string }{
		{"Dentist Friday 5pm", "2027-01-01", "5 pm", "", "Dentist"},
		{"dentist on friday at 5:30 pm", "2027-01-01", "5:30 pm", "", "dentist"},
		{"Dentist 5 p.m. tomorrow", "2026-12-27", "5 pm", "", "Dentist"},
		{"Run 3k tomorrow 07:00", "2026-12-27", "07:00", "", "Run 3k"},
		{"call the bank today", "2026-12-26", "", "", "call the bank"},
		{"Dinner tonight 8pm", "2026-12-26", "8 pm", "", "Dinner"},
		{"Trash the day after tomorrow", "2026-12-28", "", "", "Trash"},
		{"Mum birthday 3 March", "2027-03-03", "", "", "Mum birthday"},
		{"Mum birthday March 3rd every year", "2027-03-03", "", "yearly", "Mum birthday"},
		{"Party 31 Dec", "2026-12-31", "", "", "Party"},
		{"Tax 15/04", "2027-04-15", "", "", "Tax"},
		{"Tax 15/04/2028", "2028-04-15", "", "", "Tax"},
		{"Visa 2027-02-10", "2027-02-10", "", "", "Visa"},
		{"Leap 29 February", "2028-02-29", "", "", "Leap"},
		{"Bike service in 2 weeks", "2027-01-09", "", "", "Bike service"},
		{"Water plants every friday", "2027-01-01", "", "weekly", "Water plants"},
		{"Pills daily 9am", "2026-12-26", "9 am", "daily", "Pills"},
		{"Rent every month", "2026-12-26", "", "monthly", "Rent"},
		{"Gym Saturday", "2027-01-02", "", "", "Gym"},
		{"Gym next Monday", "2026-12-28", "", "", "Gym"},
		{"Pay rent by 5 May", "2027-05-05", "", "", "Pay rent"},
		// no day in it
		{"The sun is hot, he sat down", "", "", "", "The sun is hot, he sat down"},
		{"Party 31 June", "", "", "", "Party 31 June"},
		{"buy 3 apples", "", "", "", "buy 3 apples"},
		{"", "", "", "", ""},
	} {
		f := Parse(c.in, now)
		day := ""
		if !f.Day.IsZero() {
			day = f.Day.Format("2006-01-02")
		}
		if day != c.day || f.Clock != c.clock || f.Every != c.every || f.Rest != c.rest {
			t.Errorf("%q = %s, %q, %q, %q", c.in, day, f.Clock, f.Every, f.Rest)
		}
	}
	if f := Parse("Visa urgent tomorrow", now); !f.High || f.Rest != "Visa" {
		t.Errorf("urgent: %+v", f)
	}
}

func TestSpan(t *testing.T) {
	for _, c := range []struct{ in, from, to string }{
		{"What is due this week?", "2026-12-26", "2026-12-27"},
		{"what is due next week", "2026-12-28", "2027-01-03"},
		{"anything on the weekend?", "2026-12-26", "2026-12-27"},
		{"what is due today", "2026-12-26", "2026-12-26"},
		{"what do I have tomorrow", "2026-12-27", "2026-12-27"},
		{"plans for next month", "2027-01-01", "2027-01-31"},
		{"this month", "2026-12-26", "2026-12-31"},
		{"next 3 days", "2026-12-26", "2026-12-29"},
		{"am I free on friday", "2027-01-01", "2027-01-01"},
		{"what is overdue", "0001-01-01", "2026-12-25"},
	} {
		from, to, ok := Span(c.in, now)
		if !ok || from.Format("2006-01-02") != c.from || to.Format("2006-01-02") != c.to {
			t.Errorf("%q = %s to %s, %v", c.in, from.Format("2006-01-02"), to.Format("2006-01-02"), ok)
		}
	}
	if _, _, ok := Span("why is the sky blue", now); ok {
		t.Error("a question without a day has one")
	}
}

func TestAway(t *testing.T) {
	for n, want := range map[int]string{0: "today", 1: "tomorrow", -1: "yesterday", 3: "in 3 days", -4: "4 days ago"} {
		if got := Away(Day(now).AddDate(0, 0, n), now); got != want {
			t.Errorf("%d = %q", n, got)
		}
	}
}
