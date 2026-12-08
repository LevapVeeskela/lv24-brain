package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/mcpserver"
)

func recordCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runForTest(t, args...)
}

func recordCLIOK(t *testing.T, args ...string) string {
	t.Helper()
	code, stdout, stderr := recordCLI(t, args...)
	if code != 0 {
		t.Fatalf("%v exit %d: %s", args, code, stderr)
	}
	return stdout
}

// recordJSONData decodes the --json envelope and returns its data.
func recordJSONData(t *testing.T, stdout string) any {
	t.Helper()
	var doc struct {
		Schema int `json:"schema"`
		Data   any `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	return doc.Data
}

func TestRecordCLILifecycle(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	recordCLIOK(t, "init", "--mode", "local", "--data-dir", dataDir)
	recordCLIOK(t, "note", "--create", "--config", cfg, "--project", "demo", "--title", "Kickoff", "--body", "first line\nsecond line")
	proposed := strings.Fields(recordCLIOK(t, "decision", "--create", "--config", cfg, "--project", "demo",
		"--title", "Use fsstore", "--context", "Need persistence", "--alternatives", "sqlite,postgres"))[1]
	accepted := strings.Fields(recordCLIOK(t, "decision", "--create", "--config", cfg, "--project", "demo",
		"--title", "Use sqlite", "--status", "accepted"))[1]

	// list: every kind, then the kind and status filters.
	all := recordCLIOK(t, "record", "list", "demo", "--config", cfg)
	if !strings.Contains(all, "  note  ") || !strings.Contains(all, "  decision  "+proposed+"  [proposed]  Use fsstore") {
		t.Fatalf("list = %q", all)
	}
	decisions := recordCLIOK(t, "record", "list", "--project", "demo", "--kind", "decision", "--config", cfg)
	if strings.Contains(decisions, "  note  ") || strings.Count(decisions, "\n") != 2 {
		t.Fatalf("kind filter = %q", decisions)
	}
	onlyAccepted := recordCLIOK(t, "record", "list", "demo", "--status", "accepted", "--config", cfg)
	if strings.TrimSpace(onlyAccepted) == "" || hasID(onlyAccepted, proposed) || !strings.Contains(onlyAccepted, "[accepted]") {
		t.Fatalf("status filter = %q", onlyAccepted)
	}
	if code, _, stderr := recordCLI(t, "record", "list", "demo", "--since", "0", "--config", cfg); code != 2 || stderr == "" {
		t.Fatalf("--since 0 = exit %d", code)
	}
	if code, _, _ := recordCLI(t, "record", "list", "demo", "--since", "soon", "--config", cfg); code != 2 {
		t.Fatalf("--since soon = exit %d, want 2", code)
	}
	recent := recordCLIOK(t, "record", "list", "demo", "--since", "7d", "--config", cfg)
	if !hasID(recent, proposed) {
		t.Fatalf("--since 7d dropped a new record: %q", recent)
	}
	data, ok := recordJSONData(t, recordCLIOK(t, "record", "list", "demo", "--kind", "decision", "--json", "--config", cfg)).([]any)
	if !ok || len(data) != 2 || data[0].(map[string]any)["kind"] != "decision" {
		t.Fatalf("list --json data = %v", data)
	}

	// show: human and JSON.
	human := recordCLIOK(t, "record", "show", proposed, "--project", "demo", "--config", cfg)
	for _, want := range []string{"title: Use fsstore", "status: proposed", "context: Need persistence", "alternatives:\n  - sqlite\n  - postgres"} {
		if !strings.Contains(human, want) {
			t.Fatalf("show missing %q in %q", want, human)
		}
	}
	shown := recordJSONData(t, recordCLIOK(t, "record", "show", proposed, "--project", "demo", "--json", "--config", cfg)).(map[string]any)
	record := shown["record"].(map[string]any)
	if shown["kind"] != "decision" || record["context"] != "Need persistence" || record["project_id"] != "demo" {
		t.Fatalf("show --json = %v", shown)
	}

	// status change and supersede.
	if out := recordCLIOK(t, "record", "status", proposed, "accepted", "--project", "demo", "--config", cfg); strings.TrimSpace(out) != "decision "+proposed+": accepted" {
		t.Fatalf("status = %q", out)
	}
	if code, _, _ := recordCLI(t, "record", "status", proposed, "maybe", "--project", "demo", "--config", cfg); code != 2 {
		t.Fatalf("unknown status exit %d, want 2", code)
	}
	if out := recordCLIOK(t, "record", "supersede", proposed, "--by", accepted, "--project", "demo", "--config", cfg); strings.TrimSpace(out) != "decision "+proposed+": superseded by "+accepted {
		t.Fatalf("supersede = %q", out)
	}
	if code, _, _ := recordCLI(t, "record", "supersede", proposed, "--project", "demo", "--config", cfg); code != 2 {
		t.Fatalf("supersede without --by exit %d, want 2", code)
	}

	// trash needs --yes; with it the record leaves the listing and shows in trash-list.
	if code, _, stderr := recordCLI(t, "record", "trash", accepted, "--project", "demo", "--config", cfg); code != 2 || !strings.Contains(stderr, "--yes") {
		t.Fatalf("trash without --yes = exit %d, stderr %q", code, stderr)
	}
	if out := recordCLIOK(t, "record", "list", "demo", "--config", cfg); !hasID(out, accepted) {
		t.Fatalf("refused trash removed the record: %q", out)
	}
	if out := recordCLIOK(t, "record", "trash", accepted, "--yes", "--project", "demo", "--config", cfg); !strings.Contains(out, "trashed decision "+accepted+" (brain record restore "+accepted+")") {
		t.Fatalf("trash = %q", out)
	}
	if out := recordCLIOK(t, "record", "list", "demo", "--config", cfg); hasID(out, accepted) {
		t.Fatalf("trashed record still listed: %q", out)
	}
	trashed := recordCLIOK(t, "record", "trash-list", "demo", "--config", cfg)
	if !hasID(trashed, accepted) || !strings.Contains(trashed, "Use sqlite") {
		t.Fatalf("trash-list = %q", trashed)
	}
	trashData, ok := recordJSONData(t, recordCLIOK(t, "record", "trash-list", "demo", "--json", "--config", cfg)).([]any)
	if !ok || len(trashData) != 1 || trashData[0].(map[string]any)["id"] != accepted {
		t.Fatalf("trash-list --json = %v", trashData)
	}

	// restore brings it back.
	if out := recordCLIOK(t, "record", "restore", accepted, "--project", "demo", "--config", cfg); strings.TrimSpace(out) != "restored decision "+accepted {
		t.Fatalf("restore = %q", out)
	}
	if out := recordCLIOK(t, "record", "list", "demo", "--config", cfg); !hasID(out, accepted) {
		t.Fatalf("restored record missing from list: %q", out)
	}
}

func TestRecordCLIErrors(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	recordCLIOK(t, "init", "--mode", "local", "--data-dir", dataDir)
	recordCLIOK(t, "note", "--create", "--config", cfg, "--project", "demo", "--title", "Kickoff", "--body", "x")

	if code, _, _ := recordCLI(t, "record"); code != 2 {
		t.Fatalf("bare record exit %d, want 2", code)
	}
	if code, _, _ := recordCLI(t, "record", "frobnicate", "--config", cfg); code != 2 {
		t.Fatalf("unknown subcommand exit %d, want 2", code)
	}
	if code, _, _ := recordCLI(t, "record", "show", "--project", "demo", "--config", cfg); code != 2 {
		t.Fatalf("show without id exit %d, want 2", code)
	}
	if code, _, stderr := recordCLI(t, "record", "show", "decision-missing", "--project", "demo", "--config", cfg); code != 1 || !strings.Contains(stderr, "not found") {
		t.Fatalf("missing record exit %d, stderr %q", code, stderr)
	}
	if code, _, _ := recordCLI(t, "record", "list", "--project", "nope", "--config", cfg); code != 1 {
		t.Fatalf("unknown project exit %d, want 1", code)
	}
	if code, stdout, _ := recordCLI(t, "record", "trash", "--help"); code != 0 || stdout != "" {
		t.Fatalf("trash --help exit %d", code)
	}
}

// hasID reports whether out lists id as a whole field; IDs created in the same
// second share a prefix, so a plain substring check is ambiguous.
func hasID(out, id string) bool {
	return strings.Contains(out, "  "+id+"  ")
}

// TestRecordShowPrintsSessionAttribution proves the read-back half of session
// attribution: a record written by a session hook carries its session and
// harness into `record show`, in text and in JSON.
func TestRecordShowPrintsSessionAttribution(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	recordCLIOK(t, "init", "--mode", "local", "--data-dir", dataDir)
	checkout := filepath.Join(root, "demo")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	recordCLIOK(t, "project", "set", "demo", "--add-path", checkout, "--config", cfg)
	payload := `{"cwd":` + strconv.Quote(checkout) +
		`,"last_assistant_message":"Done: expose attribution","session_id":"ses_readback"}`
	if code, _, stderr := runWithInputForTest(t, payload, "session", "end", "--hook", "claude", "--config", cfg); code != 0 {
		t.Fatalf("session end: exit %d: %s", code, stderr)
	}
	rows, ok := recordJSONData(t, recordCLIOK(t, "record", "list", "--project", "demo", "--kind", "handoff", "--json", "--config", cfg)).([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("handoffs = %v", rows)
	}
	id := rows[0].(map[string]any)["id"].(string)

	human := recordCLIOK(t, "record", "show", id, "--project", "demo", "--config", cfg)
	for _, want := range []string{"origin: agent", "reviewed: yes", "trust: stated", "session: ses_readback", "harness: claude"} {
		if !strings.Contains(human, want) {
			t.Fatalf("show missing %q in:\n%s", want, human)
		}
	}
	for _, unwanted := range []string{"last_session:", "last_harness:"} {
		if strings.Contains(human, unwanted) {
			t.Fatalf("no topic upsert happened, yet show names a last writer (%q):\n%s", unwanted, human)
		}
	}

	shown := recordJSONData(t, recordCLIOK(t, "record", "show", id, "--project", "demo", "--json", "--config", cfg)).(map[string]any)
	provenance, ok := shown["record"].(map[string]any)["provenance"].(map[string]any)
	if !ok {
		t.Fatalf("record has no provenance block: %v", shown["record"])
	}
	for field, want := range map[string]any{
		"origin": "agent", "reviewed": true, "trust": "stated",
		"quarantined": false, "needs_review": false,
		"session": "ses_readback", "harness": "claude",
	} {
		if provenance[field] != want {
			t.Fatalf("provenance[%q] = %v, want %v (block %v)", field, provenance[field], want, provenance)
		}
	}
	for _, field := range []string{"lastSession", "lastHarness"} {
		if value, ok := provenance[field]; ok {
			t.Fatalf("record without a topic upsert carries %q = %v (block %v)", field, value, provenance)
		}
	}
}

// TestRecordShowJSONMarksAQuarantinedRecord proves the review state survives
// the JSON projection: a reviewed record says so, and a quarantined one emits
// reviewed=false plus quarantined/needs_review=true instead of looking
// defaulted.
func TestRecordShowJSONMarksAQuarantinedRecord(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	recordCLIOK(t, "init", "--mode", "local", "--data-dir", dataDir)
	reviewed := strings.Fields(recordCLIOK(t, "note", "--create", "--config", cfg, "--project", "demo",
		"--title", "Owner note", "--body", "owner text",
		"--session", "ses_owner", "--harness", "opencode"))[1]

	loaded, err := config.Load(cfg)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	loaded.Security.QuarantineAgent = true
	if err := config.Save(cfg, loaded); err != nil {
		t.Fatalf("config.Save: %v", err)
	}
	quarantined := strings.Fields(recordCLIOK(t, "note", "--config", cfg, "--project", "demo",
		"--title", "Agent note", "--body", "agent text",
		"--session", "ses_quarantined", "--harness", "claude"))[1]

	for record, want := range map[string]map[string]any{
		reviewed:    {"reviewed": true, "quarantined": false, "needs_review": false, "origin": "agent"},
		quarantined: {"reviewed": false, "quarantined": true, "needs_review": true, "origin": "agent"},
	} {
		shown := recordJSONData(t, recordCLIOK(t, "record", "show", record, "--project", "demo", "--json", "--config", cfg)).(map[string]any)
		provenance, ok := shown["record"].(map[string]any)["provenance"].(map[string]any)
		if !ok {
			t.Fatalf("%s has no provenance block: %v", record, shown["record"])
		}
		for field, value := range want {
			if provenance[field] != value {
				t.Fatalf("%s provenance[%q] = %v, want %v (block %v)", record, field, provenance[field], value, provenance)
			}
		}
	}

	human := recordCLIOK(t, "record", "show", quarantined, "--project", "demo", "--config", cfg)
	for _, want := range []string{"reviewed: no", "quarantined: yes", "needs_review: yes"} {
		if !strings.Contains(human, want) {
			t.Fatalf("quarantined show missing %q in:\n%s", want, human)
		}
	}
}

// TestRecordShowPrintsLastWriterAttribution proves the read-back of the
// last-writer pair: a topic upsert keeps the creator pair and records the
// session and harness that supplied the current body.
func TestRecordShowPrintsLastWriterAttribution(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	recordCLIOK(t, "init", "--mode", "local", "--data-dir", dataDir)
	first := strings.Fields(recordCLIOK(t, "note", "--create", "--config", cfg, "--project", "demo",
		"--topic", "architecture/auth", "--title", "Auth", "--body", "v1",
		"--session", "ses_creator", "--harness", "opencode"))[1]
	recordCLIOK(t, "note", "--config", cfg, "--project", "demo",
		"--topic", "architecture/auth", "--title", "Auth", "--body", "v2",
		"--session", "ses_writer", "--harness", "claude")

	human := recordCLIOK(t, "record", "show", first, "--project", "demo", "--config", cfg)
	for _, want := range []string{
		"origin: agent", "reviewed: yes", "trust: verified",
		"session: ses_creator", "harness: opencode",
		"last_session: ses_writer", "last_harness: claude",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("show missing %q in:\n%s", want, human)
		}
	}

	shown := recordJSONData(t, recordCLIOK(t, "record", "show", first, "--project", "demo", "--json", "--config", cfg)).(map[string]any)
	provenance, ok := shown["record"].(map[string]any)["provenance"].(map[string]any)
	if !ok {
		t.Fatalf("record has no provenance block: %v", shown["record"])
	}
	for field, want := range map[string]any{
		"origin": "agent", "reviewed": true, "trust": "verified",
		"session": "ses_creator", "harness": "opencode",
		"lastSession": "ses_writer", "lastHarness": "claude",
	} {
		if provenance[field] != want {
			t.Fatalf("provenance[%q] = %v, want %v (block %v)", field, provenance[field], want, provenance)
		}
	}
}

// TestPrintRecordDetailProvenance pins the attribution block of a record
// view: the documented defaults for a record that predates provenance, and
// every stored field once a record carries one.
func TestPrintRecordDetailProvenance(t *testing.T) {
	var plain strings.Builder
	printRecordDetail(&plain, mcpserver.RecordDetail{Kind: "note", ID: "note-1"})
	for _, want := range []string{"origin: human", "reviewed: yes", "trust: verified"} {
		if !strings.Contains(plain.String(), want) {
			t.Fatalf("default provenance missing %q in:\n%s", want, plain.String())
		}
	}
	if strings.Contains(plain.String(), "session:") || strings.Contains(plain.String(), "harness:") {
		t.Fatalf("a human record names an attribution:\n%s", plain.String())
	}

	var attributed strings.Builder
	printRecordDetail(&attributed, mcpserver.RecordDetail{
		Kind: "note", ID: "note-2",
		Provenance: mcpserver.ProvenanceView{
			Origin: "agent", Reviewed: false, Trust: "stated",
			Quarantined: true, NeedsReview: true,
			Session: "ses_creator", Harness: "opencode",
			LastSession: "ses_writer", LastHarness: "claude",
		},
	})
	for _, want := range []string{
		"origin: agent", "reviewed: no", "trust: stated",
		"quarantined: yes", "needs_review: yes",
		"session: ses_creator", "harness: opencode",
		"last_session: ses_writer", "last_harness: claude",
	} {
		if !strings.Contains(attributed.String(), want) {
			t.Fatalf("attributed provenance missing %q in:\n%s", want, attributed.String())
		}
	}
}

func TestRecordShowWithoutProject(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	recordCLIOK(t, "init", "--mode", "local", "--data-dir", dataDir)

	alphaDir := filepath.Join(root, "alpha-repo")
	if err := os.MkdirAll(alphaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	recordCLIOK(t, "project", "set", "alpha", "--add-path", alphaDir, "--config", cfg)
	recordCLIOK(t, "project", "set", "beta", "--config", cfg)

	alphaNote := strings.Fields(recordCLIOK(t, "note", "--config", cfg, "--project", "alpha",
		"--title", "Alpha note", "--body", "lives in alpha"))[1]
	betaOld := strings.Fields(recordCLIOK(t, "decision", "--config", cfg, "--project", "beta",
		"--title", "Beta old", "--context", "old context"))[1]
	betaNew := strings.Fields(recordCLIOK(t, "decision", "--config", cfg, "--project", "beta",
		"--title", "Beta new", "--context", "new context", "--supersedes", betaOld))[1]

	// Even when working directory belongs to alpha, `record show <beta-id>` without
	// --project finds the unique record in beta (including --history and --json).
	t.Chdir(alphaDir)
	human := recordCLIOK(t, "record", "show", betaNew, "--config", cfg)
	if !strings.Contains(human, "project: beta") || !strings.Contains(human, "title: Beta new") {
		t.Fatalf("show beta without --project:\n%s", human)
	}
	shown := recordJSONData(t, recordCLIOK(t, "record", "show", betaOld, "--history", "--json", "--config", cfg)).(map[string]any)
	record := shown["record"].(map[string]any)
	if record["project_id"] != "beta" || record["id"] != betaOld {
		t.Fatalf("show --json without --project = %v", shown)
	}
	if hist, ok := shown["history"].([]any); !ok || len(hist) != 2 {
		t.Fatalf("history = %v, want 2-entry supersede chain", shown["history"])
	}
	alphaOut := recordCLIOK(t, "record", "show", alphaNote, "--config", cfg)
	if !strings.Contains(alphaOut, "project: alpha") {
		t.Fatalf("show alpha without --project:\n%s", alphaOut)
	}

	// Missing id without --project fails with a message naming --project.
	if code, _, stderr := recordCLI(t, "record", "show", "note-does-not-exist", "--config", cfg); code != 1 || !strings.Contains(stderr, "not found") || !strings.Contains(stderr, "--project") {
		t.Fatalf("missing without --project = exit %d, stderr %q", code, stderr)
	}

	// Same id in both projects is ambiguous without --project and resolved by --project.
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for _, proj := range []string{"alpha", "beta"} {
		if _, err := store.AppendNote(ctx, domain.Note{
			ID: "note-shared", ProjectID: proj, Title: "Shared in " + proj, Body: "body " + proj, CreatedAt: now,
		}); err != nil {
			t.Fatalf("AppendNote(%s): %v", proj, err)
		}
	}
	code, _, stderr := recordCLI(t, "record", "show", "note-shared", "--config", cfg)
	if code != 1 || !strings.Contains(stderr, "multiple projects") || !strings.Contains(stderr, "alpha") || !strings.Contains(stderr, "beta") || !strings.Contains(stderr, "--project") {
		t.Fatalf("ambiguous without --project = exit %d, stderr %q", code, stderr)
	}
	resolvedAlpha := recordCLIOK(t, "record", "show", "note-shared", "--project", "alpha", "--config", cfg)
	if !strings.Contains(resolvedAlpha, "title: Shared in alpha") {
		t.Fatalf("show --project alpha:\n%s", resolvedAlpha)
	}
}
