package domain_test

import (
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ideaWhenClock is the fixed clock of the K3 grammar cases: Saturday
// 2026-11-28 10:00 in Europe/Minsk.
func ideaWhenClock(t *testing.T) (time.Time, *time.Location) {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Minsk")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	return time.Date(2026, 11, 28, 10, 0, 0, 0, loc), loc
}

func TestParseIdeaWhenEnRu(t *testing.T) {
	now, loc := ideaWhenClock(t)
	at := func(year int, month time.Month, day, hour, minute int) string {
		return time.Date(year, month, day, hour, minute, 0, 0, loc).Format(time.RFC3339)
	}
	cases := []struct {
		text string
		date string // all-day due
		at   string // timed due, RFC3339 in loc
	}{
		// Brief values, verbatim.
		{text: "tomorrow", date: "2026-11-29"},
		{text: "fri 9:00", at: at(2026, 12, 4, 9, 0)},
		{text: "пн", date: "2026-11-30"},
		{text: "через 3 дн", date: "2026-12-01"},
		{text: "in 2h", at: at(2026, 11, 28, 12, 0)},
		{text: "next week", date: "2026-12-07"},
		{text: "сб", date: "2026-12-05"},
		// Relative days.
		{text: "today", date: "2026-11-28"},
		{text: "Today", date: "2026-11-28"},
		{text: "сегодня", date: "2026-11-28"},
		{text: "завтра", date: "2026-11-29"},
		{text: "послезавтра", date: "2026-11-30"},
		// Weekdays: next occurrence, today's weekday is +7.
		{text: "monday", date: "2026-11-30"},
		{text: "Mon", date: "2026-11-30"},
		{text: "tue", date: "2026-12-01"},
		{text: "wednesday", date: "2026-12-02"},
		{text: "thu", date: "2026-12-03"},
		{text: "friday", date: "2026-12-04"},
		{text: "saturday", date: "2026-12-05"},
		{text: "sun", date: "2026-11-29"},
		{text: "вт", date: "2026-12-01"},
		{text: "ср", date: "2026-12-02"},
		{text: "чт", date: "2026-12-03"},
		{text: "пт", date: "2026-12-04"},
		{text: "вс", date: "2026-11-29"},
		{text: "понедельник", date: "2026-11-30"},
		{text: "пятницу", date: "2026-12-04"},
		{text: "суббота", date: "2026-12-05"},
		// Times: HH:MM or a bare hour; a past time today stays today.
		{text: "fri 9", at: at(2026, 12, 4, 9, 0)},
		{text: "today 08:00", at: at(2026, 11, 28, 8, 0)},
		{text: "tomorrow 18:30", at: at(2026, 11, 29, 18, 30)},
		{text: "завтра 9", at: at(2026, 11, 29, 9, 0)},
		{text: "пт в 9:15", at: at(2026, 12, 4, 9, 15)},
		{text: "mon at 14", at: at(2026, 11, 30, 14, 0)},
		{text: "on fri", date: "2026-12-04"},
		{text: "в пн", date: "2026-11-30"},
		// in N d|h|w and через N дн|ч|нед.
		{text: "in 3d", date: "2026-12-01"},
		{text: "in 3 days", date: "2026-12-01"},
		{text: "in 1 day", date: "2026-11-29"},
		{text: "in 2 h", at: at(2026, 11, 28, 12, 0)},
		{text: "in 1w", date: "2026-12-05"},
		{text: "in 2 weeks", date: "2026-12-12"},
		{text: "in 2d 9:00", at: at(2026, 11, 30, 9, 0)},
		{text: "через 2 ч", at: at(2026, 11, 28, 12, 0)},
		{text: "через 5ч", at: at(2026, 11, 28, 15, 0)},
		{text: "через 1 нед", date: "2026-12-05"},
		{text: "через 2 недели", date: "2026-12-12"},
		{text: "через 4 дня", date: "2026-12-02"},
		{text: "  next   week  ", date: "2026-12-07"},
		{text: "next week 10:00", at: at(2026, 12, 7, 10, 0)},
	}
	if len(cases) < 25 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			when, err := domain.ParseIdeaWhen(tc.text, now, loc)
			if err != nil {
				t.Fatalf("ParseIdeaWhen(%q): %v", tc.text, err)
			}
			if tc.date != "" {
				if when.DueAt != nil || when.DueDate != tc.date {
					t.Fatalf("ParseIdeaWhen(%q) = %+v, want all-day %s", tc.text, when, tc.date)
				}
				return
			}
			if when.DueDate != "" || when.DueAt == nil {
				t.Fatalf("ParseIdeaWhen(%q) = %+v, want timed %s", tc.text, when, tc.at)
			}
			if got := when.DueAt.In(loc).Format(time.RFC3339); got != tc.at {
				t.Fatalf("ParseIdeaWhen(%q) = %s, want %s", tc.text, got, tc.at)
			}
		})
	}
}

