package gitstore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TestSessionsOfTwoMachinesMergeWithoutConflict is S1 acceptance item 4: two
// machines with the same native session id write two different files, and a
// sync of the diverged clones merges them without a conflict.
func TestSessionsOfTwoMachinesMergeWithoutConflict(t *testing.T) {
	// Arrange: both clones know project demo before they diverge.
	provider, repo, other := setup(t)
	ctx := context.Background()
	storeA := openSessionTestStore(t, repo.dir)
	if err := storeA.PutProject(ctx, domain.Project{ID: "demo", Name: "Demo", Kind: domain.ProjectKindOther,
		CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Commit(ctx, "brain: project"); err != nil {
		t.Fatalf("commit project: %v", err)
	}
	if _, err := provider.Push(ctx); err != nil {
		t.Fatalf("push project: %v", err)
	}
	other.run("pull", "--quiet")
	storeB := openSessionTestStore(t, other.dir)
	started := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	session := func(machineID string) domain.Session {
		return domain.Session{ProjectID: "demo", Harness: "claude", NativeID: "same-native", Machine: "demo-host",
			MachineID: machineID, StartedAt: started, Capture: domain.CaptureMetadata}
	}

	// Act: each machine records its session; the other machine pushes first.
	a, _, errA := storeA.CreateSession(ctx, session("01jdxk2m3n4p5q6r7s8t9v0w1x"))
	b, _, errB := storeB.CreateSession(ctx, session("01jdxk2m3n4p5q6r7s8t9v0w1y"))
	if errA != nil || errB != nil {
		t.Fatalf("CreateSession: %v, %v", errA, errB)
	}
	other.run("add", "--all")
	other.run("commit", "--quiet", "-m", "brain: session b")
	other.run("push", "--quiet")
	if _, err := provider.Commit(ctx, "brain: session a"); err != nil {
		t.Fatalf("commit session a: %v", err)
	}
	result, err := provider.Pull(ctx, ports.SyncOptions{})

	// Assert
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if _, err := provider.Push(ctx); err != nil {
		t.Fatalf("push: %v", err)
	}
	if len(result.Conflicts) != 0 {
		t.Fatalf("conflicts = %v, want none", result.Conflicts)
	}
	sessions, problems, err := storeA.ListSessions(ctx, ports.SessionFilter{ProjectID: "demo"})
	if err != nil || len(problems) != 0 {
		t.Fatalf("ListSessions = %v, problems %v", err, problems)
	}
	if len(sessions) != 2 || a.ID == b.ID {
		t.Fatalf("sessions after sync = %d (%s, %s), want two distinct files", len(sessions), a.ID, b.ID)
	}
	for _, id := range []string{a.ID, b.ID} {
		readFile(t, repo.dir, filepath.ToSlash(filepath.Join("projects", "demo", "sessions", id+".md")))
	}
}

func openSessionTestStore(t *testing.T, dir string) *fsstore.Store {
	t.Helper()
	store, err := fsstore.New(dir)
	if err != nil {
		t.Fatalf("fsstore.New: %v", err)
	}
	return store
}
