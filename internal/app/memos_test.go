package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// fakeSecret joins parts so no real-looking credential appears in the source.
func fakeSecret(parts ...string) string { return strings.Join(parts, "") }

var (
	memoFakeGitHubToken  = fakeSecret("ghp_", "0123456789abcdefghijklmnopqrstuvwxyzAB")
	memoFakeAWSKey       = fakeSecret("AKIA", "ABCDEFGHIJKLMNOP")
	memoFakeGitHubToken2 = fakeSecret("ghp_", "ZYXWVUTSRQPONMLKJIHGFEDCBA9876543210zy")
	memoFakeAWSKey2      = fakeSecret("AKIA", "QRSTUVWXYZABCDEF")
)

func (f *ideaIndexFixture) addMemo(t *testing.T, input app.MemoInput) domain.Memo {
	t.Helper()
	if input.Author == "" {
		input.Author = domain.MemoAuthorHuman
	}
	if input.Source == "" {
		input.Source = string(domain.MemoSourceCLI)
	}
	memo, err := f.app.AddMemo(context.Background(), input)
	if err != nil {
		t.Fatalf("AddMemo: %v", err)
	}
	return memo
}

// memoFilesText concatenates every memo file under the data directory, live
// and trashed, so a test can assert what reached disk.
func memoFilesText(t *testing.T, dataDir string) string {
	t.Helper()
	var builder strings.Builder
	err := filepath.WalkDir(filepath.Join(dataDir, "projects"), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "memo-") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		builder.Write(raw)
		return nil
	})
	if err != nil {
		t.Fatalf("walk memo files: %v", err)
	}
	return builder.String()
}

func assertNoMemoSecrets(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Fatalf("%s contains a secret %q...", label, secret[:4])
		}
	}
}

// Title and body are redacted before the store sees them, on add and on
// update, so a pasted credential never reaches disk or the returned memo.
func TestMemoRedactsOnAddAndUpdate(t *testing.T) {
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	memo := fixture.addMemo(t, app.MemoInput{
		ProjectID: "p1",
		Title:     "keys " + memoFakeAWSKey,
		Body:      "deploy token " + memoFakeGitHubToken + " and " + memoFakeAWSKey,
	})
	assertNoMemoSecrets(t, "added memo", memo.Title+memo.Body, memoFakeGitHubToken, memoFakeAWSKey)
	onDisk := memoFilesText(t, fixture.dataDir)
	if onDisk == "" {
		t.Fatal("no memo file was written")
	}
	assertNoMemoSecrets(t, "memo file after add", onDisk, memoFakeGitHubToken, memoFakeAWSKey)
	if !strings.Contains(onDisk, "[redacted]") {
		t.Fatalf("memo file has no redaction marker:\n%s", onDisk)
	}

	title := "rotated " + memoFakeAWSKey2
	body := "new token " + memoFakeGitHubToken2
	updated, err := fixture.app.UpdateMemo(ctx, app.MemoUpdateInput{
		ID: memo.ID, ExpectedUpdatedAt: memo.UpdatedAt,
		Title: &title, Body: &body, Author: domain.MemoAuthorHuman,
	})
	if err != nil {
		t.Fatalf("UpdateMemo: %v", err)
	}
	assertNoMemoSecrets(t, "updated memo", updated.Title+updated.Body, memoFakeGitHubToken2, memoFakeAWSKey2)
	assertNoMemoSecrets(t, "memo file after update", memoFilesText(t, fixture.dataDir),
		memoFakeGitHubToken, memoFakeAWSKey, memoFakeGitHubToken2, memoFakeAWSKey2)
}

