// Package when finds the day, the time and the repetition in a short text
// like "Dentist Friday 5pm", without an AI: at once, and never a wrong day.
package when

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Found is what a text says about its time.
type Found struct {
	Day    time.Time // zero = no day in the text
	Clock  string    // "5 pm", "17:30"; "" = none
	Every  string    // daily | weekly | monthly | quarterly | yearly; "" = once
	High   bool      // "urgent", "important", "high priority"
	Rest   string    // the text without all that
	Year   bool      // the text named the year
	Repeat bool      // only the repetition gave the day
}

const (
	dayNames   = `mon(?:day)?|tue(?:s(?:day)?)?|wed(?:nesday)?|thu(?:r(?:s(?:day)?)?)?|fri(?:day)?|saturday|sunday`
	monthNames = `jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?`
	before     = `(?:\b(?:on|by|due|from|starting)\s+)?`
	numbers    = `\d{1,3}|an?|one|two|three|four|five|six|seven`
)

func re(s string) *regexp.Regexp { return regexp.MustCompile(`(?i)` + s) }

var (
	everyDayRe  = re(`\b(?:every|each)\s+(` + dayNames + `|sat|sun)\b`)
	everyRe     = re(`\b(?:every|each)\s+(day|week|month|quarter|year)\b|\b(daily|weekly|monthly|quarterly|yearly|annually)\b`)
	isoRe       = re(before + `\b(\d{4})-(\d{2})-(\d{2})\b`)
	dayMonthRe  = re(before + `(?:\bthe\s+)?\b(\d{1,2})(?:st|nd|rd|th)?(?:\s+of)?\s+(` + monthNames + `)\b\.?(?:,?\s+(\d{4})\b)?`)
	monthDayRe  = re(before + `\b(` + monthNames + `)\.?\s+(\d{1,2})(?:st|nd|rd|th)?\b(?:,?\s+(\d{4})\b)?`)
	slashRe     = re(before + `\b(\d{1,2})/(\d{1,2})(?:/(\d{4}|\d{2}))?\b`)
	afterTomRe  = re(before + `(?:\bthe\s+)?\bday after tomorrow\b`)
	tomorrowRe  = re(before + `\b(?:tomorrow|tmrw)\b`)
	todayRe     = re(before + `\b(?:today|tonight)\b`)
	inRe        = re(`\bin\s+(` + numbers + `)\s+(day|week|month)s?\b`)
	weekdayRe   = re(before + `\b(this\s+|next\s+|coming\s+)?(` + dayNames + `)\b`)
	shortDayRe  = re(`\b(on|by|this|next)\s+(sat|sun)\b`)
	clock12Re   = re(`(?:\bat\s+|@\s*)?\b(1[0-2]|0?[1-9])(?:[:.]([0-5]\d))?\s*(am|pm|a\.m\.|p\.m\.)(?:\b|\s|$)`)
	clock24Re   = re(`(?:\bat\s+|@\s*)?\b([01]?\d|2[0-3]):([0-5]\d)\b`)
	highRe      = re(`\b(?:with\s+)?high priority\b|\burgent\b|\bimportant\b`)
	spaceRe     = regexp.MustCompile(`\s+`)
	danglingRe  = re(`(?:^|\s)(?:at|on|by|for|from|due)\s*$|^\s*(?:at|on|by)\s+`)
	numberWords = map[string]int{"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7}
)

// Day is the start of the day of t.
func Day(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func weekday(s string) time.Weekday {
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.HasPrefix(strings.ToLower(d.String()), strings.ToLower(s)[:3]) {
			return d
		}
	}
	return time.Sunday
}

func month(s string) time.Month {
	for m := time.January; m <= time.December; m++ {
		if strings.HasPrefix(strings.ToLower(m.String()), strings.ToLower(s)[:3]) {
			return m
		}
	}
	return time.January
}

// Parse reads text as someone writes it on the day `now`. A day without a
// year is the next one that comes.
func Parse(text string, now time.Time) Found {
	f, today, left := Found{}, Day(now), text
	// take removes the first match and returns its groups.
	take := func(r *regexp.Regexp) []string {
		i := r.FindStringSubmatchIndex(left)
		if i == nil {
			return nil
		}
		m := r.FindStringSubmatch(left)
		left = left[:i[0]] + " " + left[i[1]:]
		return m
	}
	// date sets the day; false: there is no such day, for example 31 June.
	date := func(y string, m time.Month, d int) bool {
		year := today.Year()
		if y != "" {
			year, _ = strconv.Atoi(y)
			if len(y) == 2 {
				year += 2000
			}
			f.Year = true
		}
		t := time.Date(year, m, d, 0, 0, 0, 0, today.Location())
		for n := 0; y == "" && n < 8 && (t.Before(today) || t.Day() != d); n++ { // 29 February: the next leap year
			year++
			t = time.Date(year, m, d, 0, 0, 0, 0, today.Location())
		}
		if t.Day() != d || t.Month() != m {
			return false
		}
		f.Day = t
		return true
	}
	next := func(w time.Weekday, from time.Time) time.Time {
		return from.AddDate(0, 0, (int(w)-int(from.Weekday())+7)%7)
	}

	f.High = take(highRe) != nil
	if m := take(clock12Re); m != nil {
		f.Clock = strings.TrimLeft(m[1], "0")
		if m[2] != "" {
			f.Clock += ":" + m[2]
		}
		f.Clock += " " + strings.ReplaceAll(strings.ToLower(m[3]), ".", "")
	} else if m := take(clock24Re); m != nil {
		f.Clock = m[1] + ":" + m[2]
	}

	if m := take(everyDayRe); m != nil {
		f.Every, f.Day, f.Repeat = "weekly", next(weekday(m[1]), today), true
	} else if m := take(everyRe); m != nil {
		f.Every = map[string]string{"day": "daily", "week": "weekly", "month": "monthly", "quarter": "quarterly", "year": "yearly",
			"annually": "yearly"}[strings.ToLower(m[1]+m[2])]
		if f.Every == "" {
			f.Every = strings.ToLower(m[2])
		}
	}

	num := func(s string) int { n, _ := strconv.Atoi(s); return n }
	had := left
	ok := true
	if m := take(isoRe); m != nil {
		ok = num(m[2]) >= 1 && num(m[2]) <= 12 && date(m[1], time.Month(num(m[2])), num(m[3]))
	} else if m := take(dayMonthRe); m != nil {
		ok = date(m[3], month(m[2]), num(m[1]))
	} else if m := take(monthDayRe); m != nil {
		ok = date(m[3], month(m[1]), num(m[2]))
	} else if m := take(slashRe); m != nil { // day first
		ok = num(m[2]) >= 1 && num(m[2]) <= 12 && date(m[3], time.Month(num(m[2])), num(m[1]))
	} else if take(afterTomRe) != nil {
		f.Day = today.AddDate(0, 0, 2)
	} else if take(tomorrowRe) != nil {
		f.Day = today.AddDate(0, 0, 1)
	} else if take(todayRe) != nil {
		f.Day = today
	} else if m := take(inRe); m != nil {
		n, isWord := numberWords[strings.ToLower(m[1])]
		if !isWord {
			n = num(m[1])
		}
		switch strings.ToLower(m[2]) {
		case "day":
			f.Day = today.AddDate(0, 0, n)
		case "week":
			f.Day = today.AddDate(0, 0, 7*n)
		case "month":
			f.Day = today.AddDate(0, n, 0)
		}
	} else if f.Day.IsZero() {
		m := take(weekdayRe)
		if m == nil {
			m = take(shortDayRe)
		}
		if m != nil {
			// "Friday" on a Friday is the next one: who means today says so.
			f.Day = next(weekday(m[2]), today.AddDate(0, 0, 1))
			if strings.EqualFold(strings.TrimSpace(m[1]), "next") { // the one in the next week, which starts on Monday
				monday := next(time.Monday, today.AddDate(0, 0, 1))
				f.Day = next(weekday(m[2]), monday)
			}
		}
	}
	if !ok {
		left = had
	}
	if f.Every != "" && f.Day.IsZero() && ok {
		f.Day, f.Repeat = today, true
	}

	left = strings.Trim(spaceRe.ReplaceAllString(left, " "), " ,;:-–.")
	for range 2 {
		left = strings.Trim(danglingRe.ReplaceAllString(left, " "), " ,;:-–.")
	}
	f.Rest = left
	return f
}

var (
	weekendRe   = re(`\bweekend\b`)
	nextWeekRe  = re(`\bnext week\b`)
	weekRe      = re(`\b(?:this|the) week\b|\bweek\b`)
	nextMonthRe = re(`\bnext month\b`)
	monthRe     = re(`\bmonth\b`)
	nextDaysRe  = re(`\b(?:next|coming)\s+(` + numbers + `)\s+(day|week)s?\b`)
	overdueRe   = re(`\b(?:overdue|late|missed)\b`)
)

// Span is the days a question is about, first and last. ok = false: it names
// none. "Overdue" gives a first day that is zero: everything before today.
func Span(question string, now time.Time) (from, to time.Time, ok bool) {
	today := Day(now)
	sunday := today.AddDate(0, 0, (7-int(today.Weekday()))%7)
	switch {
	case overdueRe.MatchString(question):
		return time.Time{}, today.AddDate(0, 0, -1), true
	case nextDaysRe.MatchString(question):
		m := nextDaysRe.FindStringSubmatch(question)
		n, isWord := numberWords[strings.ToLower(m[1])]
		if !isWord {
			n, _ = strconv.Atoi(m[1])
		}
		if strings.EqualFold(m[2], "week") {
			n *= 7
		}
		return today, today.AddDate(0, 0, n), true
	case weekendRe.MatchString(question):
		return sunday.AddDate(0, 0, -1), sunday, true
	case nextWeekRe.MatchString(question):
		return sunday.AddDate(0, 0, 1), sunday.AddDate(0, 0, 7), true
	case weekRe.MatchString(question):
		return today, sunday, true
	case nextMonthRe.MatchString(question):
		first := time.Date(today.Year(), today.Month()+1, 1, 0, 0, 0, 0, today.Location())
		return first, first.AddDate(0, 1, -1), true
	case monthRe.MatchString(question):
		return today, time.Date(today.Year(), today.Month()+1, 0, 0, 0, 0, 0, today.Location()), true
	}
	if f := Parse(question, now); !f.Day.IsZero() && f.Every == "" {
		return f.Day, f.Day, true
	}
	return time.Time{}, time.Time{}, false
}

// Away says how far a day is: "today", "in 3 days", "2 days ago".
func Away(day, now time.Time) string {
	a := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	b := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch n := int(a.Sub(b).Hours() / 24); {
	case n == 0:
		return "today"
	case n == 1:
		return "tomorrow"
	case n == -1:
		return "yesterday"
	case n > 0:
		return fmt.Sprintf("in %d days", n)
	default:
		return fmt.Sprintf("%d days ago", -n)
	}
}
