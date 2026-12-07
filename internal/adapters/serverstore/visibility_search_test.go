package serverstore

import (
	"context"
	"slices"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The search scope rules for visibility (S4 §5), held identical for the
// in-memory store and PostgreSQL: org records bypass Only/Exclude/NoProjects
// but stay inside OrgOnly; private records follow the reader.

func TestVisibilitySearchScopeMemory(t *testing.T) {
	runVisibilitySearchScope(t, httpapi.NewMemoryStore())
}

func TestVisibilitySearchScopePostgres(t *testing.T) {
	runVisibilitySearchScope(t, newTestStore(t))
}

func runVisibilitySearchScope(t *testing.T, store httpapi.Store) {
	// Arrange: project a holds one record of each visibility, project b one
	// org record; all match "vscope".
	ctx := ports.WithActorID(context.Background(), "u-owner")
	for _, id := range []string{"vs_a", "vs_b"} {
		if _, _, err := store.CreateProject(ctx, domain.Project{ID: id, Name: id, Kind: domain.ProjectKindApp}); err != nil {
			t.Fatalf("create project %s: %v", id, err)
		}
	}
	ids := map[string]string{}
	for _, item := range []struct {
		key, project string
		visibility   domain.Visibility
	}{
		{"a-private", "vs_a", domain.VisibilityPrivate},
		{"a-project", "vs_a", domain.VisibilityProject},
		{"a-org", "vs_a", domain.VisibilityOrg},
		{"b-org", "vs_b", domain.VisibilityOrg},
	} {
		record, _, err := store.CreateNote(ports.WithWriteVisibility(ctx, item.visibility), domain.Note{ProjectID: item.project, Title: "vscope " + item.key, Body: "b"})
		if err != nil {
			t.Fatalf("create %s: %v", item.key, err)
		}
		ids[record.ID] = item.key
	}
	owner := domain.RecordReader{UserID: "u-owner", OwnPrivate: true}
	other := domain.RecordReader{UserID: "u-other", OwnPrivate: true}
	cases := []struct {
		name   string
		reader domain.RecordReader
		scope  httpapi.ProjectScope
		want   []string
	}{
		{"owner unrestricted", owner, httpapi.ProjectScope{}, []string{"a-org", "a-private", "a-project", "b-org"}},
		{"other member", other, httpapi.ProjectScope{}, []string{"a-org", "a-project", "b-org"}},
		{"only project b", other, httpapi.ProjectScope{Only: []string{"vs_b"}}, []string{"a-org", "b-org"}},
		{"project a excluded", owner, httpapi.ProjectScope{Exclude: []string{"vs_a"}}, []string{"a-org", "b-org"}},
		{"no readable project", other, httpapi.ProjectScope{NoProjects: true}, []string{"a-org", "b-org"}},
		{"token limited to b", owner, httpapi.ProjectScope{Only: []string{"vs_b"}, OrgOnly: []string{"vs_b"}}, []string{"b-org"}},
		{"zero reader", domain.RecordReader{}, httpapi.ProjectScope{}, []string{"a-org", "a-project", "b-org"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			hits, err := store.SearchScoped(ports.WithRecordReader(ctx, tc.reader), ports.Query{Text: "vscope", Limit: 50}, tc.scope)
			if err != nil {
				t.Fatalf("SearchScoped: %v", err)
			}
			// Assert
			got := make([]string, 0, len(hits))
			for _, hit := range hits {
				got = append(got, ids[hit.ID])
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("hits = %v, want %v", got, tc.want)
			}
		})
	}
}
