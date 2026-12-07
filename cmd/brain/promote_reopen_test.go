package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// reopenDigestCounts is the part of `brain digest --source --json` the
// rollback test reads.
type reopenDigestCounts struct {
	Counts struct {
		Created   int `json:"created"`
		Unchanged int `json:"unchanged"`
		Skipped   int `json:"skipped"`
	} `json:"counts"`
	Proposals []struct {
		ID string `json:"id"`
	} `json:"proposals"`
}

// The runbook's rollback and redo of an import, through the CLI only:
// digest, bulk promote, trash the records by the saved record_ids, the stuck
// rerun names both ways out, bulk reopen (dry run, then for real), digest
// sees pending proposals again, bulk promote creates new record ids, and a
// restore of an old record is refused.
func TestPromoteReopenRollbackAndRedoThroughTheCLI(t *testing.T) {
	// Arrange: a store of two memories, digested and promoted.
	f := newVerifyCLIFixture(t)
	cli := func(args ...string) (int, string, string) {
		t.Helper()
		return runForTest(t, append(args, "--config", f.cfg)...)
	}
	if code, _, errOut := cli("digest", "--source", "mem", "--project", "demo", "--write"); code != 0 {
		t.Fatalf("digest: exit %d: %s", code, errOut)
	}
	code, out, errOut := cli("promote", "--source", "mem", "--project", "demo", "--yes", "--json")
	if code != 0 {
		t.Fatalf("bulk promote: exit %d: %s", code, errOut)
	}
	first := connectionJSON[jsonBulkPromote](t, out)
	if first.Promoted != 2 || len(first.RecordIDs) != 2 {
		t.Fatalf("bulk promote = %+v", first)
	}

	// Act 1: roll back by the saved record_ids.
	for _, id := range first.RecordIDs {
		if code, _, errOut := cli("record", "trash", id, "--project", "demo", "--yes"); code != 0 {
			t.Fatalf("trash %s: exit %d: %s", id, code, errOut)
		}
	}
	code, out, errOut = cli("digest", "--source", "mem", "--project", "demo", "--json")
	if code != 0 {
		t.Fatalf("digest after rollback: exit %d: %s", code, errOut)
	}
	if digest := connectionJSON[reopenDigestCounts](t, out); digest.Counts.Skipped != 2 {
		t.Fatalf("digest after rollback = %+v, want both proposals skipped as promoted", digest.Counts)
	}
	proposalID := promotedProposalID(t, f, first.RecordIDs[0])

	// Assert 1: the stuck rerun says what happened and names both ways out.
	code, out, errOut = cli("promote", proposalID, "--project", "demo")
	if code != 0 {
		t.Fatalf("promote stuck: exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"already promoted: " + proposalID,
		"is not among the live records",
		"brain record restore " + first.RecordIDs[0] + " --project demo",
		"brain promote " + proposalID + " --reopen --project demo",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stuck output lacks %q:\n%s", want, out)
		}
	}
	code, out, _ = cli("promote", proposalID, "--project", "demo", "--json")
	if stuck := connectionJSON[jsonPromote](t, out); code != 0 || !stuck.RecordMissing || !stuck.Already {
		t.Fatalf("stuck json = %+v (exit %d)", stuck, code)
	}

	// Act 2: bulk reopen, dry run first.
	code, out, errOut = cli("promote", "--source", "mem", "--project", "demo", "--reopen", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("reopen dry run: exit %d: %s", code, errOut)
	}
	dry := connectionJSON[jsonBulkReopen](t, out)
	if dry.Selected != 2 || dry.Reopened != 2 || dry.SkippedLive != 0 || !dry.DryRun ||
		len(dry.ProposalIDs) != 2 || !slices.Contains(dry.ProposalIDs, proposalID) {
		t.Fatalf("reopen dry run = %+v", dry)
	}
	if got, want := slices.Sorted(slices.Values(dry.RecordIDs)), slices.Sorted(slices.Values(first.RecordIDs)); !slices.Equal(got, want) {
		t.Fatalf("dry-run record_ids = %v, want %v", got, want)
	}
	code, out, errOut = cli("promote", "--source", "mem", "--project", "demo", "--reopen", "--trashed-since", "1h", "--yes")
	if code != 0 || !strings.Contains(out, "reopened: 2") || !strings.Contains(out, "skipped_live: 0") ||
		!strings.Contains(out, "skipped_not_trashed_since: 0") ||
		!strings.Contains(out, "reopened: "+proposalID+" (old record "+first.RecordIDs[0]+")") {
		t.Fatalf("reopen: exit %d: %s%s", code, out, errOut)
	}
	code, out, _ = cli("promote", "--source", "mem", "--project", "demo", "--reopen", "--yes", "--json")
	if again := connectionJSON[jsonBulkReopen](t, out); code != 0 || again.Selected != 0 || again.Reopened != 0 {
		t.Fatalf("second reopen = %+v (exit %d)", again, code)
	}

	// Assert 2: the digest sees two pending proposals again (unchanged, not skipped).
	code, out, errOut = cli("digest", "--source", "mem", "--project", "demo", "--write", "--json")
	if code != 0 {
		t.Fatalf("digest after reopen: exit %d: %s", code, errOut)
	}
	if digest := connectionJSON[reopenDigestCounts](t, out); digest.Counts.Unchanged != 2 || digest.Counts.Skipped != 0 {
		t.Fatalf("digest after reopen = %+v", digest.Counts)
	}

	// Act 3: promote again.
	code, out, errOut = cli("promote", "--source", "mem", "--project", "demo", "--yes", "--json")
	if code != 0 {
		t.Fatalf("bulk promote again: exit %d: %s", code, errOut)
	}
	second := connectionJSON[jsonBulkPromote](t, out)

	// Assert 3: new record ids, the old ones only in the trash, restore refused.
	if second.Promoted != 2 || len(second.RecordIDs) != 2 {
		t.Fatalf("bulk promote again = %+v", second)
	}
	for _, id := range second.RecordIDs {
		if slices.Contains(first.RecordIDs, id) {
			t.Fatalf("re-promotion reused record id %s", id)
		}
		if code, _, errOut := cli("get", id, "--project", "demo"); code != 0 {
			t.Fatalf("get new record %s: exit %d: %s", id, code, errOut)
		}
	}
	code, _, errOut = cli("record", "restore", first.RecordIDs[0], "--project", "demo")
	if code != 1 || !strings.Contains(errOut, "already holds proposal "+proposalID) {
		t.Fatalf("restore of an old record: exit %d: %s", code, errOut)
	}
}

