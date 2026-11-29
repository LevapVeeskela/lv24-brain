package fsstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func memoID(slug string) string {
	return domain.NewRecordID(ports.RecordMemo, time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC), slug, ideaULID)
}

func seedMemo(t *testing.T, store *Store, memo domain.Memo) domain.Memo {
	t.Helper()
	if memo.ProjectID == "" {
		memo.ProjectID = seedProject(t, store).ID
	}
	if memo.Author == "" {
		memo.Author = domain.MemoAuthorHuman
	}
	if memo.Source == "" {
		memo.Source = domain.MemoSourceDesktop
	}
	stored, err := store.AppendMemo(context.Background(), memo)
	if err != nil {
		t.Fatalf("AppendMemo: %v", err)
	}
	return stored
}

func memoPath(store *Store, projectID, id string) string {
	return filepath.Join(store.Root(), "projects", projectID, "memos", id+".md")
}

func TestAppendListGetMemo(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	input := domain.Memo{
		ProjectID: project.ID,
		Body:      "Цены на тарифы\n\nTiered pricing per seat.\n",
		Author:    domain.MemoAuthorAgent,
		Harness:   "opencode",
		Source:    domain.MemoSourceMCP,
		Links: domain.MemoLinks{
			Idea:   ideaID("2026-11-26", "pricing"),
			Record: "decision-2026-11-28-pricing-" + ideaULID,
		},
		Pinned: true,
	}

	// Act
	stored, err := store.AppendMemo(ctx, input)

	// Assert
	if err != nil {
		t.Fatalf("AppendMemo: %v", err)
	}
	if !domain.IsRecordID(ports.RecordMemo, stored.ID) || !strings.HasPrefix(stored.ID, "memo-2026-11-05-tseny-na-tarify-") {
		t.Fatalf("allocated id = %q, want memo-<date>-<first-line slug>-<ulid>", stored.ID)
	}
	if !stored.CreatedAt.Equal(testClock) || !stored.UpdatedAt.Equal(testClock) || stored.UpdatedBy != domain.MemoAuthorAgent {
		t.Fatalf("stored timestamps/updated_by = %v %v %q", stored.CreatedAt, stored.UpdatedAt, stored.UpdatedBy)
	}
	raw, err := os.ReadFile(memoPath(store, project.ID, stored.ID))
	if err != nil {
		t.Fatalf("read memo file: %v", err)
	}
	for _, want := range []string{
		"kind: memo", "schema_version: 1", "id: " + stored.ID, "project_id: " + project.ID,
		"author: agent", "harness: opencode", "source: mcp", "links:\n", "idea: " + input.Links.Idea,
		"record: " + input.Links.Record, "pinned: true", "created_at: 2026-11-05T10:30:00Z",
		"updated_at: 2026-11-05T10:30:00Z", "updated_by: agent", "\nTiered pricing per seat.\n",
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("memo file lacks %q:\n%s", want, raw)
		}
	}
	if strings.Contains(string(raw), "title:") {
		t.Fatalf("an empty title must be omitted:\n%s", raw)
	}

	got, err := store.GetMemo(ctx, stored.ID)
	if err != nil {
		t.Fatalf("GetMemo: %v", err)
	}
	if got.Body != "Цены на тарифы\n\nTiered pricing per seat." || got.Links != input.Links || !got.Pinned || got.Harness != "opencode" {
		t.Fatalf("GetMemo = %+v", got)
	}
	items, total, err := store.ListMemos(ctx, ports.MemoFilter{ProjectID: project.ID})
	if err != nil || total != 1 || len(items) != 1 || items[0].ID != stored.ID {
		t.Fatalf("ListMemos = %+v, %d, %v", items, total, err)
	}
	if _, err := store.GetMemo(ctx, memoID("missing")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetMemo(missing) = %v, want ErrNotFound", err)
	}
	if _, err := store.AppendMemo(ctx, domain.Memo{ID: stored.ID, ProjectID: project.ID, Body: "x",
		Author: domain.MemoAuthorHuman, Source: domain.MemoSourceCLI}); !errors.Is(err, domain.ErrTargetExists) {
		t.Fatalf("AppendMemo(existing id) = %v, want ErrTargetExists", err)
	}
	if _, err := store.AppendMemo(ctx, domain.Memo{ProjectID: "unknown", Body: "x",
		Author: domain.MemoAuthorHuman, Source: domain.MemoSourceCLI}); err == nil {
		t.Fatalf("AppendMemo(unregistered project) succeeded")
	}
}

