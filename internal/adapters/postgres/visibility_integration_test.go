package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Visibility in the PostgreSQL store (S4 §5): the predicate is part of every
// read query, so these tests read through readers and check SQL results.

func TestVisibilityClause(t *testing.T) {
	cases := []struct {
		name   string
		reader domain.RecordReader
		want   string
		args   []any
	}{
		{"system reader adds nothing", domain.SystemReader(), "", nil},
		{"zero reader hides every private row", domain.RecordReader{}, "r.visibility <> 'private'", nil},
		{"viewer has no private space", domain.RecordReader{UserID: "u1"}, "r.visibility <> 'private'", nil},
		{"member sees its own", domain.RecordReader{UserID: "u1", OwnPrivate: true}, "(r.visibility <> 'private' OR r.created_by = $2)", []any{"p", "u1"}},
	}
	for _, tc := range cases {
		args := []any{"p"}
		// Act
		got := visibilityClause(tc.reader, "r.", &args)
		// Assert
		if got != tc.want {
			t.Fatalf("%s: clause = %q, want %q", tc.name, got, tc.want)
		}
		if tc.args != nil && !slices.Equal(args, tc.args) {
			t.Fatalf("%s: args = %#v, want %#v", tc.name, args, tc.args)
		}
	}
}

func TestKnowledgeListQueryFiltersPrivate(t *testing.T) {
	query, args := knowledgeListQuery("notes", noteColumns, "updated_at", ListOptions{ProjectID: "p1"}, domain.RecordReader{UserID: "u1", OwnPrivate: true})
	if !strings.Contains(query, "WHERE project_id = $1 AND (visibility <> 'private' OR created_by = $2)") {
		t.Fatalf("visibility predicate missing: %s", query)
	}
	if !strings.Contains(query, "LIMIT $3 OFFSET $4") || len(args) != 4 || args[1] != "u1" {
		t.Fatalf("query = %s; args = %#v", query, args)
	}
}

// visibilityFixture: owner wrote a private and a project note in project
// "vis"; other is a second member.
type visibilityFixture struct {
	store           *Store
	ctx             context.Context
	owner, other    context.Context
	private, shared NoteRecord
}

func newVisibilityFixture(t *testing.T) visibilityFixture {
	t.Helper()
	store := newTestStore(t)
	ctx := testContext(t)
	mustProject(t, ctx, store, "vis")
	f := visibilityFixture{
		store: store, ctx: ctx,
		owner: ports.WithRecordReader(ports.WithActorID(ctx, "u-owner"), domain.RecordReader{UserID: "u-owner", OwnPrivate: true}),
		other: ports.WithRecordReader(ctx, domain.RecordReader{UserID: "u-other", OwnPrivate: true}),
	}
	var err error
	f.private, _, err = store.CreateNote(ports.WithWriteVisibility(f.owner, domain.VisibilityPrivate), domain.Note{ProjectID: "vis", Title: "mine", Body: "b"})
	if err != nil {
		t.Fatalf("create private: %v", err)
	}
	f.shared, _, err = store.CreateNote(f.owner, domain.Note{ProjectID: "vis", Title: "ours", Body: "b"})
	if err != nil {
		t.Fatalf("create shared: %v", err)
	}
	if f.private.Visibility != domain.VisibilityPrivate || f.shared.Visibility != domain.VisibilityProject || f.private.CreatedBy != "u-owner" {
		t.Fatalf("stored = %+v / %+v", f.private, f.shared)
	}
	return f
}

func noteIDs(records []NoteRecord) []string {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.ID)
	}
	return ids
}