// An agent may edit a human memo only with the revision it read: no blind
// overwrite. With the revision it succeeds and the memo records the agent as
// the last writer; a stale revision is a typed conflict.
func TestAgentCannotBlindEditHumanMemo(t *testing.T) {
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	memo := fixture.addMemo(t, app.MemoInput{ProjectID: "p1", Body: "human pricing thoughts"})

	body := "agent rewrite"
	_, err := fixture.app.UpdateMemo(ctx, app.MemoUpdateInput{ID: memo.ID, Body: &body, Author: domain.MemoAuthorAgent})
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != "memo.expected_updated_at" ||
		validation.Message != "required to edit a human memo" {
		t.Fatalf("blind agent edit error = %v, want memo.expected_updated_at validation", err)
	}
	stored, err := fixture.app.GetMemo(ctx, memo.ID)
	if err != nil {
		t.Fatalf("GetMemo: %v", err)
	}
	if stored.Body != memo.Body {
		t.Fatalf("blind edit changed the body to %q", stored.Body)
	}

	updated, err := fixture.app.UpdateMemo(ctx, app.MemoUpdateInput{
		ID: memo.ID, ExpectedUpdatedAt: memo.UpdatedAt, Body: &body, Author: domain.MemoAuthorAgent,
	})
	if err != nil {
		t.Fatalf("UpdateMemo with revision: %v", err)
	}
	if updated.Body != body || updated.UpdatedBy != domain.MemoAuthorAgent || updated.Author != domain.MemoAuthorHuman {
		t.Fatalf("updated memo = %+v", updated)
	}

	_, err = fixture.app.UpdateMemo(ctx, app.MemoUpdateInput{
		ID: memo.ID, ExpectedUpdatedAt: memo.UpdatedAt, Body: &body, Author: domain.MemoAuthorAgent,
	})
	var conflict *domain.RevisionConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale agent edit error = %v, want RevisionConflictError", err)
	}

	// A human editing their own memo needs no revision (last write wins).
	humanBody := "human again"
	human, err := fixture.app.UpdateMemo(ctx, app.MemoUpdateInput{ID: memo.ID, Body: &humanBody, Author: domain.MemoAuthorHuman})
	if err != nil {
		t.Fatalf("human edit: %v", err)
	}
	if human.UpdatedBy != domain.MemoAuthorHuman {
		t.Fatalf("human edit updated_by = %q", human.UpdatedBy)
	}
}

// A memo anchored to an idea without an explicit project lands in the idea's
// project.
func TestMemoDefaultsToIdeaProject(t *testing.T) {
	fixture := newIdeaIndexFixture(t)
	fixture.addProject(t, "p2")
	ideaResult, err := fixture.app.AddIdea(context.Background(), app.IdeaInput{ProjectID: "p2", Title: "Pricing page"})
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	memo := fixture.addMemo(t, app.MemoInput{IdeaID: ideaResult.Idea.ID, Body: "notes on pricing"})
	if memo.ProjectID != "p2" || memo.Links.Idea != ideaResult.Idea.ID {
		t.Fatalf("memo = %+v, want project p2 linked to the idea", memo)
	}
}

// Without a project or idea a memo goes to the personal project, which is
// created only after the caller confirms.
func TestPersonalProjectNeedsConfirmation(t *testing.T) {
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	_, err := fixture.app.AddMemo(ctx, app.MemoInput{Body: "loose thought", Author: domain.MemoAuthorHuman, Source: "cli"})
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != "memo.project" ||
		validation.Message != "personal project does not exist; confirm creation" {
		t.Fatalf("AddMemo without personal = %v", err)
	}
	if _, ok, lookupErr := fixture.app.LookupProject(ctx, "personal"); lookupErr != nil || ok {
		t.Fatalf("personal project exists after a refused add (ok=%v err=%v)", ok, lookupErr)
	}
	if text := memoFilesText(t, fixture.dataDir); text != "" {
		t.Fatalf("a memo file was written on refusal:\n%s", text)
	}

	memo := fixture.addMemo(t, app.MemoInput{Body: "loose thought", CreatePersonal: true})
	if memo.ProjectID != "personal" {
		t.Fatalf("memo project = %q, want personal", memo.ProjectID)
	}
	if _, ok, lookupErr := fixture.app.LookupProject(ctx, "personal"); lookupErr != nil || !ok {
		t.Fatalf("personal project missing after confirmation (ok=%v err=%v)", ok, lookupErr)
	}
	// Once it exists, no confirmation is needed.
	second := fixture.addMemo(t, app.MemoInput{Body: "second loose thought"})
	if second.ProjectID != "personal" {
		t.Fatalf("second memo project = %q", second.ProjectID)
	}
}

