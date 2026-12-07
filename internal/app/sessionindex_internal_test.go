package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var sessionIndexClock = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

const sessionIndexMachine = "01jdxk2m3n4p5q6r7s8t9v0w1x"

type sessionIndexFixture struct {
	app   *App
	store *fsstore.Store
}

func newSessionIndexFixture(t *testing.T, index ports.Index) *sessionIndexFixture {
	t.Helper()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutProject(context.Background(), domain.Project{ID: "demo", Name: "Demo",
		Kind: domain.ProjectKindOther, CreatedAt: sessionIndexClock.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if index == nil {
		opened, err := sqliteindex.Open(filepath.Join(dataDir, "index", "brain.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = opened.Close() })
		index = opened
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	return &sessionIndexFixture{
		app: New(cfg, Dependencies{Store: store, Index: index, Sessions: store,
			Now: func() time.Time { return sessionIndexClock }}),
		store: store,
	}
}

func demoSession(nativeID string) domain.Session {
	return domain.Session{
		ProjectID: "demo", Harness: "claude", NativeID: nativeID, Machine: "demo-host",
		MachineID: sessionIndexMachine, StartedAt: sessionIndexClock, Capture: domain.CaptureMetadata,
		Summary: "kiwi rollout summary",
	}
}

func (f *sessionIndexFixture) search(t *testing.T, kinds ...string) []ports.Hit {
	t.Helper()
	hits, err := f.app.SearchWith(context.Background(), SearchOptions{Text: "kiwi", ProjectID: "demo", Limit: 10, Kinds: kinds})
	if err != nil {
		t.Fatalf("SearchWith: %v", err)
	}
	return hits
}

func sessionHitIDs(hits []ports.Hit) []string {
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		if hit.Kind == ports.RecordSession {
			ids = append(ids, hit.ID)
		}
	}
	return ids
}

func TestSessionWriteIsIndexedForAnExplicitKindOnly(t *testing.T) {
	// Arrange
	f := newSessionIndexFixture(t, nil)
	sessions, err := f.app.sessionStore()
	if err != nil {
		t.Fatal(err)
	}

	// Act
	stored, created, err := sessions.CreateSession(context.Background(), demoSession("native-1"))
	if err != nil || !created {
		t.Fatalf("CreateSession = %v, created %v", err, created)
	}
	closed, err := sessions.MutateSession(context.Background(), "demo", stored.ID, stored.UpdatedAt, func(s *domain.Session) error {
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, sessionIndexClock.Add(time.Hour), domain.SessionEndExit
		return nil
	})
	if err != nil {
		t.Fatalf("MutateSession: %v", err)
	}

	// Assert
	if ids := sessionHitIDs(f.search(t)); len(ids) != 0 {
		t.Fatalf("default search returned sessions %v", ids)
	}
	hits := f.search(t, ports.RecordSession)
	if len(hits) != 1 || hits[0].ID != closed.ID || hits[0].Status != string(domain.SessionClosed) {
		t.Fatalf("kind session search = %+v, want the closed session", hits)
	}
	if !strings.HasPrefix(hits[0].Title, "claude 2026-12-06T09:00:00Z") {
		t.Fatalf("title = %q, want harness and start time", hits[0].Title)
	}
}

func TestReindexAndRepairPickUpSessions(t *testing.T) {
	// Arrange: a session written behind the index, as a git pull does.
	f := newSessionIndexFixture(t, nil)
	ctx := context.Background()
	stored, _, err := f.store.CreateSession(ctx, demoSession("native-pulled"))
	if err != nil {
		t.Fatal(err)
	}
	if ids := sessionHitIDs(f.search(t, ports.RecordSession)); len(ids) != 0 {
		t.Fatalf("unindexed session already searchable: %v", ids)
	}

	// Act: the search-time repair runs on the dirty marker.
	f.app.markIndexDirty()
	repaired := sessionHitIDs(f.search(t, ports.RecordSession))
	result, err := f.app.Reindex(ctx, IndexOptions{})

	// Assert
	if len(repaired) != 1 || repaired[0] != stored.ID {
		t.Fatalf("after repair = %v, want %s", repaired, stored.ID)
	}
	if f.app.indexDirty() {
		t.Fatal("repair left the dirty marker")
	}
	if err != nil || result.Sessions != 1 {
		t.Fatalf("Reindex = %+v, %v; want one session", result, err)
	}
	if result.Written != 0 {
		t.Fatalf("Reindex rewrote %d unchanged documents, want 0", result.Written)
	}
}

// failingIndex refuses every write, as a locked or corrupt index does.
type failingIndex struct{}

func (failingIndex) Upsert(context.Context, ports.Document) error {
	return errors.New("index unavailable")
}
func (failingIndex) Delete(context.Context, string) error { return nil }
func (failingIndex) Search(context.Context, ports.Query) ([]ports.Hit, error) {
	return []ports.Hit{}, nil
}

func TestFailedSessionUpsertMarksTheIndexDirty(t *testing.T) {
	// Arrange
	f := newSessionIndexFixture(t, failingIndex{})
	sessions, err := f.app.sessionStore()
	if err != nil {
		t.Fatal(err)
	}

	// Act
	stored, created, err := sessions.CreateSession(context.Background(), demoSession("native-1"))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "written but the search index update failed") {
		t.Fatalf("CreateSession error = %v, want written-but-not-indexed", err)
	}
	if !created || stored.ID == "" {
		t.Fatalf("CreateSession = %+v, created %v; the write must still be reported", stored, created)
	}
	if _, statErr := os.Stat(filepath.Join(f.store.Root(), "projects", "demo", "sessions", stored.ID+".md")); statErr != nil {
		t.Fatalf("session file: %v", statErr)
	}
	if !f.app.indexDirty() {
		t.Fatal("a failed upsert did not mark the index dirty")
	}
}

func TestSessionStoreIsUnsupportedWithoutOne(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	a := New(cfg, Dependencies{})
	if _, err := a.sessionStore(); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("sessionStore in server mode = %v, want ErrUnsupported", err)
	}
	if count, err := a.indexSessions(context.Background(), func(ports.Document) error { return nil }); count != 0 || err != nil {
		t.Fatalf("indexSessions without a store = %d, %v", count, err)
	}
}
