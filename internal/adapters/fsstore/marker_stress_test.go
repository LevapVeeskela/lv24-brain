package fsstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestMarkerFilesSurviveConcurrentFirstWriters starts many writers on a
// fresh directory at once, round after round: each sees the ignore file
// missing or being replaced and writes it while the others read it. On
// Windows a read that met another writer's rename failed with a sharing
// violation before the marker writes were serialised and the reads retried.
func TestMarkerFilesSurviveConcurrentFirstWriters(t *testing.T) {
	const rounds, writers = 40, 16
	markers := map[string]func(store *Store, dir string) error{
		"proposals": func(store *Store, _ string) error { return store.ensureProposalsIgnore() },
		"prompts":   func(_ *Store, dir string) error { return ensurePromptGitignore(dir) },
		"publish-policy": func(store *Store, _ string) error {
			return store.Items().SetPublishPolicy(context.Background(), "mail-1", domain.PublishLocalOnly)
		},
	}
	for name, ensure := range markers {
		t.Run(name, func(t *testing.T) {
			for round := 0; round < rounds; round++ {
				// Arrange: a fresh store, so every writer starts without the marker.
				store := newTestStore(t)
				dir := filepath.Join(store.root, "prompts-"+fmt.Sprint(round))
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				start := make(chan struct{})
				errs := make(chan error, writers)
				var wait sync.WaitGroup
				for range writers {
					wait.Add(1)
					go func() {
						defer wait.Done()
						<-start
						errs <- ensure(store, dir)
					}()
				}
				// Act
				close(start)
				wait.Wait()
				close(errs)
				// Assert
				for err := range errs {
					if err != nil {
						t.Fatalf("round %d: %v", round, err)
					}
				}
			}
		})
	}
}

// markerHelperRoot names the directory a helper process writes markers in;
// markerHelperRounds is how many fresh stores it walks through.
const (
	markerHelperRoot   = "BRAIN_FSSTORE_MARKER_HELPER_ROOT"
	markerHelperRounds = 30
	markerHelpers      = 12
	// markerHelperSlot is the time each round gets: every helper starts a
	// round at the same instant, so they meet on each fresh marker.
	markerHelperSlot = 60 * time.Millisecond
)

// TestMarkerHelperProcess is the child of
// TestMarkerFilesSurviveConcurrentProcesses, not a test of its own.
func TestMarkerHelperProcess(t *testing.T) {
	root := os.Getenv(markerHelperRoot)
	if root == "" {
		t.Skip("helper process only: run by TestMarkerFilesSurviveConcurrentProcesses")
	}
	// The parent's go file holds the start time; round r starts at
	// start + r slots in every helper.
	deadline := time.Now().Add(30 * time.Second)
	var start time.Time
	for {
		raw, err := os.ReadFile(filepath.Join(root, "go"))
		if nanos, parseErr := strconv.ParseInt(string(raw), 10, 64); err == nil && parseErr == nil {
			start = time.Unix(0, nanos)
			break
		} else if (err != nil && !errors.Is(err, fs.ErrNotExist) && !transientReadError(err)) || time.Now().After(deadline) {
			t.Fatalf("wait for the start: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	for round := range markerHelperRounds {
		time.Sleep(time.Until(start.Add(time.Duration(round) * markerHelperSlot)))
		store, err := New(filepath.Join(root, strconv.Itoa(round)))
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		// Each Put checks the marker again, so a busy process keeps reading
		// it while the others may still be replacing it.
		end := start.Add(time.Duration(round+1) * markerHelperSlot)
		for first := true; first || time.Now().Before(end); first = false {
			if err := store.ensureProposalsIgnore(); err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
	}
}

// TestMarkerFilesSurviveConcurrentProcesses runs the marker write from
// several processes at once (as the CLI, the MCP server and the daemon do),
// round after round on fresh stores. The in-process mutex does not cover
// them: a writer whose rename lost to another process's must still succeed
// when the marker it wanted is in place.
func TestMarkerFilesSurviveConcurrentProcesses(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns child processes")
	}
	// Arrange
	root := t.TempDir()
	cmds := make([]*exec.Cmd, markerHelpers)
	outputs := make([]*bytes.Buffer, markerHelpers)
	for i := range cmds {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMarkerHelperProcess$", "-test.count=1", "-test.timeout=2m")
		cmd.Env = append(os.Environ(), markerHelperRoot+"="+root)
		outputs[i] = &bytes.Buffer{}
		cmd.Stdout, cmd.Stderr = outputs[i], outputs[i]
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper: %v", err)
		}
		cmds[i] = cmd
	}
	// Act: start in a second, so every helper is waiting by then. The go
	// file appears complete through a rename.
	start := strconv.FormatInt(time.Now().Add(time.Second).UnixNano(), 10)
	if err := writeFileAtomic(filepath.Join(root, "go"), []byte(start)); err != nil {
		t.Fatal(err)
	}
	// Assert: every helper succeeded and every marker is right.
	failed := 0
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			failed++
			t.Errorf("helper %d: %v\n%s", i, err, outputs[i])
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d helpers failed", failed, markerHelpers)
	}
	for round := range markerHelperRounds {
		raw, err := os.ReadFile(filepath.Join(root, strconv.Itoa(round), proposalsDir, proposalIgnoreFile))
		if err != nil || !proposalsIgnoreCoversAll(raw) {
			t.Fatalf("round %d marker = %q, %v", round, raw, err)
		}
	}
}
