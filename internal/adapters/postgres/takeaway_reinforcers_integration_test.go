package postgres

import (
	"maps"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The reinforcing users of a takeaway (S4 WP9a item 4) live in the data
// JSONB under serverReinforcedUsers, outside the domain takeaway.
func TestTakeawayReinforcingUsersOnPostgres(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	if _, _, err := store.CreateProject(ctx, domain.Project{ID: "p1", Name: "P1", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	takeaway := pgTakeaway(t, "p1", "Count each reinforcing user once")
	if _, err := store.CreateTakeaway(ctx, ports.ServerTakeaway{Takeaway: takeaway, CreatedBy: "u1", Visibility: domain.VisibilityProject}); err != nil {
		t.Fatal(err)
	}
	// Act: a row without the key, a write that sets it, one that keeps it.
	old, err := store.GetTakeaway(ctx, takeaway.ID)
	if err != nil {
		t.Fatal(err)
	}
	next := old.Takeaway
	next.Seen, next.ReinforcedBy = 1, []string{"s-carol"}
	users := map[string]string{"s-carol": "u-carol"}
	if _, err := store.UpdateTakeaway(ctx, takeaway.ID, ports.ServerTakeawayUpdate{Expected: old.UpdatedAt, Next: next, ReinforcedUsers: users}); err != nil {
		t.Fatal(err)
	}
	set, err := store.GetTakeaway(ctx, takeaway.ID)
	if err != nil {
		t.Fatal(err)
	}
	next = set.Takeaway
	next.Helpful.Up++
	kept, err := store.UpdateTakeaway(ctx, takeaway.ID, ports.ServerTakeawayUpdate{Expected: set.UpdatedAt, Next: next})
	if err != nil {
		t.Fatal(err)
	}
	reread, err := store.GetTakeaway(ctx, takeaway.ID)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListTakeaways(ctx, ports.ServerTakeawayFilter{ProjectID: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	// Assert
	if old.ReinforcedUsers != nil {
		t.Fatalf("a row without the key = %v", old.ReinforcedUsers)
	}
	for name, got := range map[string]map[string]string{"set": set.ReinforcedUsers, "kept": kept.ReinforcedUsers, "reread": reread.ReinforcedUsers, "listed": listed[0].ReinforcedUsers} {
		if !maps.Equal(got, users) {
			t.Fatalf("%s = %v, want %v", name, got, users)
		}
	}
	if reread.Seen != 1 || reread.Helpful.Up != 1 || reread.Recommendation != takeaway.Recommendation {
		t.Fatalf("takeaway = %+v", reread.Takeaway)
	}
	var key bool
	if err := store.pool.QueryRow(ctx, `SELECT data ? 'serverReinforcedUsers' AND NOT data ? 'ReinforcedUsers' FROM takeaways WHERE id = $1`, takeaway.ID).Scan(&key); err != nil || !key {
		t.Fatalf("stored key = %v, %v", key, err)
	}
}
