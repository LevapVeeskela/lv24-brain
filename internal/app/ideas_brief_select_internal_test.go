package app

import (
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestBriefGlobalSlotPrefersOtherProject pins the third brief slot: it is the
// global overdue/today item, so when the current project dominates the store
// order an overdue item of another project still gets it.
func TestBriefGlobalSlotPrefersOtherProject(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.Local)
	overdue := "2026-11-20"
	idea := func(id, project string) domain.Idea {
		return domain.Idea{ID: id, ProjectID: project, Title: id, Status: domain.IdeaOpen, DueDate: overdue}
	}
	ideas := []domain.Idea{
		idea("idea-beta-1", "beta"),
		idea("idea-beta-2", "beta"),
		idea("idea-beta-3", "beta"),
		idea("idea-personal-1", "personal"),
		idea("idea-alpha-1", "alpha"),
	}

	selected := selectIdeaBriefItems(ideas, "beta", 3, now)

	got := make([]string, 0, len(selected))
	for _, item := range selected {
		got = append(got, item.ID)
	}
	want := []string{"idea-beta-1", "idea-beta-2", "idea-personal-1"}
	if len(got) != len(want) {
		t.Fatalf("selected = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("selected = %v, want %v", got, want)
		}
	}

	// With no other project due, the slot falls back to the current project.
	only := []domain.Idea{idea("idea-beta-1", "beta"), idea("idea-beta-2", "beta"), idea("idea-beta-3", "beta")}
	fallback := selectIdeaBriefItems(only, "beta", 3, now)
	if len(fallback) != 3 || fallback[2].ID != "idea-beta-3" {
		t.Fatalf("fallback = %+v", fallback)
	}
}
