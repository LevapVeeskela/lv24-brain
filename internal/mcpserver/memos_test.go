package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// memoFake is a Backend plus MemoBackend backed by a map. It records every
// call so a refused write can be shown never to reach it.
type memoFake struct {
	fakeBackend
	memos    map[string]domain.Memo
	adds     []MemoAddInput
	updates  []MemoUpdateInput
	trashed  []string
	restored []string
	lists    []MemoListQuery
	clock    time.Time
}

func newMemoFake() *memoFake {
	return &memoFake{
		memos: map[string]domain.Memo{},
		clock: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
	}
}

func (f *memoFake) writes() int {
	return len(f.adds) + len(f.updates) + len(f.trashed) + len(f.restored)
}

func (f *memoFake) AddMemo(_ context.Context, in MemoAddInput) (domain.Memo, error) {
	f.adds = append(f.adds, in)
	if in.ProjectID == "" && !in.CreatePersonal {
		return domain.Memo{}, domain.NewValidationError("memo.project", "personal project does not exist; confirm creation")
	}
	memo := domain.Memo{
		ID: "memo-1", ProjectID: "alpha", Title: in.Title, Body: in.Body,
		Author: domain.MemoAuthorAgent, UpdatedBy: domain.MemoAuthorAgent,
		Harness: in.Harness, Source: domain.MemoSourceMCP, Pinned: in.Pinned,
		Links:     domain.MemoLinks{Idea: in.IdeaID, Record: in.RecordID},
		CreatedAt: f.clock, UpdatedAt: f.clock,
	}
	f.memos[memo.ID] = memo
	return memo, nil
}

