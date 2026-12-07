package gitstore

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/mergedriver"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/takeawayfile"
)

const (
	syncTakeawayID   = "tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000000"
	syncTakeawayPath = "projects/demo/takeaways/" + syncTakeawayID + ".md"
	syncConflictDir  = "projects/demo/takeaways/merge-conflicts"
)

var syncTakeawayTime = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func TestMergeDriverIncludesTakeaways(t *testing.T) {
	var found bool
	for _, driver := range MergeDrivers() {
		found = found || driver.Name == "lv24-takeaways"
	}
	if !found {
		t.Fatal("lv24-takeaways is not a managed merge driver")
	}
	if got := driverCommand("lv24-takeaways"); got != "takeaways %O %A %B %L %P" {
		t.Fatalf("driverCommand = %q", got)
	}
}

// TestMergeDriverTakeawaysHelper is re-executed by git as the lv24-takeaways
// driver in the two-clone tests below, the way brain merge-driver runs it:
// the merged file replaces %A and a conflict record goes to merge-conflicts
// next to the takeaway. It returns at once unless the helper environment is
// set.
func TestMergeDriverTakeawaysHelper(t *testing.T) {
	if os.Getenv("LV24_TAKEAWAYS_DRIVER_HELPER") != "1" {
		return
	}
	args := flag.Args()
	if len(args) < 6 || args[0] != "takeaways" {
		os.Exit(2)
	}
	base, _ := os.ReadFile(args[1])
	ours, _ := os.ReadFile(args[2])
	theirs, _ := os.ReadFile(args[3])
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		os.Exit(1)
	}
	root := strings.TrimSpace(string(out))
	result, err := mergedriver.MergeTakeaways(base, ours, theirs, mergedriver.Options{Path: args[5]})
	if err != nil {
		os.Exit(1)
	}
	if err := os.WriteFile(args[2], result.Merged, 0o644); err != nil {
		os.Exit(1)
	}
	conflictDir := filepath.Join(root, filepath.Dir(filepath.FromSlash(args[5])), "merge-conflicts")
	for _, conflict := range result.Conflicts {
		if _, err := mergedriver.WriteConflict(conflictDir, conflict, syncTakeawayTime); err != nil {
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func registerTakeawaysDriver(t *testing.T, repo *testRepo) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := fmt.Sprintf("%q -test.run=TestMergeDriverTakeawaysHelper -- takeaways %%O %%A %%B %%L %%P", filepath.ToSlash(exe))
	repo.run("config", "--local", "merge.lv24-takeaways.driver", command)
}

func syncBaseTakeaway() domain.Takeaway {
	return domain.Takeaway{
		ID: syncTakeawayID, ProjectID: "demo", Polarity: domain.TakeawayNegative, Category: domain.TakeawayTooling,
		Scope: domain.TakeawayScopeProject, Status: domain.TakeawayProposed,
		Trigger:        "Running the Postgres integration packages in parallel",
		Recommendation: "Run them with -p 1; the packages share one database",
		Confidence:     0.8, Seen: 1, Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "claude",
		Evidence:  []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "def5678"}},
		CreatedAt: syncTakeawayTime, UpdatedAt: syncTakeawayTime,
		Body: "Two packages raced on the shared test database.",
	}
}

func encodeSyncTakeaway(t *testing.T, takeaway domain.Takeaway) string {
	t.Helper()
	raw, err := takeawayfile.Encode(takeaway)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return string(raw)
}

// takeawayTwoClones publishes the base takeaway from the provider clone, lets
// each clone change it (A pushes first, B rebases onto A) and returns the
// takeaway file B holds after the rebase.
func takeawayTwoClones(t *testing.T, changeA, changeB func(domain.Takeaway) domain.Takeaway) (*Provider, *testRepo, *testRepo, string) {
	t.Helper()
	provider, repo, other := setup(t)
	t.Setenv("LV24_TAKEAWAYS_DRIVER_HELPER", "1")
	ctx := context.Background()
	registerTakeawaysDriver(t, repo)
	registerTakeawaysDriver(t, other)
	writeFile(t, repo.dir, ".gitattributes",
		"projects/*/takeaways/*.md merge=lv24-takeaways\nglobal/takeaways/*.md merge=lv24-takeaways\n")
	writeFile(t, repo.dir, syncTakeawayPath, encodeSyncTakeaway(t, syncBaseTakeaway()))
	if _, err := provider.Commit(ctx, "baseline: attributes and takeaway"); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Push(ctx); err != nil {
		t.Fatal(err)
	}
	other.run("pull", "--quiet", "--rebase")
	if got := other.run("check-attr", "merge", "--", syncTakeawayPath); !strings.Contains(got, "lv24-takeaways") {
		t.Fatalf("B does not route the takeaway to the driver: %q", got)
	}

	writeFile(t, repo.dir, syncTakeawayPath, encodeSyncTakeaway(t, changeA(syncBaseTakeaway())))
	if _, err := provider.Commit(ctx, "A: change the takeaway"); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Push(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, other.dir, syncTakeawayPath, encodeSyncTakeaway(t, changeB(syncBaseTakeaway())))
	other.run("add", "--all")
	other.run("commit", "--quiet", "-m", "B: change the takeaway")
	other.run("pull", "--quiet", "--rebase")
	return provider, repo, other, readFile(t, other.dir, syncTakeawayPath)
}

