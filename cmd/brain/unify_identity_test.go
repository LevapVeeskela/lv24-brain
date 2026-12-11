package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Follow-up F1 of spec S8 through the CLI: counters for memories imported in
// another project, the overlap line and its --max-new gate, the loud failure
// without a built index, and --dismiss-duplicates.

// digestCLI is the part of `brain digest --source --json` these tests read.
type digestCLI struct {
	Counts struct {
		Scanned           int `json:"scanned"`
		Created           int `json:"created"`
		Duplicates        int `json:"duplicates"`
		ImportedElsewhere int `json:"imported_elsewhere"`
		RemovedEarlier    int `json:"removed_earlier"`
	} `json:"counts"`
	Proposals []struct {
		ID         string `json:"id"`
		Title      string `json:"title"`
		Body       string `json:"body"`
		ExternalID string `json:"external_id"`
	} `json:"proposals"`
}

func cliOK(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errOut := runForTest(t, args...)
	if code != 0 {
		t.Fatalf("%v: exit %d: %s", args, code, errOut)
	}
	return out
}

// importElsewhere writes a note into project zeta-team that carries the
// external id, as an import into that project would, then rebuilds the index.
func importElsewhere(t *testing.T, f verifyCLIFixture, externalID string) {
	t.Helper()
	cliOK(t, "project", "set", "zeta-team", "--config", f.cfg)
	store, err := fsstore.New(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendNote(context.Background(), domain.Note{
		ID: "note-2026-12-06-imported-before-01m9zzzzzzzzzzzzzzzzzzzzzz", ProjectID: "zeta-team",
		Title: "Imported before", Body: "another wording", CreatedAt: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		Source: &domain.SourceRef{ConnectionID: "mem", ExternalID: externalID},
	}); err != nil {
		t.Fatal(err)
	}
	cliOK(t, "index", "--rebuild", "--config", f.cfg)
}

func TestDigestReportAndVerifyCountMemoriesImportedElsewhere(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)
	preview := connectionJSON[digestCLI](t, cliOK(t, "digest", "--source", "mem", "--all", "--json", "--config", f.cfg))
	if len(preview.Proposals) != 2 {
		t.Fatalf("preview = %+v", preview)
	}
	importElsewhere(t, f, preview.Proposals[0].ExternalID)

	// Act
	digest := connectionJSON[digestCLI](t, cliOK(t, "digest", "--source", "mem", "--all", "--json", "--config", f.cfg))
	text := cliOK(t, "digest", "--source", "mem", "--all", "--config", f.cfg)
	report := cliOK(t, "unify", "report", "--source", "mem", "--project", "demo", "--config", f.cfg)
	reportJSON := cliOK(t, "unify", "report", "--source", "mem", "--project", "demo", "--json", "--config", f.cfg)
	verify := cliOK(t, "unify", "verify", "--source", "mem", "--project", "demo", "--config", f.cfg)
	gateCode, _, gateErr := runForTest(t, "unify", "report", "--source", "mem", "--project", "demo", "--max-new", "0", "--config", f.cfg)
	passCode, _, _ := runForTest(t, "unify", "report", "--source", "mem", "--project", "demo", "--max-new", "1", "--json", "--config", f.cfg)
	badCode, _, _ := runForTest(t, "unify", "report", "--source", "mem", "--max-new", "-2", "--config", f.cfg)

	// Assert
	if digest.Counts.Scanned != 2 || digest.Counts.ImportedElsewhere != 1 || digest.Counts.Created != 1 || digest.Counts.Duplicates != 0 {
		t.Fatalf("digest counts = %+v", digest.Counts)
	}
	if !strings.Contains(text, "imported elsewhere: 1 (") || !strings.Contains(text, "removed earlier: 0 (") {
		t.Fatalf("digest text = %s", text)
	}
	if !strings.Contains(report, "ELSEWHERE") || !strings.Contains(report, "REMOVED") ||
		!strings.Contains(report, "overlap: 0 live in the project, 1 live in other projects, 0 only in the trash, 1 new") ||
		!strings.Contains(report, "stage incomplete") {
		t.Fatalf("report = %s", report)
	}
	for _, key := range []string{`"imported_elsewhere":1`, `"removed_earlier":0`, `"live_in_other_projects":1`, `"stage":"incomplete"`} {
		if !strings.Contains(strings.ReplaceAll(reportJSON, " ", ""), key) {
			t.Fatalf("report JSON lacks %s: %s", key, reportJSON)
		}
	}
	if strings.Contains(report+reportJSON+text, "zeta-team") || strings.Contains(report+reportJSON+text, "another wording") {
		t.Fatal("output names the other project or its record")
	}
	if !strings.Contains(verify, "imported_elsewhere=1") || !strings.Contains(verify, "result: pass") {
		t.Fatalf("verify = %s", verify)
	}
	if gateCode != 1 || !strings.Contains(gateErr, "1 items are new (the digest would propose them), more than --max-new 0") {
		t.Fatalf("gate = %d %s", gateCode, gateErr)
	}
	if passCode != 0 || badCode != 2 {
		t.Fatalf("pass = %d, bad = %d", passCode, badCode)
	}
}

