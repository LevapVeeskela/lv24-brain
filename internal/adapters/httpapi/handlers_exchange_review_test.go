package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
)

// Review fixes of LvEF export and import (S4 §10, WP8): page-by-page walk,
// the shared byte budget, the mid-stream reason check, the audit of refused
// exports and the create-only state import. Synthetic data only.

// exchangeServer is a server over a wrapped memory store with an admin
// session, a superadmin token and one member, bob, owning notes in "alpha".
type exchangeServer struct {
	url, admin, super, bob string
	bobID                  string
	mem                    *MemoryStore
}

func newExchangeServer(t *testing.T, wrap func(*MemoryStore) Store, mutate func(*Config)) exchangeServer {
	t.Helper()
	mem := NewMemoryStore()
	cfg := testConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	api, err := New(cfg, wrap(mem))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(func() { ts.Close(); api.Close() })
	ctx := context.Background()
	s := exchangeServer{url: ts.URL, mem: mem}
	for login, role := range map[string]domain.Role{"root": domain.RoleSuperadmin, "boss": domain.RoleAdmin, "bob": domain.RoleMember} {
		user, _, err := mem.CreateUser(ctx, domain.User{Login: login, Role: role, AuthSource: "local"}, "")
		if err != nil {
			t.Fatal(err)
		}
		token := createAPIToken(t, mem, user.ID, role)
		switch login {
		case "root":
			s.super = token
		case "boss":
			s.admin = token
		default:
			s.bob, s.bobID = token, user.ID
		}
	}
	if _, _, err := mem.CreateProject(ctx, domain.Project{ID: "alpha", Name: "alpha", Kind: domain.ProjectKindOther}); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s exchangeServer) notes(t *testing.T, n int, visibility string) {
	t.Helper()
	for i := range n {
		resp, payload := jsonRequest(t, http.MethodPost, s.url+"/v1/projects/alpha/notes",
			map[string]any{"title": fmt.Sprintf("note %d", i), "body": "synthetic", "visibility": visibility}, s.bob)
		requireStatus(t, resp, payload, http.StatusCreated)
	}
}

// pageLogStore logs every note listing.
type pageLogStore struct {
	*MemoryStore
	mu     sync.Mutex
	events []string
}

func (s *pageLogStore) ListNotes(ctx context.Context, opts ListOptions) ([]NoteRecord, error) {
	s.mu.Lock()
	s.events = append(s.events, fmt.Sprintf("list %d", opts.Offset))
	s.mu.Unlock()
	return s.MemoryStore.ListNotes(ctx, opts)
}

func TestExportWalkHoldsOnePageAtATime(t *testing.T) {
	// Arrange: five notes listed two at a time.
	defer func(previous int) { exchangePageSize = previous }(exchangePageSize)
	exchangePageSize = 2
	store := &pageLogStore{}
	s := newExchangeServer(t, func(m *MemoryStore) Store { store.MemoryStore = m; return store }, nil)
	s.notes(t, 5, "project")
	api, err := New(testConfig(), store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	projects, err := store.ListProjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Act
	err = api.walkExport(seeAll(), exportParams{scope: exchange.ExportScopeOrg}, projects, func(page exportPage) error {
		store.mu.Lock()
		defer store.mu.Unlock()
		store.events = append(store.events, fmt.Sprintf("visit %d", len(page.entries)))
		return nil
	})
	// Assert: every page is visited before the next is listed, so the walk
	// never holds more than one page.
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"list 0", "visit 2", "list 2", "visit 2", "list 4", "visit 1"}
	if !slices.Equal(store.events, want) {
		t.Fatalf("events = %v, want %v", store.events, want)
	}
	// And the paged export over HTTP holds all five.
	bundle := completeBundle(t, exchangeCall(t, http.MethodPost, s.url+"/v1/export?scope=org", s.super, nil, nil))
	if len(bundle.Records) != 5 {
		t.Fatalf("records = %d, want 5", len(bundle.Records))
	}
}

// ownerFilterStore records the CreatedBy filter of note listings.
type ownerFilterStore struct {
	*MemoryStore
	createdBy atomic.Value
}

func (s *ownerFilterStore) ListNotes(ctx context.Context, opts ListOptions) ([]NoteRecord, error) {
	s.createdBy.Store(opts.CreatedBy)
	return s.MemoryStore.ListNotes(ctx, opts)
}

