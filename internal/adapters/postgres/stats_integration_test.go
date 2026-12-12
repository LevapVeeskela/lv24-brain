package postgres

import (
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// work_sessions.project_id is nullable (rows from before projects were
// required). The new filters read it as the empty string, like memory: a
// project-less session is never hidden and is counted.
func TestProjectlessSessionsSurviveHiddenFiltersOnPostgres(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	inProject, loose := workSession(t, "native-p1", base), workSession(t, "native-loose", base.Add(time.Minute))
	for _, session := range []ports.WorkSession{
		{Session: inProject, UserID: "user-a", Visibility: domain.VisibilityProject},
		{Session: loose, UserID: "user-a", Visibility: domain.VisibilityProject},
	} {
		if _, _, err := store.PutWorkSession(ctx, ports.WorkSessionPut{Session: session, Now: session.StartedAt}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.pool.Exec(ctx, `UPDATE work_sessions SET project_id = NULL WHERE id = $1`, loose.ID); err != nil {
		t.Fatal(err)
	}

	// Act
	listed, err := store.ListWorkSessions(ctx, ports.WorkSessionFilter{HiddenProjects: []string{"p1"}, Viewer: "user-b", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	stats, err := store.CountMine(ctx, MyStatsFilter{UserID: "user-a", Unreadable: []string{"p1"}, SessionsSince: base.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	ids := make([]string, 0, len(listed))
	for _, session := range listed {
		ids = append(ids, session.ID)
	}
	if !slices.Equal(ids, []string{loose.ID}) {
		t.Fatalf("listed = %v, want only the project-less %s", ids, loose.ID)
	}
	if stats.Sessions != 1 {
		t.Fatalf("counted sessions = %d, want 1 (the project-less one)", stats.Sessions)
	}
}