// Without a built search index the digest and the report refuse to run.
func TestDigestAndReportFailWithoutABuiltIndex(t *testing.T) {
	// Arrange: a store read once into a data directory whose index was never built.
	f := newVerifyCLIFixture(t)
	cliOK(t, "index", "--rebuild", "--config", f.cfg) // a built index is fine
	cliOK(t, "digest", "--source", "mem", "--all", "--config", f.cfg)
	removeIndexGeneration(t, f)

	// Act
	digestCode, _, digestErr := runForTest(t, "digest", "--source", "mem", "--all", "--config", f.cfg)
	reportCode, _, reportErr := runForTest(t, "unify", "report", "--source", "mem", "--config", f.cfg)

	// Assert
	for name, got := range map[string]struct {
		code int
		err  string
	}{"digest": {digestCode, digestErr}, "report": {reportCode, reportErr}} {
		if got.code != 1 || !strings.Contains(got.err, "identity map cannot recognise memories imported earlier") ||
			!strings.Contains(got.err, "brain index --rebuild") {
			t.Fatalf("%s: exit %d: %s", name, got.code, got.err)
		}
	}
}

func TestPromoteDismissDuplicatesThroughTheCLI(t *testing.T) {
	// Arrange: proposals written, then a curated note with the text of one.
	f := newVerifyCLIFixture(t)
	written := connectionJSON[digestCLI](t, cliOK(t, "digest", "--source", "mem", "--all", "--write", "--json", "--config", f.cfg))
	duplicate := written.Proposals[0]
	cliOK(t, "note", "--project", "demo", "--title", duplicate.Title, "--body", duplicate.Body, "--config", f.cfg)

	// Act
	dry := cliOK(t, "promote", "--source", "mem", "--project", "demo", "--dismiss-duplicates", "--dry-run", "--config", f.cfg)
	run := connectionJSON[map[string]any](t, cliOK(t, "promote", "--source", "mem", "--project", "demo",
		"--dismiss-duplicates", "--yes", "--json", "--config", f.cfg))
	again := cliOK(t, "promote", "--source", "mem", "--project", "demo", "--dismiss-duplicates", "--yes", "--config", f.cfg)
	verify := cliOK(t, "unify", "verify", "--source", "mem", "--project", "demo", "--expect-stage", "promoted", "--config", f.cfg)
	singleCode, _, singleErr := runForTest(t, "promote", duplicate.ID, "--dismiss-duplicates", "--project", "demo", "--config", f.cfg)
	reopenCode, _, reopenErr := runForTest(t, "promote", "--source", "mem", "--reopen", "--dismiss-duplicates", "--yes", "--config", f.cfg)

	// Assert
	if !strings.Contains(dry, "would_dismiss_duplicates: 1 (of skipped_duplicate)") {
		t.Fatalf("dry = %s", dry)
	}
	if run["dismissed_duplicates"] != float64(1) || run["skipped_duplicate"] != float64(1) || run["promoted"] != float64(1) {
		t.Fatalf("run = %v", run)
	}
	if !strings.Contains(again, "no pending proposals") {
		t.Fatalf("again = %s", again)
	}
	if !strings.Contains(verify, "result: pass") {
		t.Fatalf("verify = %s", verify)
	}
	if singleCode != 2 || !strings.Contains(singleErr, "--dismiss-duplicates needs --source") {
		t.Fatalf("single = %d %s", singleCode, singleErr)
	}
	if reopenCode != 2 || !strings.Contains(reopenErr, "--reopen cannot be combined with --dismiss-duplicates") {
		t.Fatalf("reopen = %d %s", reopenCode, reopenErr)
	}
}

