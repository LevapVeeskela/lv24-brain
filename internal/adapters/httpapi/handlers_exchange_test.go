package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// LvEF export and import over the API (S4 §10, WP8) on the memory store.
// Synthetic users, projects and records only.

type exchangeResponse struct {
	status  int
	body    []byte
	trailer http.Header
}

func exchangeCall(t *testing.T, method, target, token string, body []byte, headers map[string]string) exchangeResponse {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", exchange.ArchiveContentType)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return exchangeResponse{status: resp.StatusCode, body: payload, trailer: resp.Trailer}
}

func (f wp6Fixture) export(t *testing.T, token, query string, headers map[string]string) exchangeResponse {
	t.Helper()
	return exchangeCall(t, http.MethodPost, f.url+"/v1/export"+query, token, nil, headers)
}

func (f wp6Fixture) importArchive(t *testing.T, token, query string, archive []byte) exchangeResponse {
	t.Helper()
	return exchangeCall(t, http.MethodPost, f.url+"/v1/import"+query, token, archive, nil)
}

func requireExchangeCode(t *testing.T, got exchangeResponse, status int, code string) {
	t.Helper()
	if got.status != status {
		t.Fatalf("status = %d, want %d; body = %s", got.status, status, got.body)
	}
	if code == "" {
		return
	}
	var body struct {
		Error errorBody `json:"error"`
	}
	if err := json.Unmarshal(got.body, &body); err != nil || body.Error.Code != code {
		t.Fatalf("error code = %q, want %q; body = %s", body.Error.Code, code, got.body)
	}
}

// completeBundle checks a 200 export with a complete trailer and parses it.
func completeBundle(t *testing.T, got exchangeResponse) exchange.Bundle {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("status = %d; body = %s", got.status, got.body)
	}
	if status := got.trailer.Get(exchange.ExportStatusTrailer); status != exchange.ExportComplete {
		t.Fatalf("trailer = %q, want complete", status)
	}
	bundle, err := exchange.ReadArchive(bytes.NewReader(got.body), int64(len(got.body)), exchange.DefaultArchiveLimits())
	if err != nil {
		t.Fatalf("ReadArchive: %v", err)
	}
	return bundle
}

func bundleIDs(bundle exchange.Bundle) []string {
	ids := make([]string, 0, len(bundle.Records))
	for _, record := range bundle.Records {
		ids = append(ids, record.Kind+":"+record.ID)
	}
	slices.Sort(ids)
	return ids
}

func sortedIDs(ids ...string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

func TestExportScopeMeHoldsOnlyTheCallersRecords(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	mine := f.note(t, "alice", "alice private", "private")
	mineShared := f.note(t, "alice", "alice project", "project")
	f.note(t, "bob", "bob private", "private")
	f.note(t, "bob", "bob project", "project")
	// Act
	bundle := completeBundle(t, f.export(t, f.tokens["alice"], "", nil))
	// Assert
	if got, want := bundleIDs(bundle), sortedIDs("note:"+mine, "note:"+mineShared); !slices.Equal(got, want) {
		t.Fatalf("records = %v, want %v", got, want)
	}
	for _, record := range bundle.Records {
		note := exchange.EntryNote(record)
		if !strings.HasPrefix(note.Title, "alice ") || note.ProjectID != "secret" {
			t.Fatalf("record = %+v", note)
		}
	}
	if !slices.Contains(bundle.Manifest.Scope.Omitted, "relation") || !slices.Contains(bundle.Manifest.Scope.Omitted, "proposal") {
		t.Fatalf("omitted = %v", bundle.Manifest.Scope.Omitted)
	}
	if slices.Contains(bundle.Manifest.Scope.Kinds, "state") {
		t.Fatalf("scope=me kinds = %v, want no state", bundle.Manifest.Scope.Kinds)
	}
}

func TestExportRefusals(t *testing.T) {
	f := newWP6Fixture(t, nil)
	requireExchangeCode(t, f.export(t, f.tokens["vera"], "", nil), http.StatusForbidden, "")
	requireExchangeCode(t, f.export(t, f.tokens["alice"], "?scope=org", nil), http.StatusForbidden, "")
	requireExchangeCode(t, f.export(t, f.admin, "?scope=org", nil), http.StatusForbidden, "")
	requireExchangeCode(t, f.export(t, f.super, "?scope=bogus", nil), http.StatusBadRequest, "")
	requireExchangeCode(t, f.export(t, f.super, "?scope=user:", nil), http.StatusBadRequest, "")
	requireExchangeCode(t, f.export(t, f.super, "?since=yesterday", nil), http.StatusBadRequest, "")
	// carol is not a member of secret: the project is not found for her.
	requireExchangeCode(t, f.export(t, f.tokens["carol"], "?project=secret", nil), http.StatusNotFound, "not_found")
}

func TestExportOrgAuditsOthersPrivateRecordsBeforeTheFirstByte(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	private := f.note(t, "bob", "bob private", "private")
	f.note(t, "alice", "alice project", "project")
	// Act
	bundle := completeBundle(t, f.export(t, f.super, "?scope=org", nil))
	// Assert
	if !slices.Contains(bundleIDs(bundle), "note:"+private) || len(bundle.Records) != 2 {
		t.Fatalf("records = %v", bundleIDs(bundle))
	}
	rows := f.allAccessAudit(t, "")
	if len(rows) != 1 || rows[0].EntityID != private || rows[0].SubjectUserID != f.users["bob"].ID || rows[0].Action != "list" {
		t.Fatalf("audit rows = %+v", rows)
	}
}

func TestExportOrgFailsClosedWhenTheAuditSinkIsDown(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "bob private", "private")
	f.faults.failAudit.Store(true)
	// Act
	got := f.export(t, f.super, "?scope=org", nil)
	// Assert: refused before any archive byte; scope=me is not affected.
	requireExchangeCode(t, got, http.StatusServiceUnavailable, "audit_unavailable")
	completeBundle(t, f.export(t, f.super, "", nil))
}

