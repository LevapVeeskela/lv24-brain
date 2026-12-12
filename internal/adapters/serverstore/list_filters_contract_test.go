package serverstore

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/postgres"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The list filters the console pages rely on are applied in the store,
// before LIMIT and OFFSET: a page holds only rows the caller gets.

func TestListFiltersContractMemoryStore(t *testing.T) {
	runListFiltersContract(t, httpapi.NewMemoryStore())
}

func TestListFiltersContractPostgres(t *testing.T) {
	runListFiltersContract(t, newTestStore(t))
}

// walkPages lists with limit until a short page and returns every id seen.
func walkPages(t *testing.T, limit int, list func(limit, offset int) ([]string, error)) []string {
	t.Helper()
	var all []string
	for offset := 0; offset < 1000; offset += limit {
		page, err := list(limit, offset)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		if len(page) < limit {
			return all
		}
	}
	t.Fatal("pages do not end")
	return nil
}

func runListFiltersContract(t *testing.T, store httpapi.Store) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := store.CreateProject(ctx, domain.Project{ID: "lf_open", Name: "Lists", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	owner := contractUser(t, ctx, store, "lf-owner@example.test")
	other := contractUser(t, ctx, store, "lf-other@example.test")
	asSystem := ports.WithRecordReader(ctx, domain.SystemReader())

	t.Run("quarantined notes are dropped before the limit", func(t *testing.T) {
		writer := ports.WithRecordReader(ports.WithActorID(ctx, owner.ID), domain.RecordReader{UserID: owner.ID, OwnPrivate: true})
		writer = ports.WithWriteVisibility(writer, domain.VisibilityProject)
		var visible []string
		for i := 0; i < 9; i++ {
			note := domain.Note{ID: fmt.Sprintf("lf-note-%02d", i), ProjectID: "lf_open", Title: fmt.Sprintf("n%d", i), Body: "b"}
			if i%2 == 1 {
				note.Provenance = domain.Provenance{Origin: domain.OriginAgent}
			} else if i%4 == 2 {
				note.Provenance = domain.Provenance{Origin: domain.OriginConnector, Reviewed: true}
			}
			if _, _, err := store.CreateNote(writer, note); err != nil {
				t.Fatal(err)
			}
			if !note.Provenance.Quarantined() {
				visible = append(visible, note.ID)
			}
		}
		list := func(exclude bool) func(limit, offset int) ([]string, error) {
			return func(limit, offset int) ([]string, error) {
				items, err := store.ListNotes(asSystem, httpapi.ListOptions{ProjectID: "lf_open", ExcludeQuarantined: exclude, Limit: limit, Offset: offset})
				ids := make([]string, 0, len(items))
				for _, item := range items {
					ids = append(ids, item.ID)
				}
				return ids, err
			}
		}
		full, err := list(true)(100, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(slices.Values(full)); !slices.Equal(got, visible) {
			t.Fatalf("visible notes = %v, want %v", got, visible)
		}
		if paged := walkPages(t, 2, list(true)); !slices.Equal(paged, full) {
			t.Fatalf("pages of 2 = %v, want %v (no gap, no overlap)", paged, full)
		}
		if first, err := list(true)(1, 0); err != nil || !slices.Equal(first, full[:1]) {
			t.Fatalf("limit=1 = %v %v, want %v", first, err, full[:1])
		}
		if all, err := list(false)(100, 0); err != nil || len(all) != 9 {
			t.Fatalf("without the filter = %d rows %v, want 9", len(all), err)
		}
	})

	t.Run("sessions of hidden projects are dropped before the limit", func(t *testing.T) {
		base := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
		var want []string
		for i := 0; i < 9; i++ {
			project, user := "lf_open", owner.ID
			switch i % 3 {
			case 1:
				project = "lf_hidden"
			case 2:
				project, user = "lf_hidden", other.ID
			}
			session := contractSession(t, fmt.Sprintf("lf-native-%d", i), contractMachine, base.Add(time.Duration(i)*time.Minute))
			session.ProjectID = project
			if _, _, err := store.PutWorkSession(ctx, ports.WorkSessionPut{
				Session: ports.WorkSession{Session: session, UserID: user, Visibility: domain.VisibilityProject}, Now: session.StartedAt,
			}); err != nil {
				t.Fatal(err)
			}
			if project == "lf_open" || user == other.ID {
				want = append(want, session.ID)
			}
		}
		slices.Reverse(want)
		paged := walkPages(t, 2, func(limit, offset int) ([]string, error) {
			sessions, err := store.ListWorkSessions(asSystem, ports.WorkSessionFilter{
				HiddenProjects: []string{"lf_hidden"}, Viewer: other.ID, Limit: limit, Offset: offset,
			})
			ids := make([]string, 0, len(sessions))
			for _, session := range sessions {
				ids = append(ids, session.ID)
			}
			return ids, err
		})
		if !slices.Equal(paged, want) {
			t.Fatalf("paged sessions = %v, want %v", paged, want)
		}
	})

	t.Run("org-only relations keep relations with two org ends", func(t *testing.T) {
		asOwner := ports.WithRecordReader(ports.WithActorID(ctx, owner.ID), domain.RecordReader{UserID: owner.ID, OwnPrivate: true})
		note := func(visibility domain.Visibility, title string) string {
			record, _, err := store.CreateNote(ports.WithWriteVisibility(asOwner, visibility), domain.Note{ProjectID: "lf_open", Title: title, Body: "b"})
			if err != nil {
				t.Fatal(err)
			}
			return record.ID
		}
		anchor, orgEnd, projectEnd := note(domain.VisibilityOrg, "anchor"), note(domain.VisibilityOrg, "org end"), note(domain.VisibilityProject, "project end")
		refs, err := store.LookupRecords(asOwner, "lf_open", []string{anchor})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.ReplaceRelations(asOwner, refs[anchor], nil, []ports.ServerRelation{
			{ToKind: "note", ToID: orgEnd, Relation: domain.RelationRelatesTo, Status: domain.RelationPending},
			{ToKind: "note", ToID: projectEnd, Relation: domain.RelationRelatesTo, Status: domain.RelationPending},
		}); err != nil {
			t.Fatal(err)
		}
		got, err := store.ListRelations(asSystem, ports.ServerRelationFilter{ProjectID: "lf_open", SourceID: anchor, OrgOnly: true, Limit: 1})
		if err != nil || len(got) != 1 || got[0].ToID != orgEnd {
			t.Fatalf("org-only relations = %+v %v, want only %s", got, err, orgEnd)
		}
	})

	t.Run("takeaways filter by creator", func(t *testing.T) {
		mine := contractTakeaway(t, "Filter by the creator")
		mine.ProjectID = "lf_open"
		theirs := contractTakeaway(t, "Someone else's lesson")
		theirs.ProjectID = "lf_open"
		for _, put := range []ports.ServerTakeaway{
			{Takeaway: mine, CreatedBy: owner.ID, Visibility: domain.VisibilityProject},
			{Takeaway: theirs, CreatedBy: other.ID, Visibility: domain.VisibilityProject},
		} {
			if _, err := store.CreateTakeaway(ctx, put); err != nil {
				t.Fatal(err)
			}
		}
		got, err := store.ListTakeaways(asSystem, ports.ServerTakeawayFilter{ProjectID: "lf_open", CreatedBy: owner.ID, Limit: 10})
		if err != nil || len(got) != 1 || got[0].ID != mine.ID {
			t.Fatalf("createdBy owner = %+v %v, want only %s", got, err, mine.ID)
		}
	})
	t.Run("own row counts and the schema version", func(t *testing.T) {
		filter := httpapi.MyStatsFilter{UserID: owner.ID, SessionsSince: time.Date(2026, 12, 2, 7, 0, 0, 0, time.UTC)}
		stats, err := store.CountMine(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		takeaways, err := store.ListTakeaways(asSystem, ports.ServerTakeawayFilter{CreatedBy: owner.ID, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		proposed := 0
		for _, takeaway := range takeaways {
			if takeaway.Status == domain.TakeawayProposed {
				proposed++
			}
		}
		want := httpapi.MyStats{Notes: 12, Sessions: 6, Takeaways: len(takeaways), TakeawaysProposed: proposed}
		if stats != want {
			t.Fatalf("counts = %+v, want %+v", stats, want)
		}
		filter.Unreadable = []string{"lf_hidden"}
		if hidden, err := store.CountMine(ctx, filter); err != nil || hidden.Sessions != 3 {
			t.Fatalf("counts without lf_hidden = %+v %v, want 3 sessions", hidden, err)
		}
		filter.Unreadable, filter.Limited, filter.Allowed = nil, true, []string{"lf_hidden"}
		if limited, err := store.CountMine(ctx, filter); err != nil || limited.Notes != 0 || limited.Sessions != 3 || limited.Takeaways != 0 {
			t.Fatalf("counts limited to lf_hidden = %+v %v", limited, err)
		}
		if reader, ok := store.(httpapi.SchemaVersionReader); ok {
			if version, err := reader.SchemaVersion(ctx); err != nil || version != postgres.SchemaVersion {
				t.Fatalf("schema version = %d %v, want %d", version, err, postgres.SchemaVersion)
			}
		}
	})

	t.Run("search keeps one creator before the limit", func(t *testing.T) {
		var mine []string
		for i, author := range []httpapi.UserRecord{other, owner, other, owner, other, owner} {
			writer := ports.WithRecordReader(ports.WithActorID(ctx, author.ID), domain.RecordReader{UserID: author.ID, OwnPrivate: true})
			writer = ports.WithWriteVisibility(writer, domain.VisibilityProject)
			note := domain.Note{ID: fmt.Sprintf("lf-search-%02d", i), ProjectID: "lf_open", Title: "zephyrine", Body: "zephyrine"}
			if _, _, err := store.CreateNote(writer, note); err != nil {
				t.Fatal(err)
			}
			if author.ID == owner.ID {
				mine = append(mine, note.ID)
			}
		}
		search := func(limit int, creator string) []string {
			hits, err := store.SearchScoped(asSystem, ports.Query{Text: "zephyrine", Limit: limit}, httpapi.ProjectScope{CreatedBy: creator})
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]string, 0, len(hits))
			for _, hit := range hits {
				ids = append(ids, hit.ID)
			}
			return slices.Sorted(slices.Values(ids))
		}
		if got := search(10, owner.ID); !slices.Equal(got, mine) {
			t.Fatalf("owner's hits = %v, want %v", got, mine)
		}
		if got := search(2, owner.ID); len(got) != 2 || !slices.Contains(mine, got[0]) || !slices.Contains(mine, got[1]) {
			t.Fatalf("limit 2 = %v, want two of %v (filtered before the limit)", got, mine)
		}
		if got := search(10, ""); len(got) != 6 {
			t.Fatalf("without the filter = %v, want 6 hits", got)
		}
	})
}
