package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExchangeCLIExportImport(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	runForTestOK := func(args ...string) string {
		t.Helper()
		code, stdout, stderr := runForTest(t, args...)
		if code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, stderr)
		}
		return stdout
	}
	runForTestOK("init", "--mode", "local", "--data-dir", dataDir)
	runForTestOK("note", "--create", "--config", cfg, "--project", "demo", "--title", "n", "--body", "b")

	outDir := filepath.Join(t.TempDir(), "export")
	code, stdout, stderr := runForTest(t, "export", "--config", cfg, "--out", outDir, "--json")
	if code != 0 {
		t.Fatalf("export exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "\"records\":") {
		t.Fatalf("export json = %q", stdout)
	}

	// import into fresh data dir
	dataDir2 := filepath.Join(t.TempDir(), "brain2")
	cfg2 := filepath.Join(dataDir2, "brain.yaml")
	runForTestOK("init", "--mode", "local", "--data-dir", dataDir2)

	code, stdout, stderr = runForTest(t, "import", "--config", cfg2, "--from", outDir, "--create-projects", "--json")
	if code != 0 {
		t.Fatalf("import exit %d: %s", code, stderr)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &report); err != nil {
		t.Fatalf("import json: %v\n%s", err, stdout)
	}
	if report["created"].(float64) != 2 {
		t.Fatalf("created = %v", report["created"])
	}

	// second import: unchanged, exit 0
	code, _, stderr = runForTest(t, "import", "--config", cfg2, "--from", outDir, "--create-projects")
	if code != 0 {
		t.Fatalf("idempotent import exit %d: %s", code, stderr)
	}

	// rollback rejected
	code, _, stderr = runForTest(t, "import", "--config", cfg2, "--from", outDir, "--rollback", "x")
	if code != 2 || !strings.Contains(stderr, "not supported") {
		t.Fatalf("rollback exit=%d stderr=%q", code, stderr)
	}

	// missing --from
	code, _, _ = runForTest(t, "import", "--config", cfg2)
	if code != 2 {
		t.Fatalf("missing from exit=%d", code)
	}

	// missing --out
	code, _, _ = runForTest(t, "export", "--config", cfg)
	if code != 2 {
		t.Fatalf("missing out exit=%d", code)
	}
}

func TestExchangeCLIZipAndDryRun(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	runForTestOK := func(args ...string) string {
		t.Helper()
		code, stdout, stderr := runForTest(t, args...)
		if code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, stderr)
		}
		return stdout
	}
	runForTestOK("init", "--mode", "local", "--data-dir", dataDir)
	runForTestOK("note", "--create", "--config", cfg, "--project", "demo", "--title", "n", "--body", "b")

	zipPath := filepath.Join(t.TempDir(), "bundle.zip")
	runForTestOK("export", "--config", cfg, "--out", zipPath)

	dataDir2 := filepath.Join(t.TempDir(), "brain2")
	cfg2 := filepath.Join(dataDir2, "brain.yaml")
	runForTestOK("init", "--mode", "local", "--data-dir", dataDir2)

	// dry run writes nothing
	code, stdout, stderr := runForTest(t, "import", "--config", cfg2, "--from", zipPath, "--create-projects", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("dryrun exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "\"created\":2") {
		t.Fatalf("dryrun json = %q", stdout)
	}
	// verify nothing written
	code, stdout, _ = runForTest(t, "record", "list", "demo", "--config", cfg2)
	_ = code
	if strings.TrimSpace(stdout) != "" {
		t.Fatalf("dry run wrote records: %q", stdout)
	}
}

