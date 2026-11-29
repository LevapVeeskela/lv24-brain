package localapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The concrete app serves the memo routes without another adapter.
var _ MemoService = (*app.App)(nil)

// fakeMemos is the memo use-case double. It records the exact app request so
// a handler test proves the wire shape maps onto the shared use case.
type fakeMemos struct {
	list    app.MemoListResult
	listErr error

	added      domain.Memo
	addErr     error
	got        domain.Memo
	getErr     error
	updated    domain.Memo
	updateErr  error
	trashed    domain.Memo
	trashErr   error
	restored   domain.Memo
	restoreErr error

	lastList    app.MemoListOptions
	lastAdd     app.MemoInput
	lastGetID   string
	lastUpdate  app.MemoUpdateInput
	lastTrashID string
	lastRestore string
	getCalls    int
}

func newFakeMemos() *fakeMemos {
	memo := testMemo("memo-2026-11-28-contract-01abc", "Contract memo")
	return &fakeMemos{
		list:     app.MemoListResult{Memos: []domain.Memo{memo}, Total: 1},
		added:    memo,
		got:      memo,
		updated:  memo,
		trashed:  memo,
		restored: memo,
	}
}

func testMemo(id, title string) domain.Memo {
	created := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	return domain.Memo{
		ID:        id,
		ProjectID: "brain",
		Title:     title,
		Body:      "body of " + title,
		Author:    domain.MemoAuthorHuman,
		Source:    domain.MemoSourceAPI,
		Links:     domain.MemoLinks{Idea: "idea-2026-11-28-x-01abc"},
		CreatedAt: created,
		UpdatedAt: created,
		UpdatedBy: domain.MemoAuthorHuman,
	}
}

func (f *fakeMemos) ListMemos(_ context.Context, opts app.MemoListOptions) (app.MemoListResult, error) {
	f.lastList = opts
	return f.list, f.listErr
}

func (f *fakeMemos) AddMemo(_ context.Context, input app.MemoInput) (domain.Memo, error) {
	f.lastAdd = input
	return f.added, f.addErr
}

func (f *fakeMemos) GetMemo(_ context.Context, id string) (domain.Memo, error) {
	f.lastGetID = id
	f.getCalls++
	return f.got, f.getErr
}

func (f *fakeMemos) UpdateMemo(_ context.Context, input app.MemoUpdateInput) (domain.Memo, error) {
	f.lastUpdate = input
	return f.updated, f.updateErr
}

func (f *fakeMemos) TrashMemo(_ context.Context, _, id string) (domain.Memo, error) {
	f.lastTrashID = id
	return f.trashed, f.trashErr
}

func (f *fakeMemos) RestoreMemo(_ context.Context, _, id string) (domain.Memo, error) {
	f.lastRestore = id
	return f.restored, f.restoreErr
}

func memoErrorEnvelope(t *testing.T, body []byte) map[string]any {
	t.Helper()
	envelope, _ := decodeIdeaJSON(t, body)["error"].(map[string]any)
	if envelope == nil {
		t.Fatalf("no error envelope in %s", body)
	}
	return envelope
}

func TestMemoOperationsAreRecordedInTheContract(t *testing.T) {
	want := []string{
		"DELETE /v1/memos/{id}",
		"GET /v1/memos",
		"GET /v1/memos/{id}",
		"PATCH /v1/memos/{id}",
		"POST /v1/memos",
		"POST /v1/memos/{id}/restore",
	}
	golden := map[string]bool{}
	for _, operation := range readGoldenOperations(t) {
		golden[operation] = true
	}
	documented := map[string]bool{}
	for _, operation := range documentedOperations(t, loadOpenAPI(t).Paths) {
		documented[operation] = true
	}
	raw, err := os.ReadFile("../../../docs/localapi-v1.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range want {
		if !golden[operation] {
			t.Errorf("golden operations miss %s", operation)
		}
		if !documented[operation] {
			t.Errorf("openapi.json misses %s", operation)
		}
		method, path, _ := strings.Cut(operation, " ")
		if !strings.Contains(string(raw), "| `"+method+"` | `"+path+"` |") {
			t.Errorf("docs route table misses %s", operation)
		}
	}
}

