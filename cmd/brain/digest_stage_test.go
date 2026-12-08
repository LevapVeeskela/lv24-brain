package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
)

// stageVocabulary is a neutral word list; stageMemory picks words from it so
// the generated memories are neither duplicates nor near duplicates.
var stageVocabulary = strings.Fields(`amber basin cedar delta ember fjord grove harbor island jasper kettle
	lantern meadow nectar orchard pebble quarry ribbon saddle timber umber valley willow yonder zephyr
	anchor beacon canyon dune estuary falcon glacier heron inlet juniper kestrel lagoon marble nickel`)

func stageMemory(seed int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("stage-%d", seed)))
	words := make([]string, 0, 12)
	for index := range 12 {
		words = append(words, stageVocabulary[int(sum[index])%len(stageVocabulary)])
	}
	return fmt.Sprintf("Memory %d mentions %s.", seed, strings.Join(words, " "))
}

// newStageCLIFixture is a local brain with one memory-jsonl connection "mem"
// over n generated memories, read twice.
func newStageCLIFixture(t *testing.T, n int) verifyCLIFixture {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "brain")
	f := verifyCLIFixture{cfg: filepath.Join(dataDir, "brain.yaml"), dataDir: dataDir, file: filepath.Join(t.TempDir(), "memories.jsonl")}
	var lines strings.Builder
	for index := range n {
		fmt.Fprintf(&lines, "{\"id\":\"m-%04d\",\"text\":%q}\n", index, stageMemory(index))
	}
	if err := os.WriteFile(f.file, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "--mode", "local", "--data-dir", dataDir},
		{"project", "set", "demo", "--config", f.cfg},
		// The memory digest needs a built search index (its identity map).
		{"index", "--rebuild", "--config", f.cfg},
		{"connection", "add", "memory-jsonl", "--id", "mem", "--project", "demo", "--setting", "paths=" + f.file, "--config", f.cfg},
		{"connection", "run", "mem", "--config", f.cfg},
		{"connection", "run", "mem", "--config", f.cfg},
	} {
		if code, _, errOut := runForTest(t, args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut)
		}
	}
	return f
}

// stageDigestCounts is the part of the digest JSON the stage tests read.
type stageDigestCounts struct {
	Counts struct {
		Scanned   int  `json:"scanned"`
		Created   int  `json:"created"`
		Truncated bool `json:"truncated"`
	} `json:"counts"`
}

// TestDigestAllWithoutLimitProposesALargeStore is the defect of the
// migration runbook: 620 memories, digest --all --write without --limit.
func TestDigestAllWithoutLimitProposesALargeStore(t *testing.T) {
	if testing.Short() {
		t.Skip("reads and digests 620 memories through the CLI (about 20 s)")
	}
	// Arrange
	total := app.DefaultProposalDigestLimit + 120
	f := newStageCLIFixture(t, total)

	// Act
	code, out, errOut := runForTest(t, "digest", "--source", "mem", "--all", "--write", "--json", "--config", f.cfg)
	verifyCode, verifyOut, _ := runForTest(t, "unify", "verify", "--source", "mem", "--expect-stage", "proposed", "--json", "--config", f.cfg)

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("digest: exit %d, stderr %q", code, errOut)
	}
	digest := connectionJSON[stageDigestCounts](t, out)
	if digest.Counts.Scanned != total || digest.Counts.Created != total || digest.Counts.Truncated {
		t.Fatalf("digest counts = %+v, want %d scanned and created, not truncated", digest.Counts, total)
	}
	result := connectionJSON[app.UnifyVerifyResult](t, verifyOut)
	if verifyCode != 0 || !result.Passed || verifyStatuses(result) != "digest_reconciles=pass source_count=pass last_run_clean=pass stage=pass" {
		t.Fatalf("verify: exit %d, %s", verifyCode, verifyStatuses(result))
	}
}

