package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// bulkMemoryTexts are memory lines the digest turns into note proposals:
// long enough, no decision wording, and far apart for the simhash check.
var bulkMemoryTexts = []string{
	"The staging cluster rotates its certificates every ninety days through the renewal job.",
	"Parser fixtures live next to the grammar files so the golden tests can find them quickly.",
	"Our weekly backup of the reporting database runs on Sunday nights in the eastern region.",
	"Frontend translations are exported from the spreadsheet before each sprint review meeting.",
}

// setupBulkPromoteBrain imports count memories through a memory-jsonl
// connection "mem" and digests them into pending proposals of project demo.
func setupBulkPromoteBrain(t *testing.T, count int) (string, *fsstore.Store) {
	t.Helper()
	cfgPath := setupCatchupBrain(t)
	dataDir := filepath.Dir(cfgPath)
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	connections, err := fsstore.NewConnectionStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "memories.jsonl")
	var lines strings.Builder
	for index := 0; index < count; index++ {
		fmt.Fprintf(&lines, "{\"id\":\"m-%03d\",\"text\":%q}\n", index, bulkMemoryTexts[index])
	}
	if err := os.WriteFile(file, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	connection := domain.Connection{ID: "mem", Provider: "memory-jsonl", Projects: []string{"demo"},
		Settings: map[string]string{"paths": file}}
	if err := connections.Create(context.Background(), connection); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runForTest(t, "connection", "run", "mem", "--config", cfgPath); code != 0 {
		t.Fatalf("connection run: exit %d: %s", code, stderr)
	}
	// The memory digest needs a built search index (its identity map).
	if code, _, stderr := runForTest(t, "index", "--rebuild", "--config", cfgPath); code != 0 {
		t.Fatalf("index: exit %d: %s", code, stderr)
	}
	if code, _, stderr := runForTest(t, "digest", "--config", cfgPath, "--source", "mem", "--write"); code != 0 {
		t.Fatalf("digest: exit %d: %s", code, stderr)
	}
	if pending := pendingCLIProposals(t, store); len(pending) != count {
		t.Fatalf("pending proposals = %d, want %d", len(pending), count)
	}
	return cfgPath, store
}