func TestMemosListMapsFiltersAndShapesPage(t *testing.T) {
	fixture := newFixture(t)
	fixture.memos.list.Total = 3
	fixture.memos.list.NextCursor = "1"
	fixture.memos.list.Problems = []ports.RecordProblem{{
		Path: "C:/brain-data/projects/brain/memos/memo-bad.md", Kind: ports.RecordMemo, Reason: "git conflict markers",
	}}
	response := request(fixture, http.MethodGet,
		"/v1/memos?project=brain&idea=idea-1&record=decision-1&pinned=1&q=price&limit=1", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list = %d %s", response.Code, response.Body.String())
	}
	got := fixture.memos.lastList
	if got.ProjectID != "brain" || got.IdeaID != "idea-1" || got.RecordID != "decision-1" ||
		got.Query != "price" || got.Pinned == nil || !*got.Pinned || got.Trashed || got.Limit != 1 || got.Cursor != "" {
		t.Fatalf("list options = %+v", got)
	}
	payload := decodeIdeaJSON(t, response.Body.Bytes())
	items, _ := payload["items"].([]any)
	if len(items) != 1 || payload["total"] != float64(3) {
		t.Fatalf("page = %v", payload)
	}
	row, _ := items[0].(map[string]any)
	if row["id"] != "memo-2026-11-28-contract-01abc" || row["project_id"] != "brain" || row["body"] != "body of Contract memo" ||
		row["updated_at"] != "2026-11-28T09:00:00Z" || row["path"] != "projects/brain/memos/memo-2026-11-28-contract-01abc.md" {
		t.Fatalf("row = %v", row)
	}
	problems, _ := payload["problems"].([]any)
	problem, _ := problems[0].(map[string]any)
	if len(problems) != 1 || problem["path"] != "projects/brain/memos/memo-bad.md" || problem["reason"] != "git conflict markers" {
		t.Fatalf("problems = %v", payload["problems"])
	}
	cursor, _ := payload["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("next_cursor missing: %v", payload)
	}

	// The cursor resumes the same query at the app offset.
	response = request(fixture, http.MethodGet,
		"/v1/memos?project=brain&idea=idea-1&record=decision-1&pinned=1&q=price&limit=1&cursor="+cursor, "", nil)
	if response.Code != http.StatusOK || fixture.memos.lastList.Cursor != "1" {
		t.Fatalf("next page = %d cursor=%q %s", response.Code, fixture.memos.lastList.Cursor, response.Body.String())
	}
	// A cursor issued for another query is refused.
	response = request(fixture, http.MethodGet, "/v1/memos?project=other&cursor="+cursor, "", nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("foreign cursor = %d", response.Code)
	}
}

func TestMemosListDefaultsAndTrashedStatus(t *testing.T) {
	fixture := newFixture(t)
	response := request(fixture, http.MethodGet, "/v1/memos?status=trashed", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("trashed list = %d %s", response.Code, response.Body.String())
	}
	got := fixture.memos.lastList
	if !got.Trashed || got.Pinned != nil || got.Limit != memoListDefaultLimit || got.ProjectID != "" {
		t.Fatalf("list options = %+v", got)
	}
	payload := decodeIdeaJSON(t, response.Body.Bytes())
	if _, ok := payload["next_cursor"]; ok {
		t.Fatalf("last page carries next_cursor: %v", payload)
	}
	if problems, ok := payload["problems"].([]any); !ok || len(problems) != 0 {
		t.Fatalf("problems = %v, want []", payload["problems"])
	}
	row, _ := payload["items"].([]any)[0].(map[string]any)
	if row["path"] != "projects/brain/trash/memos/memo-2026-11-28-contract-01abc.md" {
		t.Fatalf("trashed row path = %v", row["path"])
	}
	if pinned := request(fixture, http.MethodGet, "/v1/memos?pinned=0", "", nil); pinned.Code != http.StatusOK ||
		fixture.memos.lastList.Pinned == nil || *fixture.memos.lastList.Pinned {
		t.Fatalf("pinned=0 = %d %+v", pinned.Code, fixture.memos.lastList)
	}
}