func reinforceWith(t *testing.T, session string, at time.Time) func(domain.Takeaway) domain.Takeaway {
	return func(takeaway domain.Takeaway) domain.Takeaway {
		out, counted, err := domain.ReinforceTakeaway(takeaway, session, nil, at)
		if err != nil || !counted {
			t.Fatalf("ReinforceTakeaway(%s): counted=%v err=%v", session, counted, err)
		}
		return out
	}
}

func moveTo(t *testing.T, status domain.TakeawayStatus, at time.Time) func(domain.Takeaway) domain.Takeaway {
	return func(takeaway domain.Takeaway) domain.Takeaway {
		out, err := domain.ApplyTakeawayTransition(takeaway, status, domain.TakeawayReviewerHuman, at)
		if err != nil {
			t.Fatalf("ApplyTakeawayTransition(%s): %v", status, err)
		}
		return out
	}
}

// Spec S2 §10.7: two clones reinforce the same takeaway with different
// sessions and sync; the merged file names both sessions, seen is the true
// count and nothing conflicts.
func TestTakeawayReinforcedOnTwoClonesMerges(t *testing.T) {
	// Arrange / Act
	provider, repo, other, merged := takeawayTwoClones(t,
		reinforceWith(t, "native-2", syncTakeawayTime.Add(time.Hour)),
		reinforceWith(t, "native-3", syncTakeawayTime.Add(2*time.Hour)))

	// Assert
	takeaway, err := takeawayfile.Decode([]byte(merged))
	if err != nil {
		t.Fatalf("merged file is not a takeaway: %v\n%s", err, merged)
	}
	if !reflect.DeepEqual(takeaway.ReinforcedBy, []string{"native-2", "native-3"}) || takeaway.Seen != 3 {
		t.Fatalf("reinforced_by = %v seen = %d, want both sessions and 3", takeaway.ReinforcedBy, takeaway.Seen)
	}
	if _, err := os.Stat(filepath.Join(other.dir, filepath.FromSlash(syncConflictDir))); !os.IsNotExist(err) {
		t.Fatalf("a conflict record was written: %v", err)
	}
	other.run("push", "--quiet", "origin", "main")
	result, err := provider.Pull(context.Background(), ports.SyncOptions{Autostash: true})
	if err != nil || len(result.Conflicts) != 0 {
		t.Fatalf("Pull after B published the merge = %+v, %v", result, err)
	}
	if got := readFile(t, repo.dir, syncTakeawayPath); got != merged {
		t.Fatalf("A holds a different file after the pull:\n%s\n----\n%s", got, merged)
	}
}

// Both clones change the status differently: the more restrictive status
// (rejected) is kept and a conflict record with both versions is committed by
// sync.
func TestTakeawayDivergingStatusOnTwoClonesRecordsConflict(t *testing.T) {
	// Arrange / Act
	_, _, other, merged := takeawayTwoClones(t,
		moveTo(t, domain.TakeawayAccepted, syncTakeawayTime.Add(time.Hour)),
		moveTo(t, domain.TakeawayRejected, syncTakeawayTime.Add(2*time.Hour)))

	// Assert
	takeaway, err := takeawayfile.Decode([]byte(merged))
	if err != nil || takeaway.Status != domain.TakeawayRejected {
		t.Fatalf("merged status = %s, %v; want the later rejected", takeaway.Status, err)
	}
	otherProvider := newTestProvider(t, other.dir)
	paths, changed, err := otherProvider.CommitConflictRecords(context.Background(), "brain sync: conflict records")
	if err != nil || !changed || len(paths) != 1 || !strings.HasPrefix(paths[0], syncConflictDir+"/") {
		t.Fatalf("conflict records = %v changed=%v err=%v", paths, changed, err)
	}
	record := readFile(t, other.dir, paths[0])
	for _, want := range []string{"takeaway status", "status: rejected", "status: accepted", syncTakeawayPath} {
		if !strings.Contains(record, want) {
			t.Fatalf("conflict record misses %q:\n%s", want, record)
		}
	}
}