// importedCLINotes are the notes whose source is connection mem.
func importedCLINotes(t *testing.T, store *fsstore.Store) []domain.Note {
	t.Helper()
	notes, err := store.ListNotes(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.Note
	for _, note := range notes {
		if note.Source != nil && note.Source.ConnectionID == "mem" {
			out = append(out, note)
		}
	}
	return out
}

// jsonBulkPromoteOut is the --json payload the tests read.
type jsonBulkPromoteOut struct {
	Schema int `json:"schema"`
	Data   struct {
		Project            string   `json:"project"`
		Connection         string   `json:"connection"`
		Selected           int      `json:"selected"`
		Promoted           int      `json:"promoted"`
		SkippedRule        int      `json:"skipped_rule"`
		Failed             int      `json:"failed"`
		Remaining          int      `json:"remaining"`
		DryRun             bool     `json:"dry_run"`
		Interrupted        bool     `json:"interrupted"`
		RecordIDs          []string `json:"record_ids"`
		RecordIDsTruncated bool     `json:"record_ids_truncated"`
		Failures           []struct {
			ID     string `json:"id"`
			Reason string `json:"reason"`
		} `json:"failures"`
	} `json:"data"`
}

func decodeBulkPromote(t *testing.T, stdout string) jsonBulkPromoteOut {
	t.Helper()
	var out jsonBulkPromoteOut
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if out.Schema != 1 {
		t.Fatalf("schema = %d", out.Schema)
	}
	return out
}

func TestPromoteSourceRefusesUsageErrors(t *testing.T) {
	cfgPath, _ := setupBulkPromoteBrain(t, 1)
	proposalID := pendingCLIProposals(t, setupStoreOf(t, cfgPath))[0].ID
	cases := map[string][]string{
		"positional id":      {"--source", "mem", "--yes", proposalID},
		"dismiss":            {"--source", "mem", "--yes", "--dismiss"},
		"force":              {"--source", "mem", "--yes", "--force"},
		"allow duplicate":    {"--source", "mem", "--yes", "--allow-duplicate"},
		"title":              {"--source", "mem", "--yes", "--title", "T"},
		"as":                 {"--source", "mem", "--yes", "--as", "note"},
		"status":             {"--source", "mem", "--yes", "--status", "accepted"},
		"snooze":             {"--source", "mem", "--yes", "--snooze", "7d"},
		"unsnooze":           {"--source", "mem", "--yes", "--unsnooze"},
		"missing yes":        {"--source", "mem"},
		"blank source":       {"--source", " ", "--yes", proposalID},
		"empty source":       {"--source", "", "--yes"},
		"idea kind":          {"--source", "mem", "--yes", "--kind", "idea"},
		"confidence":         {"--source", "mem", "--yes", "--min-confidence", "1.5"},
		"negative limit":     {"--source", "mem", "--yes", "--limit", "-1"},
		"bulk flag alone":    {"--limit", "3", proposalID},
		"unknown connection": {"--source", "nope", "--yes"},
		"unknown project":    {"--source", "mem", "--yes", "--project", "missing"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runForTest(t, append([]string{"promote", "--config", cfgPath}, args...)...)

			if code != 2 || stderr == "" {
				t.Fatalf("exit %d, stderr %q; want 2 with a message", code, stderr)
			}
		})
	}
	if pending := pendingCLIProposals(t, setupStoreOf(t, cfgPath)); len(pending) != 1 {
		t.Fatalf("usage errors changed proposals: %d pending", len(pending))
	}
}

func setupStoreOf(t *testing.T, cfgPath string) *fsstore.Store {
	t.Helper()
	store, err := fsstore.New(filepath.Dir(cfgPath))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestPromoteSourceDryRunThenRunJSON(t *testing.T) {
	cfgPath, store := setupBulkPromoteBrain(t, 3)

	code, stdout, stderr := runForTest(t, "promote", "--config", cfgPath, "--source", "mem", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("dry run: exit %d: %s", code, stderr)
	}
	preview := decodeBulkPromote(t, stdout)
	if !preview.Data.DryRun || preview.Data.Selected != 3 || preview.Data.Promoted != 3 ||
		preview.Data.RecordIDs == nil || len(preview.Data.RecordIDs) != 0 || preview.Data.Project != "demo" || preview.Data.Connection != "mem" {
		t.Fatalf("preview = %+v", preview.Data)
	}
	if notes := importedCLINotes(t, store); len(notes) != 0 {
		t.Fatalf("dry run wrote %d notes", len(notes))
	}

	code, stdout, stderr = runForTest(t, "promote", "--config", cfgPath, "--source", "mem", "--yes", "--limit", "2", "--json")
	if code != 0 {
		t.Fatalf("run: exit %d: %s", code, stderr)
	}
	run := decodeBulkPromote(t, stdout)
	if run.Data.DryRun || run.Data.Promoted != 2 || run.Data.Remaining != 1 || len(run.Data.RecordIDs) != 2 || run.Data.RecordIDsTruncated {
		t.Fatalf("run = %+v", run.Data)
	}

	code, stdout, stderr = runForTest(t, "promote", "--config", cfgPath, "--source", "mem", "--yes")
	if code != 0 {
		t.Fatalf("text run: exit %d: %s", code, stderr)
	}
	for _, want := range []string{"selected: 1", "promoted: 1", "skipped_duplicate: 0", "failed: 0", "remaining: 0"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("text summary missing %q:\n%s", want, stdout)
		}
	}
	notes := importedCLINotes(t, store)
	if len(notes) != 3 {
		t.Fatalf("imported notes = %d, want 3", len(notes))
	}
	for _, note := range notes {
		if note.Provenance.Origin != domain.OriginImport || note.Provenance.Reviewed {
			t.Fatalf("note %s provenance = %+v, want an unreviewed import", note.ID, note.Provenance)
		}
	}

	code, stdout, _ = runForTest(t, "promote", "--config", cfgPath, "--source", "mem", "--yes")
	if code != 0 || strings.TrimSpace(stdout) != "connection mem, project demo: no pending proposals" {
		t.Fatalf("nothing selected: exit %d:\n%s", code, stdout)
	}
}