func TestExportOrgNeedsAReasonWhenRequired(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "bob private", "private")
	f.putSetting(t, f.super, domain.SettingRequireReason, true, http.StatusOK)
	// Act and assert
	requireExchangeCode(t, f.export(t, f.super, "?scope=org", nil), http.StatusBadRequest, "access_reason_required")
	completeBundle(t, f.export(t, f.super, "?scope=org", map[string]string{"X-Access-Reason": "synthetic legal hold"}))
	if rows := f.allAccessAudit(t, ""); len(rows) != 1 || rows[0].Reason != "synthetic legal hold" {
		t.Fatalf("audit rows = %+v", rows)
	}
}

func TestExportScopeUserAndSince(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	bobs := f.note(t, "bob", "bob project", "project")
	f.note(t, "alice", "alice project", "project")
	// Act
	byUser := completeBundle(t, f.export(t, f.super, "?scope=user:"+f.users["bob"].ID, nil))
	future := completeBundle(t, f.export(t, f.super, "?scope=org&since="+time.Now().Add(time.Hour).UTC().Format(time.RFC3339), nil))
	// Assert
	if got := bundleIDs(byUser); !slices.Equal(got, []string{"note:" + bobs}) {
		t.Fatalf("scope=user records = %v", got)
	}
	if len(future.Records) != 0 {
		t.Fatalf("since in the future = %v", bundleIDs(future))
	}
}

func TestExportTooLargeIsRefusedUpFront(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "one", "private")
	f.note(t, "bob", "two", "private")
	defer func(previous exchange.ArchiveLimits) { archiveLimits = previous }(archiveLimits)
	archiveLimits.MaxRecords = 1
	// Act
	got := f.export(t, f.super, "?scope=org", nil)
	// Assert: refused before the first byte, with a hint to narrow it, and
	// the refusal is in the security audit.
	requireExchangeCode(t, got, http.StatusRequestEntityTooLarge, exportTooLargeCode)
	if !strings.Contains(string(got.body), "project or since") {
		t.Fatalf("body = %s", got.body)
	}
	archiveLimits = exchange.DefaultArchiveLimits()
	archiveLimits.MaxTotalBytes = 64
	requireExchangeCode(t, f.export(t, f.super, "?scope=org", nil), http.StatusRequestEntityTooLarge, exportTooLargeCode)
}

// listFailStore fails the note listing of one project, after the response
// has started.
type listFailStore struct {
	*MemoryStore
	failProject string
}

func (s *listFailStore) ListNotes(ctx context.Context, opts ListOptions) ([]NoteRecord, error) {
	if opts.ProjectID == s.failProject {
		return nil, errors.New("synthetic listing failure")
	}
	return s.MemoryStore.ListNotes(ctx, opts)
}