// TestExchangeCLIExportScrub drives brain export --scrub end to end on a
// temporary data directory. Planted values are synthetic.
func TestExchangeCLIExportScrub(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	stubLocalNames(t, localNames{Host: "build-host-07.corp.example", Username: "CORP\\alicetest", DisplayName: "Alice Test"})
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	runOK := func(args ...string) string {
		t.Helper()
		code, stdout, stderr := runForTest(t, args...)
		if code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, stderr)
		}
		return stdout
	}
	// The write-time redactor keeps curated patterns out of storage; a bearer
	// value is an ingest-only shape, so it reaches the store and the export.
	bearer := strings.Join([]string{"Authorization: Bearer ", "FAKEFAKEFAKEFAKE", "FAKE0000"}, "")
	planted := []string{"alice@example.com", "+1 202 555 0143", "192.0.2.10", "FAKEFAKEFAKEFAKEFAKE0000", "build-host-07", "alicetest", "Alice Test"}
	runOK("init", "--mode", "local", "--data-dir", dataDir)
	runOK("note", "--create", "--config", cfg, "--project", "demo", "--title", "contact",
		"--body", "Mail alice@example.com or call +1 202 555 0143 about 192.0.2.10 on build-host-07 (Alice Test).")
	runOK("note", "--config", cfg, "--project", "demo", "--title", "curl", "--body", "curl -H '"+bearer+"' https://api.example.org/v1")

	// Default export: unchanged output shape, planted values kept.
	plainDir := filepath.Join(t.TempDir(), "plain")
	if got := runOK("export", "--config", cfg, "--out", plainDir, "--json"); got != "{\"created\":true,\"records\":3}\n" {
		t.Fatalf("default export json = %q", got)
	}
	if got := runOK("export", "--config", cfg, "--out", plainDir); got != "exported 3 records, 1 projects to "+plainDir+"\n" {
		t.Fatalf("default export text = %q", got)
	}
	plainRecords, err := os.ReadFile(filepath.Join(plainDir, "records.jsonl"))
	if err != nil || !strings.Contains(string(plainRecords), "alice@example.com") {
		t.Fatalf("default export lost data: %v", err)
	}

	// --scrub --json: report in the output, values gone from the bundle.
	scrubDir := filepath.Join(t.TempDir(), "scrubbed")
	stdout := runOK("export", "--config", cfg, "--out", scrubDir, "--scrub", "--json")
	var payload struct {
		Created bool `json:"created"`
		Records int  `json:"records"`
		Scrub   struct {
			Strict    bool           `json:"strict"`
			Dropped   int            `json:"dropped"`
			Detectors map[string]int `json:"detectors"`
		} `json:"scrub"`
	}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("scrub json: %v\n%s", err, stdout)
	}
	if !payload.Created || payload.Records != 3 || payload.Scrub.Strict || payload.Scrub.Detectors["email"] != 1 ||
		payload.Scrub.Detectors["phone"] != 1 || payload.Scrub.Detectors["ipv4"] != 1 || payload.Scrub.Detectors["secret"] != 1 ||
		payload.Scrub.Detectors["host"] != 1 || payload.Scrub.Detectors["user"] != 1 {
		t.Fatalf("scrub payload = %+v", payload)
	}
	assertNoPlanted(t, scrubDir, stdout, planted)

	// --scrub --strict, text report: the record with the credential is dropped.
	strictDir := filepath.Join(t.TempDir(), "strict")
	stdout = runOK("export", "--config", cfg, "--out", strictDir, "--scrub", "--strict")
	if !strings.HasPrefix(stdout, "exported 2 records, 1 projects to "+strictDir+"\nscrub (strict): ") ||
		!strings.Contains(stdout, "scrub (strict): 5 replacements in 1 of 4 lines; 1 dropped (1 matches); 2 ids remapped\n") ||
		!strings.Contains(stdout, "  note: 1 of 2 changed, 1 dropped (body 5)") {
		t.Fatalf("strict text = %q", stdout)
	}
	assertNoPlanted(t, strictDir, stdout, planted)

	// --strict alone is a usage error.
	code, _, stderr := runForTest(t, "export", "--config", cfg, "--out", strictDir, "--strict")
	if code != 2 || !strings.Contains(stderr, "--strict requires --scrub") {
		t.Fatalf("strict without scrub exit=%d stderr=%q", code, stderr)
	}
}

func assertNoPlanted(t *testing.T, dir, stdout string, planted []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	texts := map[string]string{"stdout": stdout}
	for _, entry := range entries {
		b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		texts[entry.Name()] = string(b)
	}
	for name, text := range texts {
		for _, value := range planted {
			if strings.Contains(text, value) {
				t.Fatalf("%s contains planted value %q", name, value)
			}
		}
	}
}

// stubLocalNames makes the local host and account names deterministic.
func stubLocalNames(t *testing.T, names localNames) {
	t.Helper()
	previous := localNameSource
	localNameSource = func() localNames { return names }
	t.Cleanup(func() { localNameSource = previous })
}

func TestExportScrubOptions(t *testing.T) {
	cases := []struct {
		name      string
		enabled   bool
		names     localNames
		wantHosts []string
		wantUsers []string
	}{
		{"disabled is nil", false, localNames{Host: "build-host-07"}, nil, nil},
		{"qualified host and domain account", true,
			localNames{Host: "build-host-07.corp.example", Username: `CORP\alicetest`, DisplayName: "Alice Test"},
			[]string{"build-host-07.corp.example", "build-host-07"}, []string{"alicetest", "Alice Test"}},
		{"unix account without display name", true, localNames{Host: "buildbox", Username: "alicetest"},
			[]string{"buildbox"}, []string{"alicetest"}},
		{"nothing known", true, localNames{}, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := exportScrubOptions(tc.enabled, true, tc.names)
			if !tc.enabled {
				if opts != nil {
					t.Fatalf("opts = %+v, want nil", opts)
				}
				return
			}
			if !opts.Strict || strings.Join(opts.KnownHosts, ",") != strings.Join(tc.wantHosts, ",") ||
				strings.Join(opts.KnownUsers, ",") != strings.Join(tc.wantUsers, ",") {
				t.Fatalf("opts = %+v", opts)
			}
		})
	}
}
