package domain

import "time"

// IdeaDueState is the due bucket of an idea: the single contract that the
// brief, the list, the desktop UI and the reminders share. The cases that
// pin it live in testdata/idea-due-state.v1.json and are replayed verbatim by
// every consumer.
type IdeaDueState string

const (
	// IdeaDueNone: no due, a terminal status, or a parked someday idea.
	IdeaDueNone IdeaDueState = "none"
	// IdeaDueOverdue: a timed due before now, or an all-day date before today.
	IdeaDueOverdue IdeaDueState = "overdue"
	// IdeaDueToday: the due falls on the local date of now.
	IdeaDueToday IdeaDueState = "today"
	// IdeaDueWeek: the due falls within the next six local days.
	IdeaDueWeek IdeaDueState = "week"
	// IdeaDueLater: the due is seven or more local days away.
	IdeaDueLater IdeaDueState = "later"
)

// ideaDueWeekDays is the last local day offset (inclusive) that is still week.
const ideaDueWeekDays = 6

// IdeaDueStateAt classifies the due of an idea at now on the calendar of loc
// (the machine zone when loc is nil). Terminal and someday ideas and ideas
// without a due are none. A timed due before now is overdue even on the same
// day; an all-day date is compared with the local date of now. Otherwise the
// local-date distance decides: 0 today, 1 to 6 week, more later.
func IdeaDueStateAt(idea Idea, now time.Time, loc *time.Location) IdeaDueState {
	if loc == nil {
		loc = time.Local
	}
	if idea.Status.Terminal() || idea.Status == IdeaSomeday {
		return IdeaDueNone
	}
	var dueDay time.Time
	switch {
	case idea.DueAt != nil && !idea.DueAt.IsZero():
		if idea.DueAt.Before(now) {
			return IdeaDueOverdue
		}
		dueDay = civilDay(idea.DueAt.In(loc))
	case idea.DueDate != "":
		date, err := time.Parse(IdeaDateLayout, idea.DueDate)
		if err != nil {
			return IdeaDueNone
		}
		dueDay = civilDay(date)
	default:
		return IdeaDueNone
	}
	days := int(dueDay.Sub(civilDay(now.In(loc))) / (24 * time.Hour))
	switch {
	case days < 0:
		return IdeaDueOverdue
	case days == 0:
		return IdeaDueToday
	case days <= ideaDueWeekDays:
		return IdeaDueWeek
	default:
		return IdeaDueLater
	}
}

// civilDay is the calendar date of t as a UTC midnight, so the difference of
// two civil days is an exact multiple of 24h even across a DST change.
func civilDay(t time.Time) time.Time {
	year, month, day := t.Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}