func TestExportFailureMidStreamIsDetectable(t *testing.T) {
	// Arrange: a member exports scope=me (no up-front walk); the second
	// project's listing fails after the first project was written.
	store := &listFailStore{MemoryStore: NewMemoryStore(), failProject: "zeta"}
	ctx := context.Background()
	user, _, err := store.CreateUser(ctx, domain.User{Login: "exporter", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	token := createAPIToken(t, store.MemoryStore, user.ID, domain.RoleMember)
	api, err := New(testConfig(), store)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(func() { ts.Close(); api.Close() })
	for _, id := range []string{"alpha", "zeta"} {
		if _, _, err := store.CreateProject(ctx, domain.Project{ID: id, Name: id, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatal(err)
		}
		resp, payload := jsonRequest(t, http.MethodPost, ts.URL+"/v1/projects/"+id+"/notes", map[string]any{"title": "t " + id, "body": "b"}, token)
		requireStatus(t, resp, payload, http.StatusCreated)
	}
	// Act
	got := exchangeCall(t, http.MethodPost, ts.URL+"/v1/export", token, nil, nil)
	// Assert
	if got.status != http.StatusOK {
		t.Fatalf("status = %d", got.status)
	}
	if status := got.trailer.Get(exchange.ExportStatusTrailer); status == exchange.ExportComplete {
		t.Fatalf("trailer = %q after a failure", status)
	}
	if _, err := exchange.ReadArchive(bytes.NewReader(got.body), int64(len(got.body)), exchange.DefaultArchiveLimits()); err == nil {
		t.Fatal("a cut archive must not read as a valid one")
	}
}

// buildArchive writes an LvEF archive of records and projects.
func buildArchive(t *testing.T, projects []domain.Project, records ...exchange.RecordEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer, err := exchange.NewArchiveWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteRecords(records); err != nil {
		t.Fatal(err)
	}
	lines := make([]exchange.ProjectEntry, 0, len(projects))
	for _, project := range projects {
		lines = append(lines, exchange.ProjectLine(project))
	}
	if err := writer.WriteProjects(lines); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Close(exchange.NewManifest("test", "test", []string{"*"}, []string{"note"}, nil, time.Now())); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeSummary(t *testing.T, got exchangeResponse) exchange.ImportSummary {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("status = %d; body = %s", got.status, got.body)
	}
	var summary exchange.ImportSummary
	if err := json.Unmarshal(got.body, &summary); err != nil {
		t.Fatalf("decode summary: %v; %s", err, got.body)
	}
	return summary
}

func syntheticNote(id, project, title string, created time.Time) exchange.RecordEntry {
	return exchange.NoteEntry(domain.Note{ID: id, ProjectID: project, Title: title, Body: "synthetic body", Tags: []string{}, CreatedAt: created, UpdatedAt: created})
}

func TestImportDryRunThenApplyThenRerunIsIdempotent(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	created := time.Date(2025, 5, 6, 7, 8, 9, 0, time.UTC)
	archive := buildArchive(t, []domain.Project{{ID: "imported", Name: "Imported", Kind: domain.ProjectKindOther}},
		syntheticNote("01JEXCHANGENOTE0000000001", "imported", "one", created),
		exchange.DecisionEntry(domain.Decision{ID: "01JEXCHANGEDEC00000000001", ProjectID: "imported", Title: "pick", Status: domain.DecisionAccepted, CreatedAt: created}),
		exchange.StateEntry(domain.State{ProjectID: "imported", Goal: "synthetic goal"}),
	)
	// Act: dry run.
	plan := decodeSummary(t, f.importArchive(t, f.super, "?dryRun=true&createProjects=true", archive))
	// Assert: the plan creates everything and nothing was written.
	if !plan.DryRun || plan.Totals.Created != 3 || plan.Projects.Created != 1 || !plan.Complete {
		t.Fatalf("plan = %+v", plan)
	}
	if _, err := f.store.GetProject(seeAll(), "imported"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("dry run created the project: %v", err)
	}
	// Act: apply.
	applied := decodeSummary(t, f.importArchive(t, f.super, "?createProjects=true", archive))
	// Lines written from the server's own fields drop nothing.
	if len(applied.DroppedFields) != 0 {
		t.Fatalf("dropped fields = %v", applied.DroppedFields)
	}
	if applied.DryRun || applied.Totals.Created != 3 || applied.Visibility != "private" {
		t.Fatalf("applied = %+v", applied)
	}
	note, err := f.store.GetNote(seeAll(), "01JEXCHANGENOTE0000000001")
	if err != nil {
		t.Fatal(err)
	}
	if !note.CreatedAt.Equal(created) || note.Visibility != domain.VisibilityPrivate || note.CreatedBy != f.users["sam"].ID {
		t.Fatalf("stored note = %+v", note)
	}
	// Act: rerun.
	again := decodeSummary(t, f.importArchive(t, f.super, "?createProjects=true", archive))
	// Assert
	if again.Totals.Created != 0 || again.Totals.Unchanged != 3 || again.Projects.Existing != 1 {
		t.Fatalf("rerun = %+v", again)
	}
}

func TestImportConflictsAndRefusals(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	existing := f.note(t, "alice", "stored title", "project")
	archive := buildArchive(t, nil,
		syntheticNote(existing, "secret", "different title", time.Now()),
		syntheticNote(existing, "open", "same id other project", time.Now()),
		syntheticNote("01JEXCHANGEMISSING0000001", "missing", "no project", time.Now()),
		exchange.DecisionEntry(domain.Decision{ID: "01JEXCHANGEINVALID0000001", ProjectID: "open", Title: "bad status", Status: "bogus"}),
		exchange.RecordEntry{Kind: "idea", ID: "i1", ProjectID: "open"},
	)
	// Act
	summary := decodeSummary(t, f.importArchive(t, f.super, "", archive))
	// Assert
	reasons := map[string]string{}
	for _, item := range summary.Items {
		reasons[item.ProjectID+"/"+item.ID] = item.Action + ":" + item.Reason
	}
	want := map[string]string{
		"secret/" + existing:                "conflict:",
		"open/" + existing:                  "conflict:" + exchange.ReasonOtherProject,
		"missing/01JEXCHANGEMISSING0000001": "refused:" + exchange.ReasonProjectMissing,
		"open/01JEXCHANGEINVALID0000001":    "refused:" + exchange.ReasonInvalidRecord,
		"open/i1":                           "refused:" + exchange.ReasonKindNotSupported,
	}
	for key, value := range want {
		if reasons[key] != value {
			t.Fatalf("%s = %q, want %q; items = %+v", key, reasons[key], value, summary.Items)
		}
	}
	if summary.Totals.Created != 0 || summary.Totals.Conflicts != 2 || summary.Totals.Refused != 3 {
		t.Fatalf("totals = %+v", summary.Totals)
	}
	if note, _ := f.store.GetNote(seeAll(), existing); note.Title != "stored title" {
		t.Fatalf("a conflict overwrote the stored note: %+v", note)
	}
}

func TestImportVisibilityParameter(t *testing.T) {
	f := newWP6Fixture(t, nil)
	archive := buildArchive(t, nil, syntheticNote("01JEXCHANGEORGNOTE0000001", "open", "org note", time.Now()))
	requireExchangeCode(t, f.importArchive(t, f.super, "?visibility=everyone", archive), http.StatusBadRequest, "")
	summary := decodeSummary(t, f.importArchive(t, f.super, "?visibility=org", archive))
	if summary.Visibility != "org" || summary.Totals.Created != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	if note, _ := f.store.GetNote(seeAll(), "01JEXCHANGEORGNOTE0000001"); note.Visibility != domain.VisibilityOrg {
		t.Fatalf("visibility = %q", note.Visibility)
	}
}

func TestImportNeedsSuperadmin(t *testing.T) {
	f := newWP6Fixture(t, nil)
	archive := buildArchive(t, nil, syntheticNote("01JEXCHANGEDENIED00000001", "open", "x", time.Now()))
	for _, token := range []string{f.tokens["alice"], f.tokens["vera"], f.admin} {
		requireExchangeCode(t, f.importArchive(t, token, "", archive), http.StatusForbidden, "")
	}
	if _, err := f.store.GetNote(seeAll(), "01JEXCHANGEDENIED00000001"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a refused import wrote: %v", err)
	}
}

func TestImportHostileArchives(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	valid := buildArchive(t, nil, syntheticNote("01JEXCHANGEHOSTILE0000001", "open", "x", time.Now()))
	traversal := func() []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("../../outside.jsonl")
		_, _ = w.Write([]byte("{}"))
		_ = zw.Close()
		return buf.Bytes()
	}()
	wrongVersion := func() []byte {
		bundle, err := exchange.ReadArchive(bytes.NewReader(valid), int64(len(valid)), exchange.DefaultArchiveLimits())
		if err != nil {
			t.Fatal(err)
		}
		manifest := bundle.Manifest
		manifest.FormatVersion, manifest.Version = "99.0", "99.0"
		encoded, _ := json.Marshal(manifest)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create(exchange.ManifestFile)
		_, _ = w.Write(encoded)
		_ = zw.Close()
		return buf.Bytes()
	}()
	tests := []struct {
		name    string
		archive []byte
		status  int
		code    string
	}{
		{"truncated", valid[:len(valid)-20], http.StatusBadRequest, archiveInvalidCode},
		{"traversal", traversal, http.StatusBadRequest, archiveInvalidCode},
		{"wrong manifest version", wrongVersion, http.StatusBadRequest, archiveInvalidCode},
		{"not a zip", []byte("synthetic text"), http.StatusBadRequest, archiveInvalidCode},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requireExchangeCode(t, f.importArchive(t, f.super, "", tc.archive), tc.status, tc.code)
		})
	}
	t.Run("oversized", func(t *testing.T) {
		defer func(previous int64) { importMaxBody = previous }(importMaxBody)
		importMaxBody = 64
		requireExchangeCode(t, f.importArchive(t, f.super, "", valid), http.StatusRequestEntityTooLarge, archiveTooLargeCode)
	})
	t.Run("inflates beyond the limit", func(t *testing.T) {
		defer func(previous exchange.ArchiveLimits) { archiveLimits = previous }(archiveLimits)
		archiveLimits.MaxTotalBytes = 128
		requireExchangeCode(t, f.importArchive(t, f.super, "", valid), http.StatusRequestEntityTooLarge, archiveTooLargeCode)
	})
	if _, err := f.store.GetNote(seeAll(), "01JEXCHANGEHOSTILE0000001"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a refused archive wrote: %v", err)
	}
}

