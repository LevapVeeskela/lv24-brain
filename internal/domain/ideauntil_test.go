package domain

import (
	"errors"
	"testing"
	"time"
)

func TestParseIdeaUntil(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, loc)
	cases := []struct {
		in       string
		wantDate string
		wantAt   string
	}{
		{"2026-12-24", "2026-12-24", ""},
		{"  tomorrow ", "2026-11-29", ""},
		{"завтра 9:00", "", "2026-11-29T09:00:00Z"},
		{"next week", "2026-11-30", ""},
		{"2026-12-24T08:15:00+03:00", "", "2026-12-24T08:15:00+03:00"},
	}
	for _, tc := range cases {
		got, err := ParseIdeaUntil(tc.in, now, loc)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if got.DueDate != tc.wantDate {
			t.Fatalf("%q DueDate = %q, want %q", tc.in, got.DueDate, tc.wantDate)
		}
		if (tc.wantAt == "") != (got.DueAt == nil) || (got.DueAt != nil && got.DueAt.Format(time.RFC3339) != tc.wantAt) {
			t.Fatalf("%q DueAt = %v, want %q", tc.in, got.DueAt, tc.wantAt)
		}
	}
	for _, bad := range []string{"", "  ", "someday maybe", "2026-13-40"} {
		if _, err := ParseIdeaUntil(bad, now, loc); !errors.Is(err, ErrValidation) {
			t.Fatalf("%q error = %v, want validation", bad, err)
		}
	}
}
