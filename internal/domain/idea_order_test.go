package domain

import (
	"testing"
	"time"
)

// TestSortIdeasContractOrder pins the shared order prefix: status, then
// dated before undated and the earlier due first, then priority, with the
// caller's tie-break last. An empty status sorts as open and an empty
// priority as normal.
func TestSortIdeasContractOrder(t *testing.T) {
	// Arrange
	zone := time.FixedZone("MSK", 3*60*60)
	early := time.Date(2026, 11, 28, 8, 0, 0, 0, zone)
	ideas := []Idea{
		{ID: "dropped", Status: IdeaDropped},
		{ID: "done", Status: IdeaDone},
		{ID: "someday", Status: IdeaSomeday},
		{ID: "doing", Status: IdeaDoing},
		{ID: "open-undated-low", Status: IdeaOpen, Priority: IdeaPriorityLow},
		{ID: "open-undated-b", Status: "", Priority: ""},
		{ID: "open-undated-a", Status: IdeaOpen, Priority: IdeaPriorityNormal},
		{ID: "open-undated-high", Status: IdeaOpen, Priority: IdeaPriorityHigh},
		{ID: "open-allday", Status: IdeaOpen, DueDate: "2026-11-28"},
		{ID: "open-timed", Status: IdeaOpen, DueAt: &early},
	}

	// Act
	SortIdeas(ideas, zone, func(left, right Idea) bool { return left.ID < right.ID })

	// Assert
	want := []string{
		"open-timed", "open-allday", "open-undated-high", "open-undated-a", "open-undated-b",
		"open-undated-low", "doing", "someday", "done", "dropped",
	}
	for index, id := range want {
		if ideas[index].ID != id {
			got := make([]string, 0, len(ideas))
			for _, idea := range ideas {
				got = append(got, idea.ID)
			}
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// TestIdeaDueInstantAllDayIsNineLocal pins the all-day sort instant.
func TestIdeaDueInstantAllDayIsNineLocal(t *testing.T) {
	zone := time.FixedZone("MSK", 3*60*60)
	at, dated := IdeaDueInstant(Idea{DueDate: "2026-11-28"}, zone)
	if !dated || !at.Equal(time.Date(2026, 11, 28, 9, 0, 0, 0, zone)) {
		t.Fatalf("IdeaDueInstant = %v, %v", at, dated)
	}
	if _, dated := IdeaDueInstant(Idea{DueDate: "not-a-date"}, zone); dated {
		t.Fatalf("a malformed date must be undated")
	}
}