func TestExportScopeMePassesTheOwnerToTheStore(t *testing.T) {
	store := &ownerFilterStore{}
	s := newExchangeServer(t, func(m *MemoryStore) Store { store.MemoryStore = m; return store }, nil)
	s.notes(t, 1, "private")
	completeBundle(t, exchangeCall(t, http.MethodPost, s.url+"/v1/export", s.bob, nil, nil))
	if got, _ := store.createdBy.Load().(string); got != s.bobID {
		t.Fatalf("ListOptions.CreatedBy = %q, want the caller", got)
	}
}

func TestExportAtTheByteLimitImports(t *testing.T) {
	// Arrange: whole-second clock, so the manifest has the same length on
	// every export; measure the export with the default limits.
	clock := func(c *Config) { c.Now = func() time.Time { return time.Now().UTC().Truncate(time.Second) } }
	s := newExchangeServer(t, func(m *MemoryStore) Store { return m }, clock)
	s.notes(t, 3, "project")
	first := completeBundle(t, exchangeCall(t, http.MethodPost, s.url+"/v1/export", s.bob, nil, nil))
	size := decompressedSize(t, exchangeCall(t, http.MethodPost, s.url+"/v1/export", s.bob, nil, nil).body)
	defer func(previous exchange.ArchiveLimits) { archiveLimits = previous }(archiveLimits)
	archiveLimits.MaxTotalBytes, archiveLimits.MaxEntryBytes = size, size
	archiveLimits.MaxRecords = len(first.Records)
	// Act: the same export exactly at the limits.
	got := exchangeCall(t, http.MethodPost, s.url+"/v1/export", s.bob, nil, nil)
	// Assert: complete, readable under the same limits, and the import of it
	// (the same limits) succeeds.
	completeBundle(t, got)
	if _, err := exchange.ReadArchive(bytes.NewReader(got.body), int64(len(got.body)), archiveLimits); err != nil {
		t.Fatalf("read at the limit: %v", err)
	}
	summary := decodeSummary(t, exchangeCall(t, http.MethodPost, s.url+"/v1/import?dryRun=true", s.super, got.body, nil))
	if !summary.Complete || summary.Totals.Unchanged != len(first.Records) {
		t.Fatalf("import summary = %+v", summary)
	}
	// One byte under it the same export (scope=me: no up-front pass) is cut
	// while streaming and never completes.
	archiveLimits.MaxTotalBytes = size - 1
	cut := exchangeCall(t, http.MethodPost, s.url+"/v1/export", s.bob, nil, nil)
	if cut.trailer.Get(exchange.ExportStatusTrailer) == exchange.ExportComplete {
		t.Fatal("an export over the byte budget completed")
	}
	if !strings.HasPrefix(cut.trailer.Get(exchange.ExportStatusTrailer), "error: "+exportTooLargeCode) {
		t.Fatalf("trailer = %q", cut.trailer.Get(exchange.ExportStatusTrailer))
	}
	if _, err := exchange.ReadArchive(bytes.NewReader(cut.body), int64(len(cut.body)), exchange.DefaultArchiveLimits()); err == nil {
		t.Fatal("a cut export verified")
	}
}

// decompressedSize sums the uncompressed sizes of a zip's entries, as the
// archive budget counts them.
func decompressedSize(t *testing.T, raw []byte) int64 {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, file := range reader.File {
		total += int64(file.UncompressedSize64)
	}
	return total
}

// privateOnStreamStore shows bob's notes as project-visible on the first
// listing and private from the second on: records made private between the
// up-front pass and the stream.
type privateOnStreamStore struct {
	*MemoryStore
	calls atomic.Int32
}

func (s *privateOnStreamStore) ListNotes(ctx context.Context, opts ListOptions) ([]NoteRecord, error) {
	rows, err := s.MemoryStore.ListNotes(ctx, opts)
	if s.calls.Add(1) > 1 {
		for i := range rows {
			rows[i].Visibility = domain.VisibilityPrivate
		}
	}
	return rows, err
}

