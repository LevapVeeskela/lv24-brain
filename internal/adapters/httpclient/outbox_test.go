package httpclient

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var testCollections = map[ports.OutboxKind]string{
	ports.OutboxHandoff: "handoffs", ports.OutboxDecision: "decisions", ports.OutboxNote: "notes",
	ports.OutboxAttempt: "attempts", ports.OutboxEvents: "events",
}

func testEntry(kind ports.OutboxKind, key string) ports.OutboxEntry {
	return ports.OutboxEntry{
		Server: "sha256:test", Method: "POST", Path: "/v1/projects/p/" + testCollections[kind],
		Body: []byte(`{"summary":"s"}`), IdempotencyKey: key, Kind: kind,
	}
}

// plant writes an entry file directly, bypassing Enqueue's allow-list: for
// the reserved events kind, which has no route yet, and for tampered files.
func plant(t *testing.T, outbox *FileOutbox, entry ports.OutboxEntry) ports.OutboxEntry {
	t.Helper()
	entry.CreatedAt = outbox.nextStamp()
	id, err := domain.NewULID(entry.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	entry.ID = id
	raw, err := json.Marshal(toOutboxFile(entry))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outbox.Dir(), outboxDirMode); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(outbox.Dir(), entry.ID+".json", raw); err != nil {
		t.Fatal(err)
	}
	return entry
}

func listIDs(t *testing.T, outbox *FileOutbox) []string {
	t.Helper()
	entries, problems, err := outbox.List()
	if err != nil || len(problems) != 0 {
		t.Fatalf("List = %v, problems %v", err, problems)
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.IdempotencyKey)
	}
	return ids
}

func TestFileOutboxKeepsCreationOrder(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	for _, key := range []string{"k1", "k2", "k3", "k4"} {
		if dropped, err := outbox.Enqueue(testEntry(ports.OutboxHandoff, key)); err != nil || dropped != 0 {
			t.Fatalf("Enqueue(%s) = %d, %v", key, dropped, err)
		}
	}
	if got := strings.Join(listIDs(t, outbox), ","); got != "k1,k2,k3,k4" {
		t.Fatalf("order = %s", got)
	}
	entries, _, _ := outbox.List()
	for i, entry := range entries {
		if !domain.IsULID(entry.ID) || (i > 0 && entry.ID <= entries[i-1].ID) {
			t.Fatalf("ids are not increasing ULIDs: %v", entries)
		}
	}
}

func TestFileOutboxEntryFileContent(t *testing.T) {
	dir := t.TempDir()
	outbox := NewFileOutbox(dir)
	if _, err := outbox.Enqueue(testEntry(ports.OutboxDecision, "key-1")); err != nil {
		t.Fatal(err)
	}
	entries, _, _ := outbox.List()
	raw, err := os.ReadFile(filepath.Join(dir, OutboxDirName, entries[0].ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"version", "id", "created_at", "server", "method", "path", "body", "idempotency_key", "kind", "attempts"} {
		if _, ok := file[field]; !ok {
			t.Errorf("entry file lacks %q: %s", field, raw)
		}
	}
	if strings.Contains(strings.ToLower(string(raw)), "bearer") || strings.Contains(string(raw), "authorization") {
		t.Fatalf("entry file carries a credential header: %s", raw)
	}
	if runtime.GOOS != "windows" {
		info, _ := os.Stat(filepath.Join(dir, OutboxDirName, entries[0].ID+".json"))
		dirInfo, _ := os.Stat(filepath.Join(dir, OutboxDirName))
		if info.Mode().Perm() != 0o600 || dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("modes = %v / %v, want 0600 / 0700", info.Mode().Perm(), dirInfo.Mode().Perm())
		}
	}
}