func TestParseIdeaWhenRejects(t *testing.T) {
	now, loc := ideaWhenClock(t)
	for _, text := range []string{
		"", "   ", "9:00", "9", "someday", "fri 25:00", "fri 9:60", "in 0d", "in -1d", "in 2", "in d",
		"in 2h 9:00", "через 2 ч 9:00", "next", "week", "2026-12-01", "fri 9 10", "on", "fri bug",
		"in 100000d", "tomorrow at", "next month",
	} {
		if when, err := domain.ParseIdeaWhen(text, now, loc); err == nil {
			t.Fatalf("ParseIdeaWhen(%q) = %+v, want an error", text, when)
		}
	}
}

func TestParseIdeaWhenNilLocationUsesLocal(t *testing.T) {
	now, _ := ideaWhenClock(t)
	when, err := domain.ParseIdeaWhen("tomorrow", now, nil)
	if err != nil {
		t.Fatalf("ParseIdeaWhen: %v", err)
	}
	want := now.In(time.Local).AddDate(0, 0, 1).Format(domain.IdeaDateLayout)
	if when.DueDate != want {
		t.Fatalf("DueDate = %q, want %q", when.DueDate, want)
	}
}

func TestExtractIdeaWhenTrailingOnly(t *testing.T) {
	now, loc := ideaWhenClock(t)
	cases := []struct {
		title string
		ok    bool
		rest  string
		date  string
		at    string
	}{
		// Review Focus 4: brief values, verbatim.
		{title: "Fix monday bug", ok: false},
		{title: "Call Bob fri 9:00", ok: true, rest: "Call Bob", at: time.Date(2026, 12, 4, 9, 0, 0, 0, loc).Format(time.RFC3339)},
		{title: "Купить пн", ok: true, rest: "Купить", date: "2026-11-30"},
		{title: "monday", ok: false},
		// Only the trailing phrase; a leading or middle phrase is left alone.
		{title: "Tomorrow buy milk", ok: false},
		{title: "Ship release in 2h", ok: true, rest: "Ship release", at: time.Date(2026, 11, 28, 12, 0, 0, 0, loc).Format(time.RFC3339)},
		{title: "Plan the sprint next week", ok: true, rest: "Plan the sprint", date: "2026-12-07"},
		{title: "Позвонить маме завтра в 9", ok: true, rest: "Позвонить маме", at: time.Date(2026, 11, 29, 9, 0, 0, 0, loc).Format(time.RFC3339)},
		{title: "Сдать отчёт через 3 дн", ok: true, rest: "Сдать отчёт", date: "2026-12-01"},
		{title: "Review PR on fri", ok: true, rest: "Review PR", date: "2026-12-04"},
		// Ambiguous: another day word stays in the rest, so nothing moves.
		{title: "Move friday meeting to monday", ok: false},
		{title: "Сегодня или завтра", ok: false},
		// The title is never left empty.
		{title: "on monday", ok: false},
		{title: "tomorrow 9:00", ok: false},
		{title: "  ", ok: false},
		// No phrase at all.
		{title: "Buy 9", ok: false},
		{title: "Read chapter 9:00", ok: false},
		{title: "Dark theme", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.title, func(t *testing.T) {
			rest, when, ok := domain.ExtractIdeaWhen(tc.title, now, loc)
			if ok != tc.ok {
				t.Fatalf("ExtractIdeaWhen(%q) ok = %v (rest %q, when %+v), want %v", tc.title, ok, rest, when, tc.ok)
			}
			if !ok {
				if rest != tc.title || when.DueAt != nil || when.DueDate != "" {
					t.Fatalf("ExtractIdeaWhen(%q) = %q, %+v; want the title unchanged and no due", tc.title, rest, when)
				}
				return
			}
			if rest != tc.rest {
				t.Fatalf("rest = %q, want %q", rest, tc.rest)
			}
			if tc.date != "" && (when.DueDate != tc.date || when.DueAt != nil) {
				t.Fatalf("when = %+v, want all-day %s", when, tc.date)
			}
			if tc.at != "" && (when.DueAt == nil || when.DueAt.In(loc).Format(time.RFC3339) != tc.at || when.DueDate != "") {
				t.Fatalf("when = %+v, want timed %s", when, tc.at)
			}
		})
	}
}

func TestParseIdeaWhenIsDeterministic(t *testing.T) {
	now, loc := ideaWhenClock(t)
	first, err := domain.ParseIdeaWhen("fri 9:00", now, loc)
	if err != nil {
		t.Fatalf("ParseIdeaWhen: %v", err)
	}
	for i := 0; i < 50; i++ {
		again, err := domain.ParseIdeaWhen("fri 9:00", now, loc)
		if err != nil || !again.DueAt.Equal(*first.DueAt) {
			t.Fatalf("run %d = %+v, %v", i, again, err)
		}
	}
}