func TestMemosListRejectsBadQuery(t *testing.T) {
	fixture := newFixture(t)
	for _, query := range []string{"?limit=0", "?limit=201", "?status=done", "?pinned=maybe", "?cursor=bogus"} {
		response := request(fixture, http.MethodGet, "/v1/memos"+query, "", nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("list%s = %d, want 400", query, response.Code)
		}
	}
	fixture.memos.listErr = fmt.Errorf("resolve: %w", domain.ErrNotFound)
	if response := request(fixture, http.MethodGet, "/v1/memos?project=ghost", "", nil); response.Code != http.StatusNotFound {
		t.Fatalf("unknown project = %d", response.Code)
	}
}

func TestMemoCreateMapsBodyHeaderAndAuthor(t *testing.T) {
	fixture := newFixture(t)
	body := `{"project_id":"brain","idea_id":"idea-1","record_id":"decision-1","title":"T","body":"B","pinned":true,"create_personal":true}`
	response := request(fixture, http.MethodPost, "/v1/memos", body, func(r *http.Request) {
		r.Header.Set("X-Brain-Client", "desktop")
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", response.Code, response.Body.String())
	}
	got := fixture.memos.lastAdd
	want := app.MemoInput{ProjectID: "brain", IdeaID: "idea-1", RecordID: "decision-1", Title: "T", Body: "B",
		Pinned: true, CreatePersonal: true, Author: domain.MemoAuthorHuman, Source: string(domain.MemoSourceDesktop)}
	if got != want {
		t.Fatalf("add input = %+v, want %+v", got, want)
	}
	memo, _ := decodeIdeaJSON(t, response.Body.Bytes())["memo"].(map[string]any)
	if memo["id"] != "memo-2026-11-28-contract-01abc" || memo["body"] != "body of Contract memo" {
		t.Fatalf("created memo = %v", memo)
	}

	// Without the desktop header the source is api.
	response = request(fixture, http.MethodPost, "/v1/memos", `{"body":"B"}`, nil)
	if response.Code != http.StatusCreated || fixture.memos.lastAdd.Source != string(domain.MemoSourceAPI) {
		t.Fatalf("api source = %d %+v", response.Code, fixture.memos.lastAdd)
	}
}

func TestMemoCreateRejects(t *testing.T) {
	fixture := newFixture(t)
	for name, body := range map[string]string{
		"missing body":  `{"title":"T"}`,
		"unknown field": `{"body":"B","author":"agent"}`,
		"bad json":      `{"body":`,
	} {
		response := request(fixture, http.MethodPost, "/v1/memos", body, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s", name, response.Code, response.Body.String())
		}
	}
	if response := request(fixture, http.MethodPost, "/v1/memos", `{"body":"B","author":"agent"}`, nil); memoErrorEnvelope(t, response.Body.Bytes())["code"] != "invalid_json" {
		t.Fatalf("unknown field code = %s", response.Body.String())
	}
	fixture.memos.addErr = domain.NewValidationError("memo.project", "personal project does not exist; confirm creation")
	response := request(fixture, http.MethodPost, "/v1/memos", `{"body":"B"}`, nil)
	envelope := memoErrorEnvelope(t, response.Body.Bytes())
	if response.Code != http.StatusBadRequest || envelope["code"] != "validation" ||
		envelope["message"] != "memo.project: personal project does not exist; confirm creation" {
		t.Fatalf("personal refusal = %d %v", response.Code, envelope)
	}
}

func TestMemoGetTrashRestore(t *testing.T) {
	fixture := newFixture(t)
	response := request(fixture, http.MethodGet, "/v1/memos/memo-2026-11-28-contract-01abc", "", nil)
	if response.Code != http.StatusOK || fixture.memos.lastGetID != "memo-2026-11-28-contract-01abc" {
		t.Fatalf("get = %d %s", response.Code, response.Body.String())
	}
	if memo, _ := decodeIdeaJSON(t, response.Body.Bytes())["memo"].(map[string]any); memo["title"] != "Contract memo" {
		t.Fatalf("get memo = %v", memo)
	}
	response = request(fixture, http.MethodDelete, "/v1/memos/memo-x", "", nil)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 || fixture.memos.lastTrashID != "memo-x" {
		t.Fatalf("trash = %d %q", response.Code, response.Body.String())
	}
	response = request(fixture, http.MethodPost, "/v1/memos/memo-x/restore", "", nil)
	if response.Code != http.StatusOK || fixture.memos.lastRestore != "memo-x" {
		t.Fatalf("restore = %d %s", response.Code, response.Body.String())
	}

	fixture.memos.getErr = fmt.Errorf("memo: %w", domain.ErrNotFound)
	fixture.memos.trashErr = fixture.memos.getErr
	fixture.memos.restoreErr = fixture.memos.getErr
	for _, call := range [][2]string{
		{http.MethodGet, "/v1/memos/memo-x"},
		{http.MethodDelete, "/v1/memos/memo-x"},
		{http.MethodPost, "/v1/memos/memo-x/restore"},
	} {
		response := request(fixture, call[0], call[1], "", nil)
		if response.Code != http.StatusNotFound || memoErrorEnvelope(t, response.Body.Bytes())["message"] != "memo not found" {
			t.Fatalf("%s %s = %d %s", call[0], call[1], response.Code, response.Body.String())
		}
	}
	fixture.memos.restoreErr = fmt.Errorf("live file exists: %w", domain.ErrConflict)
	if response := request(fixture, http.MethodPost, "/v1/memos/memo-x/restore", "", nil); response.Code != http.StatusConflict {
		t.Fatalf("restore collision = %d", response.Code)
	}
	for _, path := range []string{"/v1/memos/memo-x/purge", "/v1/memos/a/b/c"} {
		if response := request(fixture, http.MethodPost, path, "", nil); response.Code != http.StatusNotFound {
			t.Fatalf("%s = %d, want 404", path, response.Code)
		}
	}
	if response := request(fixture, http.MethodPut, "/v1/memos/memo-x", "", nil); response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT = %d, want 405", response.Code)
	}
}

