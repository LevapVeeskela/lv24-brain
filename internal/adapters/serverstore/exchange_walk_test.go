package serverstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
)

// The LvEF routes (POST /v1/export, POST /v1/import, S4 §10) walked with
// every actor of the visibility walk plus a superadmin, a project-limited
// token and a machine-bound token, on the memory store and PostgreSQL.
// Export content is checked record by record. Synthetic data only.

// auditSwitchStore fails the access audit sink while fail is set.
type auditSwitchStore struct {
	httpapi.Store
	fail atomic.Bool
}

func (s *auditSwitchStore) RecordAccessAudit(ctx context.Context, entries []httpapi.AccessAuditEntry) error {
	if s.fail.Load() {
		return errors.New("synthetic audit sink down")
	}
	return s.Store.RecordAccessAudit(ctx, entries)
}

type exchangeWalk struct {
	*walkFixture
	store *auditSwitchStore
	users map[string]string
	// otherRecords are records created by other (one private, one project).
	otherRecords []walkRecord
}

func TestExchangeRouteWalkMemory(t *testing.T) {
	runExchangeRouteWalk(t, httpapi.NewMemoryStore())
}

func TestExchangeRouteWalkPostgres(t *testing.T) {
	runExchangeRouteWalk(t, newTestStore(t))
}

func newExchangeWalk(t *testing.T, base httpapi.Store) *exchangeWalk {
	t.Helper()
	_, w := newExchangeWalkWith(t, base)
	return w
}

// newExchangeWalkWith also returns the API, built with configure.
func newExchangeWalkWith(t *testing.T, base httpapi.Store, configure ...func(*httpapi.Config)) (*httpapi.API, *exchangeWalk) {
	t.Helper()
	store := &auditSwitchStore{Store: base}
	api, f := newWalkFixture(t, store, configure...)
	w := &exchangeWalk{walkFixture: f, store: store, users: map[string]string{}}
	ctx := context.Background()
	for _, actor := range walkActors {
		user, err := store.GetUserByLogin(ctx, "walk-"+actor)
		if err != nil {
			t.Fatalf("user %s: %v", actor, err)
		}
		w.users[actor] = user.ID
	}
	super, _, err := store.CreateUser(ctx, domain.User{Login: "walk-super", Role: domain.RoleSuperadmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	w.users["super"] = super.ID
	w.tokens["super"] = w.mintToken(httpapi.APITokenRecord{UserID: super.ID, Role: domain.RoleSuperadmin})
	w.call(http.MethodPost, "/v1/projects", map[string]any{"id": "vis_side", "name": "vis_side"}, "admin", http.StatusCreated)
	// limited: owner's token restricted to the side project; superlimited:
	// a superadmin token restricted the same way.
	w.tokens["limited"] = w.mintToken(httpapi.APITokenRecord{UserID: w.users["owner"], Role: domain.RoleMember, ProjectIDs: []string{"vis_side"}})
	w.tokens["superlimited"] = w.mintToken(httpapi.APITokenRecord{UserID: super.ID, Role: domain.RoleSuperadmin, ProjectIDs: []string{"vis_side"}})
	raw, hash, display, err := auth.GenerateToken("brain_", 32)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, _, _, err := store.EnrollMachine(ctx, domain.EnrolledMachine{
		ID: "01jexchwa1k000000000000000", UserID: w.users["owner"], Name: "synthetic-box", OS: "linux", Arch: "amd64", EngineVersion: "0.0.0",
	}, httpapi.APITokenRecord{UserID: w.users["owner"], Name: "machine", Role: domain.RoleMember, Prefix: display, TokenHash: hash, CreatedAt: now}, now); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	w.tokens["machine"] = raw
	for _, visibility := range []string{"private", "project"} {
		payload := w.call(http.MethodPost, "/v1/projects/"+walkProject+"/notes",
			map[string]any{"title": "other " + visibility, "body": "b", "visibility": visibility}, "other", http.StatusCreated)
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(payload, &created); err != nil {
			t.Fatal(err)
		}
		w.otherRecords = append(w.otherRecords, walkRecord{kind: "note", visibility: domain.Visibility(visibility), id: created.ID})
	}
	return api, w
}

func (w *exchangeWalk) mintToken(record httpapi.APITokenRecord) string {
	w.t.Helper()
	raw, hash, display, err := auth.GenerateToken("brain_", 32)
	if err != nil {
		w.t.Fatal(err)
	}
	record.Name, record.Prefix, record.TokenHash, record.CreatedAt = "walk-exchange", display, hash, time.Now().UTC()
	if _, err := w.store.CreateAPIToken(context.Background(), record); err != nil {
		w.t.Fatalf("create token: %v", err)
	}
	return raw
}

type exchangeResult struct {
	status  int
	body    []byte
	trailer http.Header
}

func (w *exchangeWalk) post(path, actor string, body []byte, headers map[string]string) exchangeResult {
	w.t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(http.MethodPost, w.url+path, reader)
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+w.tokens[actor])
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	return exchangeResult{status: resp.StatusCode, body: payload, trailer: resp.Trailer}
}

func (w *exchangeWalk) exportIDs(actor, query string, headers map[string]string) []string {
	w.t.Helper()
	got := w.post("/v1/export"+query, actor, nil, headers)
	if got.status != http.StatusOK || got.trailer.Get(exchange.ExportStatusTrailer) != exchange.ExportComplete {
		w.t.Fatalf("export %s as %s: %d %q; body = %.300s", query, actor, got.status, got.trailer.Get(exchange.ExportStatusTrailer), got.body)
	}
	bundle, err := exchange.ReadArchive(bytes.NewReader(got.body), int64(len(got.body)), exchange.DefaultArchiveLimits())
	if err != nil {
		w.t.Fatalf("export %s as %s: %v", query, actor, err)
	}
	ids := make([]string, 0, len(bundle.Records))
	for _, record := range bundle.Records {
		if record.ProjectID != walkProject && record.ProjectID != "vis_side" {
			w.t.Fatalf("record of unexpected project: %+v", record)
		}
		ids = append(ids, record.Kind+":"+record.ID)
	}
	slices.Sort(ids)
	return ids
}

func idsOf(records []walkRecord) []string {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.kind+":"+record.id)
	}
	slices.Sort(ids)
	return ids
}