// Memos never reach brain context, and a plain search leaves them out.
func TestMemoExcludedFromContextAndDefaultSearch(t *testing.T) {
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	memo := fixture.addMemo(t, app.MemoInput{ProjectID: "p1", Title: "Quokkaflux plan", Body: "quokkaflux personal scratch"})
	if _, err := fixture.store.AppendNote(ctx, domain.Note{
		ID: "note-2026-11-27-quokkaflux", ProjectID: "p1", Title: "Quokkaflux notes",
		Body: "quokkaflux notes", CreatedAt: ideaIndexClock, UpdatedAt: ideaIndexClock,
	}); err != nil {
		t.Fatal(err)
	}
	fixture.reindex(t)

	// Positive control: the note with the same word IS found, so an empty
	// result cannot pass the exclusion checks below.
	noteFound := false
	for _, hit := range fixture.search(t, "quokkaflux") {
		if hit.Kind == ports.RecordMemo || hit.ID == memo.ID {
			t.Fatalf("memo leaked into default search: %+v", hit)
		}
		noteFound = noteFound || hit.ID == "note-2026-11-27-quokkaflux"
	}
	if !noteFound {
		t.Fatalf("control note not found by the default search")
	}
	contextResult, err := fixture.app.Context(ctx, app.ContextOptions{Query: "quokkaflux", ProjectID: "p1"})
	if err != nil {
		t.Fatalf("Context: %v", err)
	}
	noteInContext := false
	for _, record := range contextResult.Records {
		if record.Kind == ports.RecordMemo || record.ID == memo.ID {
			t.Fatalf("memo leaked into context: %+v", record)
		}
		noteInContext = noteInContext || record.ID == "note-2026-11-27-quokkaflux"
	}
	if !noteInContext {
		t.Fatalf("control note not in context: %+v", contextResult.Records)
	}
	if strings.Contains(contextResult.Summary, "personal scratch") {
		t.Fatalf("memo body in the context summary:\n%s", contextResult.Summary)
	}
}

// An explicit memo kind filter finds the memo, after the write hook and after
// a full reindex, and a trashed memo drops out.
func TestSearchKindMemoFindsMemo(t *testing.T) {
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	memo := fixture.addMemo(t, app.MemoInput{ProjectID: "p1", Title: "Wombatgrid sketch", Body: "wombatgrid layout ideas"})

	hits := fixture.search(t, "wombatgrid", ports.RecordMemo)
	if len(hits) != 1 || hits[0].ID != memo.ID || hits[0].Kind != ports.RecordMemo {
		t.Fatalf("memo search after add = %+v", hits)
	}
	result := fixture.reindex(t)
	if result.Memos != 1 {
		t.Fatalf("reindex memos = %d, want 1", result.Memos)
	}
	hits = fixture.search(t, "wombatgrid", ports.RecordMemo)
	if len(hits) != 1 || hits[0].ID != memo.ID {
		t.Fatalf("memo search after reindex = %+v", hits)
	}
	if _, err := fixture.app.TrashMemo(ctx, "", memo.ID); err != nil {
		t.Fatalf("TrashMemo: %v", err)
	}
	if hits := fixture.search(t, "wombatgrid", ports.RecordMemo); len(hits) != 0 {
		t.Fatalf("trashed memo still found: %+v", hits)
	}
	restored, err := fixture.app.RestoreMemo(ctx, "", memo.ID)
	if err != nil || restored.ID != memo.ID {
		t.Fatalf("RestoreMemo = %+v, %v", restored, err)
	}
	if hits := fixture.search(t, "wombatgrid", ports.RecordMemo); len(hits) != 1 {
		t.Fatalf("restored memo not found: %+v", hits)
	}
}

// A default export leaves memos and ideas out; the explicit flags add them.
func TestExportExcludesMemosByDefault(t *testing.T) {
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	memo := fixture.addMemo(t, app.MemoInput{ProjectID: "p1", Body: "exported scratch"})
	idea, err := fixture.app.AddIdea(ctx, app.IdeaInput{ProjectID: "p1", Title: "Exported idea"})
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	if _, err := fixture.store.AppendNote(ctx, domain.Note{
		ID: "note-2026-11-27-export", ProjectID: "p1", Title: "Export note",
		Body: "export note", CreatedAt: ideaIndexClock, UpdatedAt: ideaIndexClock,
	}); err != nil {
		t.Fatal(err)
	}

	defaultOut := filepath.Join(t.TempDir(), "default")
	manifest, err := exchange.Export(ctx, fixture.store, exchange.ExportOptions{Out: defaultOut})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	records := readExportRecords(t, defaultOut)
	if strings.Contains(records, memo.ID) || strings.Contains(records, idea.Idea.ID) ||
		strings.Contains(records, "exported scratch") {
		t.Fatalf("default export contains a memo or idea:\n%s", records)
	}
	if !strings.Contains(records, "note-2026-11-27-export") {
		t.Fatalf("default export lost the note:\n%s", records)
	}
	for _, kind := range manifest.Scope.Kinds {
		if kind == ports.RecordMemo || kind == ports.RecordIdea {
			t.Fatalf("default manifest kinds = %v", manifest.Scope.Kinds)
		}
	}

	fullOut := filepath.Join(t.TempDir(), "full")
	manifest, err = exchange.Export(ctx, fixture.store, exchange.ExportOptions{
		Out: fullOut, IncludeMemos: true, IncludeIdeas: true,
	})
	if err != nil {
		t.Fatalf("Export with flags: %v", err)
	}
	records = readExportRecords(t, fullOut)
	if !strings.Contains(records, memo.ID) || !strings.Contains(records, "exported scratch") ||
		!strings.Contains(records, idea.Idea.ID) {
		t.Fatalf("flagged export misses the memo or idea:\n%s", records)
	}
	if !containsKindString(manifest.Scope.Kinds, ports.RecordMemo) || !containsKindString(manifest.Scope.Kinds, ports.RecordIdea) {
		t.Fatalf("flagged manifest kinds = %v", manifest.Scope.Kinds)
	}
}