func TestFileOutboxRefusesInvalidEntries(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	for name, mutate := range map[string]func(*ports.OutboxEntry){
		"no server":   func(e *ports.OutboxEntry) { e.Server = "" },
		"get":         func(e *ports.OutboxEntry) { e.Method = "GET" },
		"absolute":    func(e *ports.OutboxEntry) { e.Path = "https://elsewhere.test/v1/x" },
		"bad key":     func(e *ports.OutboxEntry) { e.IdempotencyKey = "a b" },
		"bad kind":    func(e *ports.OutboxEntry) { e.Kind = "tool" },
		"not json":    func(e *ports.OutboxEntry) { e.Body = []byte("{") },
		"empty body":  func(e *ports.OutboxEntry) { e.Body = nil },
		"query":       func(e *ports.OutboxEntry) { e.Path = "/v1/projects/p/notes?token=1" },
		"put":         func(e *ports.OutboxEntry) { e.Method = "PUT" },
		"wrong kind":  func(e *ports.OutboxEntry) { e.Kind = ports.OutboxHandoff },
		"events":      func(e *ports.OutboxEntry) { e.Kind = ports.OutboxEvents },
		"dot dot":     func(e *ports.OutboxEntry) { e.Path = "/v1/projects/../notes" },
		"encoded":     func(e *ports.OutboxEntry) { e.Path = "/v1/projects/a%2Fb/notes" },
		"other route": func(e *ports.OutboxEntry) { e.Path = "/v1/users" },
		"neg attempt": func(e *ports.OutboxEntry) { e.Attempts = -1 },
	} {
		entry := testEntry(ports.OutboxNote, "k")
		mutate(&entry)
		if _, err := outbox.Enqueue(entry); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: Enqueue = %v, want validation error", name, err)
		}
	}
}

func TestFileOutboxDropsEventsFirstThenOldest(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	outbox.maxEntries = 4
	for _, item := range []struct {
		kind ports.OutboxKind
		key  string
	}{{ports.OutboxHandoff, "h1"}, {ports.OutboxEvents, "e1"}, {ports.OutboxDecision, "d1"}, {ports.OutboxEvents, "e2"}} {
		if item.kind == ports.OutboxEvents {
			plant(t, outbox, testEntry(item.kind, item.key))
			continue
		}
		if _, err := outbox.Enqueue(testEntry(item.kind, item.key)); err != nil {
			t.Fatal(err)
		}
	}
	// Full: the oldest events entry goes first.
	if dropped, err := outbox.Enqueue(testEntry(ports.OutboxHandoff, "h2")); err != nil || dropped != 1 {
		t.Fatalf("Enqueue h2 = %d, %v", dropped, err)
	}
	if got := strings.Join(listIDs(t, outbox), ","); got != "h1,d1,e2,h2" {
		t.Fatalf("after h2 = %s", got)
	}
	if dropped, _ := outbox.Enqueue(testEntry(ports.OutboxHandoff, "h3")); dropped != 1 {
		t.Fatalf("dropped = %d", dropped)
	}
	if got := strings.Join(listIDs(t, outbox), ","); got != "h1,d1,h2,h3" {
		t.Fatalf("after h3 = %s", got)
	}
	// No events left: the oldest entry of any kind goes.
	if dropped, _ := outbox.Enqueue(testEntry(ports.OutboxHandoff, "h4")); dropped != 1 {
		t.Fatalf("dropped = %d", dropped)
	}
	if got := strings.Join(listIDs(t, outbox), ","); got != "d1,h2,h3,h4" {
		t.Fatalf("after h4 = %s", got)
	}
}