func TestMutateMemoConcurrentWritersOneWins(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	seeded := seedMemo(t, store, domain.Memo{ID: memoID("cas"), Body: "seed"})
	const writers = 12
	start := make(chan struct{})
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for n := 0; n < writers; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			<-start
			_, errs[n] = store.MutateMemo(ctx, seeded.ID, seeded.UpdatedAt, func(memo *domain.Memo) error {
				memo.Body = fmt.Sprintf("writer %d", n)
				memo.UpdatedBy = domain.MemoAuthorAgent
				return nil
			})
		}(n)
	}

	// Act
	close(start)
	wg.Wait()

	// Assert
	wins, conflicts := 0, 0
	for n, err := range errs {
		var conflict *domain.RevisionConflictError
		switch {
		case err == nil:
			wins++
		case errors.As(err, &conflict):
			conflicts++
		default:
			t.Fatalf("writer %d: unexpected error %v", n, err)
		}
	}
	if wins != 1 || conflicts != writers-1 {
		t.Fatalf("wins = %d, conflicts = %d; want 1 and %d", wins, conflicts, writers-1)
	}
	final, err := store.GetMemo(ctx, seeded.ID)
	if err != nil {
		t.Fatalf("GetMemo: %v", err)
	}
	if !final.UpdatedAt.After(seeded.UpdatedAt) || !strings.HasPrefix(final.Body, "writer ") ||
		final.UpdatedBy != domain.MemoAuthorAgent || final.Author != domain.MemoAuthorHuman {
		t.Fatalf("final memo = %+v, want one writer's body, a newer revision and the original author", final)
	}
}

func TestMutateMemoStaleRevisionConflict(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	seeded := seedMemo(t, store, domain.Memo{ID: memoID("stale"), Body: "seed"})
	first, err := store.MutateMemo(ctx, seeded.ID, seeded.UpdatedAt, func(memo *domain.Memo) error {
		memo.Body = "first"
		return nil
	})
	if err != nil {
		t.Fatalf("first MutateMemo: %v", err)
	}
	before, err := os.ReadFile(memoPath(store, seeded.ProjectID, seeded.ID))
	if err != nil {
		t.Fatalf("read memo: %v", err)
	}

	// Act
	_, err = store.MutateMemo(ctx, seeded.ID, seeded.UpdatedAt, func(memo *domain.Memo) error {
		memo.Body = "stale"
		return nil
	})

	// Assert
	var conflict *domain.RevisionConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, domain.ErrConflict) || !conflict.CurrentUpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("stale MutateMemo = %v, want a revision conflict naming %v", err, first.UpdatedAt)
	}
	if !first.UpdatedAt.Equal(seeded.UpdatedAt.Add(time.Second)) {
		t.Fatalf("revision = %v, want stored + 1s under a fixed clock", first.UpdatedAt)
	}
	after, _ := os.ReadFile(memoPath(store, seeded.ProjectID, seeded.ID))
	if !bytes.Equal(before, after) {
		t.Fatalf("a refused write changed the file")
	}
	if _, err := store.MutateMemo(ctx, seeded.ID, time.Time{}, func(memo *domain.Memo) error {
		memo.ProjectID = "elsewhere"
		return nil
	}); err == nil {
		t.Fatalf("MutateMemo moved a memo to another project")
	}
	sentinel := errors.New("abort")
	if _, err := store.MutateMemo(ctx, seeded.ID, time.Time{}, func(*domain.Memo) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("mutate error = %v, want it returned as is", err)
	}
}

