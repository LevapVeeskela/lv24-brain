package domain

import (
	"sort"
	"time"
)

// ideaStatusRank and ideaPriorityRank are the contract list order. An empty
// status sorts as open and an empty priority as normal, the stored defaults.
var (
	ideaStatusRank = map[IdeaStatus]int{
		IdeaOpen: 0, "": 0, IdeaDoing: 1, IdeaSomeday: 2, IdeaDone: 3, IdeaDropped: 4,
	}
	ideaPriorityRank = map[IdeaPriority]int{
		IdeaPriorityHigh: 0, IdeaPriorityNormal: 1, "": 1, IdeaPriorityLow: 2,
	}
)

// IdeaDueInstant is the effective due instant of an idea for ordering: the
// timed instant, or 09:00 on an all-day date in loc (the machine zone when loc
// is nil). An idea without a due, or with a malformed date, is undated.
func IdeaDueInstant(idea Idea, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.Local
	}
	if idea.DueAt != nil && !idea.DueAt.IsZero() {
		return *idea.DueAt, true
	}
	if idea.DueDate == "" {
		return time.Time{}, false
	}
	date, err := time.ParseInLocation(IdeaDateLayout, idea.DueDate, loc)
	if err != nil {
		return time.Time{}, false
	}
	return time.Date(date.Year(), date.Month(), date.Day(), 9, 0, 0, 0, loc), true
}

// CompareIdeaOrder compares the shared prefix of the contract order: status
// (open, doing, someday, done, dropped), then dated before undated and the
// earlier effective due first, then priority (high, normal, low). It returns
// a negative number when left sorts first, a positive one when right does and
// zero on a tie, which each caller breaks its own way.
func CompareIdeaOrder(left, right Idea, loc *time.Location) int {
	if l, r := ideaStatusRank[left.Status], ideaStatusRank[right.Status]; l != r {
		return l - r
	}
	leftDue, leftDated := IdeaDueInstant(left, loc)
	rightDue, rightDated := IdeaDueInstant(right, loc)
	if leftDated != rightDated {
		if leftDated {
			return -1
		}
		return 1
	}
	if leftDated && !leftDue.Equal(rightDue) {
		return leftDue.Compare(rightDue)
	}
	return ideaPriorityRank[left.Priority] - ideaPriorityRank[right.Priority]
}

// SortIdeas sorts ideas stably by CompareIdeaOrder and breaks ties with
// tieBreak, which reports whether left sorts before right.
func SortIdeas(ideas []Idea, loc *time.Location, tieBreak func(left, right Idea) bool) {
	sort.SliceStable(ideas, func(i, j int) bool {
		if order := CompareIdeaOrder(ideas[i], ideas[j], loc); order != 0 {
			return order < 0
		}
		return tieBreak(ideas[i], ideas[j])
	})
}