func TestMemoPatchMapsFieldsAndRequiresRevision(t *testing.T) {
	fixture := newFixture(t)
	body := `{"expected_updated_at":"2026-11-28T09:00:00Z","title":"New","body":"Text","pinned":true}`
	response := request(fixture, http.MethodPatch, "/v1/memos/memo-x", body, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("patch = %d %s", response.Code, response.Body.String())
	}
	got := fixture.memos.lastUpdate
	if got.ID != "memo-x" || got.Author != domain.MemoAuthorHuman ||
		!got.ExpectedUpdatedAt.Equal(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)) ||
		got.Title == nil || *got.Title != "New" || got.Body == nil || *got.Body != "Text" || got.Pinned == nil || !*got.Pinned {
		t.Fatalf("update input = %+v", got)
	}
	for name, body := range map[string]string{
		"missing revision": `{"title":"x"}`,
		"bad revision":     `{"expected_updated_at":"yesterday","title":"x"}`,
		"nothing to do":    `{"expected_updated_at":"2026-11-28T09:00:00Z"}`,
		"unknown field":    `{"expected_updated_at":"2026-11-28T09:00:00Z","project_id":"x"}`,
	} {
		response := request(fixture, http.MethodPatch, "/v1/memos/memo-x", body, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s", name, response.Code, response.Body.String())
		}
	}
	fixture.memos.updateErr = fmt.Errorf("memo: %w", domain.ErrNotFound)
	if response := request(fixture, http.MethodPatch, "/v1/memos/memo-x", `{"expected_updated_at":"2026-11-28T09:00:00Z","pinned":false}`, nil); response.Code != http.StatusNotFound {
		t.Fatalf("missing memo = %d", response.Code)
	}
}