func TestTrashRestoreMemo(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	seeded := seedMemo(t, store, domain.Memo{ID: memoID("trash"), Body: "keep me"})
	livePath := memoPath(store, seeded.ProjectID, seeded.ID)
	original, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read memo: %v", err)
	}

	// Act: trash
	if err := store.TrashMemo(ctx, seeded.ProjectID, seeded.ID); err != nil {
		t.Fatalf("TrashMemo: %v", err)
	}

	// Assert: trashed
	trashPath := filepath.Join(store.Root(), "projects", seeded.ProjectID, "trash", "memos", seeded.ID+".md")
	trashed, err := os.ReadFile(trashPath)
	if err != nil || !bytes.Equal(trashed, original) {
		t.Fatalf("trash copy = %q, %v; want the original bytes", trashed, err)
	}
	if _, err := store.GetMemo(ctx, seeded.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetMemo(trashed) = %v, want ErrNotFound", err)
	}
	live, _, _ := store.ListMemos(ctx, ports.MemoFilter{ProjectID: seeded.ProjectID})
	inTrash, total, err := store.ListMemos(ctx, ports.MemoFilter{ProjectID: seeded.ProjectID, Trashed: true})
	if len(live) != 0 || err != nil || total != 1 || len(inTrash) != 1 || inTrash[0].ID != seeded.ID {
		t.Fatalf("live = %+v, trash = %+v (%d, %v)", live, inTrash, total, err)
	}

	// Act/Assert: restore collision is refused and leaves both files untouched
	collision := []byte("---\nkind: memo\n---\nnot overwritten\n")
	if err := os.WriteFile(livePath, collision, 0o644); err != nil {
		t.Fatalf("write collision: %v", err)
	}
	if err := store.RestoreMemo(ctx, seeded.ProjectID, seeded.ID); !errors.Is(err, domain.ErrTargetExists) {
		t.Fatalf("RestoreMemo(collision) = %v, want ErrTargetExists", err)
	}
	if got, _ := os.ReadFile(livePath); !bytes.Equal(got, collision) {
		t.Fatalf("restore collision overwrote the live file: %q", got)
	}
	if got, _ := os.ReadFile(trashPath); !bytes.Equal(got, original) {
		t.Fatalf("restore collision changed the trash copy")
	}

	// Act/Assert: restore succeeds once the name is free
	if err := os.Remove(livePath); err != nil {
		t.Fatalf("remove collision: %v", err)
	}
	if err := store.RestoreMemo(ctx, seeded.ProjectID, seeded.ID); err != nil {
		t.Fatalf("RestoreMemo: %v", err)
	}
	if got, _ := os.ReadFile(livePath); !bytes.Equal(got, original) {
		t.Fatalf("restored bytes differ")
	}
	if _, err := os.Stat(trashPath); !os.IsNotExist(err) {
		t.Fatalf("trash copy still present: %v", err)
	}
	if err := store.RestoreMemo(ctx, seeded.ProjectID, seeded.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("RestoreMemo(not trashed) = %v, want ErrNotFound", err)
	}
	if err := store.TrashMemo(ctx, seeded.ProjectID, memoID("missing")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("TrashMemo(missing) = %v, want ErrNotFound", err)
	}
}

func TestMemoConflictFileIsProblem(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	good := seedMemo(t, store, domain.Memo{ID: memoID("good"), Body: "good"})
	conflictID := memoID("conflicted")
	conflictPath := memoPath(store, good.ProjectID, conflictID)
	conflict := []byte("---\nproject_id: " + good.ProjectID + "\nkind: memo\nid: " + conflictID +
		"\n---\n<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> origin/main\n")
	if err := os.WriteFile(conflictPath, conflict, 0o644); err != nil {
		t.Fatalf("write conflict file: %v", err)
	}
	badYAMLID := memoID("bad-yaml")
	badYAMLPath := memoPath(store, good.ProjectID, badYAMLID)
	badYAML := []byte("---\nkind: memo\nid: [unterminated\n---\nbody\n")
	if err := os.WriteFile(badYAMLPath, badYAML, 0o644); err != nil {
		t.Fatalf("write bad yaml file: %v", err)
	}

	// Act
	items, total, listErr := store.ListMemos(ctx, ports.MemoFilter{ProjectID: good.ProjectID})
	problems, problemsErr := store.Problems(ctx, good.ProjectID)
	_, getErr := store.GetMemo(ctx, conflictID)
	_, mutateErr := store.MutateMemo(ctx, conflictID, time.Time{}, func(memo *domain.Memo) error {
		memo.Body = "overwrite"
		return nil
	})
	trashErr := store.TrashMemo(ctx, good.ProjectID, conflictID)

	// Assert
	if listErr != nil || total != 1 || len(items) != 1 || items[0].ID != good.ID {
		t.Fatalf("ListMemos = %+v, %d, %v; want only the good memo", items, total, listErr)
	}
	if problemsErr != nil {
		t.Fatalf("Problems: %v", problemsErr)
	}
	reasons := map[string]string{}
	for _, problem := range problems {
		if problem.Kind == ports.RecordMemo {
			reasons[problem.Path] = problem.Reason
		}
	}
	if reasons[conflictPath] != "git conflict markers" || reasons[badYAMLPath] == "" || len(reasons) != 2 {
		t.Fatalf("memo problems = %+v", reasons)
	}
	for name, err := range map[string]error{"get": getErr, "mutate": mutateErr, "trash": trashErr} {
		var problem *domain.ProblemError
		if !errors.As(err, &problem) || problem.Kind != ports.RecordMemo {
			t.Fatalf("%s on a conflicted memo = %v, want a memo ProblemError", name, err)
		}
	}
	if got, _ := os.ReadFile(conflictPath); !bytes.Equal(got, conflict) {
		t.Fatalf("the conflicted file was changed")
	}
	if got, _ := os.ReadFile(badYAMLPath); !bytes.Equal(got, badYAML) {
		t.Fatalf("the bad YAML file was changed")
	}
}

