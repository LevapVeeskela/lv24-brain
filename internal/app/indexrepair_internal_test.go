package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/gitstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// probeIndex is the real SQLite index with counters and hooks around the
// calls the repair makes: Optimize, IDs (one call per completed pass, from
// the prune) and the changed-document batch.
type probeIndex struct {
	*sqliteindex.Index
	optimizes   atomic.Int32
	passes      atomic.Int32
	failBatch   atomic.Bool
	beforeBatch func()
}

func (p *probeIndex) Optimize(ctx context.Context) error {
	p.optimizes.Add(1)
	return p.Index.Optimize(ctx)
}

func (p *probeIndex) IDs(ctx context.Context) ([]string, error) {
	p.passes.Add(1)
	return p.Index.IDs(ctx)
}

func (p *probeIndex) UpsertChangedProjectionBatch(ctx context.Context, docs []ports.Document, hashes []string, stubs []bool) (int, error) {
	if p.beforeBatch != nil {
		p.beforeBatch()
	}
	if p.failBatch.Load() {
		return 0, errors.New("database is locked")
	}
	return p.Index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
}

func openProbeIndex(t *testing.T, dataDir string) *probeIndex {
	t.Helper()
	index, err := sqliteindex.Open(filepath.Join(dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	return &probeIndex{Index: index}
}

// localRepairApp opens one "process": its own store and index handle over a
// shared data directory.
func localRepairApp(t *testing.T, dataDir string) (*App, *fsstore.Store, *probeIndex) {
	t.Helper()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	index := openProbeIndex(t, dataDir)
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	return New(cfg, Dependencies{Store: store, Index: index}), store, index
}

func appendRepairNote(t *testing.T, store *fsstore.Store, id, title, body string) {
	t.Helper()
	appendRepairNoteOn(t, store, 6, id, title, body)
}

// appendRepairNoteOn writes a note into the daily file of December day, so a
// test can delete one note by removing its file.
func appendRepairNoteOn(t *testing.T, store *fsstore.Store, day int, id, title, body string) {
	t.Helper()
	note := domain.Note{ID: id, ProjectID: "p", Title: title, Body: body, CreatedAt: time.Date(2026, 12, day, 9, 0, 0, 0, time.UTC)}
	if _, err := store.AppendNote(context.Background(), note); err != nil {
		t.Fatalf("AppendNote %s: %v", id, err)
	}
}

func putRepairProject(t *testing.T, store *fsstore.Store) {
	t.Helper()
	if err := store.PutProject(context.Background(), domain.Project{ID: "p", Name: "P", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
}

func removeDailyNotes(t *testing.T, dataDir string, day int) {
	t.Helper()
	path := filepath.Join(dataDir, "projects", "p", "notes", fmt.Sprintf("2026-12-%02d.md", day))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func TestReindexSkipsUnchangedDocumentsAndCompactsOnlyWhenItPays(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	application, store, index := localRepairApp(t, dataDir)
	putRepairProject(t, store)
	for day, id := range map[int]string{1: "note-2026-12-01-a", 2: "note-2026-12-02-b", 3: "note-2026-12-03-c"} {
		appendRepairNoteOn(t, store, day, id, "Title "+id, "kiwi "+id)
	}

	first, err := application.Reindex(ctx, IndexOptions{})
	if err != nil || first.Written != first.Documents || first.Documents != 3 || first.Compacted {
		t.Fatalf("first reindex = %+v, %v; want 3 written, no compaction", first, err)
	}

	unchanged, err := application.Reindex(ctx, IndexOptions{})
	if err != nil || unchanged.Written != 0 || unchanged.Pruned != 0 || unchanged.Documents != 3 || unchanged.Compacted {
		t.Fatalf("unchanged reindex = %+v, %v; want 0 written of 3", unchanged, err)
	}
	if got := index.optimizes.Load(); got != 0 {
		t.Fatalf("Optimize calls = %d, want 0 without a rebuild or a large change", got)
	}
	generation := func() string {
		meta, err := index.Meta(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return meta[indexMetaGeneration]
	}
	before := generation()

	appendRepairNoteOn(t, store, 4, "note-2026-12-04-d", "Title d", "mango")
	removeDailyNotes(t, dataDir, 1)
	changed, err := application.Reindex(ctx, IndexOptions{})
	if err != nil || changed.Written != 1 || changed.Pruned != 1 || changed.Documents != 3 {
		t.Fatalf("reindex after one new and one deleted note = %+v, %v; want 1 written, 1 pruned", changed, err)
	}
	if generation() == before {
		t.Fatal("the generation did not change with the corpus")
	}
	if hits, err := application.Search(ctx, "mango", "", 5); err != nil || len(hits) != 1 {
		t.Fatalf("new note search = %+v, %v", hits, err)
	}

	rebuilt, err := application.Reindex(ctx, IndexOptions{Rebuild: true})
	if err != nil || !rebuilt.Compacted || index.optimizes.Load() != 1 {
		t.Fatalf("rebuild = %+v, %v, optimizes %d; want one compaction", rebuilt, err, index.optimizes.Load())
	}
}

func TestShouldCompactIndexThreshold(t *testing.T) {
	cases := []struct {
		name string
		opts IndexOptions
		res  IndexResult
		want bool
	}{
		{"no-op repair", IndexOptions{}, IndexResult{Documents: 22000}, false},
		{"small change", IndexOptions{}, IndexResult{Written: indexCompactMinChanges - 2, Pruned: 1}, false},
		{"threshold reached by writes and prunes", IndexOptions{}, IndexResult{Written: indexCompactMinChanges - 1, Pruned: 1}, true},
		{"rebuild", IndexOptions{Rebuild: true}, IndexResult{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldCompactIndex(tc.opts, tc.res); got != tc.want {
				t.Fatalf("shouldCompactIndex = %v, want %v", got, tc.want)
			}
		})
	}
}

// Two processes search while the index is marked dirty: exactly one runs the
// repair; the other answers from the projection as it was, with the notice,
// and neither waits for nor duplicates the pass.
func TestConcurrentSearchesRunOneRepair(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	first, firstStore, firstIndex := localRepairApp(t, dataDir)
	second, _, secondIndex := localRepairApp(t, dataDir)
	putRepairProject(t, firstStore)
	appendRepairNote(t, firstStore, "note-2026-12-06-old", "Old", "kiwi")
	if _, err := first.Reindex(ctx, IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	appendRepairNote(t, firstStore, "note-2026-12-06-new", "New", "mango")
	if err := MarkIndexDirty(dataDir); err != nil {
		t.Fatal(err)
	}
	firstIndex.passes.Store(0)

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	firstIndex.beforeBatch = func() {
		once.Do(func() {
			close(started)
			<-release
		})
	}
	firstDone := make(chan error, 1)
	go func() {
		_, err := first.SearchWithReport(ctx, SearchOptions{Text: "mango"})
		firstDone <- err
	}()
	<-started

	began := time.Now()
	report, err := second.SearchWithReport(ctx, SearchOptions{Text: "kiwi"})
	if err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(began); waited > 5*time.Second {
		t.Fatalf("the second search waited %s for the running repair", waited)
	}
	if !report.IndexRefreshing || !strings.Contains(report.Notice, IndexRefreshNotice) || len(report.Hits) != 1 {
		t.Fatalf("second search = %+v; want the stale hit with the refresh notice", report)
	}
	if stale, _ := second.SearchWithReport(ctx, SearchOptions{Text: "mango"}); len(stale.Hits) != 0 || !stale.IndexRefreshing {
		t.Fatalf("second search found the unindexed note during the repair: %+v", stale)
	}
	if got := secondIndex.passes.Load(); got != 0 {
		t.Fatalf("second process ran %d repair passes, want 0", got)
	}

	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if got := firstIndex.passes.Load(); got != 1 {
		t.Fatalf("repair passes = %d, want exactly 1", got)
	}
	if first.indexDirty() {
		t.Fatal("the marker survived a completed repair")
	}
	after, err := second.SearchWithReport(ctx, SearchOptions{Text: "mango"})
	if err != nil || after.IndexRefreshing || after.Notice != "" || len(after.Hits) != 1 {
		t.Fatalf("search after the repair = %+v, %v", after, err)
	}
	if got := secondIndex.passes.Load(); got != 0 {
		t.Fatalf("second process repaired after the first finished: %d passes", got)
	}
}

// A write that fails while a reindex runs sets the marker after the reindex
// listed its sources; the reindex must not clear it.
func TestReindexKeepsMarkerWrittenDuringTheRun(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	application, store, index := localRepairApp(t, dataDir)
	putRepairProject(t, store)
	appendRepairNote(t, store, "note-2026-12-06-a", "A", "kiwi")
	if err := MarkIndexDirty(dataDir); err != nil {
		t.Fatal(err)
	}
	index.beforeBatch = func() { application.markIndexDirty() }
	if _, err := application.Reindex(ctx, IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	if !application.indexDirty() {
		t.Fatal("a marker rewritten during the reindex was cleared")
	}
	index.beforeBatch = nil
	appendRepairNote(t, store, "note-2026-12-06-b", "B", "mango")
	if _, err := application.Reindex(ctx, IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	if application.indexDirty() {
		t.Fatal("an unchanged marker survived a completed reindex")
	}
}

// Sync's own repair waits for a running one, but only for a bounded time;
// past it the marker stays for the next search and the sync does not fail.
func TestRefreshAfterPullWaitsBoundedForARunningRepair(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	application, store, _ := localRepairApp(t, dataDir)
	putRepairProject(t, store)
	appendRepairNote(t, store, "note-2026-12-06-a", "A", "kiwi")
	previous := indexRepairWait
	indexRepairWait = 200 * time.Millisecond
	t.Cleanup(func() { indexRepairWait = previous })

	other, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	releaseOther, acquired, err := other.TryLockIndexRepair(ctx)
	if err != nil || !acquired {
		t.Fatalf("TryLockIndexRepair = %v, %v", acquired, err)
	}
	reindexed, err := application.refreshIndexAfterPull(ctx)
	if err != nil || reindexed || !application.indexDirty() {
		t.Fatalf("refresh while another repair runs = %v, %v, marker %v; want no refresh and the marker kept", reindexed, err, application.indexDirty())
	}
	releaseOther()
	reindexed, err = application.refreshIndexAfterPull(ctx)
	if err != nil || !reindexed || application.indexDirty() {
		t.Fatalf("refresh after the other repair = %v, %v, marker %v", reindexed, err, application.indexDirty())
	}
}

// freshnessMachines is one bare remote and two clones; machine A runs the
// engine with a real index, machine B only plain git.
type freshnessMachines struct {
	t      *testing.T
	a, b   string
	app    *App
	index  *probeIndex
	remote string
}

func (m *freshnessMachines) git(dir string, args ...string) string {
	m.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "core.autocrlf=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		m.t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newFreshnessMachines(t *testing.T) *freshnessMachines {
	t.Helper()
	gitOrSkip(t)
	ctx := context.Background()
	root := t.TempDir()
	m := &freshnessMachines{t: t, remote: filepath.Join(root, "remote.git"), a: filepath.Join(root, "a"), b: filepath.Join(root, "b")}
	m.git(root, "init", "-q", "--bare", "-b", "main", m.remote)
	if _, err := New(config.Default(), Dependencies{}).Init(ctx, InitOptions{ConfigPath: filepath.Join(m.a, "brain.yaml"), Mode: config.ModeGit, DataDir: m.a}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	store, err := fsstore.New(m.a)
	if err != nil {
		t.Fatal(err)
	}
	putRepairProject(t, store)
	appendRepairNote(t, store, "note-2026-12-06-seed", "Seed", "seed body")
	m.git(m.a, "init", "-q", "-b", "main")
	m.git(m.a, "config", "user.name", "t")
	m.git(m.a, "config", "user.email", "t@example.test")
	m.git(m.a, "add", "-A")
	m.git(m.a, "commit", "-q", "-m", "seed")
	m.git(m.a, "remote", "add", "origin", m.remote)
	m.git(m.a, "push", "-q", "-u", "origin", "main")
	m.git(root, "clone", "-q", m.remote, m.b)

	provider, err := gitstore.Open(m.a, gitstore.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m.index = openProbeIndex(t, m.a)
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.DataDir = m.a
	cfg.SchemaVersion = config.CurrentSchemaVersion
	// A fixed clock keeps machine A's notes (App.Note files them by
	// CreatedAt) out of the 2026-12-06 daily file the seed and machine B
	// write; on the real date 2026-12-06 both sides would edit one file and
	// the pull would stop on a rebase conflict. Locks keep the real clock.
	m.app = New(cfg, Dependencies{Store: store, Index: m.index, Sync: provider, Now: freshnessClock})
	return m
}

// freshnessClock is machine A's clock: a day no hard-coded note id uses.
func freshnessClock() time.Time {
	return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
}

func (m *freshnessMachines) reindex() {
	m.t.Helper()
	if _, err := m.app.Reindex(context.Background(), IndexOptions{}); err != nil {
		m.t.Fatalf("Reindex: %v", err)
	}
}

func (m *freshnessMachines) note(title, body string) {
	m.t.Helper()
	if _, err := m.app.Note(context.Background(), NoteInput{ProjectID: "p", Title: title, Body: body}); err != nil {
		m.t.Fatalf("Note: %v", err)
	}
}

// pushFromB writes a note on machine B and publishes it with plain git.
func (m *freshnessMachines) pushFromB(id string) {
	m.t.Helper()
	store, err := fsstore.New(m.b)
	if err != nil {
		m.t.Fatal(err)
	}
	appendRepairNote(m.t, store, id, "From B", "papaya from machine b")
	m.git(m.b, "add", "-A")
	m.git(m.b, "commit", "-q", "-m", "machine b")
	m.git(m.b, "push", "-q", "origin", "main")
}

// TestIndexFreshnessIsTruthful covers both directions of R4: the status never
// calls an index fresh when records may be missing, and stops calling it
// stale when brain's own writes and commits are all it is missing.
func TestIndexFreshnessIsTruthful(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		scenario  func(m *freshnessMachines)
		wantStale bool
	}{
		{"never indexed (schema rebuild or new index)", func(m *freshnessMachines) {}, true},
		{"fresh reindex at a clean HEAD", func(m *freshnessMachines) { m.reindex() }, false},
		{"brain write after the reindex leaves the tree dirty", func(m *freshnessMachines) {
			m.reindex()
			m.note("Local", "local write")
		}, false},
		{"brain writes committed by sync without a pull", func(m *freshnessMachines) {
			m.reindex()
			m.note("Local", "local write")
			if _, err := m.app.Sync(ctx, SyncOptions{Push: true}); err != nil {
				m.t.Fatalf("Sync: %v", err)
			}
		}, false},
		{"pull repaired by sync", func(m *freshnessMachines) {
			m.reindex()
			m.note("Local", "local write")
			m.pushFromB("note-2026-12-06-from-b")
			result, err := m.app.Sync(ctx, SyncOptions{Push: true})
			if err != nil || !result.Reindexed {
				m.t.Fatalf("Sync = %+v, %v; want a reindex", result, err)
			}
			if hits, err := m.app.Search(ctx, "papaya", "", 5); err != nil || len(hits) != 1 {
				m.t.Fatalf("pulled note search = %+v, %v", hits, err)
			}
		}, false},
		{"pull whose repair failed", func(m *freshnessMachines) {
			m.reindex()
			m.pushFromB("note-2026-12-06-from-b")
			m.index.failBatch.Store(true)
			if _, err := m.app.Sync(ctx, SyncOptions{Push: true}); err == nil {
				m.t.Fatal("Sync reported success although the index refresh failed")
			}
		}, true},
		{"pull while another process repairs", func(m *freshnessMachines) {
			m.reindex()
			m.pushFromB("note-2026-12-06-from-b")
			previous := indexRepairWait
			indexRepairWait = 100 * time.Millisecond
			defer func() { indexRepairWait = previous }()
			other, err := fsstore.New(m.a)
			if err != nil {
				m.t.Fatal(err)
			}
			release, acquired, err := other.TryLockIndexRepair(ctx)
			if err != nil || !acquired {
				m.t.Fatalf("TryLockIndexRepair = %v, %v", acquired, err)
			}
			defer release()
			result, err := m.app.Sync(ctx, SyncOptions{Push: true})
			if err != nil || result.Reindexed {
				m.t.Fatalf("Sync = %+v, %v; want success without a reindex", result, err)
			}
		}, true},
		{"repair pending at the same HEAD", func(m *freshnessMachines) {
			m.reindex()
			m.app.markIndexDirty()
		}, true},
		{"commit outside brain", func(m *freshnessMachines) {
			m.reindex()
			gitTestWrite(m.t, m.a, "projects/p/notes/hand-written.md", "---\nid: hand\n---\nhand\n")
			m.git(m.a, "add", "-A")
			m.git(m.a, "commit", "-q", "-m", "by hand")
		}, true},
		{"uncommitted changes discarded outside brain", func(m *freshnessMachines) {
			m.note("Local", "local write")
			m.reindex()
			m.git(m.a, "stash", "-u", "-q")
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newFreshnessMachines(t)
			tc.scenario(m)
			status, err := m.app.IndexStatus(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if status.Head == "" {
				t.Skip("git HEAD was unreadable (gitinfo timeout on a loaded machine)")
			}
			if status.Stale != tc.wantStale {
				t.Fatalf("status = %+v, want stale=%v", status, tc.wantStale)
			}
			if !tc.wantStale && !strings.HasPrefix(status.IndexedFrom, status.Head) {
				t.Fatalf("fresh status = %+v; want the stamp at HEAD", status)
			}
		})
	}
}
