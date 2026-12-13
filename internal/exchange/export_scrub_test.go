package exchange

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// Synthetic planted values. None of them is real: documentation addresses,
// fictional 555-01xx numbers and an obviously fake token shape.
const (
	plantedToken = "ghp_FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE0000"
	plantedEmail = "alice@example.com"
	plantedPhone = "+1 202 555 0143"
	plantedIPv4  = "192.0.2.10"
	plantedIPv6  = "2001:db8::42"
	plantedUser  = "alicetest"
	plantedHome  = `C:\Users\alicetest\work`
	plantedHost  = "build-host-07"
)

var scrubFixtureTime = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

// seedScrubFixture writes a small brain with every planted value. Times are
// fixed so the export lines are byte-stable across runs.
func seedScrubFixture(t *testing.T) *fsstore.Store {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t, filepath.Join(t.TempDir(), "src"))
	if err := store.PutProject(ctx, domain.Project{
		ID: "demo", Name: "demo", Kind: domain.ProjectKindApp,
		Paths:     []string{`C:\Users\alicetest\src\demo`},
		CreatedAt: scrubFixtureTime, UpdatedAt: scrubFixtureTime,
	}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	if _, err := store.AppendNote(ctx, domain.Note{
		ID: "note-contact", ProjectID: "demo", Title: "Contact " + plantedEmail,
		Body: "Call " + plantedPhone + " or mail " + plantedEmail + ".\nServer " + plantedIPv4 +
			" and " + plantedIPv6 + " on " + plantedHost + ".\nCheckout at " + plantedHome + `\demo` + ".\n",
		Tags:      []string{"contact"},
		CreatedAt: scrubFixtureTime, UpdatedAt: scrubFixtureTime,
	}); err != nil {
		t.Fatalf("AppendNote: %v", err)
	}
	if _, err := store.AppendNote(ctx, domain.Note{
		ID: "note-token", ProjectID: "demo", Title: "Token leak",
		Body:      "The CI used " + plantedToken + " by mistake.\n",
		CreatedAt: scrubFixtureTime, UpdatedAt: scrubFixtureTime,
	}); err != nil {
		t.Fatalf("AppendNote token: %v", err)
	}
	if _, err := store.AppendDecision(ctx, domain.Decision{
		ID: "decision-plain", ProjectID: "demo", Title: "Use Go 1.27.0.1", Status: domain.DecisionAccepted,
		Context:      "Release 2.10.4.1 stays; see https://docs.example.org/guide?page=2 for details.",
		Alternatives: []string{"stay on " + plantedHost},
		CreatedAt:    scrubFixtureTime, UpdatedAt: scrubFixtureTime,
	}); err != nil {
		t.Fatalf("AppendDecision: %v", err)
	}
	if _, err := store.AppendAttempt(ctx, domain.Attempt{
		ID: "attempt-ssh", ProjectID: "demo", Title: "ssh", Hypothesis: "ssh " + plantedUser + "@" + plantedIPv4,
		Result: "failed", Reason: "key missing in /home/" + plantedUser + "/.ssh",
		CreatedAt: scrubFixtureTime, UpdatedAt: scrubFixtureTime,
	}); err != nil {
		t.Fatalf("AppendAttempt: %v", err)
	}
	return store
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TestExportWithoutScrubIsUnchanged pins the bundle lines written without
// --scrub. The hashes were taken from the export code before the scrub
// option existed, so any drift in the default path fails here.
func TestExportWithoutScrubIsUnchanged(t *testing.T) {
	// Arrange
	store := seedScrubFixture(t)
	out := filepath.Join(t.TempDir(), "bundle")

	// Act
	manifest, err := Export(context.Background(), store, ExportOptions{Out: out})

	// Assert
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	want := map[string]string{
		"records.jsonl":    "66d87c748d504d6a8ff40b63b4ef2d14c7958044edb97d6495ca6efbb74bb8cc",
		"projects.jsonl":   "b5b8090efcd06c96068167fb60389a48cfca57180e9bae491cf8014384396bc0",
		"tombstones.jsonl": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
	}
	for name, sum := range want {
		if got := fileSHA(t, filepath.Join(out, name)); got != sum {
			t.Errorf("%s sha256 = %s, want %s", name, got, sum)
		}
	}
	raw, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	stable := strings.Replace(string(raw), manifest.CreatedAt, "CREATED", 1)
	sum := sha256.Sum256([]byte(stable))
	if got := hex.EncodeToString(sum[:]); got != wantManifestSHA {
		t.Errorf("manifest.json (createdAt masked) sha256 = %s, want %s\n%s", got, wantManifestSHA, stable)
	}
}

// wantManifestSHA is the manifest of the fixture with createdAt masked, taken
// from the export code before the scrub option existed. The manifest names the
// generator version, so a release bump (manifest.Generator.Version) changes it.
const wantManifestSHA = "0ae40a78a6d220bf6db3e71547211cd43206d84ca8570b4b4ef2acde33e81196"

// readBundle concatenates every file of a bundle directory.
func readBundle(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	for _, name := range []string{"manifest.json", "records.jsonl", "projects.jsonl", "tombstones.jsonl"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		all.Write(b)
	}
	return all.String()
}

func readRecordLines(t *testing.T, dir string) []RecordEntry {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "records.jsonl"))
	if err != nil {
		t.Fatalf("read records: %v", err)
	}
	var out []RecordEntry
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var re RecordEntry
		if err := json.Unmarshal([]byte(line), &re); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		out = append(out, re)
	}
	return out
}