func TestListMemosFilterByIdeaAndPinned(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	ideaA := ideaID("2026-11-26", "idea-a")
	ideaB := ideaID("2026-11-26", "idea-b")
	record := "decision-2026-11-28-pricing-" + ideaULID
	memos := []domain.Memo{
		{ID: memoID("a-pinned"), Body: "alpha pinned", Links: domain.MemoLinks{Idea: ideaA}, Pinned: true},
		{ID: memoID("a-plain"), Body: "alpha plain", Links: domain.MemoLinks{Idea: ideaA, Record: record}},
		{ID: memoID("b-pinned"), Body: "beta pinned", Links: domain.MemoLinks{Idea: ideaB}, Pinned: true},
		{ID: memoID("loose"), Title: "Loose Note", Body: "no anchor"},
	}
	for _, memo := range memos {
		memo.ProjectID = project.ID
		seedMemo(t, store, memo)
	}
	pinned, unpinned := true, false

	cases := []struct {
		name   string
		filter ports.MemoFilter
		want   []string
		total  int
	}{
		{name: "all, pinned first", filter: ports.MemoFilter{ProjectID: project.ID},
			want: []string{memoID("a-pinned"), memoID("b-pinned"), memoID("a-plain"), memoID("loose")}, total: 4},
		{name: "idea", filter: ports.MemoFilter{ProjectID: project.ID, IdeaID: ideaA},
			want: []string{memoID("a-pinned"), memoID("a-plain")}, total: 2},
		{name: "idea and pinned", filter: ports.MemoFilter{ProjectID: project.ID, IdeaID: ideaA, Pinned: &pinned},
			want: []string{memoID("a-pinned")}, total: 1},
		{name: "unpinned", filter: ports.MemoFilter{Pinned: &unpinned},
			want: []string{memoID("a-plain"), memoID("loose")}, total: 2},
		{name: "record", filter: ports.MemoFilter{RecordID: record}, want: []string{memoID("a-plain")}, total: 1},
		{name: "query title", filter: ports.MemoFilter{Query: "loose NOTE"}, want: []string{memoID("loose")}, total: 1},
		{name: "query body", filter: ports.MemoFilter{Query: "BETA"}, want: []string{memoID("b-pinned")}, total: 1},
		{name: "page 1", filter: ports.MemoFilter{ProjectID: project.ID, Limit: 3},
			want: []string{memoID("a-pinned"), memoID("b-pinned"), memoID("a-plain")}, total: 4},
		{name: "page 2", filter: ports.MemoFilter{ProjectID: project.ID, Limit: 3, Cursor: "3"},
			want: []string{memoID("loose")}, total: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			items, total, err := store.ListMemos(ctx, tc.filter)

			// Assert
			if err != nil {
				t.Fatalf("ListMemos: %v", err)
			}
			got := make([]string, 0, len(items))
			for _, item := range items {
				got = append(got, item.ID)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") || total != tc.total {
				t.Fatalf("ListMemos = %v (total %d), want %v (total %d)", got, total, tc.want, tc.total)
			}
		})
	}
	if _, _, err := store.ListMemos(ctx, ports.MemoFilter{Cursor: "not-a-cursor"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("ListMemos(bad cursor) = %v, want a validation error", err)
	}
	if _, _, err := store.ListMemos(ctx, ports.MemoFilter{ProjectID: "unknown"}); err == nil {
		t.Fatalf("ListMemos(unregistered project) succeeded")
	}
}

