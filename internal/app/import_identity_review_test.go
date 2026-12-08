package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/journal"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Review fixes of follow-up F1 (spec S8): the overlap agrees with the digest,
// promotion re-checks the identity, and verify fails without a usable map.

// overlapAgrees asserts the overlap invariant of one report entry: its new
// bucket is what the digest would propose, and the buckets add up to what the
// dry run read.
func overlapAgrees(t *testing.T, entry app.UnifyConnection) {
	t.Helper()
	o := entry.Overlap
	if o == nil {
		t.Fatalf("no overlap: %+v", entry)
	}
	if o.New != entry.Digest.WouldPropose {
		t.Fatalf("overlap new %d, digest would propose %d", o.New, entry.Digest.WouldPropose)
	}
	if sum := o.LiveInProject + o.LiveElsewhere + o.TrashOnly + o.New + o.TooShort + o.Skipped; sum != entry.Digest.Scanned {
		t.Fatalf("overlap adds up to %d, digest read %d: %+v", sum, entry.Digest.Scanned, *o)
	}
}

// addConnection adds a second memory connection over the fixture's file,
// mapped to projectID, and reads the store once through it. The account only
// tells the two connections apart (the catalogue refuses two connections with
// the same provider, base URL and account); the items carry the same external
// ids, as two imports of one store do.
func addConnection(t *testing.T, f *memoryFixture, id, projectID string) {
	t.Helper()
	ctx := context.Background()
	connections, err := fsstore.NewConnectionStore(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := connections.Create(ctx, domain.Connection{
		ID: id, Provider: "memory-jsonl", Projects: []string{projectID}, Account: id,
		Settings: map[string]string{"paths": f.file},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.host.RunConnection(ctx, app.RunConnectionOptions{ConnectionID: id}); err != nil {
		t.Fatalf("RunConnection %s: %v", id, err)
	}
}

// Item 1: for the same store the overlap's new bucket always equals the
// digest's would-propose count, whatever the digest filters out.
func TestUnifyOverlapNewEqualsWouldPropose(t *testing.T) {
	short := "too short to propose"
	cases := []struct {
		name    string
		arrange func(t *testing.T, f *memoryFixture) string // returns the project of the report
		want    app.UnifyOverlap
	}{
		{"short items", func(t *testing.T, f *memoryFixture) string {
			f.write(t, distinctMemory(1), short)
			f.run(t)
			return "demo"
		}, app.UnifyOverlap{New: 1, TooShort: 1}},
		{"items mapped to another project", func(t *testing.T, f *memoryFixture) string {
			saveProject(t, f, "zeta-team")
			f.write(t, distinctMemory(1), distinctMemory(2))
			f.run(t)
			return "zeta-team"
		}, app.UnifyOverlap{Skipped: 2}},
		{"dismissed proposals", func(t *testing.T, f *memoryFixture) string {
			f.write(t, distinctMemory(1), distinctMemory(2))
			f.run(t)
			f.digest(t, true)
			if _, err := f.app.Promote(context.Background(), app.PromoteOptions{
				ProposalID: f.proposalOf(t, "m-000").ID, ProjectID: "demo", Dismiss: true}); err != nil {
				t.Fatal(err)
			}
			return "demo"
		}, app.UnifyOverlap{New: 1, Skipped: 1}},
		{"tombstones", func(t *testing.T, f *memoryFixture) string {
			f.write(t, distinctMemory(1), distinctMemory(2), distinctMemory(3))
			f.run(t)
			tombstones := fmt.Sprintf("{\"id\":\"m-000\",\"text\":%q}\n{\"id\":\"m-001\",\"deleted\":true}\n{\"id\":\"m-002\",\"deleted\":true}\n",
				distinctMemory(1))
			if err := os.WriteFile(f.file, []byte(tombstones), 0o600); err != nil {
				t.Fatal(err)
			}
			f.run(t)
			return "demo"
		}, app.UnifyOverlap{New: 1}},
		{"identity in every bucket", func(t *testing.T, f *memoryFixture) string {
			saveProject(t, f, "zeta-team")
			f.write(t, distinctMemory(1), distinctMemory(2), distinctMemory(3), distinctMemory(4), short)
			f.run(t)
			recordFor(t, f, "demo", "m-000")
			recordFor(t, f, "zeta-team", "m-001")
			trash(t, f, recordFor(t, f, "demo", "m-002"))
			return "demo"
		}, app.UnifyOverlap{LiveInProject: 1, LiveElsewhere: 1, TrashOnly: 1, New: 1, TooShort: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newBulkFixture(t, bulkFixtureOptions{})
			project := tc.arrange(t, f)

			// Act
			report, err := f.app.UnifyReport(context.Background(), app.UnifyReportOptions{
				ConnectionID: "mem", ProjectID: project, MemoryProviders: memoryProviders, Runs: f.store})

			// Assert
			if err != nil || len(report.Connections) != 1 {
				t.Fatalf("report = %+v, %v", report, err)
			}
			entry := report.Connections[0]
			overlapAgrees(t, entry)
			if *entry.Overlap != tc.want || report.Totals.Overlap != tc.want {
				t.Fatalf("overlap = %+v, totals %+v, want %+v", *entry.Overlap, report.Totals.Overlap, tc.want)
			}
		})
	}
}

// Item 2: two connections over one store, mapped to two projects. Once the
// other connection's records exist, a pending proposal of the first is not
// promoted: single promotion refuses it unless --allow-duplicate, bulk
// promotion skips it in its own class, and --dismiss-duplicates dismisses it
// with a reason that names nothing of the other project. The dry run predicts
// the same counts.
func TestPromoteRefusesAMemoryImportedInAnotherProject(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	saveProject(t, f, "zeta-team")
	f.write(t, distinctMemory(1), distinctMemory(2), distinctMemory(3))
	f.run(t)
	f.digest(t, true) // pending proposals of "mem" in demo
	addConnection(t, f, "other", "zeta-team")
	if _, err := f.app.ProposalDigest(ctx, app.ProposalDigestOptions{ConnectionID: "other", ProjectID: "zeta-team", All: true, Write: true}); err != nil {
		t.Fatal(err)
	}
	elsewhere := bulkPromote(t, f, app.BulkPromoteOptions{ConnectionID: "other", ProjectID: "zeta-team", Yes: true})
	single := f.proposalOf(t, "m-002")

	// Act
	_, refused := f.app.Promote(ctx, app.PromoteOptions{ProposalID: single.ID, ProjectID: "demo", Yes: true})
	forced, forcedErr := f.app.Promote(ctx, app.PromoteOptions{ProposalID: single.ID, ProjectID: "demo", Yes: true, AllowDuplicate: true})
	plain := bulkPromote(t, f, app.BulkPromoteOptions{ProjectID: "demo", Yes: true})
	dry := bulkPromote(t, f, app.BulkPromoteOptions{ProjectID: "demo", DryRun: true, DismissDuplicates: true})
	dismissed := bulkPromote(t, f, app.BulkPromoteOptions{ProjectID: "demo", Yes: true, DismissDuplicates: true})
	again := bulkPromote(t, f, app.BulkPromoteOptions{ProjectID: "demo", Yes: true, DismissDuplicates: true})

	// Assert
	if elsewhere.Promoted != 3 {
		t.Fatalf("other connection = %+v", elsewhere)
	}
	if !errors.Is(refused, app.ErrImportedElsewhere) || !errors.Is(refused, domain.ErrConflict) ||
		!strings.Contains(refused.Error(), "--allow-duplicate") || strings.Contains(refused.Error(), "zeta-team") {
		t.Fatalf("single promotion err = %v", refused)
	}
	if forcedErr != nil || forced.Record.ID == "" {
		t.Fatalf("--allow-duplicate = %+v, %v", forced, forcedErr)
	}
	if plain.Selected != 2 || plain.Promoted != 0 || plain.SkippedImportedElsewhere != 2 || plain.DismissedImportedElsewhere != 0 || plain.Failed != 0 {
		t.Fatalf("plain = %+v", plain)
	}
	if dry.SkippedImportedElsewhere != 2 || dry.DismissedImportedElsewhere != 2 || dry.Promoted != 0 {
		t.Fatalf("dry = %+v", dry)
	}
	if dismissed.SkippedImportedElsewhere != 2 || dismissed.DismissedImportedElsewhere != 2 || dismissed.Failed != 0 {
		t.Fatalf("dismissed = %+v", dismissed)
	}
	if again.Selected != 0 {
		t.Fatalf("again = %+v", again)
	}
	for _, line := range []string{"m-000", "m-001"} {
		stored := f.proposalOf(t, line)
		if stored.Status != domain.ProposalDismissed || stored.DismissReason != "imported elsewhere" {
			t.Fatalf("%s = %s %q", line, stored.Status, stored.DismissReason)
		}
	}
}

// Item 8: verify, like the digest and the report, refuses to run without a
// usable identity map: no index, or an index built at another git HEAD.
func TestUnifyVerifyFailsWithoutAUsableIdentityMap(t *testing.T) {
	t.Run("stale HEAD", func(t *testing.T) {
		// Arrange: the index stamp names a HEAD the data directory is not at.
		ctx := context.Background()
		f := newBulkFixture(t, bulkFixtureOptions{})
		f.write(t, distinctMemory(1))
		f.run(t)
		if err := f.index.SetMeta(ctx, map[string]string{"indexed_from": "0123456789abcdef0123456789abcdef01234567"}); err != nil {
			t.Fatal(err)
		}

		// Act
		_, verifyErr := f.app.UnifyVerify(ctx, app.UnifyVerifyOptions{ConnectionID: "mem", ProjectID: "demo", MemoryProviders: memoryProviders})
		_, digestErr := f.app.ProposalDigest(ctx, app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true})

		// Assert
		for label, err := range map[string]error{"verify": verifyErr, "digest": digestErr} {
			if !errors.Is(err, app.ErrIdentityMapUnavailable) || !strings.Contains(err.Error(), "git HEAD moved") {
				t.Fatalf("%s err = %v", label, err)
			}
		}
	})
	t.Run("no index", func(t *testing.T) {
		// Arrange
		f := newMemoryFixture(t)
		f.write(t, distinctMemory(1))
		f.run(t)
		bare := withoutIndex(t, f)

		// Act
		_, err := bare.UnifyVerify(context.Background(), app.UnifyVerifyOptions{ConnectionID: "mem", ProjectID: "demo", MemoryProviders: memoryProviders})

		// Assert
		if !errors.Is(err, app.ErrIdentityMapUnavailable) || !strings.Contains(err.Error(), "brain index --rebuild") {
			t.Fatalf("verify err = %v", err)
		}
	})
}

// Item 8: the rehearsal shape on synthetic data. A store imported earlier
// into two projects by the one-shot importer (records carry the external
// ids), then merged and trashed in part; a new connection mapped to one
// project proposes only the memories nobody imported, and the report, the
// gate's input and verify all agree.
func TestRehearsalShapeProposesOnlyNewMemories(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	saveProject(t, f, "zeta-team")
	texts := make([]string, 0, 9)
	for seed := range 8 {
		texts = append(texts, distinctMemory(200+seed))
	}
	f.write(t, append(texts, "a short line")...)
	f.run(t)
	f.run(t) // a clean second run, as the runbook asks before verify
	recordFor(t, f, "demo", "m-000")
	recordFor(t, f, "demo", "m-001")
	recordFor(t, f, "zeta-team", "m-002")
	recordFor(t, f, "zeta-team", "m-003")
	trash(t, f, recordFor(t, f, "demo", "m-004"))
	survivor, absorbed := recordFor(t, f, "demo", "m-005"), recordFor(t, f, "demo", "m-006")
	if _, err := f.app.Merge(ctx, app.MergeOptions{ProjectID: "demo", Survivor: survivor, Duplicates: []string{absorbed}, Apply: true}); err != nil {
		t.Fatalf("Merge: %v", err)
	}

	// Act
	preview := dryDigest(t, f, false)
	before := reportOf(t, f)
	f.digest(t, true)
	proposed := verifyStage(t, f, app.VerifyStageProposed)
	promoted := bulkPromote(t, f, app.BulkPromoteOptions{Yes: true})
	done := verifyStage(t, f, app.VerifyStagePromoted)

	// Assert
	if got := proposedExternalIDs(preview); len(got) != 1 || !got[f.id("m-007")] {
		t.Fatalf("proposed = %v", got)
	}
	want := app.UnifyOverlap{LiveInProject: 4, LiveElsewhere: 2, TrashOnly: 1, New: 1, TooShort: 1}
	if *before.Overlap != want || before.Stage != app.StageIncomplete {
		t.Fatalf("overlap = %+v stage %q, want %+v", *before.Overlap, before.Stage, want)
	}
	overlapAgrees(t, before)
	reconciles(t, preview.Counts)
	if !proposed.Passed || !done.Passed || promoted.Promoted != 1 {
		t.Fatalf("proposed = %+v, done = %+v, promoted = %+v", proposed, done, promoted)
	}
	if after := reportOf(t, f); after.Overlap.New != 0 || after.Stage != app.StagePromoted {
		t.Fatalf("after = %+v stage %q", *after.Overlap, after.Stage)
	}
}

func verifyStage(t *testing.T, f *memoryFixture, stage string) app.UnifyVerifyResult {
	t.Helper()
	result, err := f.app.UnifyVerify(context.Background(), app.UnifyVerifyOptions{ConnectionID: "mem", ProjectID: "demo",
		ExpectStage: stage, MemoryProviders: memoryProviders, Runs: f.store})
	if err != nil {
		t.Fatalf("UnifyVerify: %v", err)
	}
	return result
}

// withoutIndex builds an application over the fixture's data with no search
// index at all.
func withoutIndex(t *testing.T, f *memoryFixture) *app.App {
	t.Helper()
	connections, err := fsstore.NewConnectionStore(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.DataDir = f.dataDir
	cfg.User = "alice"
	return app.New(cfg, app.Dependencies{Store: f.store, Connections: connections, Items: f.store.Items(),
		Proposals: f.store, Now: func() time.Time { return f.clock }})
}

// selfRelationCheck runs doctor and returns its self-relations check.
func selfRelationCheck(t *testing.T, f *memoryFixture, fix bool) app.DoctorCheck {
	t.Helper()
	report, err := f.app.Doctor(context.Background(), app.DoctorOptions{Fix: fix})
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range report.Checks {
		if check.Name == "self-relations" {
			return check
		}
	}
	t.Fatalf("no self-relations check in %+v", report.Checks)
	return app.DoctorCheck{}
}

// Item 3: doctor reports a record whose stored relation list names itself
// (left by a merge of engine 0.32) and --fix removes exactly that relation,
// once: the record's other relation stays, a journal line names the repair,
// and a second run finds nothing.
func TestDoctorRemovesSelfRelations(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	for _, note := range []domain.Note{
		{ID: "note-other", ProjectID: "demo", Title: "Other", Body: "the other note", CreatedAt: f.clock},
		{ID: "note-damaged", ProjectID: "demo", Title: "Damaged", Body: "the damaged note", CreatedAt: f.clock,
			Relations: domain.RelationList{{Target: "note-other", Relation: domain.RelationRelatesTo},
				{Target: "note-placeholder", Relation: domain.RelationRelatesTo}}},
	} {
		if _, err := f.store.AppendNote(ctx, note); err != nil {
			t.Fatal(err)
		}
	}
	notesDir := filepath.Join(f.dataDir, "projects", "demo", "notes")
	files, err := filepath.Glob(filepath.Join(notesDir, "*.md"))
	if err != nil || len(files) != 1 {
		t.Fatalf("notes files = %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], []byte(strings.ReplaceAll(string(data), "note-placeholder", "note-damaged")), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	reported := selfRelationCheck(t, f, false)
	fixed := selfRelationCheck(t, f, true)
	again := selfRelationCheck(t, f, true)

	// Assert
	if reported.Status != "warn" || reported.Code != "self-relation" || !strings.Contains(reported.Message, "demo/note-damaged") ||
		!strings.Contains(reported.Message, "brain doctor --fix") {
		t.Fatalf("reported = %+v", reported)
	}
	if fixed.Status != "ok" || !strings.Contains(fixed.Message, "removed the relation to itself from 1 records") {
		t.Fatalf("fixed = %+v", fixed)
	}
	if again.Status != "ok" || again.Message != "no record relates to itself" {
		t.Fatalf("again = %+v", again)
	}
	notes, err := f.store.ListNotes(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range notes {
		if note.ID == "note-damaged" && (len(note.Relations) != 1 || note.Relations[0].Target != "note-other") {
			t.Fatalf("relations = %+v", note.Relations)
		}
	}
	after, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(after), `"target":"note-damaged"`) != 0 || strings.Count(string(after), `"target":"note-other"`) != 1 {
		t.Fatalf("file after the fix:\n%s", after)
	}
	journals, err := filepath.Glob(filepath.Join(f.dataDir, journal.Dir, "*.jsonl"))
	if err != nil || len(journals) == 0 {
		t.Fatalf("journals = %v, %v", journals, err)
	}
	lines := 0
	for _, path := range journals {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines += strings.Count(string(data), "note-damaged relation to itself removed by brain doctor --fix")
	}
	if lines != 1 {
		t.Fatalf("journal repair lines = %d, want 1", lines)
	}
}

// Item 5: more matches than the lookup bound in a project sorted before the
// digest's own cannot turn the own project's hit into "imported elsewhere".
func TestIdentityPrefersTheOwnProjectOverManyOtherMatches(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	saveProject(t, f, "aaa-team")
	f.write(t, distinctMemory(1))
	f.run(t)
	source := &domain.SourceRef{ConnectionID: "mem", ExternalID: f.id("m-000")}
	for n := range ports.MaxExternalIDMatches + 1 {
		if _, err := f.store.AppendNote(ctx, domain.Note{ID: fmt.Sprintf("note-copy-%03d", n), ProjectID: "aaa-team",
			Title: "Copy", Body: fmt.Sprintf("copy %d", n), CreatedAt: f.clock, Source: source}); err != nil {
			t.Fatal(err)
		}
	}
	recordFor(t, f, "demo", "m-000")
	if _, err := f.app.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatal(err)
	}

	// Act
	digest := dryDigest(t, f, false)

	// Assert
	if digest.Counts.Duplicates != 1 || digest.Counts.ImportedElsewhere != 0 {
		t.Fatalf("counts = %+v", digest.Counts)
	}
}

// Re-review item 1: an older engine skipped the whole daily file that held a
// self relation, so the index has none of that file's records. --fix marks the
// index dirty, and the next identity check reindexes: the external id of a
// sibling record of the repaired file is then found, so the digest does not
// propose that memory again.
func TestDoctorFixMarksTheIndexForRepairOfTheWholeFile(t *testing.T) {
	// Arrange: the index is built before the file exists, as an engine that
	// skipped the file would have left it.
	ctx := context.Background()
	f := newBulkFixture(t, bulkFixtureOptions{})
	f.write(t, distinctMemory(1))
	f.run(t)
	if _, err := f.app.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	sibling := f.id("m-000")
	for _, note := range []domain.Note{
		{ID: "note-sibling", ProjectID: "demo", Title: "Sibling", Body: "imported earlier", CreatedAt: f.clock,
			Source: &domain.SourceRef{ConnectionID: "mem", ExternalID: sibling}},
		{ID: "note-damaged", ProjectID: "demo", Title: "Damaged", Body: "the damaged note", CreatedAt: f.clock,
			Relations: domain.RelationList{{Target: "note-placeholder", Relation: domain.RelationRelatesTo}}},
	} {
		if _, err := f.store.AppendNote(ctx, note); err != nil {
			t.Fatal(err)
		}
	}
	files, err := filepath.Glob(filepath.Join(f.dataDir, "projects", "demo", "notes", "*.md"))
	if err != nil || len(files) != 1 {
		t.Fatalf("notes files = %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], []byte(strings.ReplaceAll(string(data), "note-placeholder", "note-damaged")), 0o600); err != nil {
		t.Fatal(err)
	}
	if matches, err := f.app.FindByExternalID(ctx, "", sibling); err != nil || len(matches) != 0 {
		t.Fatalf("before the fix the index already holds the sibling: %+v, %v", matches, err)
	}

	// Act
	reported := selfRelationCheck(t, f, false)
	fixed := selfRelationCheck(t, f, true)
	_, markerErr := os.Stat(filepath.Join(f.dataDir, "index", "dirty"))
	digest := dryDigest(t, f, false) // the identity check completes the repair
	matches, findErr := f.app.FindByExternalID(ctx, "", sibling)

	// Assert
	if !strings.Contains(reported.Message, "the index may be missing the other records of those files") {
		t.Fatalf("reported = %+v", reported)
	}
	if fixed.Status != "ok" || !strings.Contains(fixed.Message, "brain index --rebuild") {
		t.Fatalf("fixed = %+v", fixed)
	}
	if markerErr != nil {
		t.Fatalf("index/dirty after --fix: %v", markerErr)
	}
	if findErr != nil || len(matches) != 1 || matches[0].ProjectID != "demo" {
		t.Fatalf("sibling after the repair = %+v, %v", matches, findErr)
	}
	if digest.Counts.Created != 0 || digest.Counts.Duplicates != 1 {
		t.Fatalf("digest counts = %+v", digest.Counts)
	}
}