func (w *exchangeWalk) requireStatus(path, actor string, body []byte, want int) {
	w.t.Helper()
	if got := w.post(path, actor, body, nil); got.status != want {
		w.t.Fatalf("POST %s as %s: %d, want %d; body = %.300s", path, actor, got.status, want, got.body)
	}
}

func runExchangeRouteWalk(t *testing.T, base httpapi.Store) {
	w := newExchangeWalk(t, base)
	owned := idsOf(w.records)
	others := idsOf(w.otherRecords)
	all := sortedUnion(owned, others)
	none := []string{}

	t.Run("export scope=me per actor", func(t *testing.T) {
		w.t = t
		expect := map[string][]string{
			"owner": owned, "other": others, "admin": none, "outsider": none, "super": none,
			// The limited token cannot read the walk project at all.
			"limited": none,
		}
		for actor, want := range expect {
			if got := w.exportIDs(actor, "", nil); !slices.Equal(got, want) {
				t.Fatalf("%s scope=me = %v, want %v", actor, got, want)
			}
		}
		w.requireStatus("/v1/export", "viewer", nil, http.StatusForbidden)
		w.requireStatus("/v1/export", "machine", nil, http.StatusForbidden)
		w.requireStatus("/v1/export?project="+walkProject, "limited", nil, http.StatusNotFound)
		w.requireStatus("/v1/export?project="+walkProject, "outsider", nil, http.StatusNotFound)
	})

	t.Run("export scope=org and user", func(t *testing.T) {
		w.t = t
		for _, actor := range []string{"owner", "other", "admin", "outsider", "viewer", "limited", "machine"} {
			w.requireStatus("/v1/export?scope=org", actor, nil, http.StatusForbidden)
		}
		if got := w.exportIDs("super", "?scope=org", nil); !slices.Equal(got, all) {
			t.Fatalf("super scope=org = %v, want %v", got, all)
		}
		if got := w.exportIDs("super", "?scope=user:"+w.users["other"], nil); !slices.Equal(got, others) {
			t.Fatalf("super scope=user:other = %v, want %v", got, others)
		}
		if got := w.exportIDs("superlimited", "?scope=org", nil); !slices.Equal(got, none) {
			t.Fatalf("superlimited scope=org = %v", got)
		}
	})

	t.Run("export audit fails closed", func(t *testing.T) {
		w.t = t
		w.store.fail.Store(true)
		defer w.store.fail.Store(false)
		got := w.post("/v1/export?scope=org", "super", nil, nil)
		if got.status != http.StatusServiceUnavailable || bytes.HasPrefix(got.body, []byte("PK")) {
			t.Fatalf("audit down: %d; body = %.200s", got.status, got.body)
		}
		// The owner's own export reads no one else's private records.
		if ids := w.exportIDs("owner", "", nil); !slices.Equal(ids, owned) {
			t.Fatalf("owner with audit down = %v", ids)
		}
	})

	t.Run("export require reason", func(t *testing.T) {
		w.t = t
		w.call(http.MethodPut, "/v1/settings/"+domain.SettingRequireReason, map[string]any{"value": true}, "super", http.StatusOK)
		defer w.call(http.MethodPut, "/v1/settings/"+domain.SettingRequireReason, map[string]any{"value": nil}, "super", http.StatusOK)
		w.requireStatus("/v1/export?scope=org", "super", nil, http.StatusBadRequest)
		if got := w.exportIDs("super", "?scope=org", map[string]string{"X-Access-Reason": "synthetic review"}); !slices.Equal(got, all) {
			t.Fatalf("with reason = %v", got)
		}
	})

	t.Run("import actors", func(t *testing.T) {
		w.t = t
		archive := exchangeArchive(t, exchange.NoteEntry(domain.Note{ID: "01JWALKIMPORT000000000001", ProjectID: walkProject, Title: "imported", Body: "b"}))
		for _, actor := range []string{"owner", "other", "admin", "viewer", "outsider", "limited", "machine"} {
			w.requireStatus("/v1/import", actor, archive, http.StatusForbidden)
		}
		got := w.post("/v1/import", "superlimited", archive, nil)
		summary := decodeImportSummary(t, got)
		if summary.Totals.Created != 0 || summary.Totals.Refused != 1 || summary.Items[0].Reason != exchange.ReasonProjectNotWritable {
			t.Fatalf("superlimited import = %+v", summary)
		}
		summary = decodeImportSummary(t, w.post("/v1/import", "super", archive, nil))
		if summary.Totals.Created != 1 {
			t.Fatalf("super import = %+v", summary)
		}
		// The imported record is private to the importer: the owner does not see it.
		if status, _ := w.request(http.MethodGet, "/v1/notes/01JWALKIMPORT000000000001", nil, "owner"); status != http.StatusNotFound {
			t.Fatalf("owner sees the superadmin's private import: %d", status)
		}
	})
}