func TestFileOutboxByteLimit(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	big := testEntry(ports.OutboxNote, "big")
	big.Body = []byte(`{"body":"` + strings.Repeat("x", 600) + `"}`)
	outbox.maxBytes = 2000
	for _, key := range []string{"a", "b", "c"} {
		entry := big
		entry.IdempotencyKey = key
		if _, err := outbox.Enqueue(entry); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(listIDs(t, outbox), ","); got != "b,c" {
		t.Fatalf("byte limit kept %s", got)
	}
	huge := big
	huge.Body = []byte(`{"body":"` + strings.Repeat("x", 3000) + `"}`)
	if _, err := outbox.Enqueue(huge); err == nil {
		t.Fatal("an entry larger than the whole queue must be refused")
	}
}

func TestFileOutboxDefaultLimits(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	if outbox.maxEntries != 500 || outbox.maxBytes != 20<<20 || outbox.maxRejected != 50 {
		t.Fatalf("limits = %d entries, %d bytes, %d rejected", outbox.maxEntries, outbox.maxBytes, outbox.maxRejected)
	}
}

func TestFileOutboxReportsCorruptFiles(t *testing.T) {
	dir := t.TempDir()
	outbox := NewFileOutbox(dir)
	if _, err := outbox.Enqueue(testEntry(ports.OutboxHandoff, "good")); err != nil {
		t.Fatal(err)
	}
	queue := filepath.Join(dir, OutboxDirName)
	_ = os.WriteFile(filepath.Join(queue, "01aaaaaaaaaaaaaaaaaaaaaaaa.json"), []byte("{not json"), 0o600)
	_ = os.WriteFile(filepath.Join(queue, "notanid.json"), []byte(`{"version":1}`), 0o600)
	entries, problems, err := outbox.List()
	if err != nil || len(entries) != 1 || len(problems) != 2 {
		t.Fatalf("List = %d entries, %v problems, %v", len(entries), problems, err)
	}
}

func TestFileOutboxRejectMovesAndCaps(t *testing.T) {
	dir := t.TempDir()
	outbox := NewFileOutbox(dir)
	outbox.maxRejected = 2
	var removed int
	for _, key := range []string{"r1", "r2", "r3"} {
		if _, err := outbox.Enqueue(testEntry(ports.OutboxDecision, key)); err != nil {
			t.Fatal(err)
		}
		entries, _, _ := outbox.List()
		n, err := outbox.Reject(entries[0])
		if err != nil {
			t.Fatal(err)
		}
		removed += n
	}
	if len(listIDs(t, outbox)) != 0 {
		t.Fatal("rejected entries stay in the queue")
	}
	rejected, _ := filepath.Glob(filepath.Join(dir, OutboxDirName, "rejected", "*.json"))
	if len(rejected) != 2 || removed != 1 {
		t.Fatalf("rejected = %v, removed %d", rejected, removed)
	}
}

func TestFileOutboxUpdateDoesNotResurrect(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	if _, err := outbox.Enqueue(testEntry(ports.OutboxHandoff, "k")); err != nil {
		t.Fatal(err)
	}
	entries, _, _ := outbox.List()
	entry := entries[0]
	entry.Attempts, entry.LastError = 3, "unreachable"
	if err := outbox.Update(entry); err != nil {
		t.Fatal(err)
	}
	entries, _, _ = outbox.List()
	if entries[0].Attempts != 3 || entries[0].LastError != "unreachable" {
		t.Fatalf("updated = %+v", entries[0])
	}
	if err := outbox.Remove(entry.ID); err != nil {
		t.Fatal(err)
	}
	if err := outbox.Update(entry); err != nil || len(listIDs(t, outbox)) != 0 {
		t.Fatalf("Update after Remove = %v, queue %v", err, listIDs(t, outbox))
	}
}

func TestFileOutboxLock(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	release, err := outbox.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := outbox.Lock(); !errors.Is(err, ports.ErrOutboxBusy) {
		t.Fatalf("second Lock = %v, want busy", err)
	}
	release()
	again, err := outbox.Lock()
	if err != nil {
		t.Fatalf("Lock after release = %v", err)
	}
	again()
}

func TestFileOutboxStaleLockIsReclaimed(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	release, err := outbox.Lock()
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(outbox.Dir(), outboxLockName)
	old := time.Now().Add(-2 * DefaultOutboxStaleLock)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	second, err := outbox.Lock()
	if err != nil {
		t.Fatalf("stale lock not reclaimed: %v", err)
	}
	// The first holder's release must not remove the new claim.
	release()
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("old holder removed the new lock: %v", err)
	}
	second()
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("lock left after release: %v", err)
	}
}

func TestFileOutboxProjectHints(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	if err := outbox.RememberProject("s1", "/w/a", "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := outbox.RememberProject("s2", "/w/a", "other"); err != nil {
		t.Fatal(err)
	}
	if err := outbox.RememberProject("s1", "/w/a", "beta"); err != nil {
		t.Fatal(err)
	}
	hints, _ := outbox.Projects("s1")
	if len(hints) != 1 || hints["/w/a"] != "beta" {
		t.Fatalf("hints = %v", hints)
	}
	if _, problems, _ := outbox.List(); len(problems) != 0 {
		t.Fatalf("projects.json is listed as an entry: %v", problems)
	}
}

