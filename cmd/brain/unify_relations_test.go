package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// relationsEngramTable is Engram's memory_relations table (user_version 1).
const relationsEngramTable = `
CREATE TABLE memory_relations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  sync_id TEXT NOT NULL UNIQUE,
  source_id TEXT,
  target_id TEXT,
  relation TEXT NOT NULL DEFAULT 'pending',
  reason TEXT, evidence TEXT, confidence REAL,
  judgment_status TEXT NOT NULL DEFAULT 'pending',
  marked_by_actor TEXT, marked_by_kind TEXT, marked_by_model TEXT,
  session_id TEXT,
  superseded_at TEXT,
  superseded_by_relation_id INTEGER REFERENCES memory_relations(id) ON DELETE SET NULL,
  created_at TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);`

var relationsEngramTexts = []string{
	"The nightly export keeps thirty days of snapshots and drops older ones first.",
	"Search results are ranked by recency when two scores are equal.",
	"Release builds inject the version tag through linker flags at build time.",
}

// newRelationsCLIFixture is a local brain with an engram connection over a
// store of three observations and relations between them, read once.
func newRelationsCLIFixture(t *testing.T, withRelations bool) verifyCLIFixture {
	t.Helper()
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	f := verifyCLIFixture{cfg: filepath.Join(dataDir, "brain.yaml"), dataDir: dataDir, file: filepath.Join(t.TempDir(), "engram.db")}
	db, err := sql.Open("sqlite", f.file)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{verifyEngramSchema}
	if withRelations {
		statements = append(statements, relationsEngramTable, `INSERT INTO memory_relations
			(sync_id, source_id, target_id, relation, reason, confidence, judgment_status, marked_by_kind, created_at, updated_at) VALUES
			('rel-1', 'obs-0', 'obs-1', 'related', 'same release topic', 0.9, 'judged', 'human', '2026-11-02 10:00:00', '2026-11-02 11:00:00'),
			('rel-2', 'obs-1', 'obs-2', 'supersedes', 'newer ranking rule', 1.0, 'judged', 'agent', '2026-11-02 10:00:00', '2026-11-02 11:00:00'),
			('rel-3', 'obs-2', 'obs-0', 'compatible', NULL, NULL, 'pending', NULL, '2026-11-02 10:00:00', '2026-11-02 10:00:00'),
			('rel-4', 'obs-0', 'obs-2', 'pending', NULL, NULL, 'pending', NULL, '2026-11-02 10:00:00', '2026-11-02 10:00:00'),
			('rel-5', 'obs-0', 'obs-9', 'related', NULL, NULL, 'judged', 'agent', '2026-11-02 10:00:00', '2026-11-02 10:00:00')`)
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for index, content := range relationsEngramTexts {
		if _, err := db.Exec(`INSERT INTO observations (sync_id, session_id, type, title, content, created_at, updated_at)
			VALUES (?, 'ses-1', 'discovery', ?, ?, '2026-11-01 10:00:00', '2026-11-01 10:00:00')`,
			fmt.Sprintf("obs-%d", index), fmt.Sprintf("Observation %d", index), content); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "--mode", "local", "--data-dir", dataDir},
		{"project", "set", "demo", "--config", f.cfg},
		// The memory digest needs a built search index (its identity map).
		{"index", "--rebuild", "--config", f.cfg},
		{"connection", "add", "engram", "--id", "eng", "--project", "demo", "--setting", "path=" + f.file, "--config", f.cfg},
		{"connection", "run", "eng", "--config", f.cfg},
		{"digest", "--source", "eng", "--all", "--write", "--config", f.cfg},
		{"promote", "--source", "eng", "--yes", "--config", f.cfg},
	} {
		if code, _, errOut := runForTest(t, args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut)
		}
	}
	return f
}