func (f *memoFake) ListMemos(_ context.Context, in MemoListQuery) (MemoList, error) {
	f.lists = append(f.lists, in)
	ids := make([]string, 0, len(f.memos))
	for id := range f.memos {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := MemoList{Total: len(ids)}
	for _, id := range ids {
		out.Memos = append(out.Memos, f.memos[id])
	}
	out.Problems = []MemoProblem{{Path: "projects/alpha/memos/bad.md", Kind: "memo", Reason: "conflict markers"}}
	return out, nil
}

const (
	memoProblemID  = "memo-problem"
	memoHumanID    = "memo-human"
	memoOtherProID = "memo-beta"
)

func (f *memoFake) GetMemo(_ context.Context, id string) (domain.Memo, error) {
	switch id {
	case memoProblemID:
		return domain.Memo{}, fmt.Errorf("fsstore: memo %q: %w", id, &domain.ProblemError{
			Path: `C:\data\projects\alpha\memos\` + id + ".md", Kind: "memo", Reason: "git conflict markers",
		})
	case memoHumanID:
		return domain.Memo{ID: id, ProjectID: "alpha", Title: "mine", Body: "secret body",
			Author: domain.MemoAuthorHuman, UpdatedBy: domain.MemoAuthorHuman, UpdatedAt: f.clock}, nil
	case memoOtherProID:
		return domain.Memo{ID: id, ProjectID: "beta", Title: "elsewhere", Author: domain.MemoAuthorAgent, UpdatedAt: f.clock}, nil
	}
	memo, ok := f.memos[id]
	if !ok {
		return domain.Memo{}, fmt.Errorf("memo %q: %w", id, domain.ErrNotFound)
	}
	return memo, nil
}

func (f *memoFake) UpdateMemo(_ context.Context, in MemoUpdateInput) (domain.Memo, error) {
	f.updates = append(f.updates, in)
	memo, err := f.GetMemo(context.Background(), in.ID)
	if err != nil {
		return domain.Memo{}, err
	}
	if memo.Author == domain.MemoAuthorHuman && in.ExpectedUpdatedAt.IsZero() {
		return domain.Memo{}, domain.NewValidationError("memo.expected_updated_at", "required to edit a human memo")
	}
	if !in.ExpectedUpdatedAt.IsZero() && !in.ExpectedUpdatedAt.Equal(memo.UpdatedAt) {
		return domain.Memo{}, domain.NewRevisionConflictError("memo", in.ID, memo.UpdatedAt)
	}
	if in.Title != nil {
		memo.Title = *in.Title
	}
	if in.Body != nil {
		memo.Body = *in.Body
	}
	if in.Pinned != nil {
		memo.Pinned = *in.Pinned
	}
	memo.UpdatedBy = domain.MemoAuthorAgent
	memo.UpdatedAt = memo.UpdatedAt.Add(time.Minute)
	f.memos[memo.ID] = memo
	return memo, nil
}

func (f *memoFake) TrashMemo(_ context.Context, _, id string) (domain.Memo, error) {
	f.trashed = append(f.trashed, id)
	memo, err := f.GetMemo(context.Background(), id)
	if err != nil {
		return domain.Memo{}, err
	}
	delete(f.memos, id)
	return memo, nil
}

func (f *memoFake) RestoreMemo(_ context.Context, _, id string) (domain.Memo, error) {
	f.restored = append(f.restored, id)
	return domain.Memo{ID: id, ProjectID: "alpha", Title: "back", Author: domain.MemoAuthorAgent, UpdatedAt: f.clock}, nil
}

func memoRow(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	if result["isError"] != false {
		t.Fatalf("unexpected refusal: %v", result)
	}
	row, ok := structured(t, result)["memo"].(map[string]any)
	if !ok {
		t.Fatalf("structured content has no memo row: %v", result["structuredContent"])
	}
	return row
}

func TestMemoReadOnlyRefusesWrites(t *testing.T) {
	backend := newMemoFake()
	names := policyTools(t, backend, Policy{ReadOnly: true})
	if !names["brain_memo"] {
		t.Fatal("a read-only server dropped brain_memo")
	}
	for _, args := range []string{
		`{"action":"add","title":"x"}`,
		`{"action":"update","id":"memo-1","title":"y"}`,
		`{"action":"rm","id":"memo-1"}`,
		`{"action":"restore","id":"memo-1"}`,
		`{"action":"pin","id":"memo-1"}`,
		`{"action":"unpin","id":"memo-1"}`,
		`{"action":" PIN ","id":"memo-1"}`,
	} {
		result := policyCall(t, backend, Policy{ReadOnly: true}, "brain_memo", args)
		if result["isError"] != true || structured(t, result)["code"] != RefusalUnsupported {
			t.Fatalf("%s was not refused: %v", args, result)
		}
	}
	if backend.writes() != 0 {
		t.Fatalf("a read-only refusal reached the backend: %+v", backend)
	}
	for _, args := range []string{`{"action":"list"}`, `{"action":"get","id":"memo-human"}`} {
		if result := policyCall(t, backend, Policy{ReadOnly: true}, "brain_memo", args); result["isError"] != false {
			t.Fatalf("read-only %s = %v", args, result)
		}
	}
}

func TestMemoRoundTripAddGetUpdate(t *testing.T) {
	backend := newMemoFake()

	added := memoRow(t, toolCall(t, backend, "brain_memo",
		`{"action":"add","project":"alpha","title":"Plan","body":"first draft","idea":"idea-alpha-1","harness":"opencode","pinned":true}`))
	if added["author"] != "agent" || added["source"] != "mcp" || added["harness"] != "opencode" || added["pinned"] != true {
		t.Fatalf("added row = %v", added)
	}
	if len(backend.adds) != 1 || backend.adds[0].ProjectID != "alpha" || backend.adds[0].IdeaID != "idea-alpha-1" {
		t.Fatalf("add input = %+v", backend.adds)
	}

	got := memoRow(t, toolCall(t, backend, "brain_memo", `{"action":"get","id":"memo-1"}`))
	if got["body"] != "first draft" || got["title"] != "Plan" {
		t.Fatalf("get row = %v", got)
	}

	updated := memoRow(t, toolCall(t, backend, "brain_memo", `{"action":"update","id":"memo-1","body":"second draft"}`))
	if updated["body"] != "second draft" || updated["updated_by"] != "agent" || updated["title"] != "Plan" {
		t.Fatalf("updated row = %v", updated)
	}
	if backend.updates[0].Title != nil || backend.updates[0].Body == nil {
		t.Fatalf("update input = %+v", backend.updates[0])
	}

	unpinned := memoRow(t, toolCall(t, backend, "brain_memo", `{"action":"unpin","id":"memo-1"}`))
	if unpinned["pinned"] != false {
		t.Fatalf("unpin row = %v", unpinned)
	}
	if last := backend.updates[len(backend.updates)-1]; last.Pinned == nil || *last.Pinned {
		t.Fatalf("unpin input = %+v", last)
	}

	out := structured(t, toolCall(t, backend, "brain_memo", `{"action":"list","pinned":false}`))
	rows := out["memos"].([]any)
	if len(rows) != 1 || out["total"] != float64(1) {
		t.Fatalf("list = %v", out)
	}
	if _, hasBody := rows[0].(map[string]any)["body"]; hasBody {
		t.Fatalf("list row carries a body: %v", rows[0])
	}
	if len(out["problems"].([]any)) != 1 {
		t.Fatalf("problems = %v", out["problems"])
	}
	if pin := backend.lists[0].Pinned; pin == nil || *pin {
		t.Fatalf("pinned filter = %v", pin)
	}

	rm := structured(t, toolCall(t, backend, "brain_memo", `{"action":"rm","id":"memo-1"}`))
	if rm["id"] != "memo-1" || rm["trashed"] != true {
		t.Fatalf("rm = %v", rm)
	}
	if got := toolCall(t, backend, "brain_memo", `{"action":"restore","id":"memo-1","project":"alpha"}`); got["isError"] != false {
		t.Fatalf("restore = %v", got)
	}
}

func TestMemoRefusals(t *testing.T) {
	backend := newMemoFake()

	// A human memo needs the revision the caller read; the arg passes through.
	missing := toolCall(t, backend, "brain_memo", `{"action":"update","id":"memo-human","body":"x"}`)
	if missing["isError"] != true || structured(t, missing)["code"] != RefusalInvalidArguments {
		t.Fatalf("blind human edit = %v", missing)
	}
	stale := toolCall(t, backend, "brain_memo",
		`{"action":"update","id":"memo-human","body":"x","expected_updated_at":"2020-01-01T00:00:00Z"}`)
	refusal := structured(t, stale)
	if stale["isError"] != true || refusal["code"] != RefusalConflict || refusal["retryable"] != true {
		t.Fatalf("stale edit = %v", stale)
	}
	if try, _ := refusal["try_instead"].(string); !strings.Contains(try, "action=get") ||
		!strings.Contains(refusal["message"].(string), "2026-11-28T10:00:00Z") {
		t.Fatalf("conflict hint = %v", refusal)
	}
	fresh := toolCall(t, backend, "brain_memo",
		`{"action":"pin","id":"memo-human","expected_updated_at":"2026-11-28T10:00:00Z"}`)
	if memoRow(t, fresh)["pinned"] != true {
		t.Fatalf("fresh pin = %v", fresh)
	}
	if bad := toolCall(t, backend, "brain_memo",
		`{"action":"pin","id":"memo-human","expected_updated_at":"yesterday"}`); bad["isError"] != true {
		t.Fatalf("malformed revision accepted: %v", bad)
	}

	// The personal project is never created implicitly.
	noPersonal := toolCall(t, backend, "brain_memo", `{"action":"add","title":"x"}`)
	if noPersonal["isError"] != true || !strings.Contains(structured(t, noPersonal)["try_instead"].(string), "create_personal") {
		t.Fatalf("personal add = %v", noPersonal)
	}
	if ok := toolCall(t, backend, "brain_memo", `{"action":"add","title":"x","create_personal":true}`); ok["isError"] != false {
		t.Fatalf("confirmed personal add = %v", ok)
	}

	// A problem file is a non-retryable conflict with no machine path.
	problem := toolCall(t, backend, "brain_memo", `{"action":"get","id":"`+memoProblemID+`"}`)
	refusal = structured(t, problem)
	if refusal["code"] != RefusalConflict || refusal["retryable"] != false ||
		!strings.Contains(refusal["try_instead"].(string), "resolve the file in git") {
		t.Fatalf("problem refusal = %v", refusal)
	}
	out := textOf(t, problem) + refusal["message"].(string)
	if strings.Contains(out, `C:\`) || !strings.Contains(out, "projects/alpha/memos/"+memoProblemID+".md") {
		t.Fatalf("problem refusal path = %q", out)
	}

	// An unknown id points at the tool, never an empty result.
	notFound := structured(t, toolCall(t, backend, "brain_memo", `{"action":"get","id":"memo-404"}`))
	if notFound["code"] != RefusalNotFound || !strings.Contains(notFound["try_instead"].(string), "brain_memo") {
		t.Fatalf("not found = %v", notFound)
	}
	if unknown := toolCall(t, backend, "brain_memo", `{"action":"purge","id":"memo-1"}`); unknown["isError"] != true {
		t.Fatalf("purge accepted: %v", unknown)
	}
}

func TestMemoWriteScope(t *testing.T) {
	backend := newMemoFake()
	policy := Policy{RestrictWrites: true, DefaultProject: "alpha"}
	for _, args := range []string{
		`{"action":"update","id":"` + memoOtherProID + `","title":"y"}`,
		`{"action":"rm","id":"` + memoOtherProID + `"}`,
	} {
		if bad := policyCall(t, backend, policy, "brain_memo", args); bad["isError"] != true {
			t.Fatalf("write outside the default project: %s = %v", args, bad)
		}
	}
	limited := Policy{Projects: []string{"alpha"}}
	if bad := policyCall(t, backend, limited, "brain_memo", `{"action":"get","id":"`+memoOtherProID+`"}`); bad["isError"] != true {
		t.Fatalf("read outside the allowlist = %v", bad)
	}
	if backend.writes() != 0 {
		t.Fatalf("a refused write reached the backend: %+v", backend)
	}
}

func TestBrainMemoCatalogue(t *testing.T) {
	spec := findSpec(t, Catalog("test-version", DefaultProfile()), "brain_memo")
	if spec.Annotations.ReadOnlyHint || spec.Annotations.DestructiveHint {
		t.Fatalf("annotations = %+v", spec.Annotations)
	}
	actions := spec.InputSchema["properties"].(map[string]any)["action"].(map[string]any)["enum"].([]string)
	if slices.Contains(actions, "purge") {
		t.Fatalf("purge is exposed over MCP: %v", actions)
	}
	if !slices.Equal(spec.ReadActions, []string{"list", "get"}) {
		t.Fatalf("read actions = %v", spec.ReadActions)
	}
}

// TestEveryDispatchedActionIsListed ties each mixed tool's dispatch table to
// its action lists: a dispatched action missing from read or write would slip
// past the read-only guard, and a listed action without a handler would be
// advertised but unusable. Both tools dispatch through a map, so the test
// enumerates the real handlers instead of searching source text.
func TestEveryDispatchedActionIsListed(t *testing.T) {
	cases := []struct {
		tool       string
		dispatched []string
		read       []string
		write      []string
		schema     []string
	}{
		{"brain_idea", mapKeys(ideaDispatch), ideaReadActions, ideaWriteActions, ideaActions},
		{"brain_memo", mapKeys(memoDispatch), memoReadActions, memoWriteActions, memoActions},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			listed := append(slices.Clone(tc.read), tc.write...)
			for _, action := range tc.dispatched {
				if !slices.Contains(listed, action) {
					t.Errorf("dispatched action %q is in neither the read nor the write list", action)
				}
			}
			for _, action := range listed {
				if !slices.Contains(tc.dispatched, action) {
					t.Errorf("listed action %q has no handler", action)
				}
			}
			for _, action := range tc.read {
				if slices.Contains(tc.write, action) {
					t.Errorf("action %q is both read and write", action)
				}
			}
			if got, want := slices.Sorted(slices.Values(listed)), slices.Sorted(slices.Values(tc.schema)); !slices.Equal(got, want) {
				t.Errorf("schema actions %v differ from read+write %v", want, got)
			}
			spec := findSpec(t, Catalog("test-version", DefaultProfile()), tc.tool)
			if !slices.Equal(spec.ReadActions, tc.read) || !slices.Equal(spec.WriteActions, tc.write) {
				t.Errorf("catalogue lists %v / %v", spec.ReadActions, spec.WriteActions)
			}
		})
	}
}

func mapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

// TestMemoAddWithoutProjectUnderWriteScopeHintsProject pins the refusal hint:
// with the write scope bound to the checkout's project, an add without a
// project targets personal and is refused, and the hint names the project
// argument that would make the same call succeed.
func TestMemoAddWithoutProjectUnderWriteScopeHintsProject(t *testing.T) {
	// Arrange
	backend := newMemoFake()
	policy := Policy{RestrictWrites: true, DefaultProject: "alpha"}

	// Act
	refused := policyCall(t, backend, policy, "brain_memo", `{"action":"add","body":"loose thought"}`)

	// Assert
	if refused["isError"] != true {
		t.Fatalf("add outside the write scope accepted: %v", refused)
	}
	refusal := structured(t, refused)
	try, _ := refusal["try_instead"].(string)
	if !strings.Contains(try, `project="alpha"`) {
		t.Fatalf("try_instead = %q, want a hint to pass project=\"alpha\"", try)
	}
	if backend.writes() != 0 {
		t.Fatalf("a refused add reached the backend")
	}
}

// TestCapabilitiesAdvertiseMemos pins the memos feature flag: it mirrors
// ideas, true on the native profile that serves brain_memo.
func TestCapabilitiesAdvertiseMemos(t *testing.T) {
	capabilities := CapabilityReport("test-version", DefaultProfile(), Policy{})
	if capabilities.Features["memos"] != true || capabilities.Features["ideas"] != true {
		t.Fatalf("features = %v, want ideas and memos true", capabilities.Features)
	}
}