func sortedUnion(lists ...[]string) []string {
	var out []string
	for _, list := range lists {
		out = append(out, list...)
	}
	slices.Sort(out)
	return out
}

func exchangeArchive(t *testing.T, records ...exchange.RecordEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer, err := exchange.NewArchiveWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteRecords(records); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteProjects(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Close(exchange.NewManifest("test", "test", []string{"*"}, []string{"note"}, nil, time.Now())); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeImportSummary(t *testing.T, got exchangeResult) exchange.ImportSummary {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("import: %d; body = %s", got.status, got.body)
	}
	var summary exchange.ImportSummary
	if err := json.Unmarshal(got.body, &summary); err != nil {
		t.Fatal(err)
	}
	return summary
}

// The round trip: export everything from one store as a superadmin, import
// it into an empty store, export again and compare record by record; a
// second import creates nothing.

func TestExchangeRoundTripMemory(t *testing.T) {
	runExchangeRoundTrip(t, httpapi.NewMemoryStore(), httpapi.NewMemoryStore())
}

func TestExchangeRoundTripPostgres(t *testing.T) {
	runExchangeRoundTrip(t, newTestStore(t), newTestStore(t))
}

func runExchangeRoundTrip(t *testing.T, source, target httpapi.Store) {
	// Arrange: the walk data plus project state in the source.
	from := newExchangeWalk(t, source)
	from.call(http.MethodPut, "/v1/projects/"+walkProject+"/state",
		map[string]any{"goal": "synthetic goal", "active": []string{"a"}, "nextAction": "n"}, "admin", http.StatusOK)
	exported := from.post("/v1/export?scope=org", "super", nil, nil)
	sourceBundle := completeArchive(t, exported)
	if len(sourceBundle.Records) != 15 {
		t.Fatalf("source records = %d, want 15", len(sourceBundle.Records))
	}
	to := newExchangeWalkEmpty(t, target)

	// Act
	first := decodeImportSummary(t, to.post("/v1/import?createProjects=true&visibility=project", "super", exported.body, nil))
	second := decodeImportSummary(t, to.post("/v1/import?createProjects=true&visibility=project", "super", exported.body, nil))
	targetBundle := completeArchive(t, to.post("/v1/export?scope=org", "super", nil, nil))

	// Assert
	if !first.Complete || first.Totals.Created != 15 || first.Totals.Refused+first.Totals.Conflicts != 0 {
		t.Fatalf("first import = %+v", first)
	}
	if second.Totals.Created != 0 || second.Totals.Unchanged != 15 {
		t.Fatalf("second import = %+v", second)
	}
	want, got := comparable(sourceBundle), comparable(targetBundle)
	if len(want) != len(got) {
		t.Fatalf("target records = %d, want %d", len(got), len(want))
	}
	for key, line := range want {
		if got[key] != line {
			t.Fatalf("record %s differs:\nsource %s\ntarget %s", key, line, got[key])
		}
	}
}

// newExchangeWalkEmpty is a server with only a superadmin and no projects.
func newExchangeWalkEmpty(t *testing.T, base httpapi.Store) *exchangeWalk {
	t.Helper()
	store := &auditSwitchStore{Store: base}
	api, err := httpapi.New(httpapi.Config{
		Secret:         []byte("exchange-roundtrip-signing-key-12345"),
		AccessTTL:      5 * time.Minute,
		RefreshTTL:     time.Hour,
		SSEHeartbeat:   time.Hour,
		PasswordParams: auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1},
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	server := newHTTPServer(t, api)
	w := &exchangeWalk{walkFixture: &walkFixture{t: t, url: server, tokens: map[string]string{}, events: map[string][]string{}}, store: store, users: map[string]string{}}
	super, _, err := store.CreateUser(context.Background(), domain.User{Login: "target-super", Role: domain.RoleSuperadmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	w.tokens["super"] = w.mintToken(httpapi.APITokenRecord{UserID: super.ID, Role: domain.RoleSuperadmin})
	return w
}

func completeArchive(t *testing.T, got exchangeResult) exchange.Bundle {
	t.Helper()
	if got.status != http.StatusOK || got.trailer.Get(exchange.ExportStatusTrailer) != exchange.ExportComplete {
		t.Fatalf("export: %d %q; body = %.300s", got.status, got.trailer.Get(exchange.ExportStatusTrailer), got.body)
	}
	bundle, err := exchange.ReadArchive(bytes.NewReader(got.body), int64(len(got.body)), exchange.DefaultArchiveLimits())
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

// comparable renders each record line without the fields a write stamps
// (updated time, hash) and with the created time at database precision.
func comparable(bundle exchange.Bundle) map[string]string {
	out := map[string]string{}
	for _, record := range bundle.Records {
		record.UpdatedAt, record.ContentHash = time.Time{}, ""
		record.CreatedAt = record.CreatedAt.UTC().Truncate(time.Microsecond)
		if record.Kind == "state" {
			record.CreatedAt = time.Time{}
		}
		raw, _ := json.Marshal(record)
		out[record.Kind+":"+record.ProjectID+":"+record.ID] = string(raw)
	}
	return out
}

func newHTTPServer(t *testing.T, api *httpapi.API) string {
	t.Helper()
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		server.Close()
		api.Close()
	})
	return server.URL
}

func TestCreateStateIfAbsentPostgres(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	if _, _, err := store.CreateProject(ctx, domain.Project{ID: "state_once", Name: "state_once", Kind: domain.ProjectKindOther}); err != nil {
		t.Fatal(err)
	}
	// Act
	first, _, err := store.CreateStateIfAbsent(ctx, domain.State{ProjectID: "state_once", Goal: "first"})
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	_, _, again := store.CreateStateIfAbsent(ctx, domain.State{ProjectID: "state_once", Goal: "second"})
	_, _, missing := store.CreateStateIfAbsent(ctx, domain.State{ProjectID: "no_such_project", Goal: "x"})
	// Assert: existing state is a conflict and stays as it was.
	if !errors.Is(again, domain.ErrConflict) {
		t.Fatalf("second create: err = %v, want ErrConflict", again)
	}
	if missing == nil {
		t.Fatal("state for a missing project was created")
	}
	stored, err := store.GetState(ctx, "state_once")
	if err != nil || stored.Goal != "first" || stored.Revision != first.Revision {
		t.Fatalf("state = %+v (%v), want the first write", stored, err)
	}
}