// removeIndexGeneration deletes the search index files, so the next command
// opens an empty index without a generation: "never built".
func removeIndexGeneration(t *testing.T, f verifyCLIFixture) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(f.dataDir, "index", "brain.db*"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("index files = %v, %v", paths, err)
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// Item 4: a connection whose digest part cannot run (here: mapped to two
// projects, so its items have no project) makes --max-new fail and names it.
func TestMaxNewFailsWhenAConnectionHasAProblem(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)
	// --account goes to the secret store: keep it out of the operating system's.
	connectionSecrets(t, newCLISecretStore())
	cliOK(t, "project", "set", "zeta-team", "--config", f.cfg)
	cliOK(t, "connection", "add", "memory-jsonl", "--id", "split", "--account", "split", "--project", "demo", "--project", "zeta-team",
		"--setting", "paths="+f.file, "--config", f.cfg)
	cliOK(t, "connection", "run", "split", "--config", f.cfg)

	// Act
	plain := cliOK(t, "unify", "report", "--config", f.cfg)
	code, _, errOut := runForTest(t, "unify", "report", "--max-new", "5", "--config", f.cfg)

	// Assert
	if !strings.Contains(plain, "split") || !strings.Contains(plain, "digest not run") {
		t.Fatalf("report = %s", plain)
	}
	if code != 1 || !strings.Contains(errOut, "--max-new cannot pass: connection split has a problem") {
		t.Fatalf("gate = %d %s", code, errOut)
	}
}

// Item 2 through the CLI: two connections over one store, mapped to two
// projects. After the other connection's promotion, a single promotion of the
// first connection's proposal is refused unless --allow-duplicate, and bulk
// promotion skips (and with --dismiss-duplicates dismisses) the rest.
func TestPromoteRefusesAMemoryImportedElsewhereThroughTheCLI(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)
	// --account goes to the secret store: keep it out of the operating system's.
	connectionSecrets(t, newCLISecretStore())
	cliOK(t, "project", "set", "zeta-team", "--config", f.cfg)
	written := connectionJSON[digestCLI](t, cliOK(t, "digest", "--source", "mem", "--all", "--write", "--json", "--config", f.cfg))
	cliOK(t, "connection", "add", "memory-jsonl", "--id", "other", "--account", "other", "--project", "zeta-team",
		"--setting", "paths="+f.file, "--config", f.cfg)
	cliOK(t, "connection", "run", "other", "--config", f.cfg)
	cliOK(t, "digest", "--source", "other", "--all", "--write", "--config", f.cfg)
	cliOK(t, "promote", "--source", "other", "--project", "zeta-team", "--yes", "--config", f.cfg)
	first := written.Proposals[0].ID

	// Act
	refusedCode, _, refusedErr := runForTest(t, "promote", first, "--project", "demo", "--yes", "--config", f.cfg)
	cliOK(t, "promote", first, "--project", "demo", "--yes", "--allow-duplicate", "--config", f.cfg)
	dry := cliOK(t, "promote", "--source", "mem", "--project", "demo", "--dismiss-duplicates", "--dry-run", "--config", f.cfg)
	run := connectionJSON[map[string]any](t, cliOK(t, "promote", "--source", "mem", "--project", "demo",
		"--dismiss-duplicates", "--yes", "--json", "--config", f.cfg))

	// Assert
	if refusedCode == 0 || !strings.Contains(refusedErr, "already carries this memory") ||
		!strings.Contains(refusedErr, "--allow-duplicate") || strings.Contains(refusedErr, "zeta-team") {
		t.Fatalf("refused = %d %s", refusedCode, refusedErr)
	}
	if !strings.Contains(dry, "skipped_imported_elsewhere: 1") || !strings.Contains(dry, "would_dismiss_imported_elsewhere: 1 (of skipped_imported_elsewhere)") {
		t.Fatalf("dry = %s", dry)
	}
	if run["skipped_imported_elsewhere"] != float64(1) || run["dismissed_imported_elsewhere"] != float64(1) || run["promoted"] != float64(0) {
		t.Fatalf("run = %v", run)
	}
}

// Re-review item 4: a truncated digest dry run counts only part of the
// items, so --max-new cannot pass on it, whatever the count.
func TestMaxNewFailsOnATruncatedDryRun(t *testing.T) {
	cases := map[string]app.UnifyReport{
		"connection": {Connections: []app.UnifyConnection{{ConnectionID: "mem", Digest: app.UnifyDigest{Truncated: true}}}},
		"totals":     {Totals: app.UnifyTotals{Digest: app.UnifyDigest{Truncated: true}}},
	}
	for name, report := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			var stderr strings.Builder

			// Act
			passed := maxNewGate(report, 100, &stderr)

			// Assert
			if passed || !strings.Contains(stderr.String(), "lower bound") {
				t.Fatalf("gate = %v, %q", passed, stderr.String())
			}
		})
	}
}
