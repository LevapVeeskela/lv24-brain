package main

import (
	"strings"
	"testing"
)

// The pointer is generated in the app layer; this checks the CLI wiring and
// that it stays below the state and handoff blocks.
func TestBrainOpenShowsTheIdeasPointer(t *testing.T) {
	cfgPath, _, _ := sessionIdeasFixture(t)
	addSessionIdeas(t, cfgPath, "Ship the parser", "Write the docs")
	started := backlogAdd(t, cfgPath, "demo", "Fix the footer")
	backlogRun(t, "idea", "start", started, "--config", cfgPath)
	code, stdout, stderr := runForTest(t, "open", "--config", cfgPath, "--project", "demo")
	if code != 0 {
		t.Fatalf("brain open: %s", stderr)
	}
	if !strings.Contains(stdout, "## Backlog — demo: 1 in work · 2 next · 0 later · 0 from agents") {
		t.Fatalf("brain open has no ideas pointer:\n%s", stdout)
	}
	if !strings.Contains(stdout, "- ▶ in work — Fix the footer (owner, ") {
		t.Fatalf("brain open has no in-work item:\n%s", stdout)
	}
	if strings.Index(stdout, "## Backlog") < strings.Index(stdout, "## Latest handoff") {
		t.Fatalf("pointer is above the handoff:\n%s", stdout)
	}
}