// importedRelations maps each imported record's external id to its relations,
// with targets named by their external ids too.
func importedRelations(t *testing.T, cfgPath string) map[string][]string {
	t.Helper()
	store := setupStoreOf(t, cfgPath)
	ctx := context.Background()
	notes, err := store.ListNotes(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	decisions, err := store.ListDecisions(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	type imported struct {
		id, external string
		relations    domain.RelationList
	}
	var records []imported
	for _, note := range notes {
		if note.Source != nil && note.Source.ConnectionID == "eng" {
			records = append(records, imported{note.ID, note.Source.ExternalID, note.Relations})
		}
	}
	for _, decision := range decisions {
		if decision.Source != nil && decision.Source.ConnectionID == "eng" {
			records = append(records, imported{decision.ID, decision.Source.ExternalID, decision.Relations})
		}
	}
	if len(records) != len(relationsEngramTexts) {
		t.Fatalf("imported records = %d, want %d", len(records), len(relationsEngramTexts))
	}
	byID := map[string]string{}
	for _, record := range records {
		byID[record.id] = strings.TrimPrefix(record.external, "engram:observations:")
	}
	out := map[string][]string{}
	for _, record := range records {
		var lines []string
		for _, relation := range record.relations.Normalize() {
			lines = append(lines, fmt.Sprintf("%s %s %s %s", relation.Relation, byID[relation.Target], relation.Status, relation.VerdictBy))
		}
		sort.Strings(lines)
		out[byID[record.id]] = lines
	}
	return out
}

func TestUnifyRelationsEndToEnd(t *testing.T) {
	// Arrange
	f := newRelationsCLIFixture(t, true)
	before := dirDigest(t, f.dataDir)

	// Act
	dryCode, dryOut, dryErr := runForTest(t, "unify", "relations", "--source", "eng", "--dry-run", "--json", "--config", f.cfg)
	afterDry := dirDigest(t, f.dataDir)
	code, out, errOut := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--json", "--config", f.cfg)
	againCode, againOut, _ := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--json", "--config", f.cfg)

	// Assert
	if dryCode != 0 || code != 0 || againCode != 0 {
		t.Fatalf("exits %d %d %d: %s %s", dryCode, code, againCode, dryErr, errOut)
	}
	if afterDry != before {
		t.Fatal("a dry run changed the data directory")
	}
	preview, result, again := connectionJSON[app.UnifyRelationsResult](t, dryOut), connectionJSON[app.UnifyRelationsResult](t, out), connectionJSON[app.UnifyRelationsResult](t, againOut)
	if result.Read != 5 || result.Written != 3 || result.SkippedUnjudged != 1 || result.Unresolved != 1 || result.RecordsChanged != 3 || result.Failed != 0 {
		t.Fatalf("run = %+v", result)
	}
	if preview.Written != result.Written || !preview.DryRun {
		t.Fatalf("preview = %+v", preview)
	}
	if again.Written != 0 || again.Already != 3 || again.RecordsChanged != 0 {
		t.Fatalf("second run = %+v", again)
	}
	want := map[string][]string{
		"obs-0": {"relates_to obs-1 accepted human"},
		"obs-1": {"supersedes obs-2 pending "},
		"obs-2": {"compatible obs-0 pending "},
	}
	got := importedRelations(t, f.cfg)
	for id, lines := range want {
		if strings.Join(got[id], "|") != strings.Join(lines, "|") {
			t.Fatalf("relations of %s = %q, want %q", id, got[id], lines)
		}
	}
}

func TestUnifyRelationsJSONShapeIsContentFree(t *testing.T) {
	// Arrange
	f := newRelationsCLIFixture(t, true)

	// Act
	code, out, _ := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--json", "--config", f.cfg)
	textCode, text, _ := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--config", f.cfg)

	// Assert
	var envelope struct {
		Schema int                        `json:"schema"`
		Data   map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil || code != 0 || envelope.Schema != 1 {
		t.Fatalf("exit %d, envelope %v: %s", code, err, out)
	}
	for _, key := range []string{"read", "written", "already", "kept_existing", "unresolved", "skipped_unjudged",
		"skipped_orphaned", "skipped_superseded", "skipped_unknown_verb", "rejected_invalid", "replaced_pending",
		"failed", "remaining", "records_changed", "dry_run", "interrupted", "written_by_verb"} {
		if _, ok := envelope.Data[key]; !ok {
			t.Errorf("JSON has no %q", key)
		}
	}
	for _, leaked := range []string{"same release topic", "newer ranking rule", "snapshots", f.file} {
		if strings.Contains(out, leaked) || strings.Contains(text, leaked) {
			t.Fatalf("output carries %q", leaked)
		}
	}
	if textCode != 0 || !strings.Contains(text, "already") {
		t.Fatalf("text exit %d:\n%s", textCode, text)
	}
}

func TestUnifyRelationsUsageExits(t *testing.T) {
	f := newRelationsCLIFixture(t, false)
	jsonl := filepath.Join(t.TempDir(), "memories.jsonl")
	if err := os.WriteFile(jsonl, []byte("{\"id\":\"m-1\",\"text\":\"A memory without relations.\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runForTest(t, "connection", "add", "memory-jsonl", "--id", "mem", "--project", "demo", "--setting", "paths="+jsonl, "--config", f.cfg); code != 0 {
		t.Fatalf("connection add: %s", errOut)
	}
	for name, test := range map[string]struct {
		args []string
		want string
	}{
		"missing yes":        {[]string{"--source", "eng"}, "--yes"},
		"missing source":     {[]string{"--yes"}, "--source"},
		"unknown connection": {[]string{"--source", "nope", "--yes"}, "unknown connection"},
		"unknown project":    {[]string{"--source", "eng", "--project", "nope", "--yes"}, "project"},
		"no relations port":  {[]string{"--source", "mem", "--yes"}, "keeps no relations"},
		"positional":         {[]string{"--source", "eng", "--yes", "extra"}, ""},
	} {
		code, _, errOut := runForTest(t, append(append([]string{"unify", "relations"}, test.args...), "--config", f.cfg)...)
		if code != 2 || !strings.Contains(errOut, test.want) {
			t.Errorf("%s: exit %d, stderr %q", name, code, errOut)
		}
	}
	// A store without the relation table is a result, not an error.
	code, out, _ := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--config", f.cfg)
	if code != 0 || !strings.Contains(out, "keeps no relations") {
		t.Fatalf("store without relations: exit %d:\n%s", code, out)
	}
}

func TestUnifyRelationsProtectedProject(t *testing.T) {
	// Arrange
	f := newRelationsCLIFixture(t, true)
	config, err := os.ReadFile(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.cfg, append(config, []byte("\nlimits:\n  protected_projects: [demo]\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	before := dirDigest(t, f.dataDir)

	// Act
	dryCode, _, dryErr := runForTest(t, "unify", "relations", "--source", "eng", "--dry-run", "--config", f.cfg)
	code, _, errOut := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--config", f.cfg)
	refused := dirDigest(t, f.dataDir)
	allowedCode, allowedOut, _ := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--allow-protected", "--json", "--config", f.cfg)

	// Assert
	if dryCode != 2 || code != 2 || !strings.Contains(dryErr, "protected") || !strings.Contains(errOut, "protected") {
		t.Fatalf("exits %d %d, stderr %q %q", dryCode, code, dryErr, errOut)
	}
	if refused != before {
		t.Fatal("a refused run changed the data directory")
	}
	if result := connectionJSON[app.UnifyRelationsResult](t, allowedOut); allowedCode != 0 || result.Written != 3 {
		t.Fatalf("--allow-protected: exit %d, %+v", allowedCode, result)
	}
}

func TestUnifyRelationsRefusesServerMode(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	cfgPath := filepath.Join(t.TempDir(), "brain.yaml")
	if err := os.WriteFile(cfgPath, []byte("mode: server\nserver_url: http://127.0.0.1:1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--config", cfgPath)
	if code != 2 || !strings.Contains(stderr, "local or git mode") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestUnifyRelationsInterruptExits130AndResumes(t *testing.T) {
	// Arrange
	f := newRelationsCLIFixture(t, true)
	original := bulkSignalContext
	t.Cleanup(func() { bulkSignalContext = original })
	bulkSignalContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx, cancel
	}

	// Act
	code, out, stderr := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--json", "--config", f.cfg)
	bulkSignalContext = original
	resumeCode, resumeOut, _ := runForTest(t, "unify", "relations", "--source", "eng", "--yes", "--json", "--config", f.cfg)

	// Assert
	if code != exitInterrupted || !strings.Contains(stderr, "interrupted") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if stopped := connectionJSON[app.UnifyRelationsResult](t, out); !stopped.Interrupted || stopped.Written != 0 {
		t.Fatalf("interrupted summary = %+v", stopped)
	}
	if resumed := connectionJSON[app.UnifyRelationsResult](t, resumeOut); resumeCode != 0 || resumed.Written != 3 {
		t.Fatalf("resume: exit %d, %+v", resumeCode, resumed)
	}
}