func TestVisibilityGetAndListFilterPrivate(t *testing.T) {
	// Arrange
	f := newVisibilityFixture(t)
	admin := ports.WithRecordReader(f.ctx, domain.RecordReader{UserID: "u-admin", OwnPrivate: true, OthersPrivate: true})

	// Act + Assert: get
	if _, err := f.store.GetNote(f.other, f.private.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other GetNote(private) err = %v, want not found", err)
	}
	if _, err := f.store.GetNote(f.ctx, f.private.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("zero reader GetNote(private) err = %v, want not found", err)
	}
	for _, ctx := range []context.Context{f.owner, admin} {
		if _, err := f.store.GetNote(ctx, f.private.ID); err != nil {
			t.Fatalf("GetNote(private): %v", err)
		}
	}
	// list
	for name, tc := range map[string]struct {
		ctx  context.Context
		want []string
	}{
		"owner": {f.owner, []string{f.private.ID, f.shared.ID}},
		"other": {f.other, []string{f.shared.ID}},
		"admin": {admin, []string{f.private.ID, f.shared.ID}},
	} {
		records, err := f.store.ListNotes(tc.ctx, ListOptions{ProjectID: "vis"})
		if err != nil {
			t.Fatalf("%s ListNotes: %v", name, err)
		}
		got := noteIDs(records)
		slices.Sort(got)
		want := slices.Clone(tc.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s ListNotes = %v, want %v", name, got, want)
		}
	}
}

func TestVisibilityRevisionsHiddenAfterDelete(t *testing.T) {
	// Arrange
	f := newVisibilityFixture(t)
	if _, err := f.store.DeleteNote(f.owner, f.private.ID, 0); err != nil {
		t.Fatalf("delete private: %v", err)
	}
	filter := RevisionFilter{EntityKind: "note", EntityID: f.private.ID}

	// Act
	ownerTrail, err := f.store.ListRevisions(f.owner, filter)
	if err != nil {
		t.Fatalf("owner revisions: %v", err)
	}
	otherTrail, err := f.store.ListRevisions(f.other, filter)
	if err != nil {
		t.Fatalf("other revisions: %v", err)
	}
	sharedTrail, err := f.store.ListRevisions(f.other, RevisionFilter{EntityKind: "note", EntityID: f.shared.ID})
	if err != nil {
		t.Fatalf("shared revisions: %v", err)
	}

	// Assert
	if len(ownerTrail) != 2 || ownerTrail[0].Visibility != domain.VisibilityPrivate {
		t.Fatalf("owner trail = %+v, want create and delete, private", ownerTrail)
	}
	if len(otherTrail) != 0 {
		t.Fatalf("other member sees a deleted private trail: %+v", otherTrail)
	}
	if len(sharedTrail) != 1 || sharedTrail[0].Visibility != domain.VisibilityProject {
		t.Fatalf("shared trail = %+v", sharedTrail)
	}
}

func TestSetRecordVisibility(t *testing.T) {
	// Arrange
	f := newVisibilityFixture(t)
	stale := f.private.Revision

	// Act
	if _, err := f.store.SetRecordVisibility(f.owner, "note", f.private.ID, domain.VisibilityProject, stale); err != nil {
		t.Fatalf("share: %v", err)
	}
	_, conflict := f.store.SetRecordVisibility(f.owner, "note", f.private.ID, domain.VisibilityOrg, stale)
	_, missing := f.store.SetRecordVisibility(f.owner, "note", "missing", domain.VisibilityOrg, 0)
	_, invalid := f.store.SetRecordVisibility(f.owner, "note", f.private.ID, "public", 0)

	// Assert
	got, err := f.store.GetNote(f.other, f.private.ID)
	if err != nil || got.Visibility != domain.VisibilityProject || got.Revision == stale {
		t.Fatalf("after share: %+v, %v", got, err)
	}
	var conflictErr *RevisionConflictError
	if !errors.As(conflict, &conflictErr) {
		t.Fatalf("stale revision err = %v, want conflict", conflict)
	}
	if !errors.Is(missing, domain.ErrNotFound) {
		t.Fatalf("missing err = %v", missing)
	}
	var validation *domain.ValidationError
	if !errors.As(invalid, &validation) {
		t.Fatalf("invalid err = %v", invalid)
	}
	// The private-era create stays hidden; the trail opens at the share.
	trail, err := f.store.ListRevisions(f.other, RevisionFilter{EntityKind: "note", EntityID: f.private.ID, Ascending: true})
	if err != nil || len(trail) != 1 || trail[0].Detail["visibility"] != "project" || trail[0].Detail["created_by"] != "u-owner" {
		t.Fatalf("other's trail after share = %+v, %v", trail, err)
	}
	ownerTrail, err := f.store.ListRevisions(f.owner, RevisionFilter{EntityKind: "note", EntityID: f.private.ID, Ascending: true})
	if err != nil || len(ownerTrail) != 2 {
		t.Fatalf("owner's trail after share = %+v, %v", ownerTrail, err)
	}
}