func readExportRecords(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "records.jsonl"))
	if err != nil {
		t.Fatalf("read records.jsonl: %v", err)
	}
	return string(raw)
}

func containsKindString(kinds []string, kind string) bool {
	for _, value := range kinds {
		if value == kind {
			return true
		}
	}
	return false
}

// Listing clamps the page to the per-project cap, pages with a cursor and
// reports the total.
func TestListMemosPagesAndClamps(t *testing.T) {
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	for _, body := range []string{"first memo", "second memo", "third memo"} {
		fixture.addMemo(t, app.MemoInput{ProjectID: "p1", Body: body})
	}
	page, err := fixture.app.ListMemos(ctx, app.MemoListOptions{ProjectID: "p1", Limit: 2})
	if err != nil {
		t.Fatalf("ListMemos: %v", err)
	}
	if len(page.Memos) != 2 || page.Total != 3 || page.NextCursor != "2" {
		t.Fatalf("first page = %d memos, total %d, next %q", len(page.Memos), page.Total, page.NextCursor)
	}
	rest, err := fixture.app.ListMemos(ctx, app.MemoListOptions{ProjectID: "p1", Limit: 2, Cursor: page.NextCursor})
	if err != nil {
		t.Fatalf("ListMemos page 2: %v", err)
	}
	if len(rest.Memos) != 1 || rest.NextCursor != "" {
		t.Fatalf("second page = %d memos, next %q", len(rest.Memos), rest.NextCursor)
	}
	all, err := fixture.app.ListMemos(ctx, app.MemoListOptions{ProjectID: "p1", Limit: 1_000_000})
	if err != nil || len(all.Memos) != 3 {
		t.Fatalf("clamped list = %d memos, %v", len(all.Memos), err)
	}
	if app.MaxMemoListLimit != 2000 {
		t.Fatalf("MaxMemoListLimit = %d", app.MaxMemoListLimit)
	}
}

// An idea anchor must name a live idea of the memo's project. With an
// explicit project a missing idea or an idea of another project is a
// memo.links.idea validation error, and without a project a missing idea is
// the same error; nothing is written either way.
func TestMemoIdeaAnchorMustBelongToProject(t *testing.T) {
	// Arrange
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	fixture.addProject(t, "p2")
	other, err := fixture.app.AddIdea(ctx, app.IdeaInput{ProjectID: "p2", Title: "Other project idea"})
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	missing := domain.NewRecordID(ports.RecordIdea, ideaIndexClock, "missing", "01jcs6abcdefghjkmnpqrstvwx")
	cases := map[string]app.MemoInput{
		"explicit project, idea elsewhere": {ProjectID: "p1", IdeaID: other.Idea.ID},
		"explicit project, missing idea":   {ProjectID: "p1", IdeaID: missing},
		"no project, missing idea":         {IdeaID: missing},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			input.Body, input.Author, input.Source = "anchored", domain.MemoAuthorHuman, "cli"

			// Act
			_, err := fixture.app.AddMemo(ctx, input)

			// Assert
			var validation *domain.ValidationError
			if !errors.As(err, &validation) || validation.Field != "memo.links.idea" {
				t.Fatalf("AddMemo = %v, want a memo.links.idea validation error", err)
			}
		})
	}
	if text := memoFilesText(t, fixture.dataDir); text != "" {
		t.Fatalf("a memo file was written on refusal:\n%s", text)
	}
	// Control: the matching project is accepted.
	if _, err := fixture.app.AddMemo(ctx, app.MemoInput{ProjectID: "p2", IdeaID: other.Idea.ID, Body: "ok",
		Author: domain.MemoAuthorHuman, Source: "cli"}); err != nil {
		t.Fatalf("AddMemo(matching project) = %v", err)
	}
}
