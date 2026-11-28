package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestIdeaListShowsTruncationFooter pins the human list footer: a default
// limit that hides rows says so on the last line instead of printing a section
// count that looks complete.
func TestIdeaListShowsTruncationFooter(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.Local)
	ideas := make([]domain.Idea, 0, 402)
	for i := 0; i < 402; i++ {
		ideas = append(ideas, domain.Idea{
			ID: fmt.Sprintf("idea-bulk-%03d", i), ProjectID: "beta", Title: fmt.Sprintf("bulk %d", i),
			Status: domain.IdeaOpen, Priority: domain.IdeaPriorityNormal,
		})
	}
	var out bytes.Buffer

	printIdeaList(&out, ideas[:100], len(ideas), nil, "", now)

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if last := lines[len(lines)-1]; last != "showing 100 of 402 · --limit 0 for all" {
		t.Fatalf("last line = %q", last)
	}
	if !strings.Contains(out.String(), "OPEN (100)") {
		t.Fatalf("section header = %q", lines[0])
	}

	out.Reset()
	printIdeaList(&out, ideas[:2], 2, nil, "", now)
	if strings.Contains(out.String(), "showing") {
		t.Fatalf("an untruncated list printed a footer: %q", out.String())
	}
}

// TestListSomedayNotOverdue pins the parked bucket: a someday idea with a past
// due renders under SOMEDAY, never under OPEN, and without the [!] overdue
// marker or an "overdue" chip.
func TestListSomedayNotOverdue(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.Local)
	ideas := []domain.Idea{
		{ID: "idea-open-1", ProjectID: "alpha", Title: "Open now", Status: domain.IdeaOpen, Priority: domain.IdeaPriorityNormal},
		{ID: "idea-someday-1", ProjectID: "alpha", Title: "Someday overdue", Status: domain.IdeaSomeday,
			Priority: domain.IdeaPriorityNormal, DueDate: "2026-11-03"},
	}
	var out bytes.Buffer

	printIdeaList(&out, ideas, len(ideas), nil, "", now)

	text := out.String()
	open := strings.Index(text, "OPEN (1)")
	someday := strings.Index(text, "SOMEDAY (1)")
	row := strings.Index(text, "Someday overdue")
	if open < 0 || someday < 0 || row < someday || row < open {
		t.Fatalf("someday is not its own section after OPEN:\n%s", text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "Someday overdue") && (strings.Contains(line, "[!]") || strings.Contains(line, "overdue 25d")) {
			t.Fatalf("someday row is marked overdue: %q", line)
		}
	}
}
