package main

import (
	"strings"
	"testing"
)

// TestSearchKindHelpListsIdeaAndMemo pins the --kind help text: idea and memo
// are accepted kinds, and memo is named as the opt-in kind it is.
func TestSearchKindHelpListsIdeaAndMemo(t *testing.T) {
	// Act
	_, stdout, stderr := runForTest(t, "search", "-h")

	// Assert
	help := stdout + stderr
	if !strings.Contains(help, "idea, memo") || !strings.Contains(help, "memos only with an explicit --kind memo") {
		t.Fatalf("search --kind help does not list idea and memo:\n%s", help)
	}
}