// promotedProposalID reads the proposal store of the fixture for the
// proposal that was promoted to recordID.
func promotedProposalID(t *testing.T, f verifyCLIFixture, recordID string) string {
	t.Helper()
	store, err := fsstore.New(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	proposals, err := store.List(context.Background(), "demo", ports.ProposalListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, proposal := range proposals {
		if proposal.PromotedRecordID == recordID {
			return proposal.ID
		}
	}
	t.Fatalf("no proposal was promoted to %s", recordID)
	return ""
}

func TestPromoteReopenUsageErrors(t *testing.T) {
	f := newVerifyCLIFixture(t)
	const id = "proposal-demo-mem-0123456789abcdef0123456789abcdef"
	for name, args := range map[string][]string{
		"dismiss":              {"promote", id, "--reopen", "--dismiss"},
		"as":                   {"promote", id, "--reopen", "--as", "note"},
		"status":               {"promote", id, "--reopen", "--status", "accepted"},
		"title":                {"promote", id, "--reopen", "--title", "x"},
		"force":                {"promote", id, "--reopen", "--force"},
		"snooze":               {"promote", id, "--reopen", "--snooze", "7d"},
		"unsnooze":             {"promote", id, "--reopen", "--unsnooze"},
		"allow-duplicate":      {"promote", id, "--reopen", "--allow-duplicate"},
		"limit without bulk":   {"promote", id, "--reopen", "--limit", "1"},
		"bulk without yes":     {"promote", "--source", "mem", "--reopen"},
		"bulk min-conf":        {"promote", "--source", "mem", "--reopen", "--min-confidence", "0.5", "--yes"},
		"bulk near":            {"promote", "--source", "mem", "--reopen", "--include-near-duplicates", "--yes"},
		"bulk protected":       {"promote", "--source", "mem", "--reopen", "--allow-protected", "--yes"},
		"bulk dismiss":         {"promote", "--source", "mem", "--reopen", "--dismiss", "--yes"},
		"bulk kind":            {"promote", "--source", "mem", "--reopen", "--kind", "idea", "--yes"},
		"bulk with id":         {"promote", id, "--source", "mem", "--reopen", "--yes"},
		"single protected":     {"promote", id, "--reopen", "--allow-protected"},
		"since without reopen": {"promote", "--source", "mem", "--trashed-since", "2h", "--yes"},
		"since without bulk":   {"promote", id, "--reopen", "--trashed-since", "2h"},
		"since bad value":      {"promote", "--source", "mem", "--reopen", "--trashed-since", "soon", "--yes"},
		"since negative":       {"promote", "--source", "mem", "--reopen", "--trashed-since", "-2h", "--yes"},
		"since future time":    {"promote", "--source", "mem", "--reopen", "--trashed-since", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "--yes"},
		"since future date":    {"promote", "--source", "mem", "--reopen", "--trashed-since", time.Now().AddDate(0, 0, 2).Format("2006-01-02"), "--dry-run"},
	} {
		code, _, errOut := runForTest(t, append(args, "--config", f.cfg)...)
		if code != 2 || !strings.HasPrefix(errOut, "brain promote: ") {
			t.Errorf("%s: exit %d, stderr %q; want a usage error", name, code, errOut)
		}
	}
}

// A single reopen whose merge and consolidation history cannot be read still
// reopens (exit 0) and prints one warning line on stderr; --json carries it
// as history_warning.
func TestPromoteReopenWarnsWhenTheHistoryIsUnreadable(t *testing.T) {
	f := newVerifyCLIFixture(t)
	cli := func(args ...string) (int, string, string) {
		t.Helper()
		return runForTest(t, append(args, "--config", f.cfg)...)
	}
	if code, _, errOut := cli("digest", "--source", "mem", "--project", "demo", "--write"); code != 0 {
		t.Fatalf("digest: exit %d: %s", code, errOut)
	}
	code, out, errOut := cli("promote", "--source", "mem", "--project", "demo", "--yes", "--json")
	if code != 0 {
		t.Fatalf("bulk promote: exit %d: %s", code, errOut)
	}
	promoted := connectionJSON[jsonBulkPromote](t, out)
	for _, id := range promoted.RecordIDs {
		if code, _, errOut := cli("record", "trash", id, "--project", "demo", "--yes"); code != 0 {
			t.Fatalf("trash %s: exit %d: %s", id, code, errOut)
		}
	}
	dir := filepath.Join(f.dataDir, "backups", "consolidate-20261206T120000Z")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	first := promotedProposalID(t, f, promoted.RecordIDs[0])
	second := promotedProposalID(t, f, promoted.RecordIDs[1])

	code, _, errOut = cli("promote", "--source", "mem", "--project", "demo", "--reopen", "--yes")
	if code == 0 || !strings.Contains(errOut, "manifest.json") {
		t.Fatalf("bulk reopen with a broken manifest: exit %d: %s", code, errOut)
	}
	code, out, errOut = cli("promote", first, "--project", "demo", "--reopen")
	if code != 0 || !strings.Contains(out, "reopened: "+first) ||
		strings.Count(errOut, "\n") != 1 || !strings.Contains(errOut, "brain promote: warning: ") {
		t.Fatalf("single reopen: exit %d: %s / %s", code, out, errOut)
	}
	code, out, _ = cli("promote", second, "--project", "demo", "--reopen", "--json")
	if result := connectionJSON[jsonReopen](t, out); code != 0 || !result.Reopened || !strings.Contains(result.HistoryWarning, "manifest.json") {
		t.Fatalf("single reopen json = %+v (exit %d)", result, code)
	}
}