// A connection whose provider emits no memory items is refused with exit 2
// and nothing is written: its proposals would not stay quarantined.
func TestPromoteSourceRefusesNonMemoryConnection(t *testing.T) {
	cfgPath, store := setupPromoteBrain(t, domain.PublishShared)
	addPromoteCLIItem(t, store, promoteClosedCLIItem("issue-00", "Bulk issue 00"))
	if code, _, stderr := runForTest(t, "digest", "--config", cfgPath, "--source", "gh", "--write"); code != 0 {
		t.Fatalf("digest: exit %d: %s", code, stderr)
	}
	before := pendingCLIProposals(t, store)

	for _, mode := range []string{"--yes", "--dry-run"} {
		code, _, stderr := runForTest(t, "promote", "--config", cfgPath, "--source", "gh", mode)

		if code != 2 || !strings.Contains(stderr, "memory connections only") {
			t.Fatalf("%s: exit %d, stderr %q", mode, code, stderr)
		}
	}
	if after := pendingCLIProposals(t, store); len(after) != len(before) || len(before) != 1 {
		t.Fatalf("pending proposals %d -> %d", len(before), len(after))
	}
	if decisions, _ := store.ListDecisions(context.Background(), "demo"); len(decisions) != 0 {
		t.Fatalf("refused run wrote %d decisions", len(decisions))
	}
}

// An interrupted run prints its summary, exits 130 and a rerun continues.
func TestPromoteSourceInterruptExits130AndResumes(t *testing.T) {
	cfgPath, store := setupBulkPromoteBrain(t, 3)
	original := bulkSignalContext
	t.Cleanup(func() { bulkSignalContext = original })
	bulkSignalContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx, cancel
	}

	code, stdout, stderr := runForTest(t, "promote", "--config", cfgPath, "--source", "mem", "--yes", "--json")

	if code != exitInterrupted || !strings.Contains(stderr, "interrupted") {
		t.Fatalf("interrupted: exit %d, stderr %q", code, stderr)
	}
	stopped := decodeBulkPromote(t, stdout)
	if !stopped.Data.Interrupted || stopped.Data.Promoted != 0 || stopped.Data.Remaining != 3 {
		t.Fatalf("interrupted summary = %+v", stopped.Data)
	}
	bulkSignalContext = original
	code, stdout, stderr = runForTest(t, "promote", "--config", cfgPath, "--source", "mem", "--yes", "--json")
	if code != 0 {
		t.Fatalf("resume: exit %d: %s", code, stderr)
	}
	if resumed := decodeBulkPromote(t, stdout); resumed.Data.Interrupted || resumed.Data.Promoted != 3 || resumed.Data.Remaining != 0 {
		t.Fatalf("resumed summary = %+v", resumed.Data)
	}
	if notes := importedCLINotes(t, store); len(notes) != 3 {
		t.Fatalf("imported notes = %d, want 3", len(notes))
	}
}

func TestPromoteSourceExitsOneWhenAnyProposalFails(t *testing.T) {
	cfgPath, _ := setupBulkPromoteBrain(t, 2)
	appendConfig(t, cfgPath, "limits:\n  protected_globs:\n    - projects/demo/notes\n")

	code, stdout, _ := runForTest(t, "promote", "--config", cfgPath, "--source", "mem", "--yes", "--json")

	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	out := decodeBulkPromote(t, stdout)
	if out.Data.Failed != 2 || out.Data.Promoted != 0 || len(out.Data.Failures) != 2 || out.Data.Failures[0].Reason != "protected" {
		t.Fatalf("summary = %+v", out.Data)
	}
}