// TestVisibilityMigrationKeepsRowsProject replays migration 0013 on rows
// written before it (the column dropped) and checks that every row, including
// rows without an owner, reads project and that the CHECK holds new writes.
func TestVisibilityMigrationKeepsRowsProject(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	mustProject(t, ctx, store, "legacy")
	owned, _, err := store.CreateNote(ports.WithActorID(ctx, "u1"), domain.Note{ProjectID: "legacy", Body: "owned"})
	if err != nil {
		t.Fatalf("create owned: %v", err)
	}
	if _, _, err := store.CreateNote(ctx, domain.Note{ProjectID: "legacy", Body: "ownerless"}); err != nil {
		t.Fatalf("create ownerless: %v", err)
	}
	if _, _, err := store.CreateHandoff(ctx, domain.Handoff{ProjectID: "legacy", Summary: "h"}); err != nil {
		t.Fatalf("create handoff: %v", err)
	}
	for _, table := range []string{"notes", "decisions", "attempts", "handoffs"} {
		if _, err := store.pool.Exec(ctx, "ALTER TABLE "+table+" DROP COLUMN visibility"); err != nil {
			t.Fatalf("drop %s.visibility: %v", table, err)
		}
	}
	migration := migrationSQL(t, 13)

	// Act: twice, the file is idempotent.
	for run := 0; run < 2; run++ {
		tx, err := store.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if _, err := tx.Exec(ctx, migration); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("replay 0013 (run %d): %v", run+1, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	// Assert
	var notProject int
	if err := store.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM notes WHERE visibility <> 'project') +
		(SELECT count(*) FROM handoffs WHERE visibility <> 'project')`).Scan(&notProject); err != nil {
		t.Fatalf("count: %v", err)
	}
	if notProject != 0 {
		t.Fatalf("%d existing rows are not project", notProject)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE notes SET visibility = 'public' WHERE id = $1`, owned.ID); err == nil {
		t.Fatal("CHECK constraint accepted an unknown visibility")
	}
	var version int
	if err := store.pool.QueryRow(ctx, `SELECT max(version) FROM brain_schema_migrations`).Scan(&version); err != nil || version != SchemaVersion || SchemaVersion < 13 {
		t.Fatalf("schema version = %d (const %d), %v", version, SchemaVersion, err)
	}
}

func migrationSQL(t *testing.T, version int) string {
	t.Helper()
	migrations, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	for _, migration := range migrations {
		if migration.Version == version {
			return migration.SQL
		}
	}
	t.Fatalf("migration %d not found", version)
	return ""
}

