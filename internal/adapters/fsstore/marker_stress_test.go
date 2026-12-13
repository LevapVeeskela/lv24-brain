package fsstore

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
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