func TestFileOutboxConcurrentReclaimersTakeTheStaleLockOnce(t *testing.T) {
	dir := t.TempDir()
	first := NewFileOutbox(dir)
	if _, err := first.Lock(); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(first.Dir(), outboxLockName)
	old := time.Now().Add(-2 * DefaultOutboxStaleLock)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}

	const reclaimers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	var releases []func()
	busy := 0
	start := make(chan struct{})
	for range reclaimers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			release, err := NewFileOutbox(dir).Lock()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				releases = append(releases, release)
			case errors.Is(err, ports.ErrOutboxBusy):
				busy++
			default:
				t.Error(err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(releases) != 1 || busy != reclaimers-1 {
		t.Fatalf("winners %d, busy %d; want exactly one winner", len(releases), busy)
	}
	if _, err := os.Stat(lock + outboxReclaimSuffix); !os.IsNotExist(err) {
		t.Fatalf("reclaim guard left behind: %v", err)
	}
	// The winner's fresh lock is not stale for anyone else.
	if _, err := NewFileOutbox(dir).Lock(); !errors.Is(err, ports.ErrOutboxBusy) {
		t.Fatalf("a fresh lock was taken over: %v", err)
	}
	releases[0]()
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("lock left after release: %v", err)
	}
}

func TestFileOutboxStaleReclaimGuardIsCleared(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	if _, err := outbox.Lock(); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(outbox.Dir(), outboxLockName)
	guard := lock + outboxReclaimSuffix
	if err := os.WriteFile(guard, []byte("dead"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * DefaultOutboxStaleLock)
	for _, path := range []string{lock, guard} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := outbox.Lock(); !errors.Is(err, ports.ErrOutboxBusy) {
		t.Fatalf("Lock with a dead guard = %v, want busy once", err)
	}
	release, err := outbox.Lock()
	if err != nil {
		t.Fatalf("Lock after the dead guard was cleared = %v", err)
	}
	release()
}

func TestFileOutboxUpdateNeverCreatesAFile(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	entry := plant(t, outbox, testEntry(ports.OutboxHandoff, "k"))
	if err := outbox.Remove(entry.ID); err != nil {
		t.Fatal(err)
	}
	entry.Attempts = 2
	if err := outbox.Update(entry); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outbox.Dir(), entry.ID+".json")); !os.IsNotExist(err) {
		t.Fatalf("Update recreated a removed entry: %v", err)
	}
	// A shorter rewrite leaves no tail of the old content.
	long := plant(t, outbox, testEntry(ports.OutboxHandoff, "k2"))
	long.LastError = "http_503"
	if err := outbox.Update(long); err != nil {
		t.Fatal(err)
	}
	long.LastError = ""
	if err := outbox.Update(long); err != nil {
		t.Fatal(err)
	}
	if entries, problems, _ := outbox.List(); len(entries) != 1 || len(problems) != 0 || entries[0].LastError != "" {
		t.Fatalf("after shrinking update: %+v %v", entries, problems)
	}
}

func TestFileOutboxReadsOnlyRegularBoundedFiles(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	good := plant(t, outbox, testEntry(ports.OutboxHandoff, "good"))
	queue := outbox.Dir()
	if err := os.Mkdir(filepath.Join(queue, "01bbbbbbbbbbbbbbbbbbbbbbbb.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	outbox.maxEntry = 2048
	big := testEntry(ports.OutboxHandoff, "big")
	big.Body = []byte(`{"summary":"` + strings.Repeat("x", 4096) + `"}`)
	plant(t, outbox, big)
	target := filepath.Join(queue, good.ID+".json")
	symlinked := false
	if err := os.Symlink(target, filepath.Join(queue, "01cccccccccccccccccccccccc.json")); err == nil {
		symlinked = true
	}
	staleTemp := filepath.Join(queue, outboxTempPrefix+"old")
	freshTemp := filepath.Join(queue, outboxTempPrefix+"new")
	for _, path := range []string{staleTemp, freshTemp} {
		if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * outboxTempMaxAge)
	if err := os.Chtimes(staleTemp, old, old); err != nil {
		t.Fatal(err)
	}

	entries, problems, err := outbox.List()

	wantProblems := 2 // the directory and the oversized file
	if symlinked {
		wantProblems++
	}
	if err != nil || len(entries) != 1 || entries[0].ID != good.ID || len(problems) != wantProblems {
		t.Fatalf("List = %d entries, problems %v, %v", len(entries), problems, err)
	}
	if _, err := os.Stat(staleTemp); !os.IsNotExist(err) {
		t.Fatal("a temp file older than an hour was kept")
	}
	if _, err := os.Stat(freshTemp); err != nil {
		t.Fatal("a fresh temp file was removed")
	}
	if pending, err := outbox.Pending(); err != nil || !pending {
		t.Fatalf("Pending = %v, %v", pending, err)
	}
	if pending, err := NewFileOutbox(t.TempDir()).Pending(); err != nil || pending {
		t.Fatalf("Pending on an empty outbox = %v, %v", pending, err)
	}
}