// TestVisibilityMigratorUpgradesSchema12 builds a schema-12 database the way
// the migrator does (migrations 1-12 applied and recorded), writes rows the
// way a 0.32 server did (no visibility, one without an owner), then runs the
// real migrator, which must apply 0013 and later only.
func TestVisibilityMigratorUpgradesSchema12(t *testing.T) {
	// Arrange
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrations, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	if _, err := store.pool.Exec(ctx, createMigrationTableSQL); err != nil {
		t.Fatalf("create migration table: %v", err)
	}
	for _, migration := range migrations {
		if migration.Version > 12 {
			break
		}
		tx, err := store.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("apply %d: %v", migration.Version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO brain_schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
			migration.Version, migration.Name, migration.Checksum); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("record %d: %v", migration.Version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %d: %v", migration.Version, err)
		}
	}
	var revision int64
	if err := store.pool.QueryRow(ctx,
		`INSERT INTO revisions (entity_kind, entity_id, detail) VALUES ('note', 'note_legacy_owned', '{"project_id": "legacy"}') RETURNING id`,
	).Scan(&revision); err != nil {
		t.Fatalf("insert revision: %v", err)
	}
	for _, statement := range []string{
		`INSERT INTO projects (id, name, revision) VALUES ('legacy', 'legacy', $1)`,
		`INSERT INTO notes (id, project_id, body, revision, created_by) VALUES ('note_legacy_owned', 'legacy', 'owned', $1, 'u1')`,
		`INSERT INTO notes (id, project_id, body, revision) VALUES ('note_legacy_unowned', 'legacy', 'unowned', $1)`,
	} {
		if _, err := store.pool.Exec(ctx, statement, revision); err != nil {
			t.Fatalf("seed schema-12 rows: %v", err)
		}
	}

	// Act
	result, err := store.Migrate(ctx)

	// Assert
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if len(result.Applied) == 0 || result.Applied[0] != 13 || result.Version != SchemaVersion {
		t.Fatalf("migration result = %+v, want 13..%d applied", result, SchemaVersion)
	}
	other := ports.WithRecordReader(ctx, domain.RecordReader{UserID: "u2", OwnPrivate: true})
	records, err := store.ListNotes(other, ListOptions{ProjectID: "legacy"})
	if err != nil || len(records) != 2 {
		t.Fatalf("legacy notes after upgrade = %+v, %v", records, err)
	}
	for _, record := range records {
		if record.Visibility != domain.VisibilityProject {
			t.Fatalf("%s visibility = %q, want project", record.ID, record.Visibility)
		}
	}
	trail, err := store.ListRevisions(other, RevisionFilter{EntityKind: "note", EntityID: "note_legacy_owned"})
	if err != nil || len(trail) != 1 || trail[0].Visibility != domain.VisibilityProject {
		t.Fatalf("legacy trail = %+v, %v", trail, err)
	}
}

// TestRevisionAccessResolution pins how revisionAccessJoin judges a revision:
// by its stamp, by the live row when the revision has no stamp (written
// before stamping), by the delete stamp after the row is gone, and as
// unknown (NULL, shown like project) without row or stamp.
func TestRevisionAccessResolution(t *testing.T) {
	// Arrange
	f := newVisibilityFixture(t)
	// A legacy private note: its create revision lost the stamp.
	legacy, _, err := f.store.CreateNote(ports.WithWriteVisibility(f.owner, domain.VisibilityPrivate), domain.Note{ProjectID: "vis", Title: "legacy", Body: "b"})
	if err != nil {
		t.Fatalf("create legacy: %v", err)
	}
	if _, err := f.store.pool.Exec(f.ctx, `UPDATE revisions SET detail = '{"project_id": "vis"}' WHERE entity_id = $1`, legacy.ID); err != nil {
		t.Fatalf("strip stamp: %v", err)
	}
	if _, err := f.store.DeleteNote(f.owner, f.private.ID, 0); err != nil {
		t.Fatalf("delete private: %v", err)
	}
	if _, err := f.store.pool.Exec(f.ctx, `INSERT INTO revisions (entity_kind, entity_id, detail) VALUES ('note', 'note_ghost', '{}')`); err != nil {
		t.Fatalf("insert ghost revision: %v", err)
	}
	cases := []struct {
		name       string
		id         string
		ownerSees  int
		otherSees  int
		visibility domain.Visibility
	}{
		{"live row, stamped create", f.shared.ID, 1, 1, domain.VisibilityProject},
		{"live row, unstamped revision", legacy.ID, 1, 0, domain.VisibilityPrivate},
		{"deleted row with stamp", f.private.ID, 2, 0, domain.VisibilityPrivate},
		{"deleted row without stamp", "note_ghost", 1, 1, ""},
	}
	for _, tc := range cases {
		filter := RevisionFilter{EntityKind: "note", EntityID: tc.id}
		// Act
		ownerTrail, err := f.store.ListRevisions(f.owner, filter)
		if err != nil {
			t.Fatalf("%s: owner: %v", tc.name, err)
		}
		otherTrail, err := f.store.ListRevisions(f.other, filter)
		if err != nil {
			t.Fatalf("%s: other: %v", tc.name, err)
		}
		// Assert
		if len(ownerTrail) != tc.ownerSees || len(otherTrail) != tc.otherSees {
			t.Fatalf("%s: owner sees %d, other sees %d; want %d, %d", tc.name, len(ownerTrail), len(otherTrail), tc.ownerSees, tc.otherSees)
		}
		for _, record := range ownerTrail {
			if record.Visibility != tc.visibility {
				t.Fatalf("%s: judged %q, want %q", tc.name, record.Visibility, tc.visibility)
			}
		}
	}
	// SkipAccess is honoured only for a reader that filters nothing.
	system := ports.WithRecordReader(f.ctx, domain.SystemReader())
	all, err := f.store.ListRevisions(system, RevisionFilter{EntityKind: "note", EntityID: f.private.ID, SkipAccess: true})
	if err != nil || len(all) != 2 || all[0].Visibility != "" {
		t.Fatalf("skip-access trail = %+v, %v", all, err)
	}
	filtered, err := f.store.ListRevisions(f.other, RevisionFilter{EntityKind: "note", EntityID: f.private.ID, SkipAccess: true})
	if err != nil || len(filtered) != 0 {
		t.Fatalf("SkipAccess bypassed the filter: %+v, %v", filtered, err)
	}
}

