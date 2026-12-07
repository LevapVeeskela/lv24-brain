package gitstore

import (
	"context"
	"strings"
	"testing"
)

// TestCommitNeverStagesSessionEventLogs pins spec S1 §8: the machine-local
// session event logs under index/sessions are covered by the index/ entry of
// the data directory .gitignore and never reach a commit.
func TestCommitNeverStagesSessionEventLogs(t *testing.T) {
	provider, repo, _ := setup(t)
	writeFile(t, repo.dir, ".gitignore", "index/\n")
	writeFile(t, repo.dir, "index/sessions/ses-2026-12-06-claude-0123456789abcdef.jsonl", `{"t":"2026-12-06T09:00:00Z","e":"stop"}`+"\n")
	writeFile(t, repo.dir, "index/sessions/ses-2026-12-06-claude-0123456789abcdef.count", "o")
	writeFile(t, repo.dir, "projects/demo/state.md", "goal: session-logs-ignored\n")

	if _, err := provider.Commit(context.Background(), "brain: session logs ignored"); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	if files := repo.run("ls-files"); strings.Contains(files, "index/") {
		t.Errorf("ls-files contains a session log:\n%s", files)
	}
}