// TestMemoPatchConflictCarriesCurrentMemo pins the Task 5 ruling: a stale
// revision is a 409 with current_revision and the current memo, so the widget
// can show "Keep mine / Take theirs" without another round trip.
func TestMemoPatchConflictCarriesCurrentMemo(t *testing.T) {
	fixture := newFixture(t)
	current := testMemo("memo-x", "Theirs")
	current.UpdatedAt = time.Date(2026, 11, 28, 9, 5, 0, 0, time.UTC)
	fixture.memos.got = current
	fixture.memos.updateErr = domain.NewRevisionConflictError(ports.RecordMemo, "memo-x", current.UpdatedAt)
	response := request(fixture, http.MethodPatch, "/v1/memos/memo-x",
		`{"expected_updated_at":"2026-11-28T09:00:00Z","body":"mine"}`, nil)
	if response.Code != http.StatusConflict {
		t.Fatalf("stale patch = %d %s", response.Code, response.Body.String())
	}
	envelope := memoErrorEnvelope(t, response.Body.Bytes())
	memo, _ := envelope["memo"].(map[string]any)
	if envelope["code"] != "conflict" || envelope["current_revision"] != "2026-11-28T09:05:00Z" ||
		memo["title"] != "Theirs" || memo["body"] != "body of Theirs" || memo["updated_at"] != "2026-11-28T09:05:00Z" {
		t.Fatalf("conflict envelope = %v", envelope)
	}
	if envelope["problem"] != nil {
		t.Fatalf("stale revision carries problem: %v", envelope)
	}

	// A failed re-read still answers 409, just without the memo.
	fixture.memos.getErr = errors.New("disk gone")
	response = request(fixture, http.MethodPatch, "/v1/memos/memo-x",
		`{"expected_updated_at":"2026-11-28T09:00:00Z","body":"mine"}`, nil)
	envelope = memoErrorEnvelope(t, response.Body.Bytes())
	if response.Code != http.StatusConflict || envelope["current_revision"] != "2026-11-28T09:05:00Z" {
		t.Fatalf("re-read failure = %d %v", response.Code, envelope)
	}
	if _, ok := envelope["memo"]; ok {
		t.Fatalf("re-read failure carries memo: %v", envelope)
	}
}

// TestMemoProblemFileConflict reuses the ideas problem detail: a data-dir
// relative path with forward slashes and no current_revision.
func TestMemoProblemFileConflict(t *testing.T) {
	fixture := newFixture(t)
	problem := &domain.ProblemError{
		Path: "C:/brain-data/projects/brain/memos/memo-x.md", Kind: ports.RecordMemo, Reason: "git conflict markers",
	}
	fixture.memos.getErr = fmt.Errorf("fsstore: memo %q: %w", "memo-x", problem)
	fixture.memos.updateErr = problem
	fixture.memos.trashErr = problem
	for _, call := range [][3]string{
		{http.MethodGet, "", ""},
		{http.MethodPatch, `{"expected_updated_at":"2026-11-28T09:00:00Z","title":"x"}`, ""},
		{http.MethodDelete, "", ""},
	} {
		response := request(fixture, call[0], "/v1/memos/memo-x", call[1], nil)
		if response.Code != http.StatusConflict {
			t.Fatalf("%s problem = %d %s", call[0], response.Code, response.Body.String())
		}
		envelope := memoErrorEnvelope(t, response.Body.Bytes())
		detail, _ := envelope["problem"].(map[string]any)
		if envelope["code"] != "conflict" || detail["path"] != "projects/brain/memos/memo-x.md" ||
			detail["reason"] != "git conflict markers" || envelope["current_revision"] != nil || envelope["memo"] != nil {
			t.Fatalf("%s problem envelope = %v", call[0], envelope)
		}
	}
}

func TestMemosUnavailableAndUnsupported(t *testing.T) {
	fixture := newFixture(t)
	fixture.memos.listErr = fmt.Errorf("%w: server mode", domain.ErrUnsupported)
	if response := request(fixture, http.MethodGet, "/v1/memos", "", nil); response.Code != http.StatusBadRequest ||
		memoErrorEnvelope(t, response.Body.Bytes())["code"] != "unsupported" {
		t.Fatalf("unsupported = %d %s", response.Code, response.Body.String())
	}
	fixture.handler.opts.Memos = nil
	if response := request(fixture, http.MethodGet, "/v1/memos", "", nil); response.Code != http.StatusInternalServerError {
		t.Fatalf("unwired = %d", response.Code)
	}
}

