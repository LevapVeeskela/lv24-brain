package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
)

// rehearsalCounts is the part of the bulk promotion and bulk review JSON the
// rehearsal reads.
type rehearsalCounts struct {
	Selected int  `json:"selected"`
	Promoted int  `json:"promoted"`
	Reviewed int  `json:"reviewed"`
	Failed   int  `json:"failed"`
	DryRun   bool `json:"dry_run"`
}

func rehearsalRun(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errOut := runForTest(t, args...)
	if code != 0 {
		t.Fatalf("%v: exit %d: %s", args, code, errOut)
	}
	return out
}

func verifyStatuses(result app.UnifyVerifyResult) string {
	var parts []string
	for _, check := range result.Checks {
		parts = append(parts, check.ID+"="+check.Status)
	}
	return strings.Join(parts, " ")
}

// TestMigrationRehearsal walks the stages of one store's migration (spec S8
// §4 and test T3) through the CLI, over a JSON Lines store and over an Engram
// SQLite store: fingerprint, digest, dry run, bulk promotion, a second
// promotion that finds nothing, verify with a sample and the recorded
// fingerprint, bulk review, and a search after the index was rebuilt.
func TestMigrationRehearsal(t *testing.T) {
	stores := map[string]struct {
		fixture    func(*testing.T) verifyCLIFixture
		connection string
		query      string
	}{
		"memory-jsonl": {fixture: newVerifyCLIFixture, connection: "mem", query: "checklist"},
		"engram":       {fixture: newVerifyEngramFixture, connection: "eng", query: "snapshots"},
	}
	for name, store := range stores {
		t.Run(name, func(t *testing.T) {
			// Arrange: a store read twice, its fingerprint recorded, proposals written.
			f := store.fixture(t)
			source := []string{"--source", store.connection, "--config", f.cfg}
			with := func(command []string, extra ...string) []string {
				return append(append(append([]string{}, command...), source...), extra...)
			}
			storeBefore := dirDigest(t, filepath.Dir(f.file))
			recorded := connectionJSON[app.UnifyVerifyResult](t,
				rehearsalRun(t, with([]string{"unify", "verify"}, "--fingerprint", "--json")...)).Fingerprint
			rehearsalRun(t, with([]string{"digest"}, "--all", "--write")...)
			proposed := connectionJSON[app.UnifyVerifyResult](t, rehearsalRun(t,
				with([]string{"unify", "verify"}, "--expect-stage", "proposed", "--json")...))
			beforeDryRun := dirDigest(t, f.dataDir)

			// Act
			dry := connectionJSON[rehearsalCounts](t, rehearsalRun(t, with([]string{"promote"}, "--dry-run", "--json")...))
			afterDryRun := dirDigest(t, f.dataDir)
			first := connectionJSON[rehearsalCounts](t, rehearsalRun(t, with([]string{"promote"}, "--yes", "--json")...))
			second := connectionJSON[rehearsalCounts](t, rehearsalRun(t, with([]string{"promote"}, "--yes", "--json")...))
			rehearsalRun(t, "connection", "run", store.connection, "--config", f.cfg)
			verified := connectionJSON[app.UnifyVerifyResult](t, rehearsalRun(t,
				with([]string{"unify", "verify"}, "--sample", "2", "--expect-fingerprint", recorded, "--expect-stage", "promoted", "--json")...))
			reviewed := connectionJSON[rehearsalCounts](t, rehearsalRun(t, with([]string{"record", "review"}, "--yes", "--json")...))
			reviewedAgain := connectionJSON[rehearsalCounts](t, rehearsalRun(t, with([]string{"record", "review"}, "--yes", "--json")...))
			rehearsalRun(t, "index", "--rebuild", "--config", f.cfg)
			found := rehearsalRun(t, "search", store.query, "--project", "demo", "--config", f.cfg)

			// Assert
			if !dry.DryRun || dry.Promoted != 2 || afterDryRun != beforeDryRun {
				t.Fatalf("dry run = %+v, data directory changed = %v", dry, afterDryRun != beforeDryRun)
			}
			if first.Promoted != 2 || first.Failed != 0 || second.Promoted != 0 || second.Failed != 0 {
				t.Fatalf("first = %+v, second = %+v; want 2 promoted, then 0", first, second)
			}
			if got := verifyStatuses(proposed); !proposed.Passed || got != "digest_reconciles=pass source_count=pass last_run_clean=pass stage=pass" {
				t.Fatalf("verify after the digest: passed = %v, checks %s", proposed.Passed, got)
			}
			want := "digest_reconciles=pass source_count=pass last_run_clean=pass sample_matches=pass fingerprint=pass stage=pass"
			if got := verifyStatuses(verified); !verified.Passed || got != want {
				t.Fatalf("verify passed = %v\n got %s\nwant %s", verified.Passed, got, want)
			}
			if reviewed.Reviewed != 2 || reviewed.Failed != 0 || reviewedAgain.Reviewed != 0 {
				t.Fatalf("review = %+v, again = %+v; want 2 reviewed, then 0", reviewed, reviewedAgain)
			}
			if !strings.Contains(found, store.query) {
				t.Fatalf("search after the index rebuild does not show the imported record:\n%s", found)
			}
			if dirDigest(t, filepath.Dir(f.file)) != storeBefore {
				t.Fatal("the migration wrote next to the source store")
			}
		})
	}
}