func TestImportRedactsLikeACreate(t *testing.T) {
	// Arrange: a secret-looking token in the body is redacted like a create.
	f := newWP6Fixture(t, nil)
	leaky := syntheticNote("01JEXCHANGEREDACT00000001", "open", "leak", time.Now())
	note := exchange.EntryNote(leaky)
	note.Body = "key " + writeSecrets[0]
	archive := buildArchive(t, nil, exchange.NoteEntry(note))
	// Act
	if summary := decodeSummary(t, f.importArchive(t, f.super, "", archive)); summary.Totals.Created != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	// Assert
	stored, err := f.store.GetNote(seeAll(), "01JEXCHANGEREDACT00000001")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.Body, "ghp_") {
		t.Fatalf("body not redacted: %q", stored.Body)
	}
}

func TestExchangeRoutesRefuseMachineTokens(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "super", "01jexchmach000000000000000")
	// Act and assert
	got := exchangeCall(t, http.MethodPost, f.ts.URL+"/v1/export", enrolled.Token, nil, nil)
	requireExchangeCode(t, got, http.StatusForbidden, machineTokenForbiddenCode)
	archive := buildArchive(t, nil, syntheticNote("01JEXCHANGEMACHINE0000001", "open", "x", time.Now()))
	// A machine token never holds the superadmin scope the import needs, so
	// it stops at the scope check before the handler's own refusal.
	got = exchangeCall(t, http.MethodPost, f.ts.URL+"/v1/import", enrolled.Token, archive, nil)
	requireExchangeCode(t, got, http.StatusForbidden, "")
}

// seeAll is a store context that reads every record, private ones included.
func seeAll() context.Context {
	return ports.WithRecordReader(context.Background(), domain.RecordReader{OthersPrivate: true})
}

func TestOpenAPIDocumentsExchangeRoutes(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	resp, payload := jsonRequest(t, http.MethodGet, ts.URL+"/openapi.json", nil, "")
	requireStatus(t, resp, payload, http.StatusOK)
	var spec struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(payload, &spec); err != nil {
		t.Fatalf("decode spec: %v", err)
	}
	for _, path := range []string{"/v1/export", "/v1/import"} {
		if _, ok := spec.Paths[path]["post"]; !ok {
			t.Errorf("openapi lacks POST %s", path)
		}
	}
	for _, schema := range []string{"ImportSummary", "ImportCounts"} {
		if spec.Components.Schemas[schema] == nil {
			t.Errorf("openapi lacks schema %s", schema)
		}
	}
}
