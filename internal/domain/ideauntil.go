package domain

import (
	"fmt"
	"strings"
	"time"
)

// IdeaUntilForm says which grammar of ParseIdeaUntilForm matched.
type IdeaUntilForm int

const (
	// IdeaUntilDate is an ISO calendar date (all-day).
	IdeaUntilDate IdeaUntilForm = iota + 1
	// IdeaUntilPhrase is a natural-language phrase (ParseIdeaWhen).
	IdeaUntilPhrase
	// IdeaUntilInstant is an RFC3339 instant (timed, offset kept).
	IdeaUntilInstant
)

// ParseIdeaUntil parses a snooze target: an ISO calendar date (all-day), an
// RFC3339 instant (timed, offset kept) or any phrase ParseIdeaWhen accepts.
// today and tomorrow resolve through the phrase grammar on the calendar of loc.
func ParseIdeaUntil(text string, now time.Time, loc *time.Location) (IdeaWhen, error) {
	when, _, err := ParseIdeaUntilForm(text, now, loc)
	return when, err
}

// ParseIdeaUntilForm is ParseIdeaUntil that also reports which form matched,
// so a caller with extra rules per form (the CLI --at flag) shares one
// grammar. The forms are tried in order: date, phrase, RFC3339 instant.
func ParseIdeaUntilForm(text string, now time.Time, loc *time.Location) (IdeaWhen, IdeaUntilForm, error) {
	value := strings.TrimSpace(text)
	if value == "" {
		return IdeaWhen{}, 0, NewValidationError("idea.until", "must not be empty")
	}
	if len(value) == len(IdeaDateLayout) {
		if _, err := time.Parse(IdeaDateLayout, value); err == nil {
			return IdeaWhen{DueDate: value}, IdeaUntilDate, nil
		}
	}
	if when, err := ParseIdeaWhen(value, now, loc); err == nil {
		return when, IdeaUntilPhrase, nil
	}
	timed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return IdeaWhen{}, 0, NewValidationError("idea.until",
			fmt.Sprintf("%q: want today, tomorrow, YYYY-MM-DD, RFC3339 or a phrase such as \"fri 9:00\", \"in 3 days\", \"через 2 ч\"", value))
	}
	return IdeaWhen{DueAt: &timed}, IdeaUntilInstant, nil
}