// TestUnifyVerifyExpectStageGatesAnIncompleteMigration: a truncated digest
// and a promotion of only what it proposed pass the arithmetic but fail the
// stage gates until the digest and the promotion are complete.
func TestUnifyVerifyExpectStageGatesAnIncompleteMigration(t *testing.T) {
	// Arrange
	f := newStageCLIFixture(t, 5)
	source := []string{"--source", "mem", "--config", f.cfg}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		return runForTest(t, append(args, source...)...)
	}
	stage := func(want string) app.UnifyVerifyCheck {
		// want may be capitalised: the stage value is case-insensitive.
		t.Helper()
		_, out, _ := run("unify", "verify", "--expect-stage", want, "--json")
		result := connectionJSON[app.UnifyVerifyResult](t, out)
		for _, check := range result.Checks {
			if check.ID == app.VerifyStage {
				return check
			}
		}
		t.Fatalf("no stage check in %s", out)
		return app.UnifyVerifyCheck{}
	}

	// Act + Assert: a digest cut at 3 of 5 says how to reach the rest.
	code, _, errOut := run("digest", "--all", "--limit", "3", "--write")
	if code != 0 || !strings.Contains(errOut, "a rerun starts again from the first item") {
		t.Fatalf("truncated digest: exit %d, stderr %q", code, errOut)
	}
	proposedCode, proposedOut, _ := run("unify", "verify", "--expect-stage", "proposed")
	if proposedCode != 1 || !strings.Contains(proposedOut, "not_proposed=2") || !strings.Contains(proposedOut, "result: fail") {
		t.Fatalf("expect-stage proposed: exit %d\n%s", proposedCode, proposedOut)
	}

	// Without the flag the result is unchanged but the progress is named.
	plainCode, plainOut, _ := run("unify", "verify")
	if plainCode != 0 || !strings.Contains(plainOut, "not finished: not_proposed=2 pending=3; --expect-stage") ||
		!strings.Contains(plainOut, "result: pass") {
		t.Fatalf("plain verify: exit %d\n%s", plainCode, plainOut)
	}

	// Promoting what was proposed is not the end of the migration.
	if code, _, errOut := run("promote", "--yes", "--json"); code != 0 {
		t.Fatalf("promote: exit %d: %s", code, errOut)
	}
	if check := stage("Promoted"); check.Status != app.VerifyFail || check.Numbers["not_proposed"] != 2 || check.Numbers["pending"] != 0 {
		t.Fatalf("stage promoted after a partial migration = %+v", check)
	}

	// A complete digest and promotion pass both gates.
	if code, _, errOut := run("digest", "--all", "--write"); code != 0 || errOut != "" {
		t.Fatalf("full digest: exit %d, stderr %q", code, errOut)
	}
	if check := stage("proposed"); check.Status != app.VerifyPass {
		t.Fatalf("stage proposed after the full digest = %+v", check)
	}
	if code, _, errOut := run("promote", "--yes", "--json"); code != 0 {
		t.Fatalf("promote: exit %d: %s", code, errOut)
	}
	finalCode, finalOut, _ := run("unify", "verify", "--expect-stage", "promoted")
	if finalCode != 0 || !strings.Contains(finalOut, "result: pass") || strings.Contains(finalOut, "not finished") {
		t.Fatalf("final verify: exit %d\n%s", finalCode, finalOut)
	}
}

func TestUnifyVerifyExpectStageUsageError(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)

	// Act
	code, _, errOut := runForTest(t, "unify", "verify", "--source", "mem", "--expect-stage", "imported", "--config", f.cfg)
	fpCode, _, fpErr := runForTest(t, "unify", "verify", "--source", "mem", "--fingerprint", "--expect-stage", "proposed", "--config", f.cfg)

	// Assert
	if code != 2 || !strings.Contains(errOut, "--expect-stage must be proposed or promoted") {
		t.Fatalf("unknown stage: exit %d: %s", code, errOut)
	}
	if fpCode != 2 || !strings.Contains(fpErr, "runs alone") {
		t.Fatalf("fingerprint with a stage: exit %d: %s", fpCode, fpErr)
	}
}