func TestPromoteSourceRefusesServerMode(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	cfgPath := filepath.Join(t.TempDir(), "brain.yaml")
	if err := os.WriteFile(cfgPath, []byte("mode: server\nserver_url: http://127.0.0.1:1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"promote", "--config", cfgPath, "--source", "mem", "--yes"},
		{"record", "review", "--config", cfgPath, "--source", "mem", "--yes"},
	} {
		code, _, stderr := runForTest(t, args...)

		if code != 2 || !strings.Contains(stderr, "local or git mode") {
			t.Fatalf("%v: exit %d, stderr %q", args[:2], code, stderr)
		}
	}
}

// A protected project refuses the whole run with exit 2, dry or real.
func TestPromoteSourceRefusesProtectedProject(t *testing.T) {
	cfgPath, store := setupBulkPromoteBrain(t, 2)
	appendConfig(t, cfgPath, "limits:\n  protected_projects:\n    - demo\n")

	for _, mode := range []string{"--yes", "--dry-run"} {
		code, _, stderr := runForTest(t, "promote", "--config", cfgPath, "--source", "mem", mode)

		if code != 2 || !strings.Contains(stderr, "protected") {
			t.Fatalf("%s: exit %d, stderr %q", mode, code, stderr)
		}
	}
	if pending := pendingCLIProposals(t, store); len(pending) != 2 {
		t.Fatalf("pending = %d, want 2", len(pending))
	}
}

// addImportedCLINote stores an unreviewed imported note whose primary origin
// is connection.
func addImportedCLINote(t *testing.T, store *fsstore.Store, connection, externalID, title string) string {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	ulid, err := domain.NewULID(now)
	if err != nil {
		t.Fatal(err)
	}
	note := domain.Note{
		ID: domain.NewRecordID("note", now, domain.Slugify(title), ulid), ProjectID: "demo",
		Title: title, Body: title + " body text",
		Source:     &domain.SourceRef{ProjectID: "demo", ConnectionID: connection, ExternalID: externalID},
		Provenance: domain.Provenance{Origin: domain.OriginImport, Trust: domain.TrustStated},
		CreatedAt:  now, UpdatedAt: now,
	}
	if _, err := store.AppendNote(context.Background(), note); err != nil {
		t.Fatal(err)
	}
	return note.ID
}

func TestRecordReviewSourceCLI(t *testing.T) {
	cfgPath, store := setupPromoteBrain(t, domain.PublishShared)
	connections, err := fsstore.NewConnectionStore(filepath.Dir(cfgPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := connections.Create(context.Background(), domain.Connection{ID: "quiet", Provider: "gitlab", Projects: []string{"demo"}}); err != nil {
		t.Fatal(err)
	}
	addImportedCLINote(t, store, "gh", "gh:1", "Imported one")
	addImportedCLINote(t, store, "gh", "gh:2", "Imported two")
	foreign := addImportedCLINote(t, store, "other", "other:1", "Imported elsewhere")
	usage := map[string][]string{
		"missing yes":      {"--source", "gh", "--project", "demo"},
		"positional id":    {"--source", "gh", "--yes", "--project", "demo", foreign},
		"all":              {"--source", "gh", "--yes", "--project", "demo", "--all"},
		"trust":            {"--source", "gh", "--yes", "--project", "demo", "--trust", "verified"},
		"limit alone":      {"--limit", "1", "--project", "demo", foreign},
		"negative limit":   {"--source", "gh", "--yes", "--project", "demo", "--limit", "-1"},
		"unknown project":  {"--source", "gh", "--yes", "--project", "missing"},
		"unknown source":   {"--source", "nope", "--yes", "--project", "demo"},
		"blank source":     {"--source", " ", "--yes", "--project", "demo"},
		"dry-run alone":    {"--dry-run", "--project", "demo", foreign},
		"review-after":     {"--source", "gh", "--yes", "--project", "demo", "--review-after", "30d"},
		"clear-review-day": {"--source", "gh", "--yes", "--project", "demo", "--clear-review-after"},
	}
	for name, args := range usage {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runForTest(t, append([]string{"record", "review", "--config", cfgPath}, args...)...)

			if code != 2 || stderr == "" {
				t.Fatalf("exit %d, stderr %q; want 2 with a message", code, stderr)
			}
		})
	}

	code, stdout, stderr := runForTest(t, "record", "review", "--config", cfgPath, "--project", "demo", "--source", "gh", "--dry-run", "--json")
	if code != 0 || !strings.Contains(stdout, `"reviewed": 2`) || !strings.Contains(stdout, `"dry_run": true`) {
		t.Fatalf("dry run: exit %d, stdout %s, stderr %s", code, stdout, stderr)
	}
	code, stdout, stderr = runForTest(t, "record", "review", "--config", cfgPath, "--project", "demo", "--source", "gh", "--yes", "--json")
	if code != 0 {
		t.Fatalf("review: exit %d: %s", code, stderr)
	}
	var out struct {
		Schema int `json:"schema"`
		Data   struct {
			Selected        int      `json:"selected"`
			Reviewed        int      `json:"reviewed"`
			AlreadyReviewed int      `json:"already_reviewed"`
			Failed          int      `json:"failed"`
			Remaining       int      `json:"remaining"`
			RecordIDs       []string `json:"record_ids"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Schema != 1 || out.Data.Selected != 2 || out.Data.Reviewed != 2 || out.Data.AlreadyReviewed != 0 ||
		out.Data.Failed != 0 || out.Data.Remaining != 0 || len(out.Data.RecordIDs) != 2 {
		t.Fatalf("review = %+v", out.Data)
	}
	notes, err := store.ListNotes(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range notes {
		if note.ID == foreign && note.Provenance.Reviewed {
			t.Fatal("a record of another connection was reviewed")
		}
	}
	code, stdout, _ = runForTest(t, "record", "review", "--config", cfgPath, "--project", "demo", "--source", "gh", "--yes")
	if code != 0 || !strings.Contains(stdout, "already_reviewed: 2") || !strings.Contains(stdout, "reviewed: 0") {
		t.Fatalf("second run: exit %d:\n%s", code, stdout)
	}
	code, stdout, _ = runForTest(t, "record", "review", "--config", cfgPath, "--project", "demo", "--source", "quiet", "--yes")
	if code != 0 || strings.TrimSpace(stdout) != "connection quiet, project demo: no records of this origin" {
		t.Fatalf("nothing selected: exit %d:\n%s", code, stdout)
	}

	original := bulkSignalContext
	t.Cleanup(func() { bulkSignalContext = original })
	addImportedCLINote(t, store, "gh", "gh:3", "Imported three")
	bulkSignalContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx, cancel
	}
	code, stdout, stderr = runForTest(t, "record", "review", "--config", cfgPath, "--project", "demo", "--source", "gh", "--yes")
	if code != exitInterrupted || !strings.Contains(stdout, "remaining: 3") {
		t.Fatalf("interrupted review: exit %d:\n%s\n%s", code, stdout, stderr)
	}
	bulkSignalContext = original
	code, stdout, _ = runForTest(t, "record", "review", "--config", cfgPath, "--project", "demo", "--source", "gh", "--yes")
	if code != 0 || !strings.Contains(stdout, "reviewed: 1") {
		t.Fatalf("resumed review: exit %d:\n%s", code, stdout)
	}
}