var plantedValues = []string{plantedToken, plantedEmail, plantedPhone, plantedIPv4, plantedIPv6, plantedUser, plantedHost, "page=2"}

func TestExportScrubRemovesPlantedValues(t *testing.T) {
	// Arrange
	store := seedScrubFixture(t)
	out := filepath.Join(t.TempDir(), "bundle")

	// Act
	manifest, err := Export(context.Background(), store, ExportOptions{
		Out: out, Scrub: &scrub.Options{KnownHosts: []string{plantedHost}},
	})

	// Assert
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	all := readBundle(t, out)
	for _, value := range plantedValues {
		if strings.Contains(all, value) {
			t.Errorf("bundle still contains %q", value)
		}
	}
	report := manifest.Scrub
	if report == nil || report.Strict || report.Dropped != 0 || manifest.Counts.Records != 4 {
		t.Fatalf("manifest = %+v scrub = %+v", manifest.Counts, report)
	}
	for _, kind := range []scrub.Kind{scrub.KindSecret, scrub.KindEmail, scrub.KindPhone, scrub.KindIPv4,
		scrub.KindIPv6, scrub.KindHomePath, scrub.KindHost, scrub.KindURLQuery} {
		if report.Detectors[kind] == 0 {
			t.Errorf("report counted no %s: %+v", kind, report.Detectors)
		}
	}
	if report.Sections["project"].Fields["paths"] != 1 || report.Sections["note"].Fields["body"] == 0 {
		t.Errorf("sections = %+v", report.Sections)
	}
	byID := map[string]RecordEntry{}
	for _, re := range readRecordLines(t, out) {
		if re.ContentHash != contentHashOf(re) {
			t.Errorf("%s content hash not recomputed", re.ID)
		}
		byID[re.Kind] = re
	}
	decision := byID["decision"]
	// "Release 2.10.4.1" reads as a version and stays; "Go 1.27.0.1" has no
	// version word before it and is a valid IPv4 address, a documented false
	// positive of the IPv4 detector.
	if decision.Title != "Use Go <IPV4_1>" || decision.Context != "Release 2.10.4.1 stays; see https://docs.example.org/guide for details." {
		t.Errorf("decision = %q / %q", decision.Title, decision.Context)
	}
	if got := byID["attempt"]; got.Hypothesis != "ssh <USER_1>@<IPV4_1>" || got.Reason != "key missing in /home/<USER_1>/.ssh" {
		t.Errorf("attempt = %q / %q", got.Hypothesis, got.Reason)
	}
}