// TestMemoRoutesEndToEnd drives the real app and file store: create with the
// personal confirmation, a stale PATCH that returns the stored memo, trash and
// restore.
func TestMemoRoutesEndToEnd(t *testing.T) {
	store, err := fsstore.New(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.New: %v", err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	service := app.New(cfg, app.Dependencies{Store: store})
	fixture := newFixture(t)
	fixture.handler.opts.Memos = service

	response := request(fixture, http.MethodPost, "/v1/memos", `{"body":"first"}`, nil)
	if response.Code != http.StatusBadRequest ||
		!strings.Contains(response.Body.String(), "memo.project: personal project does not exist; confirm creation") {
		t.Fatalf("unconfirmed personal = %d %s", response.Code, response.Body.String())
	}
	response = request(fixture, http.MethodPost, "/v1/memos", `{"body":"first","create_personal":true}`, func(r *http.Request) {
		r.Header.Set("X-Brain-Client", "desktop")
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", response.Code, response.Body.String())
	}
	created, _ := decodeIdeaJSON(t, response.Body.Bytes())["memo"].(map[string]any)
	id, _ := created["id"].(string)
	revision, _ := created["updated_at"].(string)
	if created["project_id"] != "personal" || created["source"] != "desktop" || created["author"] != "human" || id == "" {
		t.Fatalf("created = %v", created)
	}

	fresh := fmt.Sprintf(`{"expected_updated_at":%q,"body":"second"}`, revision)
	if response := request(fixture, http.MethodPatch, "/v1/memos/"+id, fresh, nil); response.Code != http.StatusOK {
		t.Fatalf("fresh patch = %d %s", response.Code, response.Body.String())
	}
	stale := `{"expected_updated_at":"2020-01-01T00:00:00Z","body":"third"}`
	response = request(fixture, http.MethodPatch, "/v1/memos/"+id, stale, nil)
	envelope := memoErrorEnvelope(t, response.Body.Bytes())
	memo, _ := envelope["memo"].(map[string]any)
	if response.Code != http.StatusConflict || memo["body"] != "second" || envelope["current_revision"] == nil {
		t.Fatalf("stale patch = %d %v", response.Code, envelope)
	}

	if response := request(fixture, http.MethodDelete, "/v1/memos/"+id, "", nil); response.Code != http.StatusNoContent {
		t.Fatalf("trash = %d %s", response.Code, response.Body.String())
	}
	if response := request(fixture, http.MethodGet, "/v1/memos/"+id, "", nil); response.Code != http.StatusNotFound {
		t.Fatalf("get trashed = %d", response.Code)
	}
	response = request(fixture, http.MethodGet, "/v1/memos?status=trashed", "", nil)
	if items, _ := decodeIdeaJSON(t, response.Body.Bytes())["items"].([]any); response.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("trashed list = %d %s", response.Code, response.Body.String())
	}
	if response := request(fixture, http.MethodPost, "/v1/memos/"+id+"/restore", "", nil); response.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", response.Code, response.Body.String())
	}
	response = request(fixture, http.MethodGet, "/v1/memos", "", nil)
	if items, _ := decodeIdeaJSON(t, response.Body.Bytes())["items"].([]any); response.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("active list = %d %s", response.Code, response.Body.String())
	}
}

// TestMemoSchemaRequiresBody pins that every memo response carries body: the
// Memo schema lists it as required, and a memo whose body is empty (a
// title-only memo) still serializes the key on a list page and a single read.
func TestMemoSchemaRequiresBody(t *testing.T) {
	// Arrange
	raw, err := os.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Required []string `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	fixture := newFixture(t)
	titleOnly := testMemo("memo-2026-11-28-title-only-01abc", "Title only")
	titleOnly.Body = ""
	fixture.memos.list = app.MemoListResult{Memos: []domain.Memo{titleOnly}, Total: 1}
	fixture.memos.got = titleOnly

	// Act
	list := request(fixture, http.MethodGet, "/v1/memos", "", nil)
	get := request(fixture, http.MethodGet, "/v1/memos/"+titleOnly.ID, "", nil)

	// Assert
	required := false
	for _, field := range document.Components.Schemas["Memo"].Required {
		required = required || field == "body"
	}
	if !required {
		t.Fatalf("openapi Memo.required lacks body")
	}
	items, _ := decodeIdeaJSON(t, list.Body.Bytes())["items"].([]any)
	row, _ := items[0].(map[string]any)
	if _, ok := row["body"]; !ok {
		t.Fatalf("list row lacks body: %v", row)
	}
	memo, _ := decodeIdeaJSON(t, get.Body.Bytes())["memo"].(map[string]any)
	if _, ok := memo["body"]; !ok {
		t.Fatalf("get memo lacks body: %v", memo)
	}
}