func TestDuplicateMemoIDIsProblem(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"alpha", "beta"} {
		project := domain.Project{ID: id, Name: id, Kind: domain.ProjectKindRepository,
			CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
		if err := store.PutProject(ctx, project); err != nil {
			t.Fatalf("PutProject(%s): %v", id, err)
		}
	}
	dup := seedMemo(t, store, domain.Memo{ID: memoID("dup"), ProjectID: "alpha", Body: "alpha copy"})
	other := seedMemo(t, store, domain.Memo{ID: memoID("other"), ProjectID: "beta", Body: "unique"})
	alphaPath := memoPath(store, "alpha", dup.ID)
	betaPath := memoPath(store, "beta", dup.ID)
	alphaBytes, err := os.ReadFile(alphaPath)
	if err != nil {
		t.Fatalf("read alpha copy: %v", err)
	}
	betaBytes := []byte(strings.Replace(string(alphaBytes), "project_id: alpha", "project_id: beta", 1))
	if err := os.WriteFile(betaPath, betaBytes, 0o644); err != nil {
		t.Fatalf("write beta copy: %v", err)
	}
	const wantReason = "duplicate id in projects alpha, beta"

	// Act
	listed, total, listErr := store.ListMemos(ctx, ports.MemoFilter{})
	alphaProblems, alphaErr := store.Problems(ctx, "alpha")
	betaProblems, betaErr := store.Problems(ctx, "beta")
	_, getErr := store.GetMemo(ctx, dup.ID)
	_, mutateErr := store.MutateMemo(ctx, dup.ID, time.Time{}, func(memo *domain.Memo) error {
		memo.Body = "overwrite"
		return nil
	})
	trashAlphaErr := store.TrashMemo(ctx, "alpha", dup.ID)
	trashBetaErr := store.TrashMemo(ctx, "beta", dup.ID)

	// Assert
	if listErr != nil || total != 1 || len(listed) != 1 || listed[0].ID != other.ID {
		t.Fatalf("ListMemos = %+v (total %d), %v; want only the unique memo", listed, total, listErr)
	}
	for project, problems := range map[string][]Problem{"alpha": alphaProblems, "beta": betaProblems} {
		path := memoPath(store, project, dup.ID)
		found := false
		for _, problem := range problems {
			if problem.Kind == ports.RecordMemo && problem.Path == path && problem.Reason == wantReason {
				found = true
			}
		}
		if !found {
			t.Fatalf("Problems(%s) = %+v, want a %q row for %s", project, problems, wantReason, path)
		}
	}
	if alphaErr != nil || betaErr != nil {
		t.Fatalf("Problems errors: %v, %v", alphaErr, betaErr)
	}
	for name, err := range map[string]error{"get": getErr, "mutate": mutateErr,
		"trash alpha": trashAlphaErr, "trash beta": trashBetaErr} {
		var problem *domain.ProblemError
		if !errors.As(err, &problem) || problem.Kind != ports.RecordMemo || problem.Reason != wantReason {
			t.Fatalf("%s on a duplicated memo = %v, want a memo ProblemError %q", name, err, wantReason)
		}
	}
	if got, _ := os.ReadFile(alphaPath); !bytes.Equal(got, alphaBytes) {
		t.Fatalf("the alpha copy was changed")
	}
	if got, _ := os.ReadFile(betaPath); !bytes.Equal(got, betaBytes) {
		t.Fatalf("the beta copy was changed")
	}
	if _, err := os.Stat(filepath.Join(store.Root(), "projects", "alpha", "trash", "memos")); !os.IsNotExist(err) {
		t.Fatalf("a duplicated memo reached the trash: %v", err)
	}
}

func TestRecordIDKindsHaveDirectories(t *testing.T) {
	for _, kind := range ports.RecordIDKinds() {
		if dir, ok := recordKindDirs[kind]; !ok || dir == "" {
			t.Fatalf("record kind %q has no recordKindDirs directory", kind)
		}
	}
}