func TestExportCutsWhenPrivateReadsAppearMidStreamWithoutAReason(t *testing.T) {
	// Arrange
	store := &privateOnStreamStore{}
	s := newExchangeServer(t, func(m *MemoryStore) Store { store.MemoryStore = m; return store }, nil)
	s.notes(t, 2, "project")
	resp, payload := jsonRequest(t, http.MethodPut, s.url+"/v1/settings/"+domain.SettingRequireReason, map[string]any{"value": true}, s.super)
	requireStatus(t, resp, payload, http.StatusOK)
	// Act
	got := exchangeCall(t, http.MethodPost, s.url+"/v1/export?scope=org", s.super, nil, nil)
	// Assert: the up-front pass saw nothing private, so the stream started;
	// the private reads that appeared then need the reason and cut it.
	if got.status != http.StatusOK {
		t.Fatalf("status = %d; %s", got.status, got.body)
	}
	if status := got.trailer.Get(exchange.ExportStatusTrailer); status != "error: "+accessReasonRequiredCode {
		t.Fatalf("trailer = %q", status)
	}
	if _, err := exchange.ReadArchive(bytes.NewReader(got.body), int64(len(got.body)), exchange.DefaultArchiveLimits()); err == nil {
		t.Fatal("a cut export verified")
	}
	if rows := accessAuditRows(t, s); len(rows) != 0 {
		t.Fatalf("access audit rows = %+v, want none without a reason", rows)
	}
	// With a reason the same stream audits the reads it finds.
	store.calls.Store(0)
	completeBundle(t, exchangeCall(t, http.MethodPost, s.url+"/v1/export?scope=org", s.super, nil, map[string]string{AccessReasonHeader: "synthetic review"}))
	rows := accessAuditRows(t, s)
	if len(rows) != 1 || rows[0].Count != 2 || rows[0].SubjectUserID != s.bobID || rows[0].Reason != "synthetic review" {
		t.Fatalf("access audit rows = %+v", rows)
	}
}

func accessAuditRows(t *testing.T, s exchangeServer) []AccessAuditEntry {
	t.Helper()
	resp, payload := jsonRequest(t, http.MethodGet, s.url+"/v1/access-audit", nil, s.super)
	requireStatus(t, resp, payload, http.StatusOK)
	return decodeAccessAudit(t, payload)
}

func TestRefusedExportsLeaveAnAuditRow(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "bob private", "private")
	// Act: a forbidden scope, then an export over the record limit.
	requireExchangeCode(t, f.export(t, f.tokens["alice"], "?scope=org", nil), http.StatusForbidden, "")
	func() {
		defer func(previous exchange.ArchiveLimits) { archiveLimits = previous }(archiveLimits)
		archiveLimits.MaxRecords = 0
		archiveLimits.MaxTotalBytes = 1
		requireExchangeCode(t, f.export(t, f.super, "?scope=org", nil), http.StatusRequestEntityTooLarge, exportTooLargeCode)
	}()
	f.faults.failAudit.Store(true)
	requireExchangeCode(t, f.export(t, f.super, "?scope=org", nil), http.StatusServiceUnavailable, accessAuditUnavailableCode)
	// Assert
	events := listAuditForTest(t, f.url, f.admin, "?action="+AuditExchangeExport)
	outcomes := map[string]string{}
	for _, event := range events {
		outcome, _ := event.Detail["outcome"].(string)
		outcomes[outcome] = event.Actor
	}
	for _, want := range []string{"forbidden", exportTooLargeCode, accessAuditUnavailableCode} {
		if _, ok := outcomes[want]; !ok {
			t.Fatalf("no %q export audit row in %+v", want, events)
		}
	}
	if outcomes["forbidden"] != "alice" {
		t.Fatalf("forbidden row actor = %q, want alice", outcomes["forbidden"])
	}
}

// raceStateStore writes a state of its own between the import's read and
// its write: a concurrent writer.
type raceStateStore struct {
	*MemoryStore
}

func (s *raceStateStore) GetState(ctx context.Context, projectID string) (StateRecord, error) {
	record, err := s.MemoryStore.GetState(ctx, projectID)
	if err == nil {
		return record, nil
	}
	if _, _, putErr := s.MemoryStore.PutState(ctx, domain.State{ProjectID: projectID, Goal: "written in between"}, 0); putErr != nil {
		return StateRecord{}, putErr
	}
	return record, err
}

func TestImportStateNeverOverwritesAConcurrentWrite(t *testing.T) {
	// Arrange
	store := &raceStateStore{}
	s := newExchangeServer(t, func(m *MemoryStore) Store { store.MemoryStore = m; return store }, nil)
	archive := buildArchive(t, nil, exchange.StateEntry(domain.State{ProjectID: "alpha", Goal: "from the archive"}))
	// Act
	summary := decodeSummary(t, exchangeCall(t, http.MethodPost, s.url+"/v1/import", s.super, archive, nil))
	// Assert
	if summary.Totals.Conflicts != 1 || summary.Totals.Created != 0 {
		t.Fatalf("summary = %+v", summary)
	}
	stored, err := s.mem.GetState(context.Background(), "alpha")
	if err != nil || stored.Goal != "written in between" {
		t.Fatalf("state = %+v, %v", stored, err)
	}
	// A direct create-only put on existing state is a conflict too.
	if _, _, err := s.mem.CreateStateIfAbsent(context.Background(), domain.State{ProjectID: "alpha", Goal: "x"}); err == nil {
		t.Fatal("CreateStateIfAbsent replaced existing state")
	}
}