func TestExportScrubStrictDropsRecordsWithCredentials(t *testing.T) {
	// Arrange
	store := seedScrubFixture(t)
	out := filepath.Join(t.TempDir(), "bundle")

	// Act
	manifest, err := Export(context.Background(), store, ExportOptions{
		Out: out, Scrub: &scrub.Options{Strict: true, KnownHosts: []string{plantedHost}},
	})

	// Assert
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if manifest.Counts.Records != 3 || manifest.Scrub.Dropped != 1 || manifest.Scrub.Sections["note"].Dropped != 1 {
		t.Fatalf("counts=%+v scrub=%+v", manifest.Counts, manifest.Scrub)
	}
	for _, re := range readRecordLines(t, out) {
		if re.Title == "Token leak" {
			t.Fatal("strict export kept the record with the token")
		}
	}
	all := readBundle(t, out)
	for _, value := range plantedValues {
		if strings.Contains(all, value) {
			t.Errorf("bundle still contains %q", value)
		}
	}
}

func TestExportScrubIsDeterministicAndImports(t *testing.T) {
	// Arrange
	store := seedScrubFixture(t)
	first := filepath.Join(t.TempDir(), "a")
	second := filepath.Join(t.TempDir(), "b")
	opts := scrub.Options{KnownHosts: []string{plantedHost}}

	// Act
	if _, err := Export(context.Background(), store, ExportOptions{Out: first, Scrub: &opts}); err != nil {
		t.Fatalf("Export a: %v", err)
	}
	if _, err := Export(context.Background(), store, ExportOptions{Out: second, Scrub: &opts}); err != nil {
		t.Fatalf("Export b: %v", err)
	}
	dst := newTestStore(t, filepath.Join(t.TempDir(), "dst"))
	report, err := Import(context.Background(), dst, ImportOptions{From: first, CreateProjects: true})

	// Assert
	for _, name := range []string{"records.jsonl", "projects.jsonl"} {
		if fileSHA(t, filepath.Join(first, name)) != fileSHA(t, filepath.Join(second, name)) {
			t.Errorf("%s differs between two scrubbed exports", name)
		}
	}
	if err != nil || report.Created != 4 {
		t.Fatalf("import report=%+v err=%v", report, err)
	}
}

func TestScrubBundleUsesSessionNames(t *testing.T) {
	// Arrange
	records := []RecordEntry{
		{Kind: "session", ID: "s1", Summary: "Worked on build-host-07 as alicetest", Session: &SessionFields{
			Machine: "build-host-07", User: "alicetest", Git: domain.SessionGit{Branch: "alicetest/fix"},
		}},
		{Kind: "note", ID: "n1", Body: "build-host-07 is slow", Relations: domain.RelationList{{Target: "x", Reason: "same as alicetest said"}}},
	}

	// Act
	out, _, report := scrubBundle(records, nil, scrub.Options{})

	// Assert
	session := out[0]
	if session.Session.Machine != "<HOST_1>" || session.Session.User != "<USER_1>" ||
		session.Summary != "Worked on <HOST_1> as <USER_1>" || session.Session.Git.Branch != "<USER_1>/fix" {
		t.Fatalf("session = %+v %+v", session, session.Session)
	}
	if out[1].Body != "<HOST_1> is slow" || out[1].Relations[0].Reason != "same as <USER_1> said" {
		t.Fatalf("note = %+v", out[1])
	}
	if records[0].Session.Machine != "build-host-07" || records[1].Relations[0].Reason != "same as alicetest said" {
		t.Fatal("scrubBundle changed its input")
	}
	if report.Detectors[scrub.KindHost] != 3 || report.Detectors[scrub.KindUser] != 4 {
		t.Fatalf("detectors = %+v", report.Detectors)
	}
}
