package memtest

import (
	"context"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Relation is a neutral description of one relation between two fixture
// memories, written by Handle.Relate.
type Relation struct {
	// ID is the store's id of the relation.
	ID string
	// From and To are fixture memory ids.
	From, To string
	// Verb and Status are stored as given.
	Verb, Status string
}

// FixtureRelations returns relations between memories of Fixture, in store
// order. A fresh slice is returned on each call.
func FixtureRelations() []Relation {
	return []Relation{
		{ID: "rel-1", From: IDPlain, To: IDRussian, Verb: "related", Status: "judged"},
		{ID: "rel-2", From: IDMixed, To: IDPlain, Verb: "supersedes", Status: "judged"},
		{ID: "rel-3", From: IDPunct, To: IDNumeric, Verb: "pending", Status: "pending"},
		{ID: "rel-4", From: IDLabeled, To: IDMetaTitle, Verb: "compatible", Status: "judged"},
		{ID: "rel-5", From: IDShort, To: IDSecret, Verb: "scoped", Status: "orphaned"},
		{ID: "rel-6", From: IDMultiLine, To: IDURL, Verb: "not_conflict", Status: "judged"},
	}
}

// relations checks a source that implements ports.RelationSource: every
// relation of the fixture comes back, in pages, with ends equal to the
// external ids of the items Read emitted. Sources without the interface are
// not affected.
func (k kit) relations(t *testing.T) {
	h := k.seed(t, Fixture())
	source, ok := h.Source.(ports.RelationSource)
	if !ok {
		t.Skip("the source keeps no relations")
	}
	if h.Relate == nil {
		t.Fatal("the source implements ports.RelationSource but Handle.Relate is nil")
	}
	items, _ := Drain(t, h.Source, h.Connection, nil, k.caps.PageSize)
	emitted := map[string]bool{}
	for _, item := range items {
		emitted[item.Ref.ExternalID] = true
	}
	want := FixtureRelations()
	h.Relate(t, want)
	got := readAllRelations(t, source, k.caps.PageSize)
	if len(got) != len(want) {
		t.Fatalf("read %d relations, want %d", len(got), len(want))
	}
	memories := byID(Fixture())
	for index, relation := range got {
		expected := want[index]
		from, to := h.ExternalID(memories[expected.From]), h.ExternalID(memories[expected.To])
		switch {
		case relation.SourceExternalID != from || relation.TargetExternalID != to:
			t.Errorf("relation %d ends %q -> %q, want %q -> %q", index, relation.SourceExternalID, relation.TargetExternalID, from, to)
		case !emitted[from] || !emitted[to]:
			t.Errorf("relation %d ends are not ids of items Read emitted", index)
		case relation.Verb != expected.Verb || relation.JudgmentStatus != expected.Status:
			t.Errorf("relation %d = %s/%s, want %s/%s", index, relation.Verb, relation.JudgmentStatus, expected.Verb, expected.Status)
		case relation.ID == "":
			t.Errorf("relation %d has no id", index)
		}
	}
}

// readAllRelations pages the relations with the given page size.
func readAllRelations(t *testing.T, source ports.RelationSource, pageSize int) []ports.ForeignRelation {
	t.Helper()
	var out []ports.ForeignRelation
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 1000 {
			t.Fatal("ReadRelations does not finish")
		}
		page, err := source.ReadRelations(context.Background(), ports.RelationPageRequest{Cursor: cursor, Limit: pageSize})
		if err != nil {
			t.Fatalf("ReadRelations: %v", err)
		}
		if page.Absent {
			t.Fatal("ReadRelations reports no relations after Relate")
		}
		if len(page.Relations) > pageSize {
			t.Fatalf("page of %d relations, limit %d", len(page.Relations), pageSize)
		}
		out = append(out, page.Relations...)
		if page.NextCursor == "" {
			return out
		}
		cursor = page.NextCursor
	}
}
