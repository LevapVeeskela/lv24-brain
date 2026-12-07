package journal

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Until is an inclusive upper bound: entries at exactly Until are kept, later
// ones are dropped; with Since it selects a closed window.
func TestReadHonoursUntilInclusively(t *testing.T) {
	// Arrange
	store := New(t.TempDir())
	ctx := context.Background()
	base := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	for _, entry := range []ports.JournalEntry{
		{Time: base, Event: "trash", User: "alice", Project: "p", ID: "a"},
		{Time: base.Add(time.Minute), Event: "trash", User: "alice", Project: "p", ID: "b"},
		{Time: base.Add(time.Minute), Event: "trash", User: "bob", Project: "p", ID: "c"},
		{Time: base.Add(time.Minute + time.Nanosecond), Event: "trash", User: "alice", Project: "p", ID: "d"},
	} {
		if err := store.Append(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(entries []ports.JournalEntry) []string {
		out := []string{}
		for _, entry := range entries {
			out = append(out, entry.ID)
		}
		return out
	}

	// Act
	upTo, err := store.Read(ctx, ports.JournalQuery{Until: base.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	window, err := store.Read(ctx, ports.JournalQuery{Since: base.Add(time.Minute), Until: base.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	unbounded, err := store.Read(ctx, ports.JournalQuery{})
	if err != nil {
		t.Fatal(err)
	}

	// Assert: b and c share the boundary timestamp and are both kept.
	if got := ids(upTo); len(got) != 3 || got[2] != "a" || !reflect.DeepEqual(sortedIDs(got[:2]), []string{"b", "c"}) {
		t.Fatalf("until = %v, want b and c (boundary), then a", got)
	}
	if got := sortedIDs(ids(window)); !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Fatalf("since = until window = %v, want [b c]", got)
	}
	if got := ids(unbounded); len(got) != 4 || got[0] != "d" {
		t.Fatalf("zero until = %v, want all four, d first", got)
	}
}

func sortedIDs(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}