// TestAppendMemoRefusesIDDateMismatch pins the id rule: the date part of a
// caller-supplied id must be the UTC date of created_at. A mismatch is a
// validation error and nothing is written; the id is never regenerated, so a
// pinned id (an import) cannot silently change.
func TestAppendMemoRefusesIDDateMismatch(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	project := seedProject(t, store)
	id := memoID("dated") // memo-2026-11-28-...
	memo := domain.Memo{
		ID: id, ProjectID: project.ID, Body: "dated", Author: domain.MemoAuthorHuman,
		Source: domain.MemoSourceCLI, CreatedAt: time.Date(2026, 11, 29, 0, 30, 0, 0, time.UTC),
	}

	// Act
	_, err := store.AppendMemo(context.Background(), memo)

	// Assert
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != "memo.id" || !strings.Contains(validation.Message, "2026-11-29") {
		t.Fatalf("AppendMemo = %v, want a memo.id validation error naming 2026-11-29", err)
	}
	if _, statErr := os.Stat(memoPath(store, project.ID, id)); !os.IsNotExist(statErr) {
		t.Fatalf("a mismatched id was written: %v", statErr)
	}
	memo.CreatedAt = time.Date(2026, 11, 28, 23, 59, 0, 0, time.UTC)
	if _, err := store.AppendMemo(context.Background(), memo); err != nil {
		t.Fatalf("AppendMemo(matching date) = %v", err)
	}
}

// TestMemoFileKindIsRequired pins the kind check of readMemoFile: a memo file
// without a kind, or with another kind, is a problem row, never a memo.
func TestMemoFileKindIsRequired(t *testing.T) {
	for name, kindLine := range map[string]string{"missing": "", "other": "kind: note\n"} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			store := newTestStore(t)
			project := seedProject(t, store)
			id := memoID("kindless")
			path := memoPath(store, project.ID, id)
			raw := "---\nproject_id: " + project.ID + "\n" + kindLine +
				"updated_at: 2026-11-28T10:00:00Z\nschema_version: 1\nid: " + id +
				"\nauthor: human\nsource: cli\npinned: false\ncreated_at: 2026-11-28T10:00:00Z\nupdated_by: human\n---\nbody\n"
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("create memos dir: %v", err)
			}
			if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
				t.Fatalf("write memo: %v", err)
			}

			// Act
			_, err := store.GetMemo(context.Background(), id)

			// Assert
			var problem *domain.ProblemError
			if !errors.As(err, &problem) || !strings.Contains(problem.Reason, "kind") {
				t.Fatalf("GetMemo = %v, want a kind ProblemError", err)
			}
		})
	}
}

// TestTrashedMemoListingKeepsNewestCopy pins the trash dedupe: a memo trashed
// twice has <id>.md and <id>-2.md in the trash. The listing shows the id once,
// as the most recent trash copy (the highest suffix), and restore brings back
// that same copy.
func TestTrashedMemoListingKeepsNewestCopy(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	seeded := seedMemo(t, store, domain.Memo{ID: memoID("twice"), Body: "old copy"})
	if err := store.TrashMemo(ctx, seeded.ProjectID, seeded.ID); err != nil {
		t.Fatalf("TrashMemo: %v", err)
	}
	trashDirPath := filepath.Join(store.Root(), "projects", seeded.ProjectID, "trash", "memos")
	older, err := os.ReadFile(filepath.Join(trashDirPath, seeded.ID+".md"))
	if err != nil {
		t.Fatalf("read trash copy: %v", err)
	}
	newer := strings.Replace(string(older), "old copy", "new copy", 1)
	if err := os.WriteFile(filepath.Join(trashDirPath, seeded.ID+"-2.md"), []byte(newer), 0o644); err != nil {
		t.Fatalf("write second trash copy: %v", err)
	}

	// Act
	listed, total, listErr := store.ListMemos(ctx, ports.MemoFilter{ProjectID: seeded.ProjectID, Trashed: true})
	restoreErr := store.RestoreMemo(ctx, seeded.ProjectID, seeded.ID)

	// Assert
	if listErr != nil || total != 1 || len(listed) != 1 || listed[0].Body != "new copy" {
		t.Fatalf("trash listing = %+v (%d, %v), want the id once as the newest copy", listed, total, listErr)
	}
	if restoreErr != nil {
		t.Fatalf("RestoreMemo: %v", restoreErr)
	}
	if restored, err := store.GetMemo(ctx, seeded.ID); err != nil || restored.Body != "new copy" {
		t.Fatalf("restored = %+v, %v; want the newest copy", restored, err)
	}
	if left, _, _ := store.ListMemos(ctx, ports.MemoFilter{ProjectID: seeded.ProjectID, Trashed: true}); len(left) != 1 || left[0].Body != "old copy" {
		t.Fatalf("trash after restore = %+v, want the older copy", left)
	}
}
