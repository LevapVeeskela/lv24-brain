package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

type datasetFixture struct {
	t       *testing.T
	dataDir string
	cfgPath string
	store   *fsstore.Store
}

func newDatasetFixture(t *testing.T) *datasetFixture {
	t.Helper()
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfgPath := filepath.Join(dataDir, "brain.yaml")
	f := &datasetFixture{t: t, dataDir: dataDir, cfgPath: cfgPath}
	f.mustRun("init", "--mode", "local", "--data-dir", dataDir)
	store, err := fsstore.OpenExisting(dataDir)
	if err != nil {
		t.Fatalf("OpenExisting: %v", err)
	}
	f.store = store
	return f
}

func (f *datasetFixture) mustRun(args ...string) string {
	f.t.Helper()
	code, stdout, stderr := runForTest(f.t, args...)
	if code != 0 {
		f.t.Fatalf("%v exit %d\nstdout: %s\nstderr: %s", args, code, stdout, stderr)
	}
	return stdout
}

func (f *datasetFixture) allowProject(id string) {
	f.t.Helper()
	f.mustRun("project", "set", id, "--dataset", "allow", "--config", f.cfgPath)
}

func (f *datasetFixture) addDecision(project, id, title, context, status string, at time.Time) {
	f.t.Helper()
	f.addDecisionFull(domain.Decision{
		ID:           id,
		ProjectID:    project,
		Title:        title,
		Status:       domain.DecisionStatus(status),
		Context:      context,
		Alternatives: []string{"Keep the synchronous polling path", "Switch to an event queue"},
		Consequences: []string{"Lower tail latency under load"},
		Provenance:   domain.Provenance{Origin: domain.OriginHuman, Reviewed: true, Trust: domain.TrustVerified},
		CreatedAt:    at,
		UpdatedAt:    at,
	})
}

func (f *datasetFixture) addDecisionFull(d domain.Decision) {
	f.t.Helper()
	if _, err := f.store.AppendDecision(context.Background(), d); err != nil {
		f.t.Fatalf("AppendDecision(%s): %v", d.ID, err)
	}
}

func readJSONLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []map[string]any
	for i, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("%s line %d json: %v\n%s", path, i+1, err, line)
		}
		out = append(out, obj)
	}
	return out
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func snapshotDirFiles(t *testing.T, root string, ignoreSuffixes ...string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, s := range ignoreSuffixes {
			if strings.HasSuffix(rel, s) {
				return nil
			}
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[rel] = b
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return files
}

func TestDatasetRecipesCLI(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	code, stdout, stderr := runForTest(t, "dataset", "recipes")
	if code != 0 {
		t.Fatalf("dataset recipes exit %d: %s", code, stderr)
	}
	wantNames := []string{
		"attempt-diagnosis",
		"decision-rationale",
		"handoff-summarisation",
		"preference-pairs",
		"retrieval-triplets",
		"session-trajectories",
		"takeaways-sft",
	}
	for _, name := range wantNames {
		if !strings.Contains(stdout, name) {
			t.Fatalf("recipes output missing %q:\n%s", name, stdout)
		}
	}

	code, stdout, stderr = runForTest(t, "dataset", "recipes", "--json")
	if code != 0 {
		t.Fatalf("dataset recipes --json exit %d: %s", code, stderr)
	}
	var env struct {
		Schema int          `json:"schema"`
		Data   []recipeView `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("recipes json: %v\n%s", err, stdout)
	}
	if env.Schema != jsonSchemaVersion || len(env.Data) != len(wantNames) {
		t.Fatalf("recipes json = %+v", env)
	}
	gotNames := make([]string, len(env.Data))
	for i, r := range env.Data {
		gotNames[i] = r.Name
		if r.Summary == "" || len(r.Formats) == 0 || len(r.Labels) == 0 || len(r.Limits) == 0 {
			t.Fatalf("recipe %q incomplete: %+v", r.Name, r)
		}
	}
	sort.Strings(gotNames)
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("recipes = %v, want %v", gotNames, wantNames)
	}
}

// Acceptance 1: Two builds with the same flags over the same revision are byte-identical.
func TestDatasetBuildDeterministic(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	for i := range 6 {
		id := string(rune('a'+i)) + "-dec"
		f.addDecision("demo", id, "Use bounded worker pool "+id,
			"Workers need predictable memory bounds under bursty traffic for case "+id+".",
			string(domain.DecisionAccepted), at.Add(time.Duration(i)*time.Minute))
	}

	outA := filepath.Join(t.TempDir(), "ds-a")
	outB := filepath.Join(t.TempDir(), "ds-b")
	f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--out", outA, "--seed", "42", "--validation-percent", "50", "--config", f.cfgPath)
	f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--out", outB, "--seed", "42", "--validation-percent", "50", "--config", f.cfgPath)

	filesA := snapshotDirFiles(t, outA)
	filesB := snapshotDirFiles(t, outB)
	if len(filesA) == 0 {
		t.Fatal("no files written")
	}
	if !reflect.DeepEqual(filesA, filesB) {
		for k, a := range filesA {
			if !bytes.Equal(a, filesB[k]) {
				t.Fatalf("file %s differs between identical builds", k)
			}
		}
		t.Fatalf("file sets differ: %d vs %d", len(filesA), len(filesB))
	}
}

// Acceptance 2: No group appears in both train.jsonl and validation.jsonl.
func TestDatasetBuildNoGroupLeakBetweenSplits(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	// Create pairs of decisions sharing a topic key across 8 distinct topics so
	// both splits get examples and related decisions share a group.
	for i := range 8 {
		topic := "arch/topic-" + string(rune('a'+i))
		for j := range 2 {
			id := "dec-" + string(rune('a'+i)) + "-" + string(rune('1'+j))
			f.addDecisionFull(domain.Decision{
				ID:           id,
				ProjectID:    "demo",
				Title:        "Choose strategy " + id + " for subsystem",
				Status:       domain.DecisionAccepted,
				Context:      "Evaluating configuration trade-offs for subsystem " + id + " under load.",
				Alternatives: []string{"Option one", "Option two"},
				Taxonomy:     domain.Taxonomy{TopicKey: topic},
				Provenance:   domain.Provenance{Origin: domain.OriginHuman, Reviewed: true, Trust: domain.TrustVerified},
				CreatedAt:    at.Add(time.Duration(i*2+j) * time.Minute),
				UpdatedAt:    at.Add(time.Duration(i*2+j) * time.Minute),
			})
		}
	}

	out := filepath.Join(t.TempDir(), "ds-split")
	f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--out", out, "--format", "chat", "--seed", "7", "--validation-percent", "50", "--config", f.cfgPath)

	trainLines := readJSONLines(t, filepath.Join(out, "data", "train.jsonl"))
	valLines := readJSONLines(t, filepath.Join(out, "data", "validation.jsonl"))
	if len(trainLines) == 0 || len(valLines) == 0 {
		t.Fatalf("expected non-empty train (%d) and validation (%d)", len(trainLines), len(valLines))
	}
	trainGroups := map[string]bool{}
	for _, line := range trainLines {
		meta := line["meta"].(map[string]any)
		trainGroups[meta["group"].(string)] = true
	}
	for _, line := range valLines {
		meta := line["meta"].(map[string]any)
		g := meta["group"].(string)
		if trainGroups[g] {
			t.Fatalf("group %q appeared in both train.jsonl and validation.jsonl", g)
		}
	}
}

// Acceptance 3: Planted token, email, phone, home path, and host name are
// scrubbed and counted; --strict drops the example with the credential.
func TestDatasetBuildScrubAndStrict(t *testing.T) {
	stubLocalNames(t, localNames{Host: "build-host-07.corp.example", Username: `CORP\alicetest`, DisplayName: "Alice Test"})
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	bearer := strings.Join([]string{"Authorization: Bearer ", "FAKEFAKEFAKEFAKE", "FAKE0000"}, "")
	planted := []string{
		"alice@example.com",
		"+1 202 555 0143",
		`C:\Users\alicetest\work\repo`,
		"build-host-07",
		"Alice Test",
		"FAKEFAKEFAKEFAKEFAKE0000",
	}

	f.addDecision("demo", "dec-pii", "Route alerts through local relay",
		`Owner Alice Test (alice@example.com, +1 202 555 0143) saw build-host-07 fail in C:\Users\alicetest\work\repo.`,
		string(domain.DecisionAccepted), at)
	f.addDecision("demo", "dec-secret", "Rotate ingest header format",
		"Request failed with header '"+bearer+"' against https://api.example.org/v1?token=abc.",
		string(domain.DecisionAccepted), at.Add(time.Minute))

	// Non-strict: all planted values removed, counters recorded in scrub-report.json.
	out := filepath.Join(t.TempDir(), "ds-scrub")
	stdout := f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--out", out, "--validation-percent", "0", "--json", "--config", f.cfgPath)
	assertDatasetHasNoPlanted(t, out, stdout, planted)

	reportRaw, err := os.ReadFile(filepath.Join(out, "scrub-report.json"))
	if err != nil {
		t.Fatalf("read scrub-report.json: %v", err)
	}
	var scrubRep struct {
		Strict    bool           `json:"strict"`
		Dropped   int            `json:"dropped"`
		Detectors map[string]int `json:"detectors"`
	}
	if err := json.Unmarshal(reportRaw, &scrubRep); err != nil {
		t.Fatalf("scrub-report.json: %v", err)
	}
	for _, det := range []string{"email", "phone", "home_path", "host", "user", "secret"} {
		if scrubRep.Detectors[det] < 1 {
			t.Fatalf("detector %q count = %d, want >= 1 (all: %+v)", det, scrubRep.Detectors[det], scrubRep.Detectors)
		}
	}

	// Strict: example with credential is absent.
	outStrict := filepath.Join(t.TempDir(), "ds-strict")
	stdoutStrict := f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--out", outStrict, "--validation-percent", "0", "--strict", "--json", "--config", f.cfgPath)
	assertDatasetHasNoPlanted(t, outStrict, stdoutStrict, planted)

	var env struct {
		Data datasetBuildReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdoutStrict), &env); err != nil {
		t.Fatalf("strict json: %v", err)
	}
	if env.Data.Manifest.Counts.Examples != 1 || env.Data.Manifest.Counts.RejectedByRule[dataset.RuleScrubRefused] != 1 || env.Data.Scrub.Dropped != 1 {
		t.Fatalf("strict counts = %+v, scrub = %+v", env.Data.Manifest.Counts, env.Data.Scrub)
	}
}

func assertDatasetHasNoPlanted(t *testing.T, dir, stdout string, planted []string) {
	t.Helper()
	files := snapshotDirFiles(t, dir)
	files["stdout"] = []byte(stdout)
	for name, content := range files {
		text := string(content)
		for _, p := range planted {
			if strings.Contains(text, p) {
				t.Fatalf("%s leaked planted value %q", name, p)
			}
		}
	}
}

// Acceptance 4: Consent denial refuses the build with the exact allow command;
// unconsented projects are excluded when no --project is passed; quarantined
// records and memos never appear.
func TestDatasetConsentAndQuarantineMemoExclusion(t *testing.T) {
	f := newDatasetFixture(t)
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	// alpha = allow, beta = absent (default deny), gamma = explicit deny.
	f.allowProject("alpha")
	f.mustRun("project", "set", "beta", "--config", f.cfgPath)
	f.mustRun("project", "set", "gamma", "--dataset", "deny", "--config", f.cfgPath)

	f.addDecision("alpha", "dec-ok", "Keep alpha decision in dataset",
		"Alpha project decision with reviewed human provenance.", string(domain.DecisionAccepted), at)
	f.addDecision("beta", "dec-beta", "Beta secret architecture choice",
		"Beta project has no dataset consent so this must never export.", string(domain.DecisionAccepted), at)
	f.addDecision("gamma", "dec-gamma", "Gamma denied architecture choice",
		"Gamma project has explicit deny consent.", string(domain.DecisionAccepted), at)

	// Quarantined decision (reviewed=false) in alpha.
	f.addDecisionFull(domain.Decision{
		ID:         "dec-quarantined",
		ProjectID:  "alpha",
		Title:      "Quarantined imported decision",
		Status:     domain.DecisionAccepted,
		Context:    "Imported unreviewed decision that must never enter a dataset.",
		Provenance: domain.Provenance{Origin: domain.OriginImport, Reviewed: false, Trust: domain.TrustInferred},
		CreatedAt:  at,
		UpdatedAt:  at,
	})
	// Memo in alpha.
	f.mustRun("memo", "add", "--project", "alpha", "--title", "Private scratch memo", "Do not put this memo in any dataset.", "--config", f.cfgPath)

	// Named unconsented project is refused with the exact command.
	refusedOut := filepath.Join(t.TempDir(), "ds-refused")
	code, _, stderr := runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", refusedOut, "--project", "beta", "--config", f.cfgPath)
	if code == 0 {
		t.Fatal("expected refusal for beta")
	}
	if !strings.Contains(stderr, "beta") || !strings.Contains(stderr, "brain project set beta --dataset allow") {
		t.Fatalf("refusal stderr = %q", stderr)
	}
	if _, err := os.Stat(refusedOut); !os.IsNotExist(err) {
		t.Fatalf("refused build created %s", refusedOut)
	}

	// No --project with zero allowed projects is refused too.
	fNone := newDatasetFixture(t)
	fNone.mustRun("project", "set", "only-denied", "--config", fNone.cfgPath)
	code, _, stderr = runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", refusedOut, "--config", fNone.cfgPath)
	if code == 0 || !strings.Contains(stderr, "brain project set <id> --dataset allow") {
		t.Fatalf("zero allowed projects exit=%d stderr=%q", code, stderr)
	}

	// Mixed allowed + denied explicit --project is refused too.
	code, _, stderr = runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", refusedOut, "--project", "alpha", "--project", "gamma", "--config", f.cfgPath)
	if code == 0 || !strings.Contains(stderr, "brain project set gamma --dataset allow") {
		t.Fatalf("mixed consent exit=%d stderr=%q", code, stderr)
	}

	// No --project builds from alpha only, reports beta and gamma as excluded,
	// and excludes the quarantined decision and memo.
	out := filepath.Join(t.TempDir(), "ds-alpha")
	code, stdout, stderr := runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", out, "--validation-percent", "0", "--config", f.cfgPath)
	if code != 0 {
		t.Fatalf("build exit %d: %s", code, stderr)
	}
	if !strings.Contains(stderr, "left out 2 project(s) without dataset consent: beta, gamma") {
		t.Fatalf("stderr missing excluded projects: %q", stderr)
	}
	if !strings.Contains(stdout, "examples: 1") {
		t.Fatalf("stdout = %q", stdout)
	}
	trainRaw, err := os.ReadFile(filepath.Join(out, "data", "train.jsonl"))
	if err != nil {
		t.Fatalf("read train.jsonl: %v", err)
	}
	text := string(trainRaw)
	for _, forbidden := range []string{"Beta secret", "Gamma denied", "Quarantined imported", "Private scratch memo"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("train.jsonl leaked %q:\n%s", forbidden, text)
		}
	}
	manifestRaw, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var m dataset.Manifest
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		t.Fatalf("manifest json: %v", err)
	}
	if m.Selection.Excluded[dataset.ExcludedQuarantined] < 1 {
		t.Fatalf("expected quarantined exclusion count, got %+v", m.Selection.Excluded)
	}
}

// Acceptance 5: preference-pairs builds a pair from a superseded decision and
// its replacement with the replacement as chosen.
func TestDatasetPreferencePairsSupersededDecision(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	f.addDecisionFull(domain.Decision{
		ID:           "decision-2026-11-20-001",
		ProjectID:    "demo",
		Title:        "Poll database every second",
		Status:       domain.DecisionSuperseded,
		Context:      "Initial polling prototype.",
		Consequences: []string{"High idle load"},
		Validity:     domain.Validity{SupersededBy: "decision-2026-11-20-002"},
		Provenance:   domain.Provenance{Origin: domain.OriginHuman, Reviewed: true, Trust: domain.TrustVerified},
		CreatedAt:    at,
		UpdatedAt:    at,
	})
	f.addDecisionFull(domain.Decision{
		ID:           "decision-2026-11-20-002",
		ProjectID:    "demo",
		Title:        "Notify workers over an internal event bus",
		Status:       domain.DecisionAccepted,
		Context:      "Idle polling saturated connections at scale; replace with push notifications.",
		Consequences: []string{"Near-zero idle queries"},
		Validity:     domain.Validity{Supersedes: "decision-2026-11-20-001"},
		Provenance:   domain.Provenance{Origin: domain.OriginHuman, Reviewed: true, Trust: domain.TrustVerified},
		CreatedAt:    at.Add(time.Minute),
		UpdatedAt:    at.Add(time.Minute),
	})

	out := filepath.Join(t.TempDir(), "ds-pairs")
	f.mustRun("dataset", "build", "--recipe", "preference-pairs", "--out", out, "--validation-percent", "0", "--config", f.cfgPath)

	lines := readJSONLines(t, filepath.Join(out, "data", "train.jsonl"))
	if len(lines) != 1 {
		t.Fatalf("train lines = %d, want 1 (%v)", len(lines), lines)
	}
	chosen := lines[0]["chosen"].(string)
	rejected := lines[0]["rejected"].(string)
	if !strings.Contains(chosen, "Notify workers over an internal event bus") {
		t.Fatalf("chosen = %q, want replacement decision", chosen)
	}
	if !strings.Contains(rejected, "Poll database every second") {
		t.Fatalf("rejected = %q, want superseded decision", rejected)
	}
}

// Acceptance 6: brain dataset inspect fails when a data file was edited after the build.
func TestDatasetInspectDetectsTampering(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	f.addDecision("demo", "dec-1", "Use deterministic hashing for group splits",
		"Splits must remain stable across identical builds.", string(domain.DecisionAccepted), at)

	out := filepath.Join(t.TempDir(), "ds-inspect")
	f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--out", out, "--validation-percent", "0", "--config", f.cfgPath)

	code, stdout, stderr := runForTest(t, "dataset", "inspect", out)
	if code != 0 || !strings.Contains(stdout, "integrity: ok") {
		t.Fatalf("clean inspect exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	trainPath := filepath.Join(out, "data", "train.jsonl")
	raw, err := os.ReadFile(trainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trainPath, append(raw, ' '), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr = runForTest(t, "dataset", "inspect", out)
	if code == 0 || !strings.Contains(stdout, "integrity: FAILED") || !strings.Contains(stdout, "modified data/train.jsonl") {
		t.Fatalf("tampered inspect exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, _ = runForTest(t, "dataset", "inspect", out, "--json")
	if code == 0 {
		t.Fatalf("tampered inspect --json exited 0: %s", stdout)
	}
	var env struct {
		Data inspectReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("inspect json: %v\n%s", err, stdout)
	}
	if env.Data.OK || len(env.Data.Result.Findings) == 0 || env.Data.Result.Findings[0].Problem != dataset.ProblemModified {
		t.Fatalf("inspect --json report = %+v", env.Data)
	}
}

// Acceptance 8: Every format validates against its schema.
func TestDatasetAllFormatsSchema(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	f.addDecisionFull(domain.Decision{
		ID:         "decision-2026-11-20-010",
		ProjectID:  "demo",
		Title:      "Use unbuffered channel",
		Status:     domain.DecisionSuperseded,
		Context:    "Initial prototype choice.",
		Validity:   domain.Validity{SupersededBy: "decision-2026-11-20-011"},
		Provenance: domain.Provenance{Origin: domain.OriginHuman, Reviewed: true, Trust: domain.TrustVerified},
		CreatedAt:  at,
		UpdatedAt:  at,
	})
	f.addDecisionFull(domain.Decision{
		ID:           "decision-2026-11-20-011",
		ProjectID:    "demo",
		Title:        "Use buffered queue with backpressure",
		Status:       domain.DecisionAccepted,
		Context:      "Unbuffered handoffs stalled producers; use a bounded queue.",
		Alternatives: []string{"Drop oldest messages", "Block producers"},
		Consequences: []string{"Predictable memory usage"},
		Validity:     domain.Validity{Supersedes: "decision-2026-11-20-010"},
		Provenance:   domain.Provenance{Origin: domain.OriginHuman, Reviewed: true, Trust: domain.TrustVerified},
		CreatedAt:    at.Add(time.Minute),
		UpdatedAt:    at.Add(time.Minute),
	})
	f.addDecision("demo", "decision-2026-11-20-012", "Configure HTTP server timeouts",
		"Set read and write timeouts on public endpoints.", string(domain.DecisionAccepted), at.Add(2*time.Minute))

	queriesPath := filepath.Join(t.TempDir(), "queries.json")
	queriesBody := `{
  "version": 1,
  "queries": [
    {
      "project": "demo",
      "query": "bounded queue backpressure",
      "expected_id": "decision-2026-11-20-011",
      "forbidden_ids": ["decision-2026-11-20-012"]
    }
  ]
}
`
	if err := os.WriteFile(queriesPath, []byte(queriesBody), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		args     []string
		wantKeys []string
		check    func(t *testing.T, line map[string]any)
	}{
		{
			name:     "chat",
			args:     []string{"--recipe", "decision-rationale", "--format", "chat"},
			wantKeys: []string{"messages", "meta"},
			check: func(t *testing.T, line map[string]any) {
				msgs := line["messages"].([]any)
				if len(msgs) < 2 {
					t.Fatalf("chat messages = %v", msgs)
				}
				for _, m := range msgs {
					mm := m.(map[string]any)
					if !slices.Equal(sortedMapKeys(mm), []string{"content", "role"}) {
						t.Fatalf("message keys = %v", sortedMapKeys(mm))
					}
				}
				meta := line["meta"].(map[string]any)
				for _, k := range []string{"id", "group", "recipe", "language", "tokens"} {
					if meta[k] == nil {
						t.Fatalf("meta missing %q: %v", k, meta)
					}
				}
			},
		},
		{
			name:     "alpaca",
			args:     []string{"--recipe", "decision-rationale", "--format", "alpaca"},
			wantKeys: []string{"input", "instruction", "output"},
		},
		{
			name:     "sharegpt",
			args:     []string{"--recipe", "decision-rationale", "--format", "sharegpt"},
			wantKeys: []string{"conversations"},
			check: func(t *testing.T, line map[string]any) {
				turns := line["conversations"].([]any)
				if len(turns) != 2 {
					t.Fatalf("conversations = %v", turns)
				}
				for _, turn := range turns {
					tm := turn.(map[string]any)
					if !slices.Equal(sortedMapKeys(tm), []string{"from", "value"}) {
						t.Fatalf("turn keys = %v", sortedMapKeys(tm))
					}
				}
			},
		},
		{
			name:     "dpo",
			args:     []string{"--recipe", "preference-pairs", "--format", "dpo"},
			wantKeys: []string{"chosen", "prompt", "rejected"},
		},
		{
			name:     "triplets",
			args:     []string{"--recipe", "retrieval-triplets", "--format", "triplets", "--queries", queriesPath},
			wantKeys: []string{"negatives", "positive", "query"},
			check: func(t *testing.T, line map[string]any) {
				negs := line["negatives"].([]any)
				if len(negs) == 0 {
					t.Fatalf("triplets negatives empty: %v", line)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "ds-"+tc.name)
			args := append([]string{"dataset", "build", "--out", out, "--validation-percent", "0", "--config", f.cfgPath}, tc.args...)
			f.mustRun(args...)
			lines := readJSONLines(t, filepath.Join(out, "data", "train.jsonl"))
			if len(lines) == 0 {
				t.Fatalf("%s produced 0 train lines", tc.name)
			}
			for _, line := range lines {
				if !slices.Equal(sortedMapKeys(line), tc.wantKeys) {
					t.Fatalf("%s keys = %v, want %v", tc.name, sortedMapKeys(line), tc.wantKeys)
				}
				if tc.check != nil {
					tc.check(t, line)
				}
			}
		})
	}
}

func TestDatasetDryRunWritesNothing(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	f.addDecision("demo", "dec-good", "Keep dry-run builds read-only",
		"Dry runs report counts and scrub statistics without creating any file.", string(domain.DecisionAccepted), at)
	f.addDecision("demo", "dec-nocontext", "Decision missing context", "", string(domain.DecisionAccepted), at.Add(time.Minute))

	// Build the SQLite index beforehand so brain.db (and potentially -shm) exists,
	// then snapshot dataDir ignoring SQLite -shm.
	f.mustRun("index", "--config", f.cfgPath)
	before := snapshotDirFiles(t, f.dataDir, "-shm")

	dryOut := filepath.Join(t.TempDir(), "never-created")
	stdout := f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--out", dryOut, "--dry-run", "--json", "--config", f.cfgPath)
	var env struct {
		Data datasetBuildReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("dry-run json: %v\n%s", err, stdout)
	}
	if !env.Data.DryRun || env.Data.Out != "" || env.Data.Manifest.Counts.Examples != 1 || env.Data.Manifest.Counts.Skipped["no_context"] != 1 {
		t.Fatalf("dry-run payload = %+v", env.Data)
	}

	// Text dry-run without --out also prints skipped counts and scrub report.
	textOut := f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--config", f.cfgPath)
	if !strings.Contains(textOut, "skipped: no_context=1") || !strings.Contains(textOut, "dry run: nothing written") {
		t.Fatalf("dry-run text = %q", textOut)
	}

	if _, err := os.Stat(dryOut); !os.IsNotExist(err) {
		t.Fatalf("--dry-run created --out directory %s", dryOut)
	}
	after := snapshotDirFiles(t, f.dataDir, "-shm")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("--dry-run modified data directory (before=%d files, after=%d files)", len(before), len(after))
	}
}

func TestDatasetOutInsideDataDirAndGitRepoRefused(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	f.addDecision("demo", "dec-1", "Keep artifacts outside brain data",
		"Datasets are training artifacts, never brain content.", string(domain.DecisionAccepted), at)

	for _, badOut := range []string{f.dataDir, filepath.Join(f.dataDir, "datasets", "ds1")} {
		code, _, stderr := runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", badOut, "--config", f.cfgPath)
		if code == 0 || !strings.Contains(stderr, "outside the data directory") {
			t.Fatalf("badOut=%s: exit=%d stderr=%q", badOut, code, stderr)
		}
	}

	// Git mode: data_dir inside a git repo also refuses --out elsewhere inside the git work tree.
	if _, err := exec.LookPath("git"); err != nil {
		return
	}
	repoRoot := filepath.Join(t.TempDir(), "repo")
	gitDataDir := filepath.Join(repoRoot, "brain")
	gitCfg := filepath.Join(t.TempDir(), "git-brain.yaml")
	if err := os.MkdirAll(repoRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", repoRoot).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	f.mustRun("init", "--mode", "git", "--data-dir", gitDataDir, "--config", gitCfg)
	f.mustRun("project", "set", "demo", "--dataset", "allow", "--config", gitCfg)
	gitStore, err := fsstore.OpenExisting(gitDataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitStore.AppendDecision(context.Background(), domain.Decision{
		ID:         "dec-git",
		ProjectID:  "demo",
		Title:      "Keep datasets outside git work tree",
		Status:     domain.DecisionAccepted,
		Context:    "A dataset inside the data repo work tree could be committed.",
		Provenance: domain.Provenance{Origin: domain.OriginHuman, Reviewed: true, Trust: domain.TrustVerified},
		CreatedAt:  at,
		UpdatedAt:  at,
	}); err != nil {
		t.Fatal(err)
	}

	insideRepoOut := filepath.Join(repoRoot, "datasets", "out")
	code, _, stderr := runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", insideRepoOut, "--config", gitCfg)
	if code == 0 || !strings.Contains(stderr, "data repository work tree") {
		t.Fatalf("inside git repo exit=%d stderr=%q", code, stderr)
	}

	// A symlink (or Windows junction) to gitDataDir still resolves to the git work tree.
	linkDir := filepath.Join(t.TempDir(), "data-link")
	linkErr := os.Symlink(gitDataDir, linkDir)
	if linkErr != nil && runtime.GOOS == "windows" {
		linkErr = exec.Command("cmd", "/c", "mklink", "/J", linkDir, gitDataDir).Run()
	}
	if linkErr == nil {
		linkCfg := filepath.Join(t.TempDir(), "link-git-brain.yaml")
		cfg, err := config.Load(gitCfg)
		if err != nil {
			t.Fatal(err)
		}
		cfg.DataDir = linkDir
		if err := config.Save(linkCfg, cfg); err != nil {
			t.Fatal(err)
		}
		code, _, stderr = runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", insideRepoOut, "--config", linkCfg)
		if code == 0 || !strings.Contains(stderr, "data repository work tree") {
			t.Fatalf("symlinked git repo exit=%d stderr=%q", code, stderr)
		}
	}
}

func TestDatasetOutInsideParentJunctionGitRepoRefused(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	repoRoot := filepath.Join(t.TempDir(), "repo")
	nestedDir := filepath.Join(repoRoot, "nested")
	gitDataDir := filepath.Join(nestedDir, "brain")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", repoRoot).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	t.Setenv("BRAIN_CONFIG", "")
	gitCfg := filepath.Join(t.TempDir(), "git-brain.yaml")
	if code, _, stderr := runForTest(t, "init", "--mode", "git", "--data-dir", gitDataDir, "--config", gitCfg); code != 0 {
		t.Fatalf("init exit=%d stderr=%s", code, stderr)
	}
	if code, _, stderr := runForTest(t, "project", "set", "demo", "--dataset", "allow", "--config", gitCfg); code != 0 {
		t.Fatalf("project set exit=%d stderr=%s", code, stderr)
	}
	gitStore, err := fsstore.OpenExisting(gitDataDir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	if _, err := gitStore.AppendDecision(context.Background(), domain.Decision{
		ID:         "dec-parent-link",
		ProjectID:  "demo",
		Title:      "Keep datasets outside parent-linked git work tree",
		Status:     domain.DecisionAccepted,
		Context:    "A parent junction or symlink to a git work tree must still reject --out inside that repo.",
		Provenance: domain.Provenance{Origin: domain.OriginHuman, Reviewed: true, Trust: domain.TrustVerified},
		CreatedAt:  at,
		UpdatedAt:  at,
	}); err != nil {
		t.Fatal(err)
	}

	parentLink := filepath.Join(t.TempDir(), "parent-link")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", parentLink, nestedDir).CombinedOutput(); err != nil {
			t.Skipf("cannot create Windows junction: %v (%s)", err, out)
		}
	} else {
		if err := os.Symlink(nestedDir, parentLink); err != nil {
			t.Skipf("cannot create parent symlink: %v", err)
		}
	}

	linkCfg := filepath.Join(t.TempDir(), "parent-link-git.yaml")
	cfg, err := config.Load(gitCfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = filepath.Join(parentLink, "brain")
	if err := config.Save(linkCfg, cfg); err != nil {
		t.Fatal(err)
	}

	insideRepoOut := filepath.Join(repoRoot, "datasets", "out")
	code, _, stderr := runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", insideRepoOut, "--config", linkCfg)
	if code == 0 || !strings.Contains(stderr, "data repository work tree") {
		t.Fatalf("parent-linked git repo exit=%d stderr=%q", code, stderr)
	}
}

func TestDatasetOutExistingFileRefusedAndPreserved(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	f.addDecision("demo", "dec-1", "Never overwrite an existing file with --out",
		"An existing regular file passed to --out must be rejected intact.", string(domain.DecisionAccepted), at)

	outFile := filepath.Join(t.TempDir(), "important.txt")
	const sentinel = "do-not-delete-this-file\n"
	if err := os.WriteFile(outFile, []byte(sentinel), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, extra := range [][]string{nil, {"--dry-run"}} {
		args := append([]string{"dataset", "build", "--recipe", "decision-rationale", "--out", outFile, "--config", f.cfgPath}, extra...)
		code, _, stderr := runForTest(t, args...)
		if code == 0 || !strings.Contains(stderr, "not a directory") {
			t.Fatalf("%v exit=%d stderr=%q", args, code, stderr)
		}
		got, err := os.ReadFile(outFile)
		if err != nil || string(got) != sentinel {
			t.Fatalf("existing file altered after %v: %q err=%v", args, got, err)
		}
	}
}

func TestDatasetServerModeRefused(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	f.addDecision("demo", "dec-1", "Build locally before inspecting in server config",
		"Inspect and recipes work in every mode.", string(domain.DecisionAccepted), at)
	out := filepath.Join(t.TempDir(), "ds-local")
	f.mustRun("dataset", "build", "--recipe", "decision-rationale", "--out", out, "--validation-percent", "0", "--config", f.cfgPath)

	srvCfg := filepath.Join(t.TempDir(), "server-brain.yaml")
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	cfg.ServerURL = "http://127.0.0.1:1"
	if err := config.Save(srvCfg, cfg); err != nil {
		t.Fatal(err)
	}

	// In server mode build is a server job (dataset_server_test.go); with no
	// reachable server it fails and writes nothing.
	srvOut := filepath.Join(t.TempDir(), "srv-out")
	code, _, stderr := runForTest(t, "dataset", "build", "--recipe", "decision-rationale", "--out", srvOut, "--config", srvCfg)
	if _, statErr := os.Stat(srvOut); code != 1 || !strings.Contains(stderr, "brain dataset build:") || statErr == nil {
		t.Fatalf("server build exit=%d stderr=%q out=%v", code, stderr, statErr)
	}

	// recipes and inspect still work when config is server mode.
	code, _, stderr = runForTest(t, "dataset", "recipes")
	if code != 0 {
		t.Fatalf("recipes exit=%d stderr=%q", code, stderr)
	}
	code, stdout, stderr := runForTest(t, "dataset", "inspect", out)
	if code != 0 || !strings.Contains(stdout, "integrity: ok") {
		t.Fatalf("inspect exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestDatasetUsageErrorsExitTwo(t *testing.T) {
	f := newDatasetFixture(t)
	cases := []struct {
		name string
		args []string
	}{
		{"no subcommand", []string{"dataset"}},
		{"unknown subcommand", []string{"dataset", "nope"}},
		{"recipes extra arg", []string{"dataset", "recipes", "extra"}},
		{"inspect no dir", []string{"dataset", "inspect"}},
		{"inspect two dirs", []string{"dataset", "inspect", "a", "b"}},
		{"inspect negative samples", []string{"dataset", "inspect", "a", "--samples", "-1"}},
		{"inspect too many samples", []string{"dataset", "inspect", "a", "--samples", "21"}},
		{"build missing recipe", []string{"dataset", "build", "--out", "a", "--config", f.cfgPath}},
		{"build missing out", []string{"dataset", "build", "--recipe", "decision-rationale", "--config", f.cfgPath}},
		{"build extra arg", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "extra", "--config", f.cfgPath}},
		{"build bad validation percent", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--validation-percent", "101", "--config", f.cfgPath}},
		{"build negative max examples", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--max-examples", "-1", "--config", f.cfgPath}},
		{"build queries wrong recipe", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--queries", "q.json", "--config", f.cfgPath}},
		{"build include-failed wrong recipe", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--include-failed", "--config", f.cfgPath}},
		{"build unknown recipe", []string{"dataset", "build", "--recipe", "no-such-recipe", "--dry-run", "--config", f.cfgPath}},
		{"build bad format", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--format", "dpo", "--config", f.cfgPath}},
		{"build bad since", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--since", "yesterday", "--config", f.cfgPath}},
		{"build until before since", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--since", "2026-12-01", "--until", "2026-11-01", "--config", f.cfgPath}},
		{"build bad trust", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--min-trust", "magic", "--config", f.cfgPath}},
		{"build bad kinds", []string{"dataset", "build", "--recipe", "decision-rationale", "--dry-run", "--kinds", "unknown", "--config", f.cfgPath}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, _, stderr := runForTest(t, tc.args...)
			if code != 2 {
				t.Fatalf("%v exit = %d, want 2 (stderr: %s)", tc.args, code, stderr)
			}
		})
	}
}

func TestDatasetQueriesBadLineReportsLineNumber(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")

	t.Run("broken json syntax", func(t *testing.T) {
		qFile := filepath.Join(t.TempDir(), "bad-syntax.json")
		body := "{\n  \"version\": 1,\n  \"queries\": [\n    {\"project\": \"demo\", \"query\": \"abc\", \"expected_id\": \"d1\"},\n    {\"project\": \"demo\" \"query\": \"broken\"}\n  ]\n}\n"
		if err := os.WriteFile(qFile, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runForTest(t, "dataset", "build", "--recipe", "retrieval-triplets", "--dry-run", "--queries", qFile, "--config", f.cfgPath)
		if code == 0 || !strings.Contains(stderr, "line 5:") {
			t.Fatalf("exit=%d stderr=%q, want line 5", code, stderr)
		}
	})

	t.Run("invalid query entry", func(t *testing.T) {
		qFile := filepath.Join(t.TempDir(), "bad-entry.json")
		body := strings.Join([]string{
			"{",
			`  "version": 1,`,
			`  "queries": [`,
			`    {`,
			`      "project": "demo",`,
			`      "query": "valid query",`,
			`      "expected_id": "d1"`,
			`    },`,
			`    {`,
			`      "project": "demo",`,
			`      "query": "missing expected"`,
			`    }`,
			`  ]`,
			"}",
		}, "\n")
		if err := os.WriteFile(qFile, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runForTest(t, "dataset", "build", "--recipe", "retrieval-triplets", "--dry-run", "--queries", qFile, "--config", f.cfgPath)
		if code == 0 || !strings.Contains(stderr, "line 9:") {
			t.Fatalf("exit=%d stderr=%q, want line 9", code, stderr)
		}
	})
}

func TestDatasetSessionTrajectoriesEventsAndIncludeFailed(t *testing.T) {
	f := newDatasetFixture(t)
	f.allowProject("demo")
	ctx := context.Background()
	log := fsstore.NewSessionLog(f.dataDir)
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	seedSession := func(nativeID string, outcome domain.SessionOutcome, prompt string) {
		t.Helper()
		sess := domain.Session{
			ProjectID: "demo",
			Harness:   "claude",
			NativeID:  nativeID,
			Machine:   "demo-host",
			MachineID: "01jdxk2m3n4p5q6r7s8t9v0w1x",
			User:      "tester",
			Status:    domain.SessionOpen,
			Capture:   domain.CaptureFull,
			StartedAt: at,
		}
		stored, _, err := f.store.CreateSession(ctx, sess)
		if err != nil {
			t.Fatalf("CreateSession(%s): %v", nativeID, err)
		}
		if _, err := f.store.MutateSession(ctx, "demo", stored.ID, stored.UpdatedAt, func(s *domain.Session) error {
			s.Status = domain.SessionClosed
			s.EndedAt = at.Add(5 * time.Minute)
			s.EndReason = domain.SessionEndExit
			s.Outcome = string(outcome)
			return nil
		}); err != nil {
			t.Fatalf("MutateSession(%s): %v", stored.ID, err)
		}
		okTrue := true
		events := []domain.SessionEvent{
			{At: at, Kind: domain.SessionEventStart},
			{At: at.Add(time.Second), Kind: domain.SessionEventPrompt, Text: prompt},
			{At: at.Add(2 * time.Second), Kind: domain.SessionEventTool, Tool: "Read", Target: "README.md", OK: &okTrue},
			{At: at.Add(3 * time.Second), Kind: domain.SessionEventEnd},
		}
		for _, ev := range events {
			if err := log.AppendSessionEvent(ctx, stored.ID, ev); err != nil {
				t.Fatalf("AppendSessionEvent(%s): %v", stored.ID, err)
			}
		}
	}

	seedSession("native-ok", domain.SessionOutcomeSuccess, "Check how README explains local mode")
	seedSession("native-fail", domain.SessionOutcomeFailed, "Investigate why build failed on test fixture")

	// Default excludes failed sessions and counts outcome_failed.
	out := filepath.Join(t.TempDir(), "ds-traj")
	stdout := f.mustRun("dataset", "build", "--recipe", "session-trajectories", "--out", out, "--validation-percent", "0", "--json", "--config", f.cfgPath)
	var env struct {
		Data datasetBuildReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout)
	}
	if env.Data.Manifest.Counts.Examples != 1 || env.Data.Manifest.Counts.Skipped["outcome_failed"] != 1 {
		t.Fatalf("default trajectory counts = %+v", env.Data.Manifest.Counts)
	}

	// --include-failed emits both, marking the failed one meta.set=failed.
	outWithFailed := filepath.Join(t.TempDir(), "ds-traj-failed")
	f.mustRun("dataset", "build", "--recipe", "session-trajectories", "--out", outWithFailed, "--include-failed", "--validation-percent", "0", "--config", f.cfgPath)
	lines := readJSONLines(t, filepath.Join(outWithFailed, "data", "train.jsonl"))
	if len(lines) != 2 {
		t.Fatalf("include-failed lines = %d, want 2", len(lines))
	}
	sets := map[string]bool{}
	for _, l := range lines {
		sets[l["meta"].(map[string]any)["set"].(string)] = true
	}
	if !sets["main"] || !sets["failed"] {
		t.Fatalf("sets = %+v, want main and failed", sets)
	}
}

func TestProjectDatasetConsentCLI(t *testing.T) {
	f := newDatasetFixture(t)
	f.mustRun("project", "set", "alpha", "--config", f.cfgPath)

	// project list shows dataset:deny by default and additive JSON key.
	stdout := f.mustRun("project", "list", "--config", f.cfgPath)
	if !strings.Contains(stdout, "alpha") || !strings.Contains(stdout, "dataset:deny") {
		t.Fatalf("project list = %q", stdout)
	}
	stdout = f.mustRun("project", "list", "--json", "--config", f.cfgPath)
	var projects []domain.Project
	if err := json.Unmarshal([]byte(stdout), &projects); err != nil {
		t.Fatalf("project list --json: %v", err)
	}
	if len(projects) != 1 || projects[0].Dataset != domain.DatasetConsentDeny {
		t.Fatalf("project list --json = %+v", projects)
	}

	// project set --dataset allow updates list and show.
	stdout = f.mustRun("project", "set", "alpha", "--dataset", "allow", "--config", f.cfgPath)
	if !strings.Contains(stdout, "dataset: allow") {
		t.Fatalf("project set stdout = %q", stdout)
	}
	stdout = f.mustRun("project", "show", "alpha", "--config", f.cfgPath)
	if !strings.Contains(stdout, "dataset: allow") {
		t.Fatalf("project show stdout = %q", stdout)
	}

	// Invalid --dataset value exits 2.
	code, _, stderr := runForTest(t, "project", "set", "alpha", "--dataset", "always", "--config", f.cfgPath)
	if code != 2 || !strings.Contains(stderr, "must be allow or deny") {
		t.Fatalf("invalid --dataset exit=%d stderr=%q", code, stderr)
	}

	// Server mode refuses project set --dataset.
	srvCfg := filepath.Join(t.TempDir(), "server.yaml")
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	cfg.ServerURL = "http://127.0.0.1:1"
	if err := config.Save(srvCfg, cfg); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runForTest(t, "project", "set", "alpha", "--dataset", "allow", "--config", srvCfg)
	if code != 1 || !strings.Contains(stderr, "local and git mode") {
		t.Fatalf("server project set --dataset exit=%d stderr=%q", code, stderr)
	}
}