// TestUpdateReadsVisibilityUnderTheRowLock is WP2 leftover A: an update
// locks the row before it writes its revision, so a share that holds the row
// makes the update wait and the update then reports the visibility the share
// committed (the HTTP layer publishes the event with it).
func TestUpdateReadsVisibilityUnderTheRowLock(t *testing.T) {
	for _, kind := range []string{"note", "decision", "attempt"} {
		t.Run(kind, func(t *testing.T) {
			// Arrange
			f := newVisibilityFixture(t)
			id, table := lockOrderingRecord(t, f, kind)
			share, err := f.store.Pool().Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = share.Rollback(f.ctx) }()
			if _, err := share.Exec(f.ctx, `UPDATE `+table+` SET visibility = 'private' WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			// Act
			done := make(chan domain.Visibility, 1)
			failed := make(chan error, 1)
			go func() {
				visibility, err := lockOrderingUpdate(f, kind, id)
				if err != nil {
					failed <- err
					return
				}
				done <- visibility
			}()
			select {
			case <-done:
				t.Fatal("the update did not wait for the row lock")
			case err := <-failed:
				t.Fatal(err)
			case <-time.After(300 * time.Millisecond):
			}
			if err := share.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			// Assert
			select {
			case visibility := <-done:
				if visibility != domain.VisibilityPrivate {
					t.Fatalf("update reported visibility %q, want private", visibility)
				}
			case err := <-failed:
				t.Fatal(err)
			case <-time.After(10 * time.Second):
				t.Fatal("the update never finished")
			}
		})
	}
}

func lockOrderingRecord(t *testing.T, f visibilityFixture, kind string) (string, string) {
	t.Helper()
	switch kind {
	case "decision":
		record, _, err := f.store.CreateDecision(f.owner, domain.Decision{ProjectID: "vis", Title: "d"})
		if err != nil {
			t.Fatal(err)
		}
		return record.ID, "decisions"
	case "attempt":
		record, _, err := f.store.CreateAttempt(f.owner, domain.Attempt{ProjectID: "vis", Title: "a"})
		if err != nil {
			t.Fatal(err)
		}
		return record.ID, "attempts"
	default:
		return f.shared.ID, "notes"
	}
}

func lockOrderingUpdate(f visibilityFixture, kind, id string) (domain.Visibility, error) {
	switch kind {
	case "decision":
		record, _, err := f.store.UpdateDecision(f.owner, domain.Decision{ID: id, ProjectID: "vis", Title: "d2"}, 0)
		return record.Visibility, err
	case "attempt":
		record, _, err := f.store.UpdateAttempt(f.owner, domain.Attempt{ID: id, ProjectID: "vis", Title: "a2"}, 0)
		return record.Visibility, err
	default:
		record, _, err := f.store.UpdateNote(f.owner, domain.Note{ID: id, ProjectID: "vis", Title: "t2", Body: "b2"}, 0)
		return record.Visibility, err
	}
}
